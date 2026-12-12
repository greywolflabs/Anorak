import {test, expect, type APIRequestContext, type APIResponse, type Browser, type CDPSession, type Locator, type Page} from '@playwright/test';
import {spawn, type ChildProcess} from 'node:child_process';
import {appendFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {env} from 'node:process';
import {apiHeaders, apiUserHeaders, baseUrl, loginUser, testUserPassword} from '../../tests/e2e/utils.ts';
import {terminalShows} from '../../tests/e2e/agents-host.ts';

// The homepage's recording and close-ups, taken by record.sh against a throwaway server: real Anorak with a real agent
// host, whose engine plays the homepage script of tests/e2e/terminalhost, so every release records the same take.
// Writes to HOMEPAGE_OUT: frames/ and take.json for the recording, still.jpg, review-loop.png, canvas.png, agent-card.png,
// ask-permission.png and phone.png.

const out = env.HOMEPAGE_OUT!;
const scale = Number(env.HOMEPAGE_SCALE) || 1.5; // the recording's size over the 1280x800 page it shows
const user = 'alex', code = 'webapp', ci = 'webapp-ci';
const sentence = 'Add a dark mode toggle to the settings page';

test.describe.configure({mode: 'serial'});

const seedFiles: Record<string, string> = {
  'README.md': '# webapp\n\nThe team\'s web app: a dashboard and the account settings, in TypeScript with Vite.\n\n```sh\npnpm install\npnpm dev\n```\n',
  'AGENTS.md': 'Run `pnpm test` before you commit. Keep each page in its own file under `src/`.\n',
  'package.json': `{\n  "name": "webapp",\n  "private": true,\n  "type": "module",\n  "scripts": {\n    "dev": "vite",\n    "build": "vite build",\n    "test": "vitest run"\n  },\n  "devDependencies": {\n    "vite": "^7.2.0",\n    "vitest": "^4.0.0"\n  }\n}\n`,
  'index.html': '<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n<title>webapp</title>\n</head>\n<body>\n<main id="app"></main>\n<script type="module" src="/src/main.ts"></script>\n</body>\n</html>\n',
  'src/main.ts': `import {dashboardPage} from './dashboard.ts';\nimport {settingsPage} from './settings.ts';\n\nconst root = document.querySelector<HTMLElement>('#app')!;\nconst pages: Record<string, (root: HTMLElement) => void> = {'/': dashboardPage, '/settings': settingsPage};\n(pages[location.pathname] ?? dashboardPage)(root);\n`,
  'src/page.ts': `export type Field = {label: string, input: 'text' | 'checkbox', name: string};\n\nexport function renderPage(root: HTMLElement, title: string, fields: Field[]) {\n  const heading = document.createElement('h1');\n  heading.textContent = title;\n  root.replaceChildren(heading, ...fields.map((field) => {\n    const label = document.createElement('label');\n    const input = document.createElement('input');\n    input.type = field.input;\n    input.name = field.name;\n    label.append(field.label, input);\n    return label;\n  }));\n}\n`,
  'src/dashboard.ts': `import {renderPage} from './page.ts';\n\nexport function dashboardPage(root: HTMLElement) {\n  renderPage(root, 'Dashboard', []);\n}\n`,
  'src/settings.ts': `import {renderPage} from './page.ts';\n\nexport function settingsPage(root: HTMLElement) {\n  renderPage(root, 'Settings', [\n    {label: 'Display name', input: 'text', name: 'name'},\n    {label: 'Email notifications', input: 'checkbox', name: 'email'},\n  ]);\n}\n`,
  'src/settings.test.ts': `import {expect, test} from 'vitest';\nimport {settingsPage} from './settings.ts';\n\ntest('renders the heading', () => {\n  const root = document.createElement('main');\n  settingsPage(root);\n  expect(root.querySelector('h1')!.textContent).toBe('Settings');\n});\n\ntest('renders the display name', () => {\n  const root = document.createElement('main');\n  settingsPage(root);\n  expect(root.querySelector('input[name="name"]')).not.toBeNull();\n});\n\ntest('renders the notifications box', () => {\n  const root = document.createElement('main');\n  settingsPage(root);\n  expect(root.querySelector<HTMLInputElement>('input[name="email"]')!.type).toBe('checkbox');\n});\n`,
};

// the pipeline the pull request starts: an agent checks it, alex approves, and a tool merges it
const pipelineFile = `on:
  pull_request:
    types: [opened, synchronize]
jobs:
  check:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          engine: claude
          prompt: Check that the change has tests, and write a one-line release note.
          tools: read_diff, comment_on_pull_request
          outputs: |
            verdict: text
            note: text
          fail-if: outputs.verdict == 'block'
  approve:
    needs: check
    runs-on: anorak
    steps:
      - uses: anorak/approval@v1
        with:
          approvers: alex
          message: Merge the pull request?
  merge:
    needs: approve
    runs-on: anorak
    steps:
      - uses: anorak/tool@v1
        with:
          tool: merge_pull_request
          number: \${{ github.event.pull_request.number }}
`;

const api = (path: string) => `${baseUrl()}/api/v1${path}`;

async function ok(res: Promise<APIResponse>, what: string) {
  const r = await res;
  expect(r.ok(), `${what}: ${r.status()} ${await r.text()}`).toBe(true);
  return r.status() === 204 ? null : r.json();
}

async function makeRepo(request: APIRequestContext, name: string, description: string, files: Record<string, string>) {
  const headers = apiUserHeaders(user);
  await ok(request.post(api('/user/repos'), {headers, data: {name, description, auto_init: true, readme: 'Default', default_branch: 'main'}}), `create ${name}`);
  const readme = await ok(request.get(api(`/repos/${user}/${name}/contents/README.md`), {headers}), 'read README');
  await ok(request.post(api(`/repos/${user}/${name}/contents`), {headers, data: {
    branch: 'main', message: 'Initial files',
    files: Object.entries(files).map(([path, content]) => ({
      operation: path === 'README.md' ? 'update' : 'create', path, sha: path === 'README.md' ? readme.sha : undefined,
      content: Buffer.from(content, 'utf8').toString('base64'),
    })),
  }}), `files of ${name}`);
}

// startHost registers the agent host for repo, runs it with the homepage script, and assigns it there
async function startHost(request: APIRequestContext, repo: string): Promise<{proc: ChildProcess, dir: string}> {
  const headers = apiUserHeaders(user);
  const person = (await ok(request.get(api(`/users/${user}`), {headers}), 'read alex')).id;
  const token = (await ok(request.post(api(`/repos/${user}/${repo}/agents/hosts/registration-tokens`), {headers}), 'host token')).token;
  const dir = mkdtempSync(join(tmpdir(), 'ahp-')); // short, as the tmux socket path under it must be
  writeFileSync(join(dir, 'host.json'), JSON.stringify({url: baseUrl(), token, person, root: dir, script: 'homepage'}), {mode: 0o600});
  const proc = spawn(env.ANORAK_E2E_TERMINAL_HOST!, [], {env: {...env, ANORAK_E2E_HOST_CONFIG: join(dir, 'host.json')}, stdio: ['ignore', 'pipe', 'pipe']});
  let stdout = '', stderr = '';
  const id = await new Promise<number>((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`the host didn't connect:\n${stderr}`)), 60000);
    const check = () => {
      const m = /^host (\d+)$/m.exec(stdout);
      if (m && stderr.includes('terminal control socket connected')) {
        clearTimeout(timer);
        resolve(Number(m[1]));
      }
    };
    proc.stdout.on('data', (c) => {
      stdout += c;
      check();
    });
    proc.stderr.on('data', (c) => {
      stderr += c;
      appendFileSync(join(out, 'host.log'), c);
      check();
    });
    proc.on('exit', (c) => reject(new Error(`the host exited with ${c}:\n${stderr}`)));
  });
  await ok(request.put(api(`/repos/${user}/${repo}/agents/host`), {headers, data: {host_id: id}}), 'assign the host');
  return {proc, dir};
}

