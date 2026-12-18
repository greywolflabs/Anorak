import {env} from 'node:process';
import {mkdtemp, readFile, rm, writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {test, expect} from '@playwright/test';
import {apiCreateRepo, apiDeleteRepo, login, randomString} from './utils.ts';

// A Drive on a folder on the server: a site admin connects a Drive with a file through the Storage form, which copies
// it into the folder, uploads, and a file put into the folder from outside shows on the next load with its tag.
test('connect a Drive to a folder on the server', async ({page, request}) => {
  const repo = `e2e-share-${randomString(8)}`;
  const drive = `/${env.GITEA_TEST_E2E_USER}/${repo}/drive`;
  const dir = await mkdtemp(join(tmpdir(), 'anorak-e2e-share-'));
  await apiCreateRepo(request, {name: repo});
  try {
    await login(page);
    await page.goto(drive);
    await page.locator('.docs-upload-input').setInputFiles({name: 'here.md', mimeType: 'text/markdown', buffer: Buffer.from('# Here\n')});
    await expect(page.locator('.docs-row').getByRole('link', {name: 'here.md'})).toBeVisible();
    await page.reload(); // the Storage form counts the Drive's files as the page loads
    await page.getByRole('button', {name: 'Storage'}).click();
    const modal = page.locator('#docs-storage-modal');
    await modal.getByText('A folder on the server').click();
    await modal.locator('#docs-storage-folder').fill(dir);
    await expect(modal.locator('.docs-storage-fields[data-kind="folder"] .docs-storage-tested')).toContainText('can write');
    await expect(modal.locator('.docs-storage-has-files')).toContainText('This Drive already has 1 file');
    await modal.getByRole('button', {name: 'Connect and copy 1 file'}).click();
    await expect(page.locator('.docs-where')).toContainText(dir, {timeout: 10000}); // the copy runs in the background
    expect(await readFile(join(dir, 'here.md'), 'utf8')).toBe('# Here\n');

    await page.locator('.docs-upload-input').setInputFiles({name: 'a.md', mimeType: 'text/markdown', buffer: Buffer.from('# A\n')});
    await expect(page.locator('.docs-row').getByRole('link', {name: 'a.md'})).toBeVisible();

    await writeFile(join(dir, 'b.md'), '# B\n');
    await page.reload();
    const row = page.locator('.docs-row').filter({has: page.getByRole('link', {name: 'b.md'})});
    await expect(row.locator('.docs-share-tag')).toHaveText('added on the share');
  } finally {
    await apiDeleteRepo(request, env.GITEA_TEST_E2E_USER, repo);
    await rm(dir, {recursive: true, force: true});
  }
});
