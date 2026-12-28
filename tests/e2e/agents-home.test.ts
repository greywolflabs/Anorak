import {test, expect} from '@playwright/test';
import {apiCreateRepo, apiUserHeaders, loginUser} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, timeoutFactor, type AgentHost} from './agents-host.ts';

// Home's prompt box against a real agent host (./agents-host.ts): what it says, before sending, for a repo whose host
// the doer isn't signed in to and for a repo with no host; and the workspace sidebar beside it.
let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'home');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

test('the prompt box says why a repo can\'t start a task yet, and sends nothing', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  const bare = `${host!.repo}-bare`;
  await apiCreateRepo(request, {name: bare, headers: apiUserHeaders(host!.username)});
  await loginUser(page, host!.username);
  await page.goto('/');
  const box = page.locator('.agents-home-compose');
  const state = box.locator('.agents-home-start-state');
  const pickRepo = async (name: string) => {
    await box.getByLabel('Repository', {exact: true}).click();
    await box.getByLabel('Find a project or repository').fill(name);
    await box.locator('.agents-home-repo .item', {hasText: new RegExp(`^${host!.username}/${name}$`)}).click();
  };

  await pickRepo(host!.repo);
  await expect(state).toContainText("You aren't signed in to an engine on this repository's agent host.");
  await expect(state.getByRole('link', {name: 'Connect one'})).toHaveAttribute('href', '/user/settings/agents');
  await box.getByLabel('Agent', {exact: true}).click(); // signed in to no engine, so no starter agents: only the way to add some
  const manage = box.locator('.agent-pick .agent-menu-foot'); // an item of the menu, so its role is the menu's
  await expect(manage).toBeVisible();
  await expect(manage).toHaveAttribute('href', '/user/settings/agents');
  await page.keyboard.press('Escape');

  await pickRepo(bare);
  await expect(state).toContainText('This repository has no agent host yet.');
  await expect(state.getByRole('link', {name: 'Set one up'})).toHaveAttribute('href', `/${host!.username}/${bare}/settings/agents`);
  const creates: string[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && new URL(r.url()).pathname.endsWith('/agents')) creates.push(r.url());
  });
  await page.getByLabel('What an agent should do').fill('Add a retry');
  await page.getByLabel('What an agent should do').press('Enter');
  await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 0))); // past the submit's own tasks, whose request would show first
  expect(creates).toEqual([]); // nothing was sent
  await expect(state).toBeVisible();

  const sidebar = page.locator('#agent-sidebar'); // Home is the workspace with no task open: the repos are in its sidebar
  await expect(sidebar.getByRole('button', {name: new RegExp(`/${bare}$`)})).toBeVisible();
  await page.getByLabel('What an agent should do').blur();
  await sidebar.getByRole('link', {name: /New task/}).click();
  await expect(page.getByLabel('What an agent should do')).toBeFocused(); // New task is the prompt box right there
  expect(new URL(page.url()).pathname).toBe('/');

  await page.setViewportSize({width: 390, height: 844}); // a phone: the Ai mark is in the top bar's one row, with the ☰ menu closed
  const boxes: Array<{x: number, y: number, width: number, height: number}> = [];
  await expect(page.getByRole('link', {name: /^AI(,|$)/})).toHaveAttribute('id', 'navbar-logo');
  const accent = page.locator('#navbar-logo .navbar-ai-accent'); // the mark's A and the i's dot take the theme's colour
  await expect(accent.first()).toHaveCSS('fill', 'rgb(146, 91, 235)');
  await page.evaluate(() => document.documentElement.style.setProperty('--color-anorak-accent', 'rgb(1, 2, 3)'));
  await expect(accent.first()).toHaveCSS('fill', 'rgb(1, 2, 3)');
  await expect(accent.last()).toHaveCSS('fill', 'rgb(1, 2, 3)');
  for (const part of ['#navbar-logo', '.navbar-mobile-right > .agents-pill-item', '.navbar-mobile-right > [href="/notifications"]', '#navbar-expand-toggle']) {
    const el = page.locator(`#navbar ${part}`);
    await expect(el).toBeVisible();
    boxes.push((await el.boundingBox())!);
  }
  const middles = boxes.map((box) => box.y + box.height / 2);
  expect(Math.max(...middles) - Math.min(...middles)).toBeLessThan(2);
  expect(Math.min(...boxes.slice(1).map((box, i) => box.x - (boxes[i].x + boxes[i].width)))).toBeGreaterThanOrEqual(0); // none over another
  expect(boxes.at(-1)!.x + boxes.at(-1)!.width).toBeLessThanOrEqual(390);
});

test('a repo\'s tile opens its popup, and the arrow keys give it a colour the page shows at once', async ({page}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  await loginUser(page, host!.username);
  await page.goto(`/?repo=${host!.username}/${host!.repo}`); // the prompt box on this repo
  await page.evaluate(() => { (window as any).notReloaded = true });
  const sidebar = page.locator('#agent-sidebar');
  const group = sidebar.locator('.agent-sidebar-repo-group', {has: page.locator(`.agent-sidebar-repo-name`, {hasText: new RegExp(`/${host!.repo}$`)})});
  await group.locator('.agent-sidebar-repo-tile').click();
  const popup = sidebar.locator('#agent-setup');
  await expect(popup.getByRole('radio', {name: 'Grey'})).toBeFocused();
  await page.keyboard.press('ArrowRight');
  await expect(popup.getByRole('radio', {name: 'Blue'})).toBeChecked();
  await expect(group.locator('.agent-sidebar-repo-tile .repo-tile')).toHaveClass(/repo-c-blue/);
  await popup.getByRole('radio', {name: 'Rocket'}).check();
  await expect(group.locator('.agent-sidebar-repo-tile .octicon-rocket')).toBeVisible();
  await expect(page.locator('.agents-home-repo-items .item', {hasText: `${host!.username}/${host!.repo}`}).locator('.repo-tile')).toHaveClass(/repo-c-blue/); // the prompt box's list, from Home's own refresh
  await expect(page.locator('.agents-home-repo-tile .repo-tile')).toHaveClass(/repo-c-blue/); // and its chip
  await expect(page.locator('.agents-home-repo-tile .octicon-rocket')).toBeVisible();
  expect(await page.evaluate(() => (window as any).notReloaded)).toBe(true);

  await popup.getByRole('button', {name: 'Reset'}).click();
  await expect(group.locator('.agent-sidebar-repo-tile .repo-tile')).toHaveClass(/repo-c-grey/);
});

test('Overview opens from the tab on the right edge, stays open on the next visit, and closes', async ({page}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  await loginUser(page, host!.username);
  await page.goto(`/?repo=${host!.username}/${host!.repo}`);
  await expect(page.getByRole('heading', {level: 1})).toHaveText(`What should we build in ${host!.repo}?`); // the box's repo
  const overview = page.getByRole('complementary', {name: 'Overview'});
  await expect(overview).toBeHidden(); // closed at first
  const tab = page.getByRole('button', {name: /^Overview/});
  await tab.click();
  await expect(overview).toBeVisible();
  await expect(overview.getByRole('heading', {name: 'Agent hosts'})).toBeVisible();
  await expect(tab).toBeHidden();
  await page.reload();
  await expect(overview).toBeVisible(); // remembered in this browser
  const close = overview.getByRole('button', {name: 'Close Overview'});
  await expect(close).toHaveAttribute('aria-expanded', 'true');
  await close.focus();
  await page.keyboard.press('Escape');
  await expect(overview).toBeHidden();
  await expect(tab).toBeFocused();
  await page.reload();
  await expect(overview).toBeHidden();
});