async function seed(page: Page, request: APIRequestContext) {
  await ok(request.post(api('/admin/users'), {headers: apiHeaders(), data: {
    username: user, full_name: 'Alex Rivera', email: 'alex@example.com', password: testUserPassword, must_change_password: false,
  }}), 'create alex');
  const headers = apiUserHeaders(user);
  await ok(request.post(api('/user/avatar'), {headers, data: {image: readFileSync(join(import.meta.dirname, 'avatar.png')).toString('base64')}}), 'avatar');
  await makeRepo(request, code, 'The team\'s web app: dashboard and account settings', seedFiles);
  await makeRepo(request, 'website', 'The public site', {'README.md': '# website\n\nThe public site, built with Astro.\n'});
  await makeRepo(request, 'old-site', 'The old site, before it moved to alex/website', {'README.md': '# old-site\n\nMoved to alex/website.\n'});
  await makeRepo(request, ci, 'Pipelines for alex/webapp', {'README.md': '# webapp-ci\n\nThe pipelines of alex/webapp.\n', 'pipelines/merge.yaml': pipelineFile});

  await loginUser(page, user);
  await page.goto(`/${user}/${ci}/settings/pipelines`); // a pipeline repository, whose pipeline webapp uses
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.locator('form', {has: page.locator('input[name="pipeline_repo"]')}).getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();
  await ok(request.post(api(`/repos/${user}/${code}/pipelines`), {headers, data: {
    name: 'merge', source: {repo: `${user}/${ci}`, pipelines: 'pipelines/merge.yaml'}, triggers: [{type: 'pull_request'}],
  }}), 'use the pipeline');

  const make = async (name: string, model: string, effort: string, instructions: string) =>
    (await ok(request.post(api('/user/agents/profiles'), {headers, data: {name, engine: 'claude', model, effort, instructions}}), `agent ${name}`)).id as number;
  const coder = await make('Web app', 'claude-opus-5-5', 'medium', 'Work in TypeScript. Run pnpm test before you commit, and add a test with each change.');
  const security = await make('Security reviewer', 'claude-sonnet-5-5', 'medium',
    'Review for security only: input validation, permission checks, secrets in logs or URLs, and unsafe HTML. Ignore style.');
  await ok(request.put(api('/user/agents/lists'), {headers, data: {coding: [coder], reviewers: [security]}}), 'agent lists');

  const host = await startHost(request, code);
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  await claude.getByRole('button', {name: /^Connect Claude on/}).click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here')).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible();
  const commands = page.getByRole('group', {name: "Run commands and edit files in the task's copy"});
  await commands.getByText('Do it', {exact: true}).click();
  await page.locator('form', {has: commands}).getByRole('button', {name: 'Save'}).click();
  await expect(commands.getByRole('radio', {name: 'Do it'})).toBeChecked();

  const csrf = await page.evaluate(() => (window as any).config.csrfToken);
  const repoID = (await ok(request.get(api(`/repos/${user}/${code}`), {headers}), 'read webapp')).id;
  await ok(page.request.post('/user/settings/agents/repos', {headers: {'X-Csrf-Token': csrf, 'Content-Type': 'application/json'},
    data: {rows: [{repo_id: repoID, coding_agent: coder, reviewers_mode: 'only', reviewers: [security]}]}}), 'repository default');
  return host;
}

