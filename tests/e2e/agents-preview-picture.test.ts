import {text} from 'node:stream/consumers';
import {test, expect, type APIRequestContext, type Locator, type Page} from '@playwright/test';
import {apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// A task's app in its Preview tab as a live picture, against a real agent host (./agents-host.ts) with a fake preview
// browser: a tab is one colour per page, and its title says what the panel sent it (tests/e2e/terminalhost/pictures_test.go),
// which the test reads from the picture's accessible name.
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

test.describe.configure({mode: 'default'}); // in turn, on one host

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'picture', undefined, {pictures: true});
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

// startTask makes a task whose agent starts the app, opens it, and allows start_app
async function startTask(page: Page, request: APIRequestContext, title: string): Promise<string> {
  const {username, repo} = host!;
  await loginUser(page, username);
  await signInClaude(page);
  const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
    headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
    data: {title, base_branch: 'main', engine: 'claude', text: 'Add dark mode and show it in the preview.', mode: 'build'},
  });
  expect(created.status()).toBe(201);
  const taskPath = `/${username}/${repo}/agents/${(await created.json()).index}`;
  await page.goto(taskPath);
  await page.locator('.agent-chat .agent-approval').getByRole('button', {name: 'Allow once'}).click({timeout: 30000 * timeoutFactor}); // start_app's card
  return taskPath;
}

// colourAt is the picture's colour at a point, in CSS pixels
const colourAt = (canvas: Locator, x: number, y: number) => canvas.evaluate((c: HTMLCanvasElement, [px, py]) => {
  const r = window.devicePixelRatio || 1;
  return Array.from(c.getContext('2d')!.getImageData(Math.round(px * r), Math.round(py * r), 1, 1).data.slice(0, 3));
}, [x, y]);
const near = (got: number[], want: number[]) => got.every((v, i) => Math.abs(v - want[i]) <= 12);

