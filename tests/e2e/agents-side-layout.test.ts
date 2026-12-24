import {test, expect, type Locator, type Page} from '@playwright/test';
import {apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// The cards beside a task's chat in the person's own order, against a real agent host (./agents-host.ts): a mouse drags
// a card by its title and the order is there after a reload; a finger moves a card only by its dots, in Customize, and a card hidden there
// stays away after a reload.
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'side');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

const cards = (page: Page) => page.locator('.agent-side-list > .agent-side-card:visible').evaluateAll((els) => els.map((el) => el.getAttribute('data-card')));

async function touchDrag(from: Locator, toY: number) { // a finger's press, move and lift, as the page's pointer events see them
  const box = (await from.boundingBox())!;
  const at = {pointerType: 'touch', pointerId: 7, bubbles: true, clientX: box.x + box.width / 2};
  await from.dispatchEvent('pointerdown', {...at, clientY: box.y + box.height / 2});
  for (const y of [box.y + box.height / 2 + 10, toY]) await from.page().evaluate((init) => window.dispatchEvent(new PointerEvent('pointermove', init)), {...at, clientY: y});
  await from.page().evaluate((init) => window.dispatchEvent(new PointerEvent('pointerup', init)), {...at, clientY: toY});
}

test('a card dragged by its title stays there after a reload, and a finger moves cards only in Customize', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(150000 * timeoutFactor);
  const {username, repo} = host!;
  await loginUser(page, username);
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
  const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
    headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
    data: {title: 'Side cards', base_branch: 'main', engine: 'claude', text: 'Say hello.', mode: 'build'},
  });
  expect(created.status()).toBe(201);
  await page.setViewportSize({width: 1280, height: 900});
  await page.goto(`/${username}/${repo}/agents/${(await created.json()).index}`);

  const branchTitle = page.locator('[data-card="branch"] .agent-side-handle');
  await expect(branchTitle).toBeVisible({timeout: 30000 * timeoutFactor});
  const before = await cards(page);
  expect(before[0]).toBe('issues');

  // the mouse: the Branch card above Linked issues
  const saved = page.waitForResponse((r) => r.url().endsWith('/user/agents/layout') && r.ok());
  const from = (await branchTitle.boundingBox())!;
  const top = (await page.locator('[data-card="issues"]').boundingBox())!;
  await page.mouse.move(from.x + 40, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(from.x + 40, from.y - 20, {steps: 4});
  await page.mouse.move(from.x + 40, top.y + 2, {steps: 4});
  await page.mouse.up();
  await saved;
  const moved = ['branch', ...before.filter((id) => id !== 'branch')];
  expect(await cards(page)).toEqual(moved);
  await page.reload();
  await expect(branchTitle).toBeVisible({timeout: 30000 * timeoutFactor});
  expect(await cards(page)).toEqual(moved);

  // a finger outside Customize moves nothing: the page keeps the touch for scrolling
  await touchDrag(page.locator('[data-card="issues"] .agent-side-handle'), 0);
  expect(await cards(page)).toEqual(moved);

  // in Customize a finger drags by the dots, and the rest of a card still scrolls the page
  await page.getByRole('tabpanel', {name: 'Details'}).getByRole('button', {name: 'Customize'}).click(); // the task list has its own
  const dots = page.getByRole('button', {name: 'Move Linked issues'});
  expect(await dots.evaluate((el) => getComputedStyle(el).touchAction)).toBe('none');
  expect(await page.locator('[data-card="issues"]').evaluate((el) => getComputedStyle(el).touchAction)).toBe('auto');
  await touchDrag(page.locator('[data-card="issues"] .agent-side-handle'), 0);
  expect((await cards(page)).indexOf('issues')).toBeGreaterThan(0);
  const again = page.waitForResponse((r) => r.url().endsWith('/user/agents/layout') && r.ok());
  await touchDrag(dots, 0);
  await again;
  expect((await cards(page))[0]).toBe('issues');

  // the eye puts a card away on every load, and a link to a file shows it while the file is open
  const hides = page.waitForResponse((r) => r.url().endsWith('/user/agents/layout') && r.ok());
  await page.getByRole('button', {name: 'Hide Changes and Files'}).click();
  await expect(page.getByRole('button', {name: 'Show Changes and Files'})).toBeFocused();
  await hides;
  await page.reload();
  await expect(page.getByText('1 hidden')).toBeVisible({timeout: 30000 * timeoutFactor});
  const changes = page.locator('[data-card="changes"]');
  await expect(changes).toHaveCount(0);
  await page.goto(`${new URL(page.url()).pathname}?file=README.md`);
  await expect(changes.locator('.agent-file-code')).toBeVisible({timeout: 30000 * timeoutFactor});
  await changes.locator('.agent-file-code').press('Escape');
  await expect(changes).toHaveCount(0);
});
