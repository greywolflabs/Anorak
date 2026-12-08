import {env} from 'node:process';
import {test, expect, type Page} from '@playwright/test';
import {apiCreateFiles, apiCreateRepo, apiDeleteRepo, apiHeaders, assertNoJsError, baseUrl, login, randomString} from './utils.ts';

test.describe.configure({mode: 'serial'}); // the instance has one fleet repository

// fleetRepo makes a pipeline repo with a go template and picks it as the fleet repository
async function fleetRepo(page: Page, request: Parameters<typeof apiCreateRepo>[0]) {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-fleet-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'runners/fleet.yaml', content: '# how many runners of each template\ngo: 2\n'},
    {path: 'runners/templates/go.yaml', content: 'labels: [go]\nimage: {from: golang:1.27}\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();
  await page.goto('/-/admin/actions/fleet');
  await page.getByLabel('Pipeline repository').selectOption({label: `${user}/${ci}`});
  await page.getByRole('button', {name: 'Save', exact: true}).click();
  await expect(page.locator('.flash-success')).toBeVisible();
  return {user, ci};
}

test('the editor saves a count as a pull request', async ({page, request}) => {
  const {user, ci} = await fleetRepo(page, request);
  await page.goto('/-/admin/actions/fleet/edit');
  await page.getByRole('button', {name: 'One runner more of go', exact: true}).click();
  await expect(page.getByLabel('Runners of go')).toHaveText('3');
  await expect(page.locator('.fl-save')).toContainText('1 change');
  await page.getByRole('button', {name: 'Save as pull request'}).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByLabel('New branch')).toHaveValue('fleet/go-3');
  await expect(dialog.getByLabel('Pull request title')).toHaveValue('ci(runners): set go to 3 runners');
  await expect(dialog.getByTestId('fleet-diff').locator('.fl-da')).toHaveText(['+ go: 3']);
  await dialog.getByRole('button', {name: 'Open pull request'}).click();
  await expect(page.getByRole('link', {name: '#1 ci(runners): set go to 3 runners'})).toBeVisible();
  await expect(page.locator('.fl-save')).toHaveCount(0);

  const prDiff = await (await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/pulls/1.diff`, {headers: apiHeaders()})).text();
  expect(prDiff.split('\n').filter((l) => /^[+-]/.test(l) && !/^(\+\+\+|---) /.test(l))).toEqual(['-go: 2', '+go: 3']);
  await assertNoJsError(page);
  await apiDeleteRepo(request, user, ci);
});

test('the Status tab shows a push without a reload', async ({page, request}) => {
  const {user, ci} = await fleetRepo(page, request);
  await page.clock.install();
  await page.goto('/-/admin/actions/fleet');
  const changes = page.locator('.fl-chg');
  await expect(changes).toContainText('new, 2 runners');
  const trials = page.locator('#fleet-trials'); // this server has no runner containers
  await expect(trials).toContainText('Trials need runner containers on this machine');
  await expect(trials.getByRole('button', {name: 'Try a template'})).toBeDisabled();
  await apiCreateFiles(request, user, ci, [{path: 'runners/templates/py.yaml', content: 'labels: [py]\nimage: {from: python:3.13}\n'}]);
  const polled = page.waitForResponse((r) => r.url().includes('/-/admin/actions/fleet?refresh=1'));
  await page.clock.runFor(13_000); // the idle poll's interval
  await polled;
  await expect(changes).toContainText('py');
  await expect(changes).toContainText('new, 0 runners');
  await assertNoJsError(page);
  await apiDeleteRepo(request, user, ci);
});

test('a pipeline warning opens the editor on a new template for its label', async ({page, request}) => {
  const {user, ci} = await fleetRepo(page, request);
  await apiCreateFiles(request, user, ci, [{path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  b:\n    runs-on: rust\n    steps: [{run: cargo test}]\n'}]);
  await page.goto(`/${user}/${ci}/pipelines?file=pipelines/build.yaml`);
  await page.locator('.pb-findings summary').click();
  await page.getByRole('link', {name: 'Create a runner template for rust'}).click();
  await expect(page).toHaveURL(/\/-\/admin\/actions\/fleet\/edit$/); // the label is dropped once handled, so a reload adds nothing
  await expect(page.locator('.fl-cc', {hasText: 'rust'}).locator('.fl-chip')).toHaveText(['rust']);
  await expect(page.locator('#fl-name')).toHaveValue('rust');
  await assertNoJsError(page);
  await apiDeleteRepo(request, user, ci);
});
