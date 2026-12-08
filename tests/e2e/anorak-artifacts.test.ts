import {test, expect} from '@playwright/test';
import {login} from './utils.ts';

// An HTML artifact in the frame the artifact page shows it in, served with the artifact page's headers: its script runs
// but can't read the viewer's cookies, reach the page around it, call Anorak as them or navigate the tab away.
test('an HTML artifact runs in its sandbox', async ({page}) => {
  await login(page);
  await page.goto('/devtest/anorak-artifact-sandbox');
  await expect(page.locator('.docs-sandbox-note')).toContainText('Shown in a sandbox');
  const results = page.frameLocator('.docs-artifact-sandbox iframe').locator('#results');
  for (const check of ['cookie', 'parent', 'top', 'fetch']) {
    await expect(results.locator(`[data-check="${check}"]`)).toHaveText(`${check}: blocked`);
  }
  await expect(page).toHaveURL(/\/devtest\/anorak-artifact-sandbox$/);
});
