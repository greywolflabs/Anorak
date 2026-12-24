import {test, expect, type Locator, type Page} from '@playwright/test';
import {apiCreateRepo, apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// The task list put in order against a real agent host (./agents-host.ts). In the phone's drawer a finger scrolls the
// list in and out of Customize, drags a repository, a section and a pinned task by their dots there and a repository's
// button by itself, opens a repository or a button's page with a tap and a task's menu with a long press; on a wide page a
// mouse drags a pinned task, a link, a section and a button.
test.use({trace: 'off', video: 'off', screenshot: 'off', hasTouch: true}); // the sign-in terminal stays out of reports

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'order');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

type Point = {x: number, y: number};
const middle = async (el: Locator): Promise<Point> => {
  const box = (await el.boundingBox())!;
  return {x: box.x + box.width / 2, y: box.y + box.height / 2};
};

// a finger: Chromium's own touches, which scroll and are taken away for it; elsewhere the pointer events a page gets
async function finger(page: Page, chromium: boolean) {
  const cdp = chromium ? await page.context().newCDPSession(page) : null;
  let at: Point = {x: 0, y: 0};
  const send = async (type: 'touchStart' | 'touchMove' | 'touchEnd', name: string) => {
    if (cdp) {
      await cdp.send('Input.dispatchTouchEvent', {type, touchPoints: type === 'touchEnd' ? [] : [at]});
      return;
    }
    await page.evaluate(([event, p]) => {
      const target = event === 'pointerdown' ? document.elementFromPoint(p.x, p.y)! : window;
      target.dispatchEvent(new PointerEvent(event, {bubbles: true, pointerType: 'touch', pointerId: 7, clientX: p.x, clientY: p.y}));
    }, [name, at] as [string, Point]);
  };
  const down = async (p: Point) => { at = p; await send('touchStart', 'pointerdown') };
  const up = () => send('touchEnd', 'pointerup');
  const swipe = async (from: Point, toY: number, toX = from.x) => {
    await down(from);
    for (let i = 1; i <= 8; i++) {
      at = {x: from.x + (toX - from.x) * i / 8, y: from.y + (toY - from.y) * i / 8};
      await send('touchMove', 'pointermove');
    }
    await page.evaluate(() => new Promise((resolve) => { setTimeout(resolve, 100) })); // at rest: a tap on a list still coasting only stops it
    await send('touchMove', 'pointermove');
    await up();
  };
  return {down, up, swipe, scrollsPast: chromium ? 50 : -1}; // only real touches scroll
}

