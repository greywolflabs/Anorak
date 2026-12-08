import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {login, apiCreateRepo, randomString} from './utils.ts';

test('the header folds its last tabs and keeps Settings until phone width', async ({page, request}) => {
  const owner = env.GITEA_TEST_E2E_USER;
  const repoName = `e2e-header-${randomString(8)}`;
  await Promise.all([apiCreateRepo(request, {name: repoName}), login(page)]);
  const bar = page.locator('overflow-menu');
  const tabs = bar.locator('.overflow-menu-items');
  const button = bar.locator('.overflow-menu-button');

  await page.setViewportSize({width: 900, height: 800});
  await page.goto(`/${owner}/${repoName}/issues`); // the AI pages have no header
  await expect(tabs.getByRole('link', {name: 'Issues'})).toBeVisible();
  await expect(tabs.getByRole('link', {name: 'Settings'})).toBeVisible();
  await button.click();
  await bar.getByRole('menuitem', {name: 'Activity'}).click();
  await expect(page).toHaveURL(new RegExp(`/${repoName}/activity`));
  await expect(button).toHaveClass(/active/); // the open page is inside ⋯

  await page.setViewportSize({width: 420, height: 800});
  await expect(tabs.getByRole('link', {name: 'Settings'})).toHaveCount(0);
  await button.click();
  await expect(bar.getByRole('menuitem', {name: 'Settings'})).toBeVisible();

  await page.setViewportSize({width: 900, height: 800});
  await expect(tabs.getByRole('link', {name: 'Settings'})).toBeVisible(); // back in the bar once there is room
});
