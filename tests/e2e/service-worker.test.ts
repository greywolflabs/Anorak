import {test, expect} from '@playwright/test';

test('service worker shows the offline page', async ({page, context}) => {
  const worker = await page.request.get('/serviceworker.js');
  expect(worker.headers()['cache-control']).toBe('no-cache');
  expect(await worker.text()).toMatch(/^self\.ANORAK_SW = \{"version":"[^"]+\+serviceworker\.[\w-]+\.js","scope":"\/"\};\n/);

  await page.goto('/explore/repos');
  await page.evaluate(() => navigator.serviceWorker.ready);
  await context.setOffline(true);
  await page.goto('/explore/users');
  const offline = page.getByRole('heading', {name: 'You\'re offline'});
  await expect(offline).toBeVisible();

  await context.setOffline(false);
  await page.getByRole('link', {name: 'Retry'}).click();
  await expect(offline).toBeHidden();
  await expect(page).toHaveURL(/\/explore\/users$/);
});
