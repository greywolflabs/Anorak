import {test, expect} from '@playwright/test';
import {loginUser, apiCreateUser, randomString} from './utils.ts';

test('update profile biography', async ({page, request}) => {
  const username = `e2e-settings-${randomString(8)}`;
  const bio = `e2e-bio-${randomString(8)}`;
  await apiCreateUser(request, username);
  await loginUser(page, username);
  await page.goto('/user/settings');
  await page.getByLabel('Biography').fill(bio);
  await page.getByRole('button', {name: 'Update Profile'}).click();
  await expect(page.getByLabel('Biography')).toHaveValue(bio);
  await page.getByLabel('Biography').fill('');
  await page.getByRole('button', {name: 'Update Profile'}).click();
  await expect(page.getByLabel('Biography')).toHaveValue('');
});

test('settings menu folds to the current page on phones', async ({page, request}) => {
  const username = `e2e-settings-${randomString(8)}`;
  await apiCreateUser(request, username);
  await loginUser(page, username);
  await page.setViewportSize({width: 390, height: 844});
  const nav = page.locator('.settings-nav');
  const toggle = nav.getByRole('button', {name: 'User Settings'});
  const profile = nav.getByRole('link', {name: 'Profile'});
  const secrets = nav.getByRole('link', {name: 'Secrets'});
  const runners = nav.getByRole('link', {name: 'Runners'});

  await page.goto('/user/settings');
  await expect(profile).toBeVisible();
  await expect(secrets).toBeHidden();

  await page.goto('/user/settings/actions/secrets'); // the current page sits in the Actions group
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await expect(secrets).toBeVisible();
  await expect(runners).toBeHidden();
  await expect(profile).toBeHidden();
  const group = nav.locator('summary', {hasText: 'Actions'});
  await group.click(); // while folded its group can't be closed, by pointer or keyboard
  await group.press('Enter');
  await group.press(' ');
  await expect(secrets).toBeVisible();

  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await expect(profile).toBeVisible();
  await expect(runners).toBeVisible();
  await group.click(); // a normal group again
  await expect(secrets).toBeHidden();
  await toggle.click(); // folding reopens it
  await expect(secrets).toBeVisible();
  await expect(profile).toBeHidden();

  await page.setViewportSize({width: 1280, height: 800});
  await expect(toggle).toBeHidden();
  await expect(profile).toBeVisible();
  await page.setViewportSize({width: 390, height: 844});
  await expect(profile).toBeHidden();

  await toggle.click(); // an unfolded menu stays unfolded across a rotation to desktop and back
  await page.setViewportSize({width: 1280, height: 800});
  await page.setViewportSize({width: 390, height: 844});
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await expect(profile).toBeVisible();
  await toggle.click();

  await nav.locator('.item.active').evaluate((el) => el.classList.remove('active')); // a page the menu has no entry for
  await expect(secrets).toBeHidden();
  await expect(toggle).toBeVisible();
  await toggle.click();
  await expect(profile).toBeVisible();
});

test('settings menu stays unfolded without JavaScript', async ({browser, request}) => {
  const username = `e2e-settings-${randomString(8)}`;
  await apiCreateUser(request, username);
  const context = await browser.newContext({javaScriptEnabled: false, viewport: {width: 390, height: 844}});
  const page = await context.newPage();
  await loginUser(page, username);
  await page.goto('/user/settings');
  await expect(page.locator('.settings-nav').getByRole('link', {name: 'Applications'})).toBeVisible();
  await expect(page.locator('.settings-nav-toggle')).toBeHidden();
  await context.close();
});