// homeCompose opens Home with webapp picked in its task box
async function homeCompose(page: Page) {
  await page.goto('/');
  const box = page.locator('.agents-home-compose');
  await box.getByLabel('Repository', {exact: true}).click();
  await box.getByLabel('Filter repositories…').fill(code);
  await box.locator('.agents-home-repo .item', {hasText: new RegExp(`^${user}/${code}$`)}).click();
  return box;
}

// Recorder keeps the page's screencast frames with their times, and the stretches the take leaves out
class Recorder {
  frames: {t: number, file: string}[] = [];
  cuts: [number, number][] = [];
  chapters: {name: string, t: number}[] = [];
  start = 0;
  end = 0;
  private cdp: CDPSession;
  private constructor(cdp: CDPSession) {
    this.cdp = cdp;
  }

  static async begin(page: Page) {
    const dir = join(out, 'frames');
    rmSync(dir, {recursive: true, force: true});
    mkdirSync(dir, {recursive: true});
    const r = new Recorder(await page.context().newCDPSession(page));
    r.cdp.on('Page.screencastFrame', async (f) => {
      const file = `${String(r.frames.length).padStart(5, '0')}.jpg`;
      writeFileSync(join(dir, file), Buffer.from(f.data, 'base64'));
      r.frames.push({t: f.metadata.timestamp!, file}); // seconds since 1970 (CDP's TimeSinceEpoch), the clock Date.now() reads
      try {
        await r.cdp.send('Page.screencastFrameAck', {sessionId: f.sessionId});
      } catch {} // the screencast stopped
    });
    await r.cdp.send('Page.startScreencast', {format: 'jpeg', quality: 92, everyNthFrame: 1});
    r.start = Date.now() / 1000;
    return r;
  }

