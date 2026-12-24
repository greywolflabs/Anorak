import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import type {Page} from '@playwright/test';
import {apiCreateFiles, apiCreateRepo, apiDeleteRepo, apiHeaders, assertNoJsError, baseUrl, login, randomString} from './utils.ts';

async function hideRun(page: Page) {
  const hide = page.getByRole('button', {name: 'Hide run'});
  if (await hide.isVisible()) await hide.click();
}

test('a CI repo\'s Pipelines tab draws its files, shows their details and opens a node', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-pipes-${randomString(6)}`;
  const code = `e2e-pipes-code-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateRepo(request, {name: code});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/build.yaml', content: '# pipelines/build.yaml: Build and check\non: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps: [{run: make build}]\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps: [{run: make check}]\n'},
  ]);
  await apiCreateFiles(request, user, ci, [{path: 'pipelines/other.yaml', content: 'on: workflow_call\njobs: {}\n'}], {newBranch: 'next'});
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  const settings = page.locator('form', {has: page.locator('input[name="pipeline_repo"]')});
  await settings.locator('input[name="pipeline_repo"] + label').click();
  await settings.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  const created = await request.post(`${baseUrl()}/api/v1/repos/${user}/${code}/pipelines`, {headers: apiHeaders(), data: {
    name: 'deploy', source: {repo: `${user}/${ci}`, pipelines: 'pipelines/build.yaml'}, triggers: [{type: 'workflow_dispatch'}],
  }});
  expect(created.status()).toBe(201);

  await page.setViewportSize({width: 1280, height: 900}); // tall enough that the page fills the window: only its list, sides and graph scroll
  await page.goto(`/${user}/${ci}/pipelines`);
  await expect(page.getByRole('link', {name: /build\.yaml/})).toHaveAttribute('title', 'Build and check');
  await expect(page.locator('.pb-node', {hasText: 'check'})).toContainText('make check');
  expect(await page.evaluate(() => {
    window.scrollTo(0, 9999);
    return window.scrollY;
  })).toBe(0);
  const canvas = (await page.locator('.pb-canvas-area').boundingBox())!, tools = (await page.locator('.pb-canvas-tools').boundingBox())!;
  expect(canvas.y + canvas.height).toBeLessThanOrEqual(900); // the graph and its buttons fit above the window's bottom
  expect(tools.y + tools.height).toBeLessThanOrEqual(canvas.y + canvas.height);
  await page.getByRole('tab', {name: 'Details'}).click(); // beside Add nodes, for a file you can edit
  const details = page.getByRole('tabpanel', {name: 'Details'});
  await expect(details.locator('.pb-trig')).toContainText(`${user}/${code} › deploy`);
  await expect(details).toContainText('No runs yet.');

  const list = page.getByRole('complementary', {name: 'Files'});
  const handle = page.getByRole('separator', {name: 'Resize the list'});
  await handle.focus();
  await handle.press('Enter');
  await expect(list).toBeHidden();
  await expect(page.getByRole('button', {name: 'Show list'})).toBeFocused();
  await page.reload();
  await expect(list).toBeHidden();
  await page.getByRole('button', {name: 'Show list'}).click();
  await expect(list).toBeVisible();
  await expect(handle).toBeFocused();

  await page.getByRole('tab', {name: 'Graph'}).press('ArrowRight');
  await expect(page.getByRole('tab', {name: 'YAML'})).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByRole('tabpanel', {name: 'YAML'})).toContainText('runs-on: pmox-runner');

  await page.goto(`/${user}/${ci}/pipelines?ref_type=branch&ref=next`);
  await expect(page.getByRole('link', {name: /other\.yaml/})).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines`);
  await page.locator('.pb-node', {hasText: 'check'}).click();
  await expect(page.locator('.pb-chip')).toContainText('build');
  await expect(list.locator('.pb-f.on')).toContainText('build.yaml'); // the node page keeps the list, its file open
  await list.getByRole('link', {name: /build\.yaml/}).click();
  await expect(page.locator('.pb-node', {hasText: 'check'})).toBeVisible();

  const runMenu = page.getByTestId('pb-run-menu'); // one ▶ Run ▾: the code repo's use runs it, nothing to try yet
  await runMenu.click();
  await expect(runMenu.getByRole('menuitem', {name: /Run now/})).toHaveAttribute('href', /\/triggers\/\d+\/run$/);
  await expect(runMenu.getByTestId('run-try')).toHaveCount(0);
  await page.keyboard.press('Escape');

  const dialogs: string[] = [];
  page.on('dialog', async (d) => { // a leave warning is dismissed, keeping the page
    dialogs.push(d.type());
    await d.dismiss();
  });
  await page.getByRole('button', {name: /New pipeline/}).first().click();
  await page.getByLabel('Name').fill('fresh.yaml');
  await page.getByRole('button', {name: 'Create'}).click();
  await expect(page).toHaveURL(/fresh\.yaml/);
  expect(dialogs).toEqual([]);
  await runMenu.click(); // no use runs the new file, but its unsaved changes can be tried
  await expect(runMenu.getByRole('menuitem', {name: /Run now/})).toHaveCount(0);
  await runMenu.getByTestId('run-try').click();
  await expect(page.getByRole('dialog', {name: 'Try your draft'})).toBeVisible();
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, code);
  await apiDeleteRepo(request, user, ci);
});

test('a workflow file opens in the editor, offering only CI nodes', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const repo = `e2e-wf-${randomString(6)}`;
  await apiCreateRepo(request, {name: repo});
  await apiCreateFiles(request, user, repo, [
    {path: '.gitea/workflows/ci.yml', content: 'on: push\njobs:\n  build:\n    runs-on: pmox-runner\n    steps: [{run: make build}]\n'},
    {path: '.gitea/workflows/lib.yml', content: 'on: workflow_call\njobs:\n  lint:\n    runs-on: pmox-runner\n    steps: [{run: make lint}]\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${repo}/pipelines?workflow=ci.yml`);
  await hideRun(page); // the push started a run, drawn live until hidden
  await expect(page.locator('.pb-node', {hasText: 'build'})).toContainText('make build');
  await page.getByRole('button', {name: '+ Add node'}).click();
  await expect(page.getByRole('menuitem', {name: /Agent/})).toBeDisabled();
  await expect(page.locator('.pb-pal-note')).toContainText('Agent nodes run in pipelines');
  await page.getByRole('menuitem', {name: /Workflow/}).click();
  await expect(page.locator('.pb-node', {hasText: 'workflow'})).toContainText('lib.yml');
  await expect(page.getByRole('button', {name: 'Propose changes'})).toBeVisible();
  const asked: string[] = []; // the builder's own pages share the unsaved changes, so going between them never asks
  page.on('dialog', (d) => {
    asked.push(d.type());
    d.dismiss();
  });
  await page.locator('.pb-start', {hasText: 'Starts on'}).click();
  await expect(page.locator('.pb-card[data-event="push"]')).toBeVisible();
  await page.getByTestId('back-to-graph').click();
  await expect(page.locator('.pb-node', {hasText: 'workflow'})).toContainText('lib.yml');
  expect(asked).toEqual([]);

  await page.setViewportSize({width: 400, height: 800});
  await page.getByRole('button', {name: 'Propose changes'}).click();
  const save = page.getByRole('radio', {name: 'Save to main'});
  await expect(save).toBeChecked(); // no rule on main asks for a pull request
  expect(await page.locator('.pb-propose-where').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await page.getByRole('button', {name: 'Save', exact: true}).click();
  await expect(page.getByRole('link', {name: 'Saved to main'})).toBeVisible();
  await expect(page.locator('.pb-node', {hasText: 'workflow'})).toContainText('lib.yml');
  await expect(page.getByRole('button', {name: 'Propose changes'})).toHaveCount(0);
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, repo);
});

test('a workflow\'s Starts on card opens its on: as a form', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const repo = `e2e-on-${randomString(6)}`;
  await apiCreateRepo(request, {name: repo});
  await apiCreateFiles(request, user, repo, [
    {path: '.gitea/workflows/ci.yml', content: 'on: push\njobs:\n  build:\n    runs-on: pmox-runner\n    steps: [{run: make build}]\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${repo}/pipelines?workflow=ci.yml`);
  await hideRun(page);
  await page.locator('.pb-start', {hasText: 'Starts on'}).click();
  await expect(page.locator('.pb-card[data-event="push"]')).toContainText('any branch');
  expect(await page.locator('.pb-row', {hasText: 'Add an event'}).evaluate((row) => row.scrollWidth <= row.clientWidth)).toBe(true); // every event fits
  await page.getByRole('textbox', {name: 'Push Branches'}).fill('main');
  await page.getByRole('textbox', {name: 'Push Branches'}).press('Enter');
  await expect(page.locator('.pb-side')).toContainText('branches: [main]');
  await expect(page.getByRole('button', {name: 'Propose changes'})).toBeVisible();
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, repo);
});