test("the driver sees and uses the task's app as a picture: click, type, path, reload, width, Ask about this page and the keyboard", async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  await startTask(page, request, 'Picture');
  const card = page.locator('.agent-chat .agent-app-card');
  await expect(card).toContainText('App is running', {timeout: 30000 * timeoutFactor});
  await card.getByRole('button', {name: 'Open preview'}).click();
  const panel = page.locator('#agent-side-panel-preview');

  // opening, then the picture of the page the agent named, with its bar and its line
  await expect(panel.getByRole('heading', {name: 'Opening the app'})).toBeVisible();
  await expect(panel.getByRole('status')).toHaveText('Opening the app');
  const picture = panel.getByRole('img', {name: /^Live picture of the app: /});
  await expect(picture).toHaveAccessibleName('Live picture of the app: Settings, /settings', {timeout: 20000 * timeoutFactor});
  await expect(panel.getByRole('status')).toHaveText('');
  await expect(panel).toContainText('Live picture from the agent host · localhost:');
  await expect(panel.getByRole('button', {name: 'Open in a new browser tab'})).toHaveCount(0);
  const field = panel.getByLabel('Page');
  await expect(field).toHaveValue('/settings');
  await expect.poll(async () => near(await colourAt(picture, 20, 20), [40, 120, 200])).toBe(true);

  // a click reaches the page where it was made, and gives the picture the keyboard
  const leaveLine = panel.getByText('Press Esc twice to leave the app');
  await picture.click({position: {x: 120, y: 40}});
  await expect(picture).toHaveAccessibleName(/ · clicked 120,40/);
  await expect(leaveLine).toBeVisible();
  await page.keyboard.type('hello');
  await expect(picture).toHaveAccessibleName(/ · typed hello/);
  await page.keyboard.press('Escape');
  await page.keyboard.press('Escape');
  await expect(leaveLine).toBeHidden();
  await expect(picture).toHaveAccessibleName(/ · esc 1 /); // the first went to the app, the second gave the keyboard back
  await page.keyboard.type('x');
  await expect(picture).toHaveAccessibleName(/ · typed hello · /); // nothing reached it
  await page.keyboard.press('Enter'); // takes the keyboard again
  await expect(leaveLine).toBeVisible();
  await panel.getByRole('button', {name: 'Leave the app'}).click();
  await expect(leaveLine).toBeHidden();

  // the bar: a path typed, reload, back, and the width
  await field.fill('/');
  await field.press('Enter');
  await expect(picture).toHaveAccessibleName('Live picture of the app: Home, /');
  await expect.poll(async () => near(await colourAt(picture, 20, 20), [200, 80, 40])).toBe(true);
  await panel.getByRole('button', {name: 'Reload'}).click();
  await expect(picture).toHaveAccessibleName(/^Live picture of the app: Home · reloads 1, \/$/);
  await panel.getByRole('button', {name: 'More'}).click();
  await panel.getByRole('button', {name: 'Back'}).click();
  await expect(picture).toHaveAccessibleName(/^Live picture of the app: Settings.*, \/settings$/);
  await expect(field).toHaveValue('/settings');
  await panel.getByRole('button', {name: 'Phone width'}).click();
  await expect(picture).toHaveAccessibleName(/ · phone, \/settings$/);
  expect((await picture.boundingBox())!.width).toBe(375);
  await panel.getByRole('button', {name: 'Computer width'}).click();
  await expect(picture).not.toHaveAccessibleName(/ · phone/);

  // Ask about this page: the preview browser's own picture and where the page is go to the reply box, and nothing is sent
  const box = page.locator('.agent-composer-input');
  await panel.getByRole('button', {name: 'Ask about this page'}).click();
  await expect(box).toHaveValue(/^On `\/settings` \(port \d+, computer width, \d+ px\): $/);
  await expect(page.locator('.agent-upload-page')).toHaveCount(1);
  await expect(page.getByText('No picture could be taken of this page')).toBeHidden();
  await page.locator('.agent-upload-page').first().getByRole('button').click();
  await page.locator('.agent-composer-box .cm-content').fill(''); // the code-box editor in the textarea's place

  // by keyboard alone: Tab onto the picture, type, Tab goes to the app, Esc twice, Tab moves on
  await panel.getByRole('button', {name: 'More'}).focus();
  await page.keyboard.press('Tab');
  await expect(leaveLine).toBeVisible();
  await expect(page.getByRole('textbox', {name: /^Live picture of the app: Settings/})).toBeFocused();
  await expect(page.getByRole('textbox', {name: /^Live picture of the app: /})).toHaveAccessibleDescription('Press Esc twice to leave the app Leave the app');
  await page.keyboard.type('abc');
  await page.keyboard.press('Tab');
  await expect(picture).toHaveAccessibleName(/ · typed (hello)?abc · .*tab 1/);
  await page.keyboard.press('Escape');
  await page.keyboard.press('Escape');
  await expect(leaveLine).toBeHidden();
  await page.keyboard.press('Shift+Tab'); // let go, Tab and Shift+Tab move on as on any page
  await expect(panel.getByRole('button', {name: 'More'})).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(leaveLine).toBeVisible();
  await page.keyboard.press('Escape');
  await page.keyboard.press('Escape');
  await page.keyboard.press('Tab');
  await expect(panel.getByRole('button', {name: 'Ask about this page'})).toBeFocused();

  // a reload of Anorak's page comes back to the same tab of the preview browser, on the page it was on
  await page.reload();
  await expect(picture).toHaveAccessibleName(/^Live picture of the app: Settings · .*typed (hello)?abc/, {timeout: 20000 * timeoutFactor});
});