  chapter(name: string) {
    this.chapters.push({name, t: Date.now() / 1000});
  }

  // wait runs a wait on the product and keeps only its first and last moments, so a slow turn doesn't drag
  async wait<T>(fn: () => Promise<T>, keep = 0.35): Promise<T> {
    const t0 = Date.now() / 1000;
    const result = await fn();
    const t1 = Date.now() / 1000;
    if (t1 - t0 > 3 * keep) this.cuts.push([t0 + keep, t1 - keep]);
    return result;
  }

  // jump leaves a page load out entirely: the take cuts from the click to the next page, settled
  async jump(fn: () => Promise<void>) {
    const t0 = Date.now() / 1000;
    await fn();
    this.cuts.push([t0, Date.now() / 1000]);
  }

  async finish() {
    this.end = Date.now() / 1000;
    await this.cdp.send('Page.stopScreencast');
    writeFileSync(join(out, 'take.json'), JSON.stringify({start: this.start, end: this.end, frames: this.frames, cuts: this.cuts, chapters: this.chapters}));
  }
}

// the pointer as a person would see it, drawn into the page since a headless browser draws none
async function showPointer(page: Page) {
  await page.addInitScript(() => {
    const draw = () => {
      const p = document.createElement('div');
      p.id = 'homepage-pointer';
      p.innerHTML = '<svg width="22" height="22" viewBox="0 0 24 24"><path d="M5 3l14 8-6 1.5L10 19z" fill="#fff" stroke="#000" stroke-width="1.5" stroke-linejoin="round"/></svg>';
      p.style.cssText = 'position:fixed;left:0;top:0;z-index:2147483647;pointer-events:none;transform:translate(-100px,-100px)';
      document.documentElement.append(p);
      const zoom = () => Number(getComputedStyle(document.documentElement).zoom) || 1;
      addEventListener('mousemove', (e: MouseEvent) => {
        p.style.transform = `translate(${e.clientX / zoom() - 5}px,${e.clientY / zoom() - 3}px)`;
      }, true);
    };
    if (document.documentElement) draw(); else addEventListener('DOMContentLoaded', draw);
  });
}

async function zoomed(page: Page) {
  if (scale === 1) return;
  await page.addInitScript((z) => {
    const set = () => {
      document.documentElement.style.zoom = String(z);
    };
    if (document.documentElement) set(); else addEventListener('DOMContentLoaded', set);
  }, scale);
}

// click moves the pointer to the target the way a hand does, then clicks
async function click(page: Page, target: Locator) {
  await target.scrollIntoViewIfNeeded();
  const box = (await target.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, {steps: 18});
  await page.waitForTimeout(150);
  await target.click();
}

async function hold(page: Page, ms: number) {
  await page.waitForTimeout(ms);
}

