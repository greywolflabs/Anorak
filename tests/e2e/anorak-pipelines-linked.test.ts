import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import type {Page} from '@playwright/test';
import {apiCreateFiles, apiCreateRepo, apiDeleteRepo, assertNoJsError, login, randomString} from './utils.ts';

async function confirmLink(page: Page, name: string) {
  const modal = page.locator('.ui.modal.visible');
  await expect(modal).toContainText(`Link ${name}?`);
  await modal.locator('.ok.button').click();
}

test('a code repository links its pipeline repositories from its Pipelines tab and edits them there', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const code = `e2e-linked-${randomString(6)}`;
  const second = `${code}-more`;
  await apiCreateRepo(request, {name: code});
  await apiCreateRepo(request, {name: second});
  await login(page);
  await page.goto(`/${user}/${second}/settings/pipelines`); // a pipeline repo to link later
  const settings = page.locator('form', {has: page.locator('input[name="pipeline_repo"]')});
  await settings.locator('input[name="pipeline_repo"] + label').click();
  await settings.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();
  await apiCreateFiles(request, user, second, [{path: 'deploy.yaml', content: 'on: workflow_dispatch\njobs:\n  deploy:\n    runs-on: pmox-runner\n    steps: [{run: make deploy}]\n'}]);

  await page.goto(`/${user}/${code}/pipelines`);
  const empty = page.locator('[data-pipelines-empty]');
  await expect(empty).toContainText('Anorak pipelines live in a pipeline repository');
  await expect(empty.getByRole('link', {name: 'Use a single shared pipeline'})).toBeVisible();

  await empty.getByRole('link', {name: 'Make one'}).click();
  await expect(page.locator('input[name="repo_name"]')).toHaveValue(`${code}-pipelines`);
  await expect(page.locator('#repo-type-pipeline')).toBeChecked();
  await page.getByRole('button', {name: 'Create Repository'}).click();
  await confirmLink(page, `${user}/${code}-pipelines`); // back on the tab, which asks before linking
  await expect(page).toHaveURL(new RegExp(`/${code}/pipelines\\?ci=`));
  await expect(page.locator(`[data-pb-group="${user}/${code}-pipelines"]`)).toContainText(`From ${user}/${code}-pipelines`);

  const linkAnother = page.locator('[data-linked-foot] [data-pb-link-menu]');
  const choice = page.locator('[data-linked-foot] .item', {hasText: `${user}/${second}`});
  await linkAnother.scrollIntoViewIfNeeded();
  await expect(async () => { // the list closes its menus on scroll, and scrolling to the foot may land after the click
    await linkAnother.click();
    await expect(choice).toBeVisible({timeout: 1000});
  }).toPass();
  await choice.click();
  await confirmLink(page, `${user}/${second}`);
  await expect(page.locator('[data-pb-group]')).toHaveCount(2);
  await page.getByRole('link', {name: /deploy\.yaml/}).click();
  await expect(page.getByTestId('kept-in')).toContainText(`Kept in ${user}/${second}`);
  await expect(page.locator('.pb-node', {hasText: 'deploy'})).toContainText('make deploy');
  await page.locator('[data-pb-new-menu]').click(); // + New pipeline asks in which
  await expect(page.locator('[data-pb-new-menu] .item')).toHaveCount(2);
  await assertNoJsError(page);

  await page.context().clearCookies(); // signed out: who can't write or fork reads it, and why
  await page.goto(`/${user}/${code}/pipelines?ci=${encodeURIComponent(`${user}/${second}`)}&file=deploy.yaml`);
  await expect(page.getByTestId('read-only')).toContainText(`takes write access to ${user}/${second}`);
  await expect(page.locator('[data-pb-link-menu]')).toHaveCount(0);

  await apiDeleteRepo(request, user, code);
  await apiDeleteRepo(request, user, `${code}-pipelines`);
  await apiDeleteRepo(request, user, second);
});