test('with a preview domain the driver switches between the picture and the real page, and the task keeps the choice', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  await startTask(page, request, 'Real page');
  const card = page.locator('.agent-chat .agent-app-card');
  await expect(card).toContainText('App is running', {timeout: 30000 * timeoutFactor});
  await card.getByRole('button', {name: 'Open preview'}).click();
  const panel = page.locator('#agent-side-panel-preview');
  const picture = panel.getByRole('img', {name: /^Live picture of the app: /});
  const pictureButton = panel.getByRole('group', {name: 'Show'}).getByRole('button', {name: 'Picture'});
  const realButton = panel.getByRole('group', {name: 'Show'}).getByRole('button', {name: 'Real page'});
  const app = page.frameLocator('.agent-preview-frame');
  await expect(picture).toHaveAccessibleName(/, \/settings$/, {timeout: 20000 * timeoutFactor});
  await expect(pictureButton).toHaveAttribute('aria-pressed', 'true');

  await realButton.click();
  await expect(realButton).toHaveAttribute('aria-pressed', 'true');
  await expect(app.getByRole('heading', {name: 'Settings'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await expect(picture).toHaveCount(0);
  await expect(panel.getByRole('button', {name: 'Open in a new browser tab'})).toBeVisible();
  await expect(panel).toContainText(/Live from the agent host · [a-z2-7]{26}\.preview\.localhost:\d+/);
  await page.reload();
  await expect(app.getByRole('heading', {name: 'Settings'})).toBeVisible({timeout: 30000 * timeoutFactor});
  await expect(realButton).toHaveAttribute('aria-pressed', 'true');

  await pictureButton.click();
  await expect(picture).toHaveAccessibleName(/, \/settings$/, {timeout: 20000 * timeoutFactor});
  await expect(page.locator('.agent-preview-frame')).toHaveCount(0);
  await expect(panel.getByRole('button', {name: 'Open in a new browser tab'})).toHaveCount(0);
  await page.reload();
  await expect(picture).toHaveAccessibleName(/, \/settings$/, {timeout: 20000 * timeoutFactor});
  await expect(pictureButton).toHaveAttribute('aria-pressed', 'true');
});

test('copied text, pastes, downloads, a file picker and a new window cross the picture', async ({page, request, context}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  await startTask(page, request, 'Picture files');
  const card = page.locator('.agent-chat .agent-app-card');
  await card.getByRole('button', {name: 'Open preview'}).click({timeout: 30000 * timeoutFactor});
  const panel = page.locator('#agent-side-panel-preview');
  const picture = panel.getByRole('img', {name: /^Live picture of the app: /});
  await expect(picture).toHaveAccessibleName(/, \/settings$/, {timeout: 20000 * timeoutFactor});
  const field = panel.getByLabel('Page', {exact: true}); // the fake app's other pages are titled Page too
  const go = async (path: string) => {
    await field.fill(path);
    await field.press('Enter');
    await expect(picture).toHaveAccessibleName(new RegExp(`, ${path.replaceAll('.', '\\.')}$`));
  };
  const strip = (text: string) => panel.locator('.agent-preview-strip').filter({hasText: text});

  // what the app copies reaches the person's clipboard, and pastes into the reply box
  const box = page.locator('.agent-composer-box .cm-content'); // the code-box editor, which writes the textarea's text
  await go('/copy');
  await picture.click({position: {x: 10, y: 10}});
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe('copied from the app');
  await box.click();
  await page.keyboard.press('ControlOrMeta+V');
  await expect(page.locator('.agent-composer-input')).toHaveValue('copied from the app');
  await box.fill('');

  // a paste into the picture is the person's text, not a key
  await page.evaluate(() => navigator.clipboard.writeText('from my clipboard'));
  await picture.click({position: {x: 10, y: 10}});
  await page.keyboard.press('ControlOrMeta+V');
  await expect(picture).toHaveAccessibleName(/ · pasted from my clipboard/);
  await panel.getByRole('button', {name: 'Leave the app'}).click();

  // a download is offered with Save, and saved; a page or a picture with scripts is saved too, never shown, also when
  // its address is opened directly
  await go('/download/users.csv');
  await expect(strip('The app downloaded')).toHaveText(/^The app downloaded users\.csv \(15 B\)\s*Save$/);
  const downloadPromise = page.waitForEvent('download');
  await strip('The app downloaded').getByRole('link', {name: 'Save'}).click();
  const saved = await downloadPromise;
  expect(saved.suggestedFilename()).toBe('users.csv');
  expect(await text(await saved.createReadStream())).toBe('id,name\n1,wolf\n'); // the browser may run elsewhere: no path
  await expect(strip('The app downloaded')).toBeHidden();
  for (const name of ['page.html', 'image.svg']) {
    await go(`/download/${name}`);
    const save = strip('The app downloaded').getByRole('link', {name: 'Save'});
    const href = (await save.getAttribute('href'))!;
    const viaSave = page.waitForEvent('download');
    await save.click();
    expect((await viaSave).suggestedFilename()).toBe(name);
    const direct = await context.newPage();
    const viaAddress = direct.waitForEvent('download');
    try {
      await direct.goto(href);
    } catch {} // a download, not a page
    expect((await viaAddress).suggestedFilename()).toBe(name);
    expect(await direct.title()).not.toBe('ran');
    await direct.close();
  }

  // the app's file picker opens the person's own, and the chosen file goes to the app
  const chooserPromise = page.waitForEvent('filechooser');
  await go('/upload');
  const chooser = await chooserPromise;
  await chooser.setFiles({name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('hello')});
  await expect(picture).toHaveAccessibleName(/ · chose notes\.txt/);

  // a new window waits until Show it here moves the picture to it
  await go('/window');
  await expect(strip('The app opened a new window')).toHaveText(/^The app opened a new window: \/help\s*Show it here$/);
  await strip('The app opened a new window').getByRole('button', {name: 'Show it here'}).click();
  await expect(picture).toHaveAccessibleName(/, \/help$/);
  await expect(field).toHaveValue('/help');
  await expect(strip('The app opened a new window')).toBeHidden();
});

test('on a phone the picture fills the full-screen Preview, and takes touch', async ({browser, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  const context = await browser.newContext({viewport: {width: 390, height: 844}, hasTouch: true});
  const page = await context.newPage();
  try {
    await startTask(page, request, 'Phone picture');
    const line = page.getByRole('button', {name: /^Preview · app running on port \d+$/});
    await line.click({timeout: 30000 * timeoutFactor});
    const dialog = page.getByRole('dialog', {name: 'Preview'});
    const picture = dialog.getByRole('img', {name: /^Live picture of the app: /});
    await expect(picture).toHaveAccessibleName('Live picture of the app: Settings · phone, /settings', {timeout: 20000 * timeoutFactor});
    expect(await picture.evaluate((el) => Math.abs(el.getBoundingClientRect().width - el.closest('dialog')!.clientWidth) <= 1)).toBe(true);
    await picture.tap({position: {x: 50, y: 60}});
    await expect(picture).toHaveAccessibleName(/ · clicked 50,60 · touch · phone, \/settings$/);
    const keys = dialog.getByRole('button', {name: 'Keyboard'}); // a tap never opens the phone's keyboard by itself
    await keys.tap();
    await expect(keys).toHaveAttribute('aria-pressed', 'true');
    await page.keyboard.type('hi');
    await expect(picture).toHaveAccessibleName(/ · typed hi · /);
    await keys.tap();
    await expect(keys).toHaveAttribute('aria-pressed', 'false');
    // full screen has no room for the Picture | Real page switch: it is in the ⋯ menu
    await expect(dialog.getByRole('button', {name: 'Real page', exact: true})).toHaveCount(0);
    await dialog.getByRole('button', {name: 'More'}).tap();
    await dialog.getByRole('button', {name: 'Show the real page'}).tap();
    await expect(page.frameLocator('.agent-preview-frame').getByRole('heading', {name: 'Settings'})).toBeVisible({timeout: 30000 * timeoutFactor});
    await dialog.getByRole('button', {name: 'More'}).tap();
    await dialog.getByRole('button', {name: 'Show the picture'}).tap();
    await expect(picture).toHaveAccessibleName(/, \/settings$/, {timeout: 20000 * timeoutFactor});
    await expect(page.locator('.agent-preview-frame')).toHaveCount(0);
    await dialog.getByRole('button', {name: 'Ask about this page'}).click();
    await expect(dialog).toBeHidden();
    await expect(page.locator('.agent-composer-input')).toHaveValue(/^On `\/settings` \(port \d+, phone width\): $/);
    await expect(page.locator('.agent-upload-page')).toHaveText('Preview · /settings · phone width.png');
  } finally {
    await context.close();
  }
});
