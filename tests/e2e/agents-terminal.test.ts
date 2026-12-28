import {test, expect} from '@playwright/test';
import {apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// The terminal page, a task's terminal drawer and the sign-in terminal of Settings → Agents against a real agent host (./agents-host.ts).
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

test("a task's Terminal button opens a drawer in the task's folder, and hiding it keeps the shell", async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(90000 * timeoutFactor);
  const rows = page.locator('.xterm-rows');
  const shows = (text: string | RegExp) => terminalShows(rows, text);
  let open = 0; // the task's terminal sockets open now
  page.on('websocket', (ws) => {
    if (!ws.url().includes('/agents/terminal?') || !ws.url().includes('task=')) return;
    open++;
    ws.on('close', () => open--);
  });
  try {
    await loginUser(page, username);
    await page.goto('/user/settings/agents'); // a Work turn needs the engine signed in on the host; the test above signed out
    const claude = page.locator('.agent-engine[data-engine="claude"]');
    await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
    await expect.poll(shows('Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
    await page.getByLabel('Terminal input').focus();
    await page.keyboard.type('e2e-code\n');
    await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});

    const planned = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
      headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
      data: {title: 'Plan the docs', base_branch: 'main', engine: 'claude', text: 'Plan a docs page.', mode: 'plan'},
    });
    expect(planned.status()).toBe(201);
    await page.goto(`/${username}/${repo}/agents/${(await planned.json()).index}`);
    await page.getByRole('button', {name: "Open a terminal in this task's folder"}).click();
    const plannedDrawer = page.getByRole('region', {name: 'Terminal'});
    await expect(plannedDrawer.getByRole('status')).toHaveText('This task has no folder yet. It gets one with its first Work turn.', {timeout: 30000 * timeoutFactor});
    await expect(plannedDrawer.getByRole('button', {name: 'Reconnect'})).toBeHidden();
    await expect(plannedDrawer.locator('.agent-terminal-screen')).toBeHidden();
    await plannedDrawer.getByRole('link', {name: "Open the repository's terminal"}).click();
    await expect(page).toHaveURL(new RegExp(`/${username}/${repo}/agents/shell$`));

    const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
      headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
      data: {title: 'Add dark mode', base_branch: 'main', engine: 'claude', text: 'Add a dark mode toggle.', mode: 'build'},
    });
    expect(created.status()).toBe(201);
    const index = (await created.json()).index;
    await page.goto(`/${username}/${repo}/agents/${index}`);
    // the Work turn has its folder once it asks to run the tests
    await expect(page.locator('.agent-approval')).toContainText('pnpm test', {timeout: 30000 * timeoutFactor});

    const button = page.getByRole('button', {name: "Open a terminal in this task's folder"});
    await button.click();
    await expect(button).toHaveAttribute('aria-expanded', 'true');
    const drawer = page.getByRole('region', {name: 'Terminal'});
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    const agentHere = drawer.locator('.agent-task-terminal-working'); // its turn waits on the approval, still in the folder
    const said = drawer.locator('[aria-live="polite"].tw-sr-only');
    const working = 'Anorak is working in this folder right now. Looking around and running tests is fine. Changing files or switching branches here can get in its way.';
    await expect(agentHere).toHaveText(working);
    await expect(said).toHaveText(working); // for a screen reader, which the drawer opened during the turn tells too
    const marker = randomString(10);
    await page.keyboard.type(`printf 'P%s:%s:%s\\n' ${marker} "$(pwd)" $$\n`); // the keyboard is in the terminal as it opens
    await expect.poll(shows(new RegExp(`P${marker}:[^:]+/${index}:\\d+`)), {message: "the shell runs in the task's folder"}).toBe(true);
    const pid = new RegExp(`P${marker}:[^:]+:(\\d+)`).exec(await rows.innerText())![1];
    await page.keyboard.press('Shift+Escape'); // out of the terminal, which keeps Tab
    await expect(drawer.getByRole('button', {name: 'Reconnect'})).toBeFocused();

    const composer = page.locator('.agent-composer-box .cm-content'); // the code-box editor in the textarea's place
    await composer.fill('still here');
    await expect(page.locator('.agent-composer-input')).toHaveValue('still here'); // the message box works with the drawer open

    await drawer.getByRole('button', {name: 'Hide the terminal'}).click();
    await expect(drawer).toBeHidden();
    await expect(button).toBeFocused();
    await expect.poll(() => open, {message: 'hiding closes the connection'}).toBe(0);
    await button.click();
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    await page.keyboard.type(`printf 'Q%s\\n' $$\n`);
    await expect.poll(shows(`Q${pid}`), {message: 'the same shell after hiding and opening again'}).toBe(true);

    const input = page.getByLabel('Terminal input');
    const sttyRows = async () => { // the lines the shell itself was told, past the host, its PTY and tmux
      const m = randomString(8);
      await page.keyboard.type(`printf 'S%s:' ${m}; stty size\n`);
      await expect.poll(shows(new RegExp(`S${m}:\\d+ \\d+`)), {message: 'stty size'}).toBe(true);
      return Number(new RegExp(`S${m}:(\\d+) \\d+`).exec(await rows.innerText())![1]);
    };
    await page.keyboard.press('Control+Backquote'); // from inside the terminal, which passes it to the page
    await expect(drawer).toBeHidden();
    await expect(button).toBeFocused();
    await page.evaluate(() => (document.activeElement as HTMLElement).blur()); // from the page, the keyboard in nothing
    await page.keyboard.press('Control+Backquote');
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    await expect(input).toBeFocused();
    await page.keyboard.press('Control+Backquote');
    await expect(drawer).toBeHidden();
    await expect(button).toBeFocused();
    await composer.focus();
    await page.keyboard.press('Control+Backquote');
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    await expect(input).toBeFocused();
    const before = await sttyRows();
    const edge = page.getByRole('separator', {name: 'Resize the terminal'});
    await expect(edge).toHaveAttribute('aria-valuenow', '150');
    const box = (await edge.boundingBox())!;
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2 - 60, {steps: 5});
    await page.mouse.up();
    await expect(edge).toHaveAttribute('aria-valuenow', '210');
    await expect(input).toBeFocused(); // dragging doesn't take the keyboard out of the terminal
    await expect.poll(sttyRows, {message: 'the shell has more lines after the drag'}).toBeGreaterThan(before);
    await page.keyboard.press('Control+Backquote');
    await expect(drawer).toBeHidden();
    await expect(composer).toBeFocused(); // back where the keyboard was before Ctrl+` opened it

    await page.keyboard.press('Control+Backquote');
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    await page.reload(); // the drawer the person opened in this tab comes back, at the height they dragged it to
    await expect(drawer.getByRole('status')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    await expect(edge).toHaveAttribute('aria-valuenow', '210');
    await expect(input).not.toBeFocused(); // a reload doesn't put the keyboard in it
    await edge.focus();
    await page.keyboard.press('End');
    await expect(edge).toHaveAttribute('aria-valuenow', '84');
    await page.keyboard.press('ArrowUp');
    await expect(edge).toHaveAttribute('aria-valuenow', '100');
    await page.keyboard.press('Home');
    const tallest = (await edge.getAttribute('aria-valuemax'))!;
    await expect(edge).toHaveAttribute('aria-valuenow', tallest);
    const viewport = page.viewportSize()!;
    await page.setViewportSize({width: viewport.width, height: viewport.height - 120}); // a shorter window shrinks it
    await expect.poll(async () => Number(await edge.getAttribute('aria-valuenow'))).toBeLessThan(Number(tallest));
    await page.setViewportSize(viewport); // and it grows back to the kept height
    await expect(edge).toHaveAttribute('aria-valuenow', tallest);
    await edge.dblclick();
    await expect(edge).toHaveAttribute('aria-valuenow', '150');

    await page.locator('.agent-approval').getByRole('button', {name: 'Allow once'}).click();
    await expect(agentHere).toBeHidden({timeout: 30000 * timeoutFactor}); // the turn ended, no reload
    await expect(said).toHaveText('');
    await composer.fill('Run the tests again.');
    await composer.press('Enter');
    await expect(agentHere).toBeVisible({timeout: 30000 * timeoutFactor}); // the next Work turn, in the open drawer
    await expect(said).toHaveText(working);
    await input.focus();

    await page.setViewportSize({width: 390, height: 800}); // a phone: the button opens the Terminal page full screen instead
    await expect(drawer).toBeHidden();
    const link = page.getByRole('link', {name: "Open a terminal in this task's folder"});
    await expect(link).toBeFocused(); // the keyboard was in the terminal
    await expect(link).toHaveAttribute('href', `/${username}/${repo}/agents/shell?task=${index}`);
    await link.click();
    await expect(page.locator('.agent-terminal-bar [role="status"]')).toHaveText("Connected. This task's folder", {timeout: 30000 * timeoutFactor});
    expect((await page.locator('.agent-terminal-bar').boundingBox())!.height).toBeLessThan(50); // one line: "Connected" is for screen readers only
    await expect(page.locator('.agent-task-terminal-working')).toHaveText(working); // the turn still waits in the folder
    await expect(page.getByRole('button', {name: 'Reconnect'})).toBeVisible(); // its icon
    await page.keyboard.type(`printf 'R%s\\n' $$\n`);
    await expect.poll(shows(`R${pid}`), {message: "the task's shell, full screen"}).toBe(true);
    await page.locator('.agent-terminal-back').getByRole('link', {name: 'Add dark mode'}).click(); // the way back, also in the phone app
    await expect(page).toHaveURL(new RegExp(`/${username}/${repo}/agents/${index}$`));
  } finally {
    await page.close();
  }
});