test('a finger in the drawer scrolls, drags by the dots in Customize and still opens repositories and menus, and a mouse drags anywhere', async ({page, request, browserName}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(180000 * timeoutFactor);
  const {username, repo} = host!;
  const headers = apiUserHeaders(username);
  for (let i = 0; i < 7; i++) await apiCreateRepo(request, {name: `more-${i}`, headers});
  await loginUser(page, username);
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
  const tasks = `${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`;
  const make = async (title: string) => {
    const created = await request.post(tasks, {
      headers: {...headers, 'Idempotency-Key': randomString(10)}, data: {title, base_branch: 'main', engine: 'claude', text: 'Say hello.', mode: 'build'},
    });
    expect(created.status()).toBe(201);
    return (await created.json()).index as number;
  };
  await make('Held task');

  await page.setViewportSize({width: 390, height: 460});
  await page.goto('/');
  const list = page.locator('#agent-sidebar');
  await page.getByRole('button', {name: 'Tasks', exact: true}).tap();
  await expect(list.locator('.agent-sidebar-head', {hasText: 'Needs you'})).toBeVisible({timeout: 30000 * timeoutFactor}); // the task waits, so nothing moves the list by itself any more
  const order = () => list.locator('.agent-sidebar-repo-group').evaluateAll((els) => els.map((el) => el.getAttribute('data-name')!));
  const line = (name: string) => list.locator(`[data-name="${name}"] .agent-sidebar-repo-name`);
  const scrolled = () => list.evaluate((el) => el.scrollTop);
  const toTop = () => list.evaluate((el) => { el.scrollTop = 0 });
  const touch = await finger(page, browserName === 'chromium');
  const before = await order();
  expect(before).toHaveLength(8);

  // outside Customize a finger on a repository only scrolls; no test can make Firefox scroll by touch, so there it's what lets a finger scroll
  const letsScroll = (el: Locator) => el.evaluate((e) => { // any element around it can take the touch
    for (let at: Element | null = e; at; at = at.parentElement) if (getComputedStyle(at).touchAction === 'none') return false;
    return true;
  });
  expect(await letsScroll(line(before[1]))).toBe(true);
  await touch.swipe(await middle(line(before[1])), 20);
  await expect.poll(scrolled).toBeGreaterThan(touch.scrollsPast);
  expect(await order()).toEqual(before);

  // a tap opens a repository, and holding a task opens its menu
  await toTop();
  await line(repo).scrollIntoViewIfNeeded();
  const task = list.locator(`[data-name="${repo}"] .agent-sidebar-task`);
  await line(repo).tap();
  await expect(task.first()).toBeVisible();
  await touch.down(await middle(task));
  const rename = page.getByRole('menuitem', {name: 'Rename'});
  await expect(rename).toBeVisible();
  await touch.up();
  await rename.press('Escape');
  await expect(rename).toBeHidden();
  await expect(list).toBeVisible();
  await line(repo).tap();
  await expect(task).toHaveCount(0);

  // in Customize the dots drag, and the rest of the line still scrolls
  const customize = list.getByRole('button', {name: 'Customize'});
  await customize.scrollIntoViewIfNeeded();
  await customize.tap();
  await toTop();
  const [first, second] = await order();
  await touch.swipe(await middle(line(second)), 20);
  await expect.poll(scrolled).toBeGreaterThan(touch.scrollsPast);
  await toTop();
  const dots = list.getByRole('button', {name: `Move ${second}`, exact: true});
  expect(await letsScroll(dots)).toBe(false);
  expect(await letsScroll(line(second))).toBe(true);
  await dots.scrollIntoViewIfNeeded(); // an open repository above it pushes it out of this low window
  const saved = page.waitForResponse((r) => r.url().endsWith('/user/agents/layout') && r.ok());
  await touch.swipe(await middle(dots), (await middle(line(first))).y - 8);
  await saved;
  await expect(list.getByText('your order')).toBeVisible();
  expect((await order()).slice(0, 2)).toEqual([second, first]);

  await page.reload();
  expect((await order()).slice(0, 2)).toEqual([second, first]);

  // two pinned tasks: the finger moves one, and then the whole section, by their dots
  for (const title of ['Older pin', 'Newer pin']) expect((await request.post(`${tasks}/${await make(title)}/pin`, {headers})).ok()).toBe(true);
  const pins = () => list.locator('.agent-sidebar-pinned').evaluateAll((els) => els.map((el) => el.getAttribute('data-name')));
  const sections = () => list.locator('.agent-sidebar-section:visible').evaluateAll((els) => els.map((el) => el.getAttribute('data-name')));
  const pin = (name: string) => list.locator('.agent-sidebar-pinned', {hasText: name}).locator('a');
  const title = (name: string) => list.locator(`.agent-sidebar-section[data-name="${name}"] > .agent-sidebar-head`);
  const saves = () => page.waitForResponse((r) => r.url().endsWith('/user/agents/layout') && r.ok());
  await page.reload();
  await page.getByRole('button', {name: 'Tasks', exact: true}).tap();
  await expect.poll(pins).toEqual(['Newer pin', 'Older pin']);
  await customize.scrollIntoViewIfNeeded();
  await customize.tap();
  await toTop();
  await expect(title('Running')).toBeVisible();
  let done = saves();
  await touch.swipe(await middle(list.getByRole('button', {name: 'Move Older pin'})), (await middle(pin('Newer pin'))).y - 8);
  await done;
  expect(await pins()).toEqual(['Older pin', 'Newer pin']);
  done = saves();
  await touch.swipe(await middle(list.getByRole('button', {name: 'Move Needs you'})), (await middle(title('Pinned'))).y);
  await done;
  expect((await sections()).slice(0, 2)).toEqual(['Needs you', 'Pinned']);

  // an open repository's buttons: a finger moves one by itself, and a tap opens its page
  const links = list.locator(`[data-name="${repo}"] .agent-sidebar-links a`);
  const link = (name: string) => links.filter({hasText: name});
  const linkSaves = () => page.waitForResponse((r) => r.url().endsWith('/agents/sidebar/setup') && r.request().method() === 'POST' && r.ok());
  const leftEnd = async (name: string) => { // the left end of a button
    const box = (await link(name).boundingBox())!;
    return {x: box.x + 4, y: box.y + box.height / 2};
  };
  await line(repo).tap();
  await expect(links.first()).toBeVisible();
  await expect(() => link('Terminal').scrollIntoViewIfNeeded({timeout: 1000})).toPass(); // a refresh may be redrawing the rows
  expect(await letsScroll(link('Terminal'))).toBe(false);
  expect(await letsScroll(links.locator('..').first())).toBe(true);
  done = linkSaves();
  let to = await leftEnd('Code');
  await touch.swipe(await middle(link('Terminal')), to.y, to.x);
  await done;
  await expect(links.first()).toHaveText('Terminal');
  await link('Issues').tap();
  await expect(page).toHaveURL(/\/issues$/);

  // a mouse needs no Customize, and a pinned task is still a link
  await page.setViewportSize({width: 1280, height: 900});
  await page.goto('/');
  await expect(links.first()).toHaveText('Terminal');
  const carry = async (from: Point, to: Point) => {
    await page.mouse.move(from.x, from.y);
    await page.mouse.down();
    await page.mouse.move(to.x, to.y, {steps: 8});
    await page.mouse.up();
  };
  await expect(title('Running')).toBeHidden();
  done = saves();
  await carry(await middle(pin('Newer pin')), {...await middle(pin('Older pin')), y: (await middle(pin('Older pin'))).y - 8});
  await done;
  expect(await pins()).toEqual(['Newer pin', 'Older pin']);
  done = saves();
  await carry(await middle(title('Pinned')), await middle(title('Needs you')));
  await done;
  await page.reload();
  expect((await sections()).slice(0, 2)).toEqual(['Pinned', 'Needs you']);
  expect(await pins()).toEqual(['Newer pin', 'Older pin']);

  done = linkSaves();
  to = await leftEnd('Terminal');
  await carry(await middle(link('Pulls')), to);
  await done;
  await page.reload();
  await expect(links.nth(0)).toHaveText('Pulls');
  await expect(links.nth(1)).toHaveText('Terminal');
  await link('Code').click();
  await expect(page).toHaveURL(new RegExp(`/${username}/${repo}`));
  await page.goto('/');
  await pin('Older pin').click();
  await expect(page).toHaveTitle(/Older pin/);
});
