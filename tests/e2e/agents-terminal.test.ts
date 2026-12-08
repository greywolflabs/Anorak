import {test, expect} from '@playwright/test';
import {loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// The terminal page and the sign-in terminal of Settings → Agents against a real agent host (./agents-host.ts).
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // what a terminal shows stays out of reports

let host: AgentHost | undefined;
let username = '';
let repo = '';

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'term');
  ({username, repo} = host);
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

test('a terminal into the workspace follows resizes and keeps its shell across reconnects', async ({page}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(60000 * timeoutFactor);
  const sockets: string[] = [];
  const resizes: Array<[number, number]> = [];
  page.on('websocket', (ws) => {
    if (!ws.url().includes('/agents/terminal')) return;
    sockets.push(ws.url());
    ws.on('framesent', ({payload}) => {
      if (typeof payload !== 'string' && payload[0] === 2) resizes.push([payload.readUInt16BE(5), payload.readUInt16BE(7)]);
    });
  });
  const rows = page.locator('.xterm-rows');
  const shows = (text: string | RegExp) => terminalShows(rows, text);
  try {
    await loginUser(page, username);
    await page.goto(`/${username}/${repo}/agents/shell`);
    const status = page.locator('.agent-terminal-bar').getByRole('status');
    await expect(status).toHaveText('Connected', {timeout: 30000 * timeoutFactor}); // a first terminal clones the repo
    const input = page.getByLabel('Terminal input');
    const screen = page.locator('.agent-terminal-screen');
    const run = async (command: string) => {
      await input.focus();
      await page.keyboard.type(`${command}\n`);
    };

    // the typed command shows %s where its output shows the values, so a match is output, not an echo
    const marker = randomString(10), saved = randomString(10);
    await run(`X=${saved}; printf 'M%s:%s\\n' ${marker} $$`);
    await expect.poll(shows(new RegExp(`M${marker}:\\d+`)), {message: "the marker command's output"}).toBe(true);
    const pid = new RegExp(`M${marker}:(\\d+)`).exec(await rows.innerText())![1];

    const before = await screen.getAttribute('data-cols');
    await page.setViewportSize({width: 900, height: 640});
    await expect(screen).not.toHaveAttribute('data-cols', before!);
    await expect(async () => { // the fit settles, and its resize reaches the shell through the host, its PTY and tmux
      const [termRows, termCols] = [Number(await screen.getAttribute('data-rows')), Number(await screen.getAttribute('data-cols'))];
      expect(resizes).toContainEqual([termRows, termCols]);
      const size = randomString(6);
      await run(`printf '${size}%s\\n' "$(stty size)"`);
      // tmux's status line takes a row
      await expect.poll(shows(`${size}${termRows - 1} ${termCols}`), {message: `stty size says ${termRows - 1} ${termCols}`, timeout: 1000}).toBe(true);
    }).toPass({timeout: 10000 * timeoutFactor});

    await page.getByRole('button', {name: 'Reconnect'}).click();
    await expect.poll(() => sockets.length).toBe(2);
    await expect(status).toHaveText('Connected');
    await run(`printf 'R%s:%s\\n' "$X" $$`);
    await expect.poll(shows(`R${saved}:${pid}`), {message: 'the same shell after reconnecting'}).toBe(true);
  } finally {
    await page.close(); // with no page left, a failure's error context has no snapshot of the terminal
  }
});

test('Settings → Agents signs in to Claude in a private terminal, and the page follows the host', async ({page}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(90000 * timeoutFactor);
  const rows = page.locator('.xterm-rows');
  try {
    await loginUser(page, username);
    await page.goto('/user/settings/agents');
    const claude = page.locator('.agent-engine[data-engine="claude"]');
    await expect(claude.getByText('Not connected', {exact: true})).toBeVisible();

    await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
    await expect.poll(terminalShows(rows, 'Paste code here'), {message: "claude's sign-in prompt", timeout: 30000 * timeoutFactor}).toBe(true);
    await expect(page.getByRole('link', {name: 'Open the sign-in page'})).toHaveAttribute('href', 'https://claude.com/cai/oauth/authorize?e2e=1'); // offered beside the screen
    await page.getByLabel('Terminal input').focus();
    await page.keyboard.type('e2e-code\n');
    await expect(page.locator('.agent-sign-in .agent-terminal-bar').getByRole('status')).toHaveText(/The sign-in program ended/);
    // the host checks the sign-in once the program ends and reports it; the page shows that without a reload
    await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
    await expect(claude).toContainText('Subscription · Max');

    await claude.getByRole('button', {name: 'Disconnect Claude on e2e'}).click();
    await page.locator('.g-modal-confirm').getByRole('button', {name: 'Confirm'}).click();
    await expect(claude.getByText('Not connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
  } finally {
    await page.close();
  }
});
