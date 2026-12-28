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

test('pick a theme from its card, by pointer and by keyboard alone', async ({page, request}) => {
  const username = `e2e-settings-${randomString(8)}`;
  await apiCreateUser(request, username);
  await loginUser(page, username);
  await page.goto('/user/settings/appearance');
  const group = page.getByRole('radiogroup', {name: 'Theme'});
  const radio = (name: string) => group.getByRole('radio', {name, exact: true});
  const theme = page.locator('html');
  await expect(group).toMatchAriaSnapshot(`
    - radiogroup "Theme":
      - radio "Auto as your device"
      - radio "Light"
      - radio "Dark" [checked]
      - radio "Terminal black and green"
      - radio "Mono black and white"
      - radio "Ember orange and grey"
      - radio "Zebra"
      - radio "Auto Red-green colorblind friendly"
      - radio "Auto Blue-yellow colorblind friendly"
      - radio "Light Red-green colorblind friendly"
      - radio "Light Blue-yellow colorblind friendly"
      - radio "Dark Red-green colorblind friendly"
      - radio "Dark Blue-yellow colorblind friendly"
  `); // what a screen reader is given: a new account's theme is picked
  const preview = (name: string) => group.locator('.theme-card', {hasText: name}).locator('.theme-card-preview');
  await expect(preview('Dark')).toHaveCSS('background-color', 'rgb(20, 21, 27)'); // from the theme's own file
  await expect(preview('Light')).toHaveCSS('background-color', 'rgb(255, 255, 255)');
  await expect(preview('Light')).toHaveCSS('border-top-color', 'rgb(208, 215, 222)');
  await expect(preview('Terminal')).toHaveCSS('background-color', 'rgb(3, 3, 3)');
  await expect(preview('Zebra')).toHaveCSS('background-color', 'rgb(20, 21, 27)'); // the plain preview: the page's own

  const terminal = radio('Terminal black and green');
  await group.locator('.theme-card', {hasText: 'Terminal'}).click();
  await expect(terminal).toBeChecked();
  await expect(theme).toHaveAttribute('data-theme', 'gitea-dark'); // nothing changes before saving
  const save = page.getByRole('button', {name: 'Update Theme'});
  await save.click();
  await expect(theme).toHaveAttribute('data-theme', 'anorak-terminal');
  await expect(terminal).toBeChecked();

  await save.focus();
  await page.keyboard.press('Shift+Tab'); // the color-blind help link
  await page.keyboard.press('Shift+Tab');
  await expect(terminal).toBeFocused(); // the group is entered at the picked theme
  await page.keyboard.press('ArrowLeft');
  await expect(radio('Dark')).toBeFocused();
  await expect(radio('Dark')).toBeChecked();
  await page.keyboard.press('ArrowLeft');
  await page.keyboard.press('ArrowLeft');
  await expect(radio('Auto as your device')).toBeChecked();
  await page.keyboard.press('ArrowLeft'); // round to the end of the color-blind list under the cards
  await expect(radio('Dark Blue-yellow colorblind friendly')).toBeFocused();
  await expect(radio('Dark Blue-yellow colorblind friendly')).toBeChecked();
  await page.keyboard.press('a'); // a letter: the next theme whose name starts with it, cards and list alike
  await expect(radio('Auto as your device')).toBeChecked();
  await page.keyboard.press('a');
  await expect(radio('Auto Red-green colorblind friendly')).toBeFocused();
  await expect(radio('Auto Red-green colorblind friendly')).toBeChecked();
  await page.keyboard.press('z'); // an admin's own theme file, which tools/test-e2e.sh adds
  await expect(radio('Zebra')).toBeFocused();
  await expect(radio('Zebra')).toBeChecked();
  await page.keyboard.press('Tab'); // the color-blind help link
  await page.keyboard.press('Tab');
  await expect(save).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(theme).toHaveAttribute('data-theme', 'e2e-own');
  await expect(radio('Zebra')).toBeChecked();
});

test('the theme cards work without JavaScript', async ({browser, request}) => {
  const username = `e2e-settings-${randomString(8)}`;
  await apiCreateUser(request, username);
  const context = await browser.newContext({javaScriptEnabled: false});
  const page = await context.newPage();
  await loginUser(page, username);
  await page.goto('/user/settings/appearance');
  const group = page.getByRole('radiogroup', {name: 'Theme'});
  const auto = group.getByRole('radio', {name: 'Auto as your device', exact: true});
  await group.locator('.theme-card', {hasText: 'Auto'}).click();
  await expect(auto).toBeChecked();
  await auto.focus();
  await page.keyboard.press('ArrowRight');
  await expect(group.getByRole('radio', {name: 'Light', exact: true})).toBeChecked();
  await page.getByRole('button', {name: 'Update Theme'}).click();
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'gitea-light');
  await context.close();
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
