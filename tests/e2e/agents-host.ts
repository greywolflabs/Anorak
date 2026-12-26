import {env} from 'node:process';
import {spawn, spawnSync, type ChildProcess} from 'node:child_process';
import {mkdtempSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {expect, type APIRequestContext, type Locator} from '@playwright/test';
import {apiCreateRepo, apiCreateUser, apiUserHeaders, baseUrl, randomString} from './utils.ts';

// A real agent host for the agents' end-to-end tests: the runner and sandbox of tests/e2e/terminalhost, as the
// current account, with tmux. `make test-e2e` builds it on Linux and enables agents; without it or tmux the tests are
// skipped, unless ANORAK_E2E_TERMINAL_REQUIRED says they must run.
const hostBinary = env.ANORAK_E2E_TERMINAL_HOST;
export const canRunAgentHost = Boolean(hostBinary) && spawnSync('tmux', ['-V']).status === 0;
export const timeoutFactor = Number(env.GITEA_TEST_E2E_TIMEOUT_FACTOR) || 1;

export type AgentHost = {
  username: string,
  repo: string,
  dir: string,
  proc: ChildProcess,
  exit: Promise<{code: number | null, signal: string | null}>,
};

// requireAgentHost fails when the host must run but can't, and reports whether it can
export function requireAgentHost(): boolean {
  if (!canRunAgentHost && env.ANORAK_E2E_TERMINAL_REQUIRED) throw new Error('the agents tests need tmux and ANORAK_E2E_TERMINAL_HOST');
  return canRunAgentHost;
}

// startAgentHost makes a user with a repo, or the project named so, registers a host for it that maps them, and assigns it.
// pictures gives the host a fake preview browser, so its Preview shows the app as a picture
export async function startAgentHost(request: APIRequestContext, prefix: string, project?: string, {pictures = false} = {}): Promise<AgentHost> {
  const username = `${prefix}-${randomString(8)}`;
  let repo = `${prefix}-${randomString(8)}`;
  await apiCreateUser(request, username);
  const headers = apiUserHeaders(username);
  const person = (await (await request.get(`${baseUrl()}/api/v1/users/${username}`, {headers})).json()).id;
  if (project) {
    const made = await request.post(`${baseUrl()}/api/v1/user/agents/projects`, {headers, data: {name: project}});
    expect(made.status()).toBe(201);
    repo = (await made.json()).name;
  } else {
    await apiCreateRepo(request, {name: repo, headers}); // with a first commit, which a first terminal clones
  }
  const tokenResponse = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/hosts/registration-tokens`, {headers});
  expect(tokenResponse.status()).toBe(201);
  const dir = mkdtempSync(join(tmpdir(), 'ae2e-')); // short, as the tmux socket path under it must be
  const config = join(dir, 'host.json');
  writeFileSync(config, JSON.stringify({url: baseUrl(), token: (await tokenResponse.json()).token, person, root: dir, pictures}), {mode: 0o600});

  const proc = spawn(hostBinary!, [], {env: {...env, ANORAK_E2E_HOST_CONFIG: config}, stdio: ['ignore', 'pipe', 'pipe']});
  const exit = new Promise<{code: number | null, signal: string | null}>((resolve) => proc.once('exit', (code, signal) => resolve({code, signal})));
  let stdout = '', stderr = '';
  const hostID = await new Promise<number>((resolve, reject) => {
    let id = 0;
    const timer = setTimeout(() => reject(new Error(`the host didn't connect its terminals:\n${stderr}`)), 60000 * timeoutFactor);
    const check = () => {
      id ||= Number(/^host (\d+)$/m.exec(stdout)?.[1] ?? 0);
      if (id && stderr.includes('terminal control socket connected')) {
        clearTimeout(timer);
        resolve(id);
      }
    };
    proc.stdout.on('data', (chunk) => {
      stdout += chunk;
      check();
    });
    proc.stderr.on('data', (chunk) => {
      stderr += chunk;
      check();
    });
    proc.on('exit', (code) => reject(new Error(`the host exited with ${code}:\n${stderr}`)));
  });
  const assign = await request.put(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/host`, {headers, data: {host_id: hostID}});
  expect(assign.ok()).toBe(true);
  return {username, repo, dir, proc, exit};
}

// stopAgentHost stops the host, which ends every shell as it stops, and removes its folder
export async function stopAgentHost(host: AgentHost | undefined) {
  if (!host) return;
  try {
    if (host.proc.exitCode === null && host.proc.signalCode === null) host.proc.kill('SIGTERM');
    let timer: ReturnType<typeof setTimeout> | undefined;
    const stopped = await Promise.race([host.exit, new Promise<null>((resolve) => {
      timer = setTimeout(() => resolve(null), 30000 * timeoutFactor);
    })]);
    clearTimeout(timer);
    if (!stopped) {
      host.proc.kill('SIGKILL');
      throw new Error("the host didn't stop within 30 seconds of SIGTERM");
    }
    expect(stopped, 'the host stopped cleanly').toEqual({code: 0, signal: null});
  } finally {
    rmSync(host.dir, {recursive: true, force: true});
  }
}

// terminalShows says whether the terminal's rows show text, so a failure reports that and never what the terminal shows
export function terminalShows(rows: Locator, text: string | RegExp) {
  return async () => {
    const content = await rows.innerText();
    return typeof text === 'string' ? content.includes(text) : text.test(content);
  };
}
