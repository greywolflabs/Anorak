import {test, expect, type Page} from '@playwright/test';
import {apiAddCollaborator, apiCreateUser, apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// A task's app in its Preview tab, against a real agent host (./agents-host.ts) whose engine starts the app with
// start_app for a task about a preview: the driver opens it from the chat's card, someone else sees only that it runs.
// The host has no preview browser, so the panel says it can't show the app's picture, and the driver opens the real page
// (agents-preview-picture.test.ts has the picture).
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

test.describe.configure({mode: 'default'}); // in turn, on one host

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'preview');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

async function signInClaude(page: Page) {
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  const connect = claude.getByRole('button', {name: 'Connect Claude on e2e', exact: true});
  const disconnect = claude.getByRole('button', {name: 'Disconnect Claude on e2e', exact: true});
  await expect(connect.or(disconnect)).toBeVisible();
  if (await disconnect.isVisible()) return; // an earlier test signed in
  await connect.click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
}

test("the driver sees the task's app in Preview, live, and stops it; someone else sees only that it runs", async ({page, browser, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  const {username, repo} = host!;
  await loginUser(page, username);
  await signInClaude(page);
  const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
    headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
    data: {title: 'Dark mode', base_branch: 'main', engine: 'claude', text: 'Add dark mode and show it in the preview.', mode: 'build'},
  });
  expect(created.status()).toBe(201);
  const taskPath = `/${username}/${repo}/agents/${(await created.json()).index}`;
  await page.goto(taskPath);

  const tabs = page.getByRole('tablist', {name: 'Side panel'});
  const previewTab = tabs.getByRole('tab', {name: /Preview/});
  await previewTab.click();
  const panel = page.locator('#agent-side-panel-preview');
  await expect(panel.getByText('No app is running in this task')).toBeVisible();
  await expect(previewTab.getByRole('img', {name: 'An app is running'})).toBeHidden();

  const chat = page.locator('.agent-chat');
  await chat.locator('.agent-approval').getByRole('button', {name: 'Allow once'}).click({timeout: 30000 * timeoutFactor}); // start_app's card
  const card = chat.locator('.agent-app-card');
  await expect(card).toContainText('App is running', {timeout: 30000 * timeoutFactor}); // live, without a reload
  await expect(card).toContainText('started by the agent');
  await expect(previewTab.getByRole('img', {name: 'An app is running'})).toBeVisible();

  await tabs.getByRole('tab', {name: 'Details'}).click();
  await card.getByRole('button', {name: 'Open preview'}).click();
  await expect(previewTab).toHaveAttribute('aria-selected', 'true');
  await expect(panel.getByRole('heading', {name: "This agent host can't show the app yet"})).toBeVisible();
  await expect(panel.getByRole('status').filter({hasText: "This agent host can't show the app yet"})).toBeAttached();
  await expect(panel).toContainText('Its admin sets it up on that machine, then restarts the agent host:');
  await expect(panel).toContainText('sudo anorak agent-runner preview-browser-setup');
  await expect(panel.getByText('Live picture from the agent host')).toBeHidden(); // drawing C: no foot
  await panel.getByRole('button', {name: 'Show the real page instead'}).click(); // kept for the task
  await expect(panel.getByLabel('Page')).toHaveValue('/settings'); // the page the agent named
  const app = page.frameLocator('.agent-preview-frame');
  await expect(app.getByRole('heading', {name: 'Settings'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await expect(panel).toContainText(/Live from the agent host · [a-z2-7]{26}\.preview\.localhost:\d+/); // the Real page's own address
  await expect(panel.getByRole('button', {name: 'Real page'})).toHaveAttribute('aria-pressed', 'true');

  await panel.getByLabel('Page').fill('/');
  await panel.getByLabel('Page').press('Enter');
  await expect(app.getByRole('heading', {name: 'Home'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await panel.getByRole('button', {name: 'Phone width'}).click();
  await expect(panel.locator('.agent-preview-size')).toContainText('375 ×');
  await panel.getByRole('button', {name: 'Computer width'}).click();
  await expect(panel.locator('.agent-preview-size')).toBeHidden();

  // the bar follows the app: a link, an address it changes itself, back, and a page that has no helper of its own
  const field = panel.getByLabel('Page');
  await app.getByRole('link', {name: 'Look'}).click();
  await expect(field).toHaveValue('/settings?tab=look');
  await app.getByRole('button', {name: 'Themes'}).click();
  await expect(field).toHaveValue('/themes#dark');
  await expect(field).toHaveAttribute('title', 'Themes');
  await app.locator('body').evaluate(() => history.back());
  await expect(field).toHaveValue('/settings?tab=look');
  await field.fill('/typed');
  await field.blur();
  await expect(field).toHaveValue('/settings?tab=look');
  const entered = page.waitForResponse((r) => new URL(r.url()).pathname === '/__anorak/enter');
  await panel.getByRole('button', {name: 'Reload'}).click();
  await entered;
  await expect(field).toHaveAttribute('title', 'Settings'); // said by the page loaded again
  await expect(field).toHaveValue('/settings?tab=look');
  await app.getByRole('link', {name: 'Notes'}).click({delay: 100}); // pressed and let go, as a person does
  await expect(app.getByText('Plain notes')).toBeVisible();
  await expect(field).toHaveValue('/notes.txt');
  await field.fill('/settings?tab=look');
  await field.press('Enter');
  await expect(field).toHaveAttribute('title', 'Settings');
  const heard = await page.evaluateHandle(() => ({leaving: new Promise<void>((resolve) => {
    window.addEventListener('message', (e) => { if (e.data?.anorakPreview === 'leaving') resolve(); });
  })}));
  await app.getByRole('link', {name: 'Notes'}).focus();
  await heard.evaluate((h) => h.leaving); // a person's Enter comes later than the focus, press's own may not
  await page.keyboard.press('Enter');
  await expect(app.getByText('Plain notes')).toBeVisible();
  await expect(field).toHaveValue('/notes.txt');

  // Ask about this page: a picture and where the page is go to the reply box, and nothing is sent
  const box = page.locator('.agent-composer-input');
  const editor = page.locator('.agent-composer-box .cm-content'); // the code-box editor in the textarea's place
  const ask = panel.getByRole('button', {name: 'Ask about this page'});
  const chips = page.locator('.agent-upload-page');
  const noPicture = page.getByText('No picture could be taken of this page');
  await ask.click();
  await expect(box).toHaveValue(/^On `\/notes\.txt` \(port \d+, computer width, \d+ px\): $/);
  await expect(noPicture).toBeVisible();
  await editor.fill('');
  await field.fill('/strict');
  await field.press('Enter');
  await expect(app.getByRole('heading', {name: 'Strict'})).toBeVisible();
  await expect(field).toHaveAttribute('title', 'Strict');
  await ask.click();
  await expect(box).toHaveValue(/^On `\/strict` /);
  await expect(noPicture).toBeVisible();
  await expect(chips).toHaveCount(0);
  await editor.fill('Look at this');
  await panel.getByRole('button', {name: 'Phone width'}).click();
  await field.fill('/settings');
  await field.press('Enter');
  await expect(field).toHaveAttribute('title', 'Settings');
  const messages = await chat.locator('.agent-msg-human').count();
  await ask.click();
  await expect(box).toHaveValue(/^Look at this\nOn `\/settings` \(port \d+, phone width\): $/);
  await expect(chips).toHaveText('Preview · /settings · phone width.png');
  await expect(noPicture).toBeHidden();
  await expect(editor).toBeFocused();
  await app.locator('body').evaluate(() => window.addEventListener('message', (e) => {
    if (e.data.anorakPreview === 'picture') location.assign('/settings?moved=1'); // the app leaves while its picture is drawn
  }));
  await ask.click();
  await expect(chips).toHaveCount(2);
  await expect(chips.last()).toHaveText('Preview · /settings?moved=1 · phone width.png');
  for (let n = 3; n <= 5; n++) {
    await ask.click();
    await expect(chips).toHaveCount(n);
  }
  const typed = await box.inputValue();
  await ask.click();
  await expect(page.getByText('A message holds at most 5 files.')).toBeVisible();
  await expect(box).toHaveValue(typed);
  await expect(chat.locator('.agent-msg-human')).toHaveCount(messages);
  while (await chips.count()) await chips.first().getByRole('button').click();
  await editor.fill('');
  await panel.getByRole('button', {name: 'Computer width'}).click();
  await field.fill('/');
  await field.press('Enter');
  await expect(app.getByRole('heading', {name: 'Home'})).toBeVisible();

  // the agent host can't be reached for a moment: the page says so, keeps trying and comes back by itself
  const passes503 = (url: URL) => url.pathname === `${taskPath}/preview`;
  await page.route(passes503, (route) => route.fulfill({status: 503, json: {error: 'host_unreachable'}}));
  await panel.getByRole('button', {name: 'Reload'}).click();
  await expect(panel.getByRole('heading', {name: "Can't reach the agent host"})).toBeVisible();
  await expect(panel.getByRole('button', {name: 'Reconnect'})).toBeVisible();
  await expect(page.locator('.agent-preview-frame')).toHaveCount(0);
  await page.unroute(passes503);
  await expect(app.getByRole('heading', {name: 'Home'})).toBeVisible({timeout: 30000 * timeoutFactor});

  // someone else who can write to the repo sees that the app runs, and never asks for a pass
  const other = `preview-other-${randomString(8)}`;
  await apiCreateUser(request, other);
  await apiAddCollaborator(request, username, repo, other, {headers: apiUserHeaders(username)});
  const context = await browser.newContext();
  const theirs = await context.newPage();
  const passes: string[] = [];
  theirs.on('request', (r) => {
    if (r.method() === 'POST' && new URL(r.url()).pathname.startsWith(`${taskPath}/preview`)) passes.push(r.url());
  });
  try {
    await loginUser(theirs, other);
    await theirs.goto(taskPath);
    const theirTab = theirs.getByRole('tab', {name: /Preview/});
    await expect(theirTab.getByRole('img', {name: 'An app is running'})).toBeVisible();
    await expect(theirs.locator('.agent-app-card')).toContainText(`Only ${username} can open it`);
    await expect(theirs.locator('.agent-app-card').getByRole('button', {name: 'Open preview'})).toHaveCount(0);
    await theirTab.click();
    await expect(theirs.locator('#agent-side-panel-preview')).toContainText(`Only ${username} can open this preview`);
    await expect(theirs.locator('.agent-preview-frame')).toHaveCount(0);
    expect(passes).toEqual([]);
  } finally {
    await context.close();
  }

  const more = panel.getByRole('button', {name: 'More'});
  await more.click();
  await expect(more).toHaveAttribute('aria-expanded', 'true');
  await panel.getByRole('button', {name: 'Copy address'}).press('Escape');
  await expect(more).toBeFocused(); // Escape closes it and gives the keyboard back to ⋯
  await expect(panel.getByRole('button', {name: 'Copy address'})).toBeHidden();
  await more.click();
  await panel.getByRole('button', {name: 'Stop the app'}).click();
  await expect(card).toContainText('App stopped', {timeout: 30000 * timeoutFactor}); // once the host ended it
  await expect(chat.getByText('The app stopped: the driver stopped it')).toBeVisible();
  await expect(panel.getByRole('heading', {name: 'The app was stopped'})).toBeVisible();
  await expect(panel.getByText('You stopped it.')).toBeVisible();
  await expect(previewTab.getByRole('img', {name: 'An app is running'})).toBeHidden();

  // started again, it crashes: its driver reads what it printed, and hands it to the agent
  await panel.getByRole('button', {name: 'Ask the agent to start it again'}).click();
  await chat.locator('.agent-approval').getByRole('button', {name: 'Allow once'}).click({timeout: 30000 * timeoutFactor});
  await expect(app.getByRole('heading', {name: 'Settings'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await more.click();
  await panel.getByRole('button', {name: "Show the app's output"}).click();
  await expect(panel.locator('.agent-preview-output')).toContainText('ready on 127.0.0.1:');
  await panel.getByRole('button', {name: 'Back'}).click();
  await expect(panel.locator('.agent-preview-output')).toBeHidden();
  await panel.getByLabel('Page').fill('/crash');
  await panel.getByLabel('Page').press('Enter');
  await expect(panel.getByRole('heading', {name: 'The app crashed'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await expect(panel.getByText(/It stopped .* with an error\./)).toBeVisible();
  await expect(panel.locator('.agent-preview-log')).toContainText("Error: Cannot find module './theme'\n    at src/pages/Settings.tsx:3:1");
  await panel.getByRole('button', {name: 'Ask the agent to fix it'}).click();
  await expect(page.locator('.agent-composer-input')).toHaveValue(/Find out why and fix it.*Cannot find module '.\/theme'/s);
});

test('on a phone the driver opens the app full screen from a folded line, and Ask about this page comes back to the chat', async ({page, browser, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  await page.setViewportSize({width: 390, height: 844});
  const {username, repo} = host!;
  await loginUser(page, username);
  await signInClaude(page);
  const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
    headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
    data: {title: 'Phone dark mode', base_branch: 'main', engine: 'claude', text: 'Add dark mode and show it in the preview.', mode: 'build'},
  });
  expect(created.status()).toBe(201);
  const taskPath = `/${username}/${repo}/agents/${(await created.json()).index}`;
  await page.goto(taskPath);
  await expect(page.getByRole('tablist', {name: 'Side panel'})).toHaveCount(0);
  const noSideways = () => page.evaluate(() => [document.scrollingElement!, ...document.querySelectorAll('dialog[open], dialog[open] .agent-preview-bar, .agent-task-side')]
    .every((el) => el.scrollWidth <= el.clientWidth));
  const dialog = page.getByRole('dialog', {name: 'Preview'});

  const none = page.getByRole('button', {name: 'Preview · no app running'}); // before the agent starts it
  await none.click();
  await expect(dialog.getByText('No app is running in this task')).toBeVisible();
  expect(await noSideways()).toBe(true);
  await dialog.getByRole('button', {name: 'Chat'}).click();
  await expect(none).toBeFocused();

  const chat = page.locator('.agent-chat');
  await chat.locator('.agent-approval').getByRole('button', {name: 'Allow once'}).click({timeout: 30000 * timeoutFactor});
  const line = page.getByRole('button', {name: /^Preview · app running on port \d+$/});
  await expect(line).toBeVisible({timeout: 30000 * timeoutFactor});
  const app = page.frameLocator('.agent-preview-frame');
  const shows = async (heading: string) => {
    const again = dialog.getByRole('button', {name: 'Try again'});
    const real = dialog.getByRole('button', {name: 'Show the real page instead'}); // the host has no preview browser
    await expect(async () => { // the test server's one preview port is free within 10 seconds of the end of the run before
      if (await real.isVisible()) await real.click();
      if (await again.isVisible()) await again.click();
      await expect(app.getByRole('heading', {name: heading})).toBeVisible({timeout: 2000});
    }).toPass({timeout: 30000 * timeoutFactor});
  };
  expect(await noSideways()).toBe(true);
  await line.click();
  await expect(dialog.getByRole('button', {name: 'Chat'})).toBeFocused();
  await expect(dialog.getByLabel('Page')).toHaveValue('/settings');
  await shows('Settings');
  await expect(dialog.getByRole('button', {name: 'Phone width'})).toHaveCount(0); // the phone is the phone width
  await expect(dialog.getByRole('button', {name: 'Open in a new browser tab'})).toHaveCount(0);
  expect(await page.locator('.agent-preview-frame').evaluate((el) => el.getBoundingClientRect().width === el.closest('dialog')!.clientWidth)).toBe(true); // the whole width, no 375 px frame
  expect(await noSideways()).toBe(true);
  const more = dialog.getByRole('button', {name: 'More'});
  await more.click();
  await page.keyboard.press('Escape');
  await expect(dialog.getByRole('button', {name: 'Copy address'})).toBeHidden();
  await expect(dialog).toBeVisible(); // Escape closed the list, not the full screen
  await dialog.getByRole('button', {name: 'Chat'}).click();
  await expect(dialog).toBeHidden();
  await expect(line).toBeFocused();
  await expect(page.locator('.agent-preview-frame')).toHaveCount(0); // closed, it keeps no connection

  await chat.locator('.agent-app-card').getByRole('button', {name: 'Open preview'}).click();
  await shows('Settings');
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await line.click();
  await page.evaluate(async () => { // opened again before the close event of the last Chat comes
    const full = document.querySelector<HTMLDialogElement>('#agent-preview-dialog')!;
    full.querySelector<HTMLElement>('.agent-preview-chat')!.click();
    for (let i = 0; i < 1000 && full.open; i++) await Promise.resolve();
    document.querySelector<HTMLElement>('.agent-preview-line')!.click();
  });
  await shows('Settings'); // the late close event left it open
  await expect(dialog).toBeVisible();
  await page.evaluate(() => { // closed by the browser, as Esc or a phone's back does, and opened again before its close event comes
    document.querySelector<HTMLDialogElement>('#agent-preview-dialog')!.close();
    document.querySelector<HTMLElement>('.agent-preview-line')!.click();
  });
  await shows('Settings');
  await expect(dialog).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();

  const box = page.locator('.agent-composer-input');
  await line.click();
  await shows('Settings');
  await dialog.getByRole('button', {name: 'Ask about this page'}).click();
  await expect(dialog).toBeHidden();
  await expect(box).toHaveValue(/^On `\/settings` \(port \d+, phone width\): $/);
  await expect(page.locator('.agent-upload-page')).toHaveText('Preview · /settings · phone width.png');
  await expect(page.locator('.agent-composer-box .cm-content')).toBeFocused();
  expect(await noSideways()).toBe(true);

  // someone else on a phone: the line says who can open it, and opening it asks no pass
  const context = await browser.newContext({viewport: {width: 390, height: 844}});
  const theirs = await context.newPage();
  const passes: string[] = [];
  theirs.on('request', (r) => {
    if (r.method() === 'POST' && new URL(r.url()).pathname === `${taskPath}/preview`) passes.push(r.url());
  });
  try {
    const other = `preview-phone-${randomString(8)}`;
    await apiCreateUser(request, other);
    await apiAddCollaborator(request, username, repo, other, {headers: apiUserHeaders(username)});
    await loginUser(theirs, other);
    await theirs.goto(taskPath);
    await theirs.getByRole('button', {name: `Preview · app running, only ${username} can open it`}).click();
    await expect(theirs.getByRole('dialog', {name: 'Preview'})).toContainText(`Only ${username} can open this preview`);
    expect(passes).toEqual([]);
  } finally {
    await context.close();
  }

  await page.setViewportSize({width: 1280, height: 900}); // wide, Preview is a tab again, and narrow its line comes back
  await page.getByRole('tablist', {name: 'Side panel'}).getByRole('tab', {name: /Preview/}).click();
  await shows('Settings');
  await page.setViewportSize({width: 390, height: 844});
  await expect(page.getByRole('tablist', {name: 'Side panel'})).toHaveCount(0);
  await expect(page.locator('.agent-preview-frame')).toHaveCount(0);
  await line.click();
  await shows('Settings');
  await more.click();
  await dialog.getByRole('button', {name: 'Stop the app'}).click();
  await expect(dialog.getByRole('heading', {name: 'The app was stopped'})).toBeVisible({timeout: 30000 * timeoutFactor});
  expect(await noSideways()).toBe(true);
  await dialog.getByRole('button', {name: 'Chat'}).click();
  const stopped = page.getByRole('button', {name: 'Preview · the app stopped'});
  await stopped.click();
  await page.setViewportSize({width: 1280, height: 900}); // grown while open: it goes on in the Preview tab
  await expect(dialog).toBeHidden();
  await expect(page.getByRole('tab', {name: /Preview/})).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('#agent-side-panel-preview').getByRole('heading', {name: 'The app was stopped'})).toBeVisible();
  await expect(stopped).toBeHidden();
});

test("an app started by hand in a shared project folder's Terminal shows in the task the Terminal was last opened from", async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  const {username, repo} = host!;
  const headers = apiUserHeaders(username);
  const api = `${baseUrl()}/api/v1/repos/${username}/${repo}/agents`;
  expect((await request.put(`${api}/workspace`, {headers, data: {workspace_mode: 'project'}})).ok()).toBe(true);
  await loginUser(page, username);
  await signInClaude(page);
  const paths: string[] = [];
  for (const title of ['Shop', 'Blog']) {
    const created = await request.post(`${api}/tasks`, {
      headers: {...headers, 'Idempotency-Key': randomString(10)}, data: {title, base_branch: 'main', engine: 'claude', text: 'Plan it.', mode: 'plan'},
    });
    expect(created.status()).toBe(201);
    paths.push(`/${username}/${repo}/agents/${(await created.json()).index}`);
  }
  const drawer = page.getByRole('region', {name: 'Terminal'});
  const panel = page.locator('#agent-side-panel-preview');
  const openTerminal = async (path: string) => {
    await page.goto(path);
    await page.getByRole('button', {name: "Open a terminal in this task's folder"}).click();
    await expect(drawer.getByRole('status')).toHaveText(/^Connected/, {timeout: 60000 * timeoutFactor});
  };
  const openPreview = async () => {
    await page.getByRole('tablist', {name: 'Side panel'}).getByRole('tab', {name: /Preview/}).click();
    const again = panel.getByRole('button', {name: 'Try again'});
    const real = panel.getByRole('button', {name: 'Show the real page instead'}); // the host has no preview browser
    await expect(real.or(panel.getByText('from your Terminal'))).toBeVisible({timeout: 60000 * timeoutFactor}); // the host finds the app with its next heartbeat
    await expect(async () => { // the test server's one preview port is free within 10 seconds of the end of the run before
      if (await real.isVisible()) await real.click();
      if (await again.isVisible()) await again.click();
      await expect(page.frameLocator('.agent-preview-frame').getByRole('heading', {name: 'Home'})).toBeVisible({timeout: 2000});
    }).toPass({timeout: 30000 * timeoutFactor});
    await expect(panel).toContainText('from your Terminal');
  };

  await openTerminal(paths[0]);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('anorak-e2e-app\n');
  await openPreview();

  await openTerminal(paths[1]);
  await openPreview();
  await page.goto(paths[0]);
  await expect(drawer.getByRole('status')).toHaveText(/^Connected/, {timeout: 60000 * timeoutFactor}); // brought back, not opened
  await page.getByRole('tablist', {name: 'Side panel'}).getByRole('tab', {name: /Preview/}).click();
  await expect(panel).toContainText('The Terminal was opened from another task, whose Preview shows it now.');
});