test('homepage recording and close-ups', async ({page, browser, request}) => {
  mkdirSync(out, {recursive: true});
  const host = await seed(page, request);
  const debug = async (at: Page, name: string) => { if (env.HOMEPAGE_DEBUG) await at.screenshot({path: join(out, `debug-${name}.png`)}); };
  try {
    // close-ups at twice the page's pixels, from a page of their own
    const sharp = await browser.newContext({viewport: {width: 1280, height: 1000}, deviceScaleFactor: 2, colorScheme: 'dark', locale: 'en-US', timezoneId: 'UTC'});
    const sharpPage = await sharp.newPage();
    await loginUser(sharpPage, user);

    // the take, in its own page at the recording's size
    const rec = await browser.newContext({viewport: {width: 1280 * scale, height: 800 * scale}, colorScheme: 'dark', locale: 'en-US', timezoneId: 'UTC'});
    const take = await rec.newPage();
    await loginUser(take, user);
    await zoomed(take);
    await showPointer(take);
    const box = await homeCompose(take);
    await take.mouse.move(640 * scale, 700 * scale);
    await hold(take, 600);

    const r = await Recorder.begin(take);
    r.chapter('Ask');
    const prompt = take.getByLabel('What an agent should do');
    await click(take, prompt);
    await take.keyboard.type(sentence, {delay: 32});
    await hold(take, 500);
    await click(take, box.getByRole('button', {name: 'Start task'}));
    await r.jump(async () => {
      await take.waitForURL(/\/agents\/\d+$/);
      await expect(take.locator('.agent-chat').getByText(sentence)).toBeVisible();
    });

    r.chapter('Work');
    const chat = take.locator('.agent-chat');
    await r.wait(() => expect(chat.getByText('the choice is kept for the next visit')).toBeVisible());
    await hold(take, 1300);

    r.chapter('Review');
    const changes = chat.locator('.agent-review', {hasText: 'Changes needed'});
    await r.wait(() => expect(changes).toBeVisible());
    await hold(take, 2200);

    r.chapter('Fix');
    await r.wait(() => expect(chat.getByText('Only light and dark are read back')).toBeVisible());
    await hold(take, 900);
    const signed = chat.locator('.agent-review', {hasText: 'Signed off'});
    await r.wait(() => expect(signed).toBeVisible());
    await hold(take, 400);
    await take.screenshot({path: join(out, 'still.jpg'), type: 'jpeg', quality: 88});
    await hold(take, 900);
    await debug(take, 'signed');

    r.chapter('Merge');
    const taskUrl = take.url();
    const side = take.locator('.agent-git');
    await click(take, side.getByRole('button', {name: 'Open pull request'}));
    const run = take.getByRole('group', {name: 'Pipeline runs'}).getByRole('link', {name: /^merge #\d+/}); // the run the pull request started
    await r.wait(() => expect(run).toBeVisible());
    await hold(take, 700);
    await click(take, run);
    const waiting = take.getByRole('link', {name: /^approve waiting/});
    await r.jump(async () => {
      await take.waitForURL(/\/runs\/\d+/);
      await expect(waiting).toBeVisible();
      await shotCanvas(sharpPage, request); // the run on the canvas, waiting for its approval
    });
    await hold(take, 1200);
    await debug(take, 'run-waiting');
    await click(take, waiting);
    const approval = take.getByRole('button', {name: 'Approve', exact: true});
    await r.jump(async () => {
      await expect(approval).toBeVisible();
      await hold(take, 300);
    });
    await hold(take, 700);
    await debug(take, 'approval');
    await click(take, approval);
    await hold(take, 700);
    await click(take, take.getByRole('link', {name: 'Summary', exact: true}));
    await r.jump(async () => {
      await take.waitForURL(/\/runs\/\d+$/);
      await hold(take, 300);
    });
    await r.wait(() => expect(take.getByText('Success', {exact: true})).toBeVisible({timeout: 60000})); // merged by the tool node
    await hold(take, 1600);
    await debug(take, 'run-done');
    const pulls = await ok(request.get(api(`/repos/${user}/${code}/pulls?state=all`), {headers: apiUserHeaders(user)}), 'pulls');
    await r.jump(async () => {
      await take.goto(`/${user}/${code}/pulls/${pulls[0].number}`);
      await expect(take.locator('.issue-title-meta').getByText('Merged', {exact: true})).toBeVisible();
      await hold(take, 500);
    });
    await hold(take, 2400);
    await r.finish();
    await debug(take, 'merged');
    await rec.close();

    // the other close-ups: the review loop, the agent asking before it deletes a repository, the phone
    await sharpPage.goto(taskUrl);
    await shotReviewLoop(sharpPage);
    await shotAsk(sharpPage, browser);
    await sharp.close();
  } finally {
    host.proc.kill('SIGTERM');
    await new Promise((resolve) => setTimeout(resolve, 3000));
    rmSync(host.dir, {recursive: true, force: true});
  }
});

async function shotReviewLoop(page: Page) {
  const chat = page.locator('.agent-chat');
  const first = chat.locator('.agent-review', {hasText: 'Changes needed'}).first();
  const last = chat.locator('.agent-review', {hasText: 'Signed off'}).last();
  await first.scrollIntoViewIfNeeded();
  const a = (await first.boundingBox())!, b = (await last.boundingBox())!;
  await page.mouse.move(0, 0);
  await page.screenshot({path: join(out, 'review-loop.png'), animations: 'disabled',
    clip: {x: a.x - 16, y: a.y - 16, width: Math.max(a.width, b.width) + 32, height: b.y + b.height - a.y + 32}});
}

// the pipeline's graph with its live run, and the agent node's card from its own page
async function shotCanvas(page: Page, request: APIRequestContext) {
  const runs = await ok(request.get(api(`/repos/${user}/${code}/actions/runs`), {headers: apiUserHeaders(user)}), 'runs');
  await page.goto(`/${user}/${code}/actions/runs/${runs.workflow_runs[0].run_number}`);
  await expect(page.getByRole('link', {name: /^approve waiting/})).toBeVisible();
  await page.goto(`/${user}/${ci}/pipelines?file=pipelines/merge.yaml`);
  const gotIt = page.getByRole('button', {name: 'Got it'});
  if (await gotIt.isVisible()) await gotIt.click();
  const graph = page.locator('#pipeline-graph');
  await expect(graph.getByText('approve', {exact: true})).toBeVisible();
  await page.waitForTimeout(800);
  await page.mouse.move(0, 0);
  await graph.screenshot({path: join(out, 'canvas.png'), animations: 'disabled'});

  await page.goto(`/${user}/${ci}/pipelines/pipelines/merge.yaml/check`);
  await expect(page.getByRole('textbox', {name: 'Prompt'})).toHaveValue('Check that the change has tests, and write a one-line release note.');
  const card = page.locator('.pb-card', {has: page.locator('.pb-card-h', {hasText: /^Agent$/})});
  const tools = card.getByRole('button', {name: '+ Tool'}); // under the tools the node lists
  await card.scrollIntoViewIfNeeded();
  await page.waitForTimeout(500);
  const a = (await card.boundingBox())!, b = (await tools.boundingBox())!;
  await page.screenshot({path: join(out, 'agent-card.png'), animations: 'disabled', clip: {x: a.x, y: a.y, width: a.width, height: b.y + b.height + 6 - a.y}});
}

// the agent asking before it deletes a repository, on a computer and on a phone: the installed app shows the page
// without the browser's bars, so a phone-sized page is what it shows
async function shotAsk(page: Page, browser: Browser) {
  const box = await homeCompose(page);
  await page.getByLabel('What an agent should do').fill('Remove the old copy of the site');
  await box.getByRole('button', {name: 'Start task'}).click();
  await page.waitForURL(/\/agents\/\d+$/);
  const asks = page.getByRole('group', {name: 'Your agent asks'});
  await expect(asks).toContainText('alex/old-site');
  const says = page.locator('.agent-chat').getByText('The old site has moved').first(); // from the agent's message down
  await says.scrollIntoViewIfNeeded();
  await page.mouse.move(0, 0);
  await page.waitForTimeout(500);
  const chat = (await page.locator('.agent-chat').boundingBox())!, a = (await says.boundingBox())!, b = (await asks.boundingBox())!;
  await page.screenshot({path: join(out, 'ask-permission.png'), animations: 'disabled',
    clip: {x: chat.x, y: a.y - 36, width: b.x + b.width + 16 - chat.x, height: b.y + b.height - a.y + 52}});

  const phone = await browser.newContext({viewport: {width: 390, height: 844}, deviceScaleFactor: 3, isMobile: true, hasTouch: true,
    colorScheme: 'dark', locale: 'en-US', timezoneId: 'UTC'});
  const small = await phone.newPage();
  await loginUser(small, user);
  await small.goto(page.url());
  await expect(small.getByRole('group', {name: 'Your agent asks'})).toContainText('alex/old-site');
  await small.locator('.agent-chat').getByText('Anorak', {exact: true}).first().evaluate((e) => e.scrollIntoView({block: 'start'}));
  await small.waitForTimeout(500);
  await small.screenshot({path: join(out, 'phone.png'), animations: 'disabled'});
  await phone.close();
}
