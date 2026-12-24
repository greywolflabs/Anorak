import {test, expect, type Locator, type Page} from '@playwright/test';
import {apiCreateUser, apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, startAgentHost, stopAgentHost, terminalShows, timeoutFactor} from './agents-host.ts';

// A project made from its name on Home, with no repository there before it.
test('one name and one click make a project, picked in the prompt box and listed in the sidebar with no reload', async ({page, request}) => {
  test.skip(!canRun, 'agents are on only with the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  const username = `projects-${randomString(8)}`;
  await apiCreateUser(request, username);
  await loginUser(page, username);
  await page.goto('/');
  await page.evaluate(() => { (window as any).notReloaded = true });
  const sidebar = page.locator('#agent-sidebar');
  const popup = page.getByRole('dialog', {name: 'New project'});
  const box = page.locator('.agents-home-compose');

  await sidebar.getByRole('button', {name: '+ New project'}).click();
  await expect(popup.getByLabel('Name', {exact: true})).toBeFocused();
  await page.keyboard.type('Home lab plans');
  await expect(popup).toContainText(`Private · ${username}/home-lab-plans`);
  await popup.getByRole('radio', {name: 'Teal'}).check();
  await popup.getByLabel('Name', {exact: true}).press('Enter');

  await expect(popup).toBeHidden();
  await expect(page.getByLabel('What an agent should do')).toBeFocused();
  await expect(box.locator('.agents-home-repo > .text')).toHaveText('Home lab plans');
  await expect(box).toContainText('This project has no agent host yet.');
  const group = sidebar.locator('.agent-sidebar-projects .agent-sidebar-repo-group');
  await expect(group.locator('.agent-sidebar-repo-name')).toHaveText('Home lab plans');
  await expect(group.locator('.agent-sidebar-links a')).toHaveText(['Files', 'Drive', 'Memory', 'Terminal']);
  await expect(group.locator('.agent-sidebar-repo-tile .repo-tile')).toHaveClass(/repo-c-teal/);

  await box.getByLabel('Repository', {exact: true}).click(); // and one more, from the picker
  await page.keyboard.press('ArrowDown');
  const last = box.getByRole('option', {name: 'New project'});
  await expect(last).toHaveClass(/selected/);
  const filter = box.getByRole('combobox', {name: 'Find a project or repository'}); // a screen reader follows it
  await expect(filter).toHaveAttribute('aria-activedescendant', (await last.getAttribute('id'))!);
  await filter.fill('home');
  const first = box.getByRole('option', {name: 'Home lab plans'});
  await expect(first).toHaveClass(/selected/);
  await expect(filter).toHaveAttribute('aria-activedescendant', (await first.getAttribute('id'))!);
  await filter.fill('');
  await page.keyboard.press('ArrowDown');
  await expect(last).toHaveClass(/selected/);
  await page.keyboard.press('Enter');
  await popup.getByLabel('Name', {exact: true}).fill('home lab plans');
  await expect(popup).toContainText('You already have a project called home lab plans.');
  await expect(popup.getByRole('button', {name: 'Create project'})).toBeDisabled();
  await page.keyboard.press('Escape');
  await expect(popup).toBeHidden();
  await expect(box.locator('.agents-home-repo > .text')).toHaveText('Home lab plans');
  expect(await page.evaluate(() => (window as any).notReloaded)).toBe(true);
});

// The same at a phone's width: the sheets, the picker, a same-files chat and the project's pages, nothing off the screen.
test('on a phone a project is made, picked and read with nothing off the screen', async ({page, request}) => {
  test.skip(!canRun, 'agents are on only with the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(120000 * timeoutFactor);
  const host = await startAgentHost(request, 'phone', 'Home lab plans');
  try {
    const {username, repo} = host;
    const width = 360;
    const fits = async (p: Page) => expect(await p.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
    const onScreen = async (l: Locator) => {
      const b = (await l.boundingBox())!;
      expect([b.x >= 0, b.x + b.width <= width, b.y >= 0, b.y + b.height <= 800]).toEqual([true, true, true, true]);
    };
    await loginUser(page, username);
    await page.goto('/user/settings/agents'); // a chat needs an engine on the project's host
    const claude = page.locator('.agent-engine[data-engine="claude"]');
    await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
    await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
    await page.getByLabel('Terminal input').focus();
    await page.keyboard.type('e2e-code\n');
    await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
    await page.setViewportSize({width, height: 800});
    await page.goto('/');
    const sidebar = page.locator('#agent-sidebar');
    const popup = page.getByRole('dialog', {name: 'New project'});
    const box = page.locator('.agents-home-compose');
    const tasks = page.getByRole('button', {name: 'Tasks', exact: true});

    await tasks.click();
    await sidebar.getByRole('button', {name: '+ New project'}).click();
    await expect(popup.getByLabel('Name', {exact: true})).toBeFocused();
    expect((await popup.boundingBox())!.width).toBe(width); // a sheet at the top, out of the keyboard's way
    await onScreen(popup.getByRole('button', {name: 'Create project'}));
    const long = 'Notes about the garden irrigation controller rebuild';
    await page.keyboard.type(long);
    await expect(popup).toContainText(`Private · ${username}/notes-about-the-garden-irrigation-contro`); // an address keeps 40 characters
    await page.keyboard.press('Enter');
    await expect(popup).toBeHidden();
    await expect(box.locator('.agents-home-repo > .text')).toHaveText(long);

    await expect(tasks).toHaveAttribute('aria-expanded', 'false'); // the drawer makes way for the prompt box
    await tasks.click();
    const all = sidebar.locator('.agent-sidebar-more', {hasText: long}); // both of its lines start under its padding
    const lefts = await all.evaluate((a) => {
      const range = document.createRange();
      range.selectNodeContents(a);
      return [...range.getClientRects()].map((r) => Math.round(r.left));
    });
    expect(lefts.length).toBeGreaterThan(1);
    expect(new Set(lefts).size).toBe(1);
    await page.keyboard.press('Escape');

    await box.getByLabel('Repository', {exact: true}).click();
    await onScreen(box.locator('.agents-home-repo > .menu'));
    await box.getByLabel('Find a project or repository').fill('home lab');
    await box.locator('.agents-home-repo .item', {hasText: /^Home lab plans$/}).click();
    const where = box.getByLabel('How the new chat works', {exact: true});
    const sheet = where.locator('.menu');
    await where.click();
    await expect(sheet.locator('[data-value="own_branch"]')).toBeVisible();
    const at = (await sheet.boundingBox())!;
    expect([at.x, at.width, Math.round(at.y + at.height)]).toEqual([0, width, 800]); // the screen's, not the workspace's
    const over = (await tasks.boundingBox())!;
    await page.mouse.click(over.x + over.width / 2, over.y + over.height / 2); // the dimmed page over the Tasks button
    await expect(sheet).toBeHidden();
    await expect(tasks).toHaveAttribute('aria-expanded', 'false'); // the tap only closed the sheet
    await where.click();
    await sheet.locator('[data-value="own_branch"]').click();
    await expect(where.locator('.text')).toHaveText('Own branch');
    await where.click();
    await sheet.locator('[data-value="same_files"]').click();
    await expect(where.locator('.text')).toHaveText('Same files');
    await box.getByLabel('Repository', {exact: true}).click(); // now after the host's + in the row
    await onScreen(box.locator('.agents-home-repo > .menu'));
    await page.keyboard.press('Escape');
    await fits(page);

    const headers = apiUserHeaders(username);
    const api = `${baseUrl()}/api/v1/repos/${username}/${repo}`;
    const main = (await (await request.get(api, {headers})).json()).default_branch;
    const made = await request.post(`${api}/agents/tasks`, {
      headers: {...headers, 'Idempotency-Key': randomString(10)},
      data: {title: 'Plan the NAS upgrade', base_branch: main, engine: 'claude', text: 'Plan it.', mode: 'plan', workspace_mode: 'same_files'},
    });
    expect(made.status()).toBe(201);
    await page.goto(`/${username}/${repo}/agents/${(await made.json()).index}`);
    const pill = page.locator('.agent-task-meta .agent-where');
    await expect(pill).toHaveText('Home lab plans');
    await expect(page.locator('.agent-task-meta')).toContainText('Same files');
    await fits(page);

    await pill.click();
    const tabs = page.locator('overflow-menu.project-tabs');
    await expect(tabs.locator('.overflow-menu-items > .item')).toHaveText(['Files', 'Drive', 'Memory', 'Settings']); // all four in the row
    await expect(tabs.locator('.overflow-menu-button')).toBeHidden();
    await fits(page);
    await page.goto(`/${username}/${repo}/files/README.md`);
    await expect(page.getByRole('button', {name: 'Source'})).toBeVisible();
    await fits(page);
    await page.goto(`/${username}/${repo}/history`);
    await expect(page.locator('.project-history-row').first()).toBeVisible();
    await fits(page);
    await page.goto(`/${username}/${repo}/settings`);
    const card = page.locator('.project-add-code');
    const lines = (await card.locator('ul').boundingBox())!;
    const add = (await card.getByRole('button', {name: 'Add code to this project'}).boundingBox())!;
    expect(add.y).toBeGreaterThanOrEqual(lines.y + lines.height); // under its lines
    await fits(page);
  } finally {
    await stopAgentHost(host);
  }
});
