import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {apiCreateRepo, apiDeleteRepo, login, randomString} from './utils.ts';

// The Drive tab: an upload with a refused type and a name clash, the list updating without a reload, the editor's
// conflict warning, and a row menu on a phone.
test('docs upload, edit with a conflict, and a phone row menu', async ({page, browser, request}) => {
  const repo = `e2e-docs-${randomString(8)}`;
  const docs = `/${env.GITEA_TEST_E2E_USER}/${repo}/drive`;
  await apiCreateRepo(request, {name: repo});
  await login(page);
  await page.goto(docs);
  await expect(page.getByText('Nothing in the Drive yet')).toBeVisible();

  const panel = page.locator('.docs-upload-panel');
  await page.locator('.docs-upload-input').setInputFiles([
    {name: 'notes.md', mimeType: 'text/markdown', buffer: Buffer.from('# Notes\n\nSee [setup](setup.md).\n')},
    {name: 'budget.xlsx', mimeType: 'application/octet-stream', buffer: Buffer.from('PK')},
  ]);
  await expect(panel.locator('.docs-upload-item').filter({hasText: 'notes.md'})).toContainText('Added');
  await expect(panel.locator('.docs-upload-item').filter({hasText: 'budget.xlsx'})).toContainText(".xlsx files aren't allowed");
  await expect(page.locator('.docs-row').getByRole('link', {name: 'notes.md'})).toBeVisible(); // no reload

  await page.locator('.docs-upload-input').setInputFiles({name: 'notes.md', mimeType: 'text/markdown', buffer: Buffer.from('# Notes v2\n')});
  const clash = panel.locator('.docs-upload-item').last();
  await expect(clash).toContainText('A file with this name exists (revision 1');
  await clash.getByRole('button', {name: 'Replace'}).click();
  await expect(clash).toContainText('Replaced');

  await page.goto(`${docs}/notes.md?edit`);
  const other = await (await browser.newContext({storageState: await page.context().storageState()})).newPage();
  await other.goto(`${docs}/notes.md?edit`);
  await other.locator('textarea[name="content"]').fill('# Theirs\n');
  await other.getByRole('button', {name: 'Save', exact: true}).click();
  await expect(other.locator('.markup h1')).toHaveText('Theirs');

  await page.locator('textarea[name="content"]').fill('# Mine\n');
  await page.getByRole('button', {name: 'Save', exact: true}).click();
  await expect(page.locator('.docs-conflict')).toContainText('after you started editing revision 2');
  await expect(page.locator('textarea[name="content"]')).toHaveValue('# Mine\n');
  await page.getByRole('button', {name: 'Save mine anyway'}).click();
  await expect(page.locator('.markup h1')).toHaveText('Mine');

  await page.setViewportSize({width: 390, height: 800});
  await page.goto(docs);
  await page.locator('.docs-row .docs-kebab-toggle').first().click();
  await expect(page.getByRole('menuitem', {name: 'Download'})).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('menuitem', {name: 'Download'})).toBeHidden();
  await apiDeleteRepo(request, env.GITEA_TEST_E2E_USER, repo);
});
