import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import type {APIRequestContext, Page} from '@playwright/test';
import {
  apiAddCollaborator, apiCreateFiles, apiCreateRepo, apiCreateUser, apiDeleteRepo, apiDeleteUser, apiHeaders, assertNoJsError, baseUrl, login,
  randomString,
} from './utils.ts';

const build = 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n';

// pipelineRepo makes a pipeline repository with build.yaml, used by uses code repositories
async function pipelineRepo(page: Page, request: APIRequestContext, uses: number) {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-save-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [{path: 'pipelines/build.yaml', content: build}]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.locator('form', {has: page.locator('input[name="pipeline_repo"]')}).getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();
  const codes: string[] = [];
  for (let i = 0; i < uses; i++) {
    const code = `${ci}-code${i}`;
    await apiCreateRepo(request, {name: code});
    const created = await request.post(`${baseUrl()}/api/v1/repos/${user}/${code}/pipelines`, {headers: apiHeaders(), data: {
      name: 'deploy', source: {repo: `${user}/${ci}`, pipelines: 'pipelines/build.yaml'}, triggers: [{type: 'workflow_dispatch'}],
    }});
    expect(created.status(), await created.text()).toBe(201);
    codes.push(code);
  }
  const live = async () => {
    const resp = await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/raw/pipelines/build.yaml`, {headers: apiHeaders()});
    return resp.text();
  };
  const cleanup = async () => {
    for (const code of codes) await apiDeleteRepo(request, user, code);
    await apiDeleteRepo(request, user, ci);
  };
  return {user, ci, live, cleanup};
}

async function setTimeout45(page: Page, user: string, ci: string) {
  await page.goto(`/${user}/${ci}/pipelines/pipelines/build.yaml/check`);
  await page.getByLabel('Timeout').fill('45 min');
  await page.getByLabel('Timeout').press('Enter');
}

test('edits are kept on the server, Try first runs them, Save puts them live and Undo takes them back', async ({page, request}) => {
  const {user, ci, live, cleanup} = await pipelineRepo(page, request, 2);
  await setTimeout45(page, user, ci);
  const bar = page.getByTestId('live-bar-unsaved');
  await expect(bar).toContainText('1 unsaved change');
  await expect(page.getByTestId('live-linked')).toContainText('Saving puts this live in 2 repositories.');

  await page.reload(); // no leave warning: the edit is on the server
  await expect(bar).toContainText('1 unsaved change');
  await expect(page.getByLabel('Timeout')).toHaveValue('45 min');
  expect(await live()).not.toContain('timeout-minutes');

  await page.goto(`/${user}/${ci}/pipelines?file=pipelines/build.yaml`);
  await expect(bar).toContainText('1 unsaved change');
  const runMenu = page.getByTestId('pb-run-menu');
  await runMenu.click();
  await runMenu.getByTestId('run-try').click();
  await expect(page.getByTestId('try-dialog')).toBeVisible();
  await page.getByRole('button', {name: 'Cancel'}).click();

  await bar.getByTestId('live-save').click();
  const toast = page.getByTestId('live-toast');
  await expect(toast).toContainText(/Saved\. Live now as version \d+\./);
  expect(await live()).toContain('timeout-minutes: 45');

  await toast.getByTestId('live-undo').click();
  await expect(toast).toContainText('Undone');
  expect(await live()).not.toContain('timeout-minutes');
  await expect(page.getByTestId('live-bar-live')).toContainText('Live');
  await assertNoJsError(page);
  await cleanup();
});

test('with a review rule Save asks for review, and Take back brings the edits back', async ({page, request}) => {
  const {user, ci, live, cleanup} = await pipelineRepo(page, request, 0);
  const reviewer = `e2e-rev-${randomString(6)}`;
  await apiCreateUser(request, reviewer);
  await apiAddCollaborator(request, user, ci, reviewer);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  const access = page.locator('[data-pipeline-access] form');
  await access.locator('[aria-labelledby="pipelines_review_label"]').click();
  await access.locator('.item', {hasText: '1 approval'}).click();
  await access.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await setTimeout45(page, user, ci);
  const bar = page.getByTestId('live-bar-unsaved');
  await bar.getByTestId('live-save-ask').click();
  const dialog = page.getByRole('dialog', {name: 'Save and ask for review'});
  await dialog.getByRole('button', {name: '+ Person or team'}).click();
  await dialog.getByRole('combobox', {name: 'Ask'}).selectOption({label: reviewer});
  await dialog.getByTestId('promote-ask-go').click();
  const asks = page.getByTestId('live-asks');
  await expect(asks).toContainText(`Waiting for ${reviewer}'s review`);
  await expect(asks.getByRole('link', {name: 'Open pull request'})).toHaveAttribute('href', /\/pulls\/\d+$/);
  await expect(page.getByTestId('live-bar-unsaved')).toHaveCount(0); // the edits went out with the request
  expect(await live()).not.toContain('timeout-minutes');

  await asks.getByTestId('live-take-back').click();
  await expect(page.getByTestId('live-asks')).toHaveCount(0);
  await expect(bar).toContainText('1 unsaved change');
  await expect(page.getByLabel('Timeout')).toHaveValue('45 min');
  await assertNoJsError(page);
  await cleanup();
  await apiDeleteUser(request, reviewer);
});
