import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {apiCreateFiles, apiCreateIssue, apiCreateRepo, apiDeleteRepo, apiHeaders, assertNoJsError, baseUrl, login, randomString} from './utils.ts';

// Tool nodes run inside Anorak, so the run needs no agent host: test reads an issue whose title is the value review
// passes on, and review opens an issue titled with it.
const pipelineFile = (marker: string) => `on: workflow_call
jobs:
  test:
    runs-on: anorak
    steps:
      - uses: anorak/tool@v1
        with:
          tool: read_issue
          number: 1
  review:
    needs: test
    runs-on: anorak
    steps:
      - uses: anorak/tool@v1
        with:
          tool: open_issue
          title: \${{ needs.test.outputs.title }} ${marker}
`;

test('the node page tests a node with its unsaved change and the run\'s needs', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const code = `e2e-nt-${randomString(6)}`;
  const ci = `e2e-nt-ci-${randomString(6)}`;
  const file = 'pipelines/review.yaml';
  await apiCreateRepo(request, {name: code});
  await apiCreateRepo(request, {name: ci});
  await apiCreateIssue(request, {owner: user, repo: code, title: 'coverage 81.4'});
  await apiCreateFiles(request, user, ci, [{path: file, content: pipelineFile('v1')}]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  const api = `${baseUrl()}/api/v1/repos/${user}/${code}`;
  const created = await request.post(`${api}/pipelines`, {headers: apiHeaders(), data: {
    name: 'review', source: {repo: `${user}/${ci}`, pipelines: file}, triggers: [{type: 'workflow_dispatch'}],
  }});
  expect(created.status()).toBe(201);
  const started = await request.post(`${api}/pipelines/${(await created.json()).id}/runs`, {headers: apiHeaders(), data: {}});
  expect(started.status()).toBe(201);
  const runID = (await started.json()).run_id;
  await expect.poll(async () => (await (await request.get(`${api}/pipelines/runs/${runID}`, {headers: apiHeaders()})).json()).status).toBe('success');

  await page.goto(`/${user}/${ci}/pipelines/${file}/review`);
  await expect(page.getByRole('complementary', {name: 'Last run'})).toContainText(`#${runID}`);
  await page.getByLabel(/^Title/).fill(`\${{ needs.test.outputs.title }} v2`);
  await page.getByLabel(/^Title/).press('Tab');
  await expect(page.locator('.pb-save')).toContainText('1 unsaved change');
  await page.getByRole('button', {name: 'Test this node'}).click();
  await page.waitForURL(/[?&]test=\d+/);

  const panel = page.getByRole('complementary', {name: 'Test', exact: true});
  await expect(panel).toContainText(`pinned from #${runID}`);
  await expect(panel).toContainText('Unsaved changes were tested');
  await expect(panel.locator('[data-pb-side-status]')).toContainText('succeeded'); // the panel refreshes itself until the test is done
  await expect(panel.getByRole('tab', {name: 'Input'})).toHaveAttribute('aria-selected', 'true');
  await expect(panel.locator('[data-pb-side-pane="in"]')).toContainText('"needs.test.outputs.title": "coverage 81.4"');
  await panel.getByRole('tab', {name: 'Output'}).click();
  await expect(panel.locator('[data-pb-side-pane="out"]')).toContainText(`/${user}/${code}/issues/3`);
  const issue = await (await request.get(`${api}/issues/3`, {headers: apiHeaders()})).json();
  expect(issue.title).toBe('coverage 81.4 v2'); // the pinned need and the unsaved title, with test not run again
  await expect(page.getByRole('link', {name: `Show run #${runID}`})).toBeVisible();
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
  await apiDeleteRepo(request, user, code);
});
