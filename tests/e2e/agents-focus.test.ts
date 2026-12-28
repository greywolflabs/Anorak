import {test, expect} from '@playwright/test';
import {apiCreateRepo, apiCreateUser, apiDeleteUser, apiUserHeaders, loginUser, randomString} from './utils.ts';

// The focus: the button beside Search tasks picks a repository,
// the task list and Home narrow to it at once, and "All projects and repositories" or the chip's × shows everything
// again, all without a reload; Shift+click adds a second, and a chip's × takes just that one out.
test('a focus picked from the list narrows the task list and Home, and ends from the list and the chip', async ({page, request}) => {
  const username = `focus-${randomString(8)}`;
  const [one, two] = [`one-${randomString(6)}`, `two-${randomString(6)}`];
  await apiCreateUser(request, username);
  for (const name of [one, two]) await apiCreateRepo(request, {name, headers: apiUserHeaders(username)});
  await loginUser(page, username);
  await page.goto('/');
  await page.evaluate(() => { (window as unknown as {stayed: boolean}).stayed = true }); // gone after a reload

  const sidebar = page.locator('#agent-sidebar');
  const group = (name: string) => sidebar.locator(`.agent-sidebar-repo-group[data-name="${name}"]`);
  const button = sidebar.getByRole('button', {name: 'Focus on a project or repository: none'});
  const chip = page.locator('.agents-home-focus-chip');
  await expect(group(one)).toBeVisible();

  await button.click();
  const search = page.getByRole('combobox', {name: 'Search projects and repositories…'});
  await expect(search).toBeFocused();
  await search.fill(two);
  await search.press('Enter');
  await expect(sidebar.getByRole('button', {name: `Focus: ${two}`})).toBeFocused();
  await expect(group(one)).toHaveCount(0);
  await expect(group(two)).toBeVisible();
  await expect(chip).toContainText(two);
  await expect(page.locator('#agents-home-ask')).toContainText(two); // the untouched prompt box follows
  await expect(sidebar.locator('.agent-sidebar-said')).toHaveText(`Focused on ${two}`);

  await chip.getByRole('button', {name: `End the focus on ${two}`}).click();
  await expect(chip).toHaveCount(0);
  await expect(group(one)).toBeVisible();
  await expect(button).toBeVisible();

  await button.click();
  await page.getByRole('option', {name: `${username}/${one}`}).click();
  await expect(group(two)).toHaveCount(0);
  await sidebar.getByRole('button', {name: `Focus: ${one}`}).click();
  await page.getByRole('option', {name: 'All projects and repositories'}).click();
  await expect(group(two)).toBeVisible();
  await expect(chip).toHaveCount(0);

  await button.click(); // two at once
  await page.getByRole('option', {name: `${username}/${one}`}).click();
  await sidebar.getByRole('button', {name: `Focus: ${one}`}).click();
  await page.getByRole('option', {name: `${username}/${two}`}).click({modifiers: ['Shift']});
  await expect(page.getByRole('option', {name: `${username}/${two}`})).toHaveAttribute('aria-selected', 'true');
  await expect(sidebar.getByRole('button', {name: `Focus: ${one}, ${two}`})).toBeVisible();
  await expect(group(one)).toBeVisible();
  await expect(group(two)).toBeVisible();
  await expect(page.getByRole('option', {name: `${username}/${one}`})).toHaveAttribute('aria-selected', 'true'); // still open
  await page.keyboard.press('Escape');
  await expect(chip).toHaveCount(2);
  await chip.getByRole('button', {name: `Take ${one} out of the focus`}).click();
  await expect(group(one)).toHaveCount(0);
  await expect(chip).toHaveCount(1);
  await expect(sidebar.getByRole('button', {name: `Focus: ${two}`})).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as {stayed?: boolean}).stayed)).toBe(true);
  await apiDeleteUser(request, username);
});

// The focus on a phone: in the task list's drawer, by taps.
test('on a phone the list opens in the drawer without the keyboard, and the focus fits 360 wide', async ({browser, browserName, request}) => {
  const username = `focus-${randomString(8)}`;
  const [one, two] = [`one-${randomString(6)}`, `two-${randomString(6)}`];
  await apiCreateUser(request, username);
  for (const name of [one, two]) await apiCreateRepo(request, {name, headers: apiUserHeaders(username)});
  const context = await browser.newContext({viewport: {width: 360, height: 740}, hasTouch: true, isMobile: browserName === 'chromium'}); // Firefox has no isMobile
  const page = await context.newPage();
  try {
    await loginUser(page, username);
    await page.goto('/');
    const sidebar = page.locator('#agent-sidebar');
    await page.getByRole('button', {name: 'Tasks', exact: true}).tap();
    await sidebar.getByRole('button', {name: 'Focus on a project or repository: none'}).tap();
    const list = page.locator('#agent-focus');
    await expect(page.getByRole('option', {name: `${username}/${two}`})).toBeVisible();
    await expect(page.getByRole('combobox', {name: 'Search projects and repositories…'})).not.toBeFocused();
    const [box, side] = [(await list.boundingBox())!, (await sidebar.boundingBox())!];
    expect(box.x).toBeGreaterThanOrEqual(side.x);
    expect(box.x + box.width).toBeLessThanOrEqual(side.x + side.width);
    const hoverless = await page.evaluate(() => matchMedia('(hover: none)').matches); // Chromium's phone; Firefox has a mouse's hover
    await expect(page.getByRole('option', {name: `${username}/${one}`}).locator('.agent-focus-gear')).toBeVisible({visible: hoverless});
    const focusButton = sidebar.locator('.agent-sidebar-focus');
    await page.getByRole('option', {name: `${username}/${two}`}).locator('.agent-focus-name').tap(); // a name picks just it
    await expect(sidebar.locator(`.agent-sidebar-repo-group[data-name="${one}"]`)).toHaveCount(0);
    await focusButton.tap();
    await page.getByRole('option', {name: `${username}/${one}`}).locator('.agent-focus-tile').tap(); // an icon adds it
    await expect(page.getByRole('option', {name: `${username}/${one}`})).toHaveAttribute('aria-selected', 'true');
    await expect(sidebar.getByRole('button', {name: `Focus: ${two}, ${one}`})).toBeVisible();
    await expect(list).toBeVisible(); // still open for a third
    await page.locator('.agent-sidebar-scrim').tap({position: {x: 340, y: 400}});
    const chip = page.locator('.agents-home-focus-chip');
    await expect(chip).toHaveCount(2);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
    await chip.getByRole('button', {name: `Take ${one} out of the focus`}).tap();
    await expect(chip).toHaveCount(1);
    await chip.getByRole('button', {name: `End the focus on ${two}`}).tap();
    await expect(chip).toHaveCount(0);
  } finally {
    await context.close();
    await apiDeleteUser(request, username);
  }
});
