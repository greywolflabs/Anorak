import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {apiCreateOrg, apiCreateRepo, apiDeleteOrg, apiDeleteRepo, login, randomString} from './utils.ts';

test('the create page offers the owner\'s pipeline repos and names a new one after the repo', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-ci-${randomString(6)}`;
  const org = `e2e-org-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateOrg(request, org);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto('/repo/create');
  await expect(page.getByRole('radio', {name: 'Use existing pipeline repos'})).toBeChecked();
  await expect(page.getByRole('listbox', {name: 'Use existing pipeline repos'})).toContainText(ci);
  await page.getByLabel('Repository Name').fill('web-app');
  await expect(page.getByLabel('Pipeline repo name')).toHaveValue('web-app-ci');

  await page.locator('#repo_owner_dropdown').click();
  await page.locator('#repo_owner_dropdown .item', {hasText: org}).click();
  await expect(page.getByRole('radio', {name: 'Create a pipeline repo for it'})).toBeChecked();
  await expect(page.getByText('This owner has no pipeline repos yet.')).toBeVisible();

  await page.getByLabel('Pipeline repo name').fill('pipelines');
  await page.getByLabel('Repository Name').fill('web-app-2');
  await expect(page.getByLabel('Pipeline repo name')).toHaveValue('pipelines');

  await page.getByRole('radio', {name: 'Pipeline repository', exact: true}).check();
  await expect(page.getByRole('radio', {name: 'Create a pipeline repo for it'})).toBeHidden();

  await apiDeleteRepo(request, user, ci);
  await apiDeleteOrg(request, org);
});
