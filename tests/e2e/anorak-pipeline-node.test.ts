import {readFileSync} from 'node:fs';
import {env} from 'node:process';
import {test, expect, type APIRequestContext, type Locator} from '@playwright/test';
import {apiCreateFiles, apiCreateRepo, apiDeleteRepo, apiHeaders, assertNoJsError, baseUrl, login, randomString} from './utils.ts';

// saveLive presses the bar's Save, which puts the changes on production, and waits for the reloaded page to say so
async function saveLive(bar: Locator) {
  await bar.getByRole('button', {name: 'Save', exact: true}).click();
  await expect(bar.page().getByTestId('live-toast')).toContainText('Saved. Live now');
}

async function fileOn(request: APIRequestContext, repo: string, path: string) {
  const resp = await request.get(`${baseUrl()}/api/v1/repos/${env.GITEA_TEST_E2E_USER}/${repo}/raw/${path}`, {headers: apiHeaders()});
  if (resp.status() === 404) return null;
  expect(resp.ok()).toBeTruthy();
  return resp.text();
}

test('a node page edits a field and keeps YAML edits', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines/pipelines/build.yaml/check`);
  await page.getByLabel('Timeout').fill('45 min');
  await page.getByLabel('Timeout').press('Enter');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('1 unsaved change');
  await expect(bar.getByRole('button', {name: 'Save', exact: true})).toBeEnabled();

  await page.getByRole('tab', {name: 'Edit in YAML'}).click();
  const yaml = page.getByRole('textbox', {name: 'Edit in YAML'});
  await expect(yaml).toHaveValue(/timeout-minutes: 45/);
  await yaml.fill((await yaml.inputValue()).replace('      - run: make check', '      - run: make check\n      - run: make more'));
  await page.getByRole('tab', {name: 'Visual'}).click();
  await expect(page.locator('.pb-step-row', {hasText: 'make more'})).toBeVisible();
  await expect(page.getByLabel('Timeout')).toHaveValue('45 min');
  await expect(bar).toContainText('2 unsaved changes');
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('a job step is edited in the middle, picked from the list on the side', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n      - run: make more\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines/pipelines/build.yaml/build`);
  const form = page.locator('#pb-step-panel');
  await expect(form).toContainText('Step 1 of 2'); // the first step is picked
  await page.getByRole('button', {name: /make more/}).click();
  await expect(form).toContainText('Step 2 of 2');
  await form.getByLabel('Command').fill('make most');
  await form.getByLabel('Command').blur();
  await expect(page.locator('.pb-step-row.pb-step-sel', {hasText: 'make most'})).toBeVisible();
  await page.getByRole('button', {name: '+ Add step'}).click();
  await expect(form).toContainText('Step 3 of 3');
  await expect(page.locator('#pb-side #pb-node-panel')).toContainText('Runs after');
  await page.getByRole('tab', {name: 'Last run'}).click();
  await expect(page.locator('#pb-side-run')).toBeVisible();
  await expect(page.locator('#pb-node-panel')).toBeHidden();
  await expect(form).toBeVisible(); // the step's form stays in the middle
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('agent and tool node cards edit their inputs', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/review.yaml', content: `on: workflow_call\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n          engine: claude\n          prompt: Review \${{ github.sha }}\n          outputs: |\n            verdict: text\n  comment:\n    needs: review\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: comment_on_pull_request\n          body: hi\n`},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines/pipelines/review.yaml/review`);
  await expect(page.locator('.pb-var', {hasText: 'github.sha'})).toBeVisible();
  await page.getByLabel('Budget').selectOption({label: '60 turns · 45 min'});
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('1 unsaved change');
  await page.getByRole('button', {name: '+ Fail the node on a value'}).click();
  await expect(page.locator('.pb-cond')).toBeVisible();
  await expect(bar).toContainText('2 unsaved changes');
  await expect(bar).not.toContainText('keeping them'); // a goto doesn't wait for the server to keep the edit, as links do

  await page.goto(`/${user}/${ci}/pipelines/pipelines/review.yaml/comment`); // the draft follows to the file's other nodes
  await page.getByLabel('Tool', {exact: true}).selectOption({label: 'Anorak · read issue'});
  await expect(page.getByLabel('Number')).toBeVisible();
  await expect(page.getByLabel('Body')).toHaveCount(0);
  await expect(bar).toContainText('3 unsaved changes');
  await page.getByRole('tab', {name: 'Edit in YAML'}).click();
  const yaml = page.getByRole('textbox', {name: 'Edit in YAML'});
  await expect(yaml).toHaveValue(/tool: read_issue/);
  await expect(yaml).not.toHaveValue(/body:/);
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('on a branch other than production, Propose changes opens a pull request holding exactly the edit', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const file = 'pipelines/build.yaml';
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: file, content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n'},
  ]);
  expect((await request.post(`${baseUrl()}/api/v1/repos/${user}/${ci}/branches`, {headers: apiHeaders(), data: {new_branch_name: 'feature'}})).ok()).toBeTruthy();
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines/${file}/check?ref_type=branch&ref=feature`); // production's Save goes live instead
  await page.getByLabel('Timeout').fill('45 min');
  await page.getByLabel('Timeout').press('Enter');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('1 unsaved change');
  await bar.getByRole('button', {name: 'Propose changes'}).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('Propose changes to build.yaml');
  await expect(dialog.getByLabel('New branch')).toHaveValue('pipeline/check-timeout-minutes');
  await expect(dialog.getByLabel('Pull request title')).toHaveValue('ci(check): change timeout-minutes');
  const diff = dialog.getByTestId('propose-diff');
  await expect(diff.locator('.pb-diff-a')).toHaveText([/^\+ +timeout-minutes: 45$/]);
  await expect(diff.locator('.pb-diff-r')).toHaveCount(0);
  await expect(dialog).toContainText('Nothing starts this file yet.');
  await dialog.getByRole('button', {name: 'Open pull request'}).click();
  await expect(page.locator('.pb-save a', {hasText: 'Opened pull request #1'})).toBeVisible();
  await expect(dialog).toHaveCount(0);

  const prDiff = await (await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/pulls/1.diff`, {headers: apiHeaders()})).text();
  const changed = prDiff.split('\n').filter((l) => /^[+-]/.test(l) && !/^(\+\+\+|---) /.test(l));
  expect(changed).toEqual([expect.stringMatching(/^\+ +timeout-minutes: 45$/)]);

  // a file changed on the branch after the page opened can't be proposed
  await page.getByLabel('Timeout').fill('50 min');
  await page.getByLabel('Timeout').press('Enter');
  await expect(bar).toContainText('1 unsaved change');
  const current = await (await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/contents/${file}?ref=feature`, {headers: apiHeaders()})).json();
  const updated = `# changed elsewhere\n${Buffer.from(current.content, 'base64').toString('utf8')}`;
  expect((await request.post(`${baseUrl()}/api/v1/repos/${user}/${ci}/contents`, {
    headers: apiHeaders(), data: {branch: 'feature', files: [{operation: 'update', path: file, sha: current.sha, content: Buffer.from(updated, 'utf8').toString('base64')}]},
  })).ok()).toBeTruthy();
  await bar.getByRole('button', {name: 'Propose changes'}).click();
  await expect(page.locator('.pb-warn', {hasText: 'This file changed since your edits started'})).toBeVisible();
  await expect(dialog).toHaveCount(0);

  // on the pull request's own branch, the change goes onto it as one more commit
  const branch = 'pipeline/check-timeout-minutes';
  await page.goto(`/${user}/${ci}/pipelines/${file}/check?ref_type=branch&ref=${encodeURIComponent(branch)}`);
  await page.getByLabel('Timeout').fill('50 min');
  await page.getByLabel('Timeout').press('Enter');
  await expect(bar).toContainText('1 unsaved change');
  await bar.getByRole('button', {name: 'Propose changes'}).click();
  await expect(dialog.getByRole('radio', {name: 'Add to #1 ci(check): change timeout-minutes'})).toBeChecked();
  await expect(dialog.getByLabel('Commit message')).toHaveValue('ci(check): change timeout-minutes');
  await expect(dialog.getByLabel('New branch')).toHaveCount(0);
  await dialog.getByRole('button', {name: 'Add to pull request'}).click();
  await expect(page.locator('.pb-save a', {hasText: 'Added to pull request #1'})).toBeVisible();
  await expect(page.getByLabel('Timeout')).toHaveValue('50 min'); // the reloaded page reads the branch
  const onBranch = await (await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/contents/${file}?ref=${encodeURIComponent(branch)}`, {headers: apiHeaders()})).json();
  expect(Buffer.from(onBranch.content, 'base64').toString('utf8')).toContain('timeout-minutes: 50');
  const pulls = await (await request.get(`${baseUrl()}/api/v1/repos/${user}/${ci}/pulls?state=all`, {headers: apiHeaders()})).json();
  expect(pulls).toHaveLength(1);
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('the canvas adds a node and deletes one, handing on its needs', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const file = 'pipelines/build.yaml';
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: file, content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  const canvas = `/${user}/${ci}/pipelines?file=${file}`;
  await page.goto(canvas);
  let release!: () => void;
  const held = new Promise<void>((resolve) => release = resolve);
  await page.route('**/pipelines/edit', async (route) => {
    await held;
    await route.continue();
  });
  const addNodes = page.locator('#pb-add-nodes');
  await addNodes.getByRole('button', {name: /Approval/}).click();
  await page.locator('.pb-node', {hasText: 'build'}).click(); // while the add saves: the card opens once it has
  release();
  await expect(page).toHaveURL(new RegExp(`/pipelines/${file}/build\\?`));
  await page.unroute('**/pipelines/edit');

  await page.goto(canvas);
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('1 unsaved change');
  const approval = page.locator('.pb-node', {hasText: 'approval'});
  await expect(approval).toBeVisible(); // it stays on the canvas, wired to nothing
  await expect(page.getByRole('button', {name: 'check → approval'})).toHaveCount(0);
  await expect(approval.locator('.pb-first')).toHaveText('starts first'); // no Started by arrow on the canvas, a mark instead
  await expect(page.locator('.pb-node', {hasText: 'check'}).locator('.pb-first')).toHaveCount(0);
  await approval.click();
  await expect(page).toHaveURL(new RegExp(`/pipelines/${file}/approval`)); // the new node's page, from the draft
  await expect(page.getByText('Who can approve')).toBeVisible();

  await page.goto(canvas);
  const more = page.getByRole('button', {name: 'Actions for check'});
  await more.click();
  await expect(page.getByRole('menuitem', {name: 'Open'})).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(page.locator('.pb-node-dd')).toHaveCount(0);
  await expect(more).toBeFocused();
  await more.click();
  await page.getByRole('menuitem', {name: 'Add node after'}).click();
  await page.getByRole('menuitem', {name: /Approval/}).click();
  await expect(more).toBeFocused();
  await expect(bar).toContainText('2 unsaved changes');
  await expect(page.getByRole('button', {name: 'check → approval-2'})).toHaveCount(1); // Add node after wires it
  await more.click();
  await page.keyboard.press('ArrowUp');
  await expect(page.getByRole('menuitem', {name: 'Delete'})).toBeFocused();
  await page.keyboard.press('Enter');
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('approval-2 will run after build instead.');
  await dialog.getByRole('button', {name: 'Delete'}).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator('.pb-node', {hasText: 'check'})).toHaveCount(0);
  await expect(bar).toContainText('3 unsaved changes');

  let releaseFirst!: () => void, releaseSecond!: () => void;
  const holds = [new Promise<void>((resolve) => releaseFirst = resolve), new Promise<void>((resolve) => releaseSecond = resolve)];
  let calls = 0;
  await page.route('**/pipelines/edit', async (route) => {
    const call = calls++;
    await holds[call];
    if (call === 0) await route.fulfill({status: 400, json: {errorMessage: 'The first add failed'}});
    else await route.continue();
  });
  const addApproval = () => addNodes.getByRole('button', {name: /Approval/}).click();
  await addApproval();
  await addApproval();
  await page.locator('.pb-node', {hasText: 'build'}).click();
  releaseFirst();
  await expect(page.locator('.pb-warn[role="alert"]')).toHaveText('The first add failed'); // shown while the second saves
  await addApproval(); // clears the shown error, but the waiting click still counts the failure
  releaseSecond();
  await expect(page.locator('.pb-node', {hasText: 'approval-4'})).toBeVisible();
  await expect(bar).toContainText('5 unsaved changes');
  await page.getByRole('tab', {name: 'YAML'}).click();
  await expect(page.locator('#pb-pane-yaml')).toContainText('needs: build');
  await expect(page).toHaveURL(/\/pipelines\?file=/); // checked last, so a navigation the waiting click started has landed
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('Add nodes: a node dropped on a zoomed graph lands there, the other cards keep their spots', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const file = 'pipelines/build.yaml';
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: file, content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.setViewportSize({width: 1280, height: 1100}); // a drop lands inside the room the canvas shows, which is its pane's, above the save bar
  await page.goto(`/${user}/${ci}/pipelines?file=${file}`);
  const nodesTab = page.getByRole('tab', {name: 'Add nodes'});
  await nodesTab.focus();
  await page.keyboard.press('ArrowRight');
  const detailsTab = page.getByRole('tab', {name: 'Details'});
  await expect(detailsTab).toBeFocused();
  await expect(page.locator('#pb-details')).toBeVisible();
  await expect(page.locator('#pb-add-nodes')).toBeHidden();
  await page.reload();
  await expect(detailsTab).toHaveAttribute('aria-selected', 'true'); // remembered
  await detailsTab.click();
  await page.keyboard.press('ArrowLeft');
  await expect(nodesTab).toHaveAttribute('aria-selected', 'true');

  const scale = await page.locator('.pb-stage').evaluate((el) => new DOMMatrix(getComputedStyle(el).transform).a);
  expect(scale).toBeGreaterThan(1);
  const build = (await page.locator('.pb-node').filter({has: page.locator('b', {hasText: /^build$/})}).boundingBox())!; // at spot -64,0
  const area = (await page.locator('.pb-canvas-area').boundingBox())!;
  const at = {x: build.x + build.width / 2 + (-112 + 64) * scale, y: build.y + build.height / 2 + 128 * scale}; // a card's centre at spot -112,128
  await page.locator('#pb-add-nodes').getByRole('button', {name: /Approval/}).dragTo(page.locator('.pb-canvas-area'), {targetPosition: {x: at.x - area.x, y: at.y - area.y}});
  await expect(page.locator('.pb-save')).toContainText('1 unsaved change');
  await page.getByRole('tab', {name: 'YAML'}).click();
  const yaml = page.locator('#pb-pane-yaml');
  await expect(yaml).toContainText('# anorak:at -112,128\n  approval:');
  await expect(yaml).toContainText('# anorak:at -64,0\n  build:'); // where the layout drew them
  await expect(yaml).toContainText('# anorak:at -64,76\n  check:');
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('wires on the canvas: drag to add a need, loops refused, delete by keyboard', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const file = 'pipelines/build.yaml';
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    // four more first-row jobs make the graph wider than the canvas, so the stage is drawn scaled down
    {path: file, content: `on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n  check:\n    needs: build\n    runs-on: pmox-runner\n    steps:\n      - run: make check\n  lint:\n    runs-on: pmox-runner\n    steps:\n      - run: make lint\n${['a', 'b', 'c', 'd'].map((x) => `  ${x}:\n    runs-on: pmox-runner\n    steps:\n      - run: make ${x}\n`).join('')}`},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.setViewportSize({width: 900, height: 900});
  await page.goto(`/${user}/${ci}/pipelines?file=${file}`);
  const scale = await page.locator('.pb-stage').evaluate((el) => new DOMMatrix(getComputedStyle(el).transform).a);
  expect(scale).toBeLessThan(1);
  const dragWire = async (from: string, to: string) => {
    const port = await page.locator(`.pb-port[title$=" ${from}"]`).boundingBox();
    const target = await page.locator('.pb-node', {hasText: to}).boundingBox();
    await page.mouse.move(port!.x + port!.width / 2, port!.y + port!.height / 2);
    await page.mouse.down();
    await page.mouse.move(target!.x + target!.width / 2, target!.y + target!.height / 2, {steps: 8});
    await page.mouse.up();
  };
  await dragWire('lint', 'check');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('1 unsaved change');
  await expect(page.getByRole('button', {name: 'lint → check'})).toBeAttached();

  await dragWire('check', 'build'); // build runs before check, so this would close a loop
  await expect(page.locator('.pb-node.pb-no-drop')).toHaveCount(0);
  await expect(bar).toContainText('1 unsaved change');

  const wire = page.getByRole('button', {name: 'build → check'});
  await wire.focus();
  await page.keyboard.press('Delete');
  await expect(bar).toContainText('2 unsaved changes');
  await expect(wire).toHaveCount(0);
  await expect(page.getByRole('button', {name: 'lint → check'})).toBeFocused(); // focus moves to the wire now in its place

  const lint = page.locator('.pb-node', {hasText: 'lint'});
  const box = (await lint.boundingBox())!;
  await page.mouse.move(box.x + 20, box.y + 10); // drag the card's body, not its dot
  await page.mouse.down();
  await page.mouse.move(box.x + 20, box.y + 150, {steps: 6});
  await page.mouse.up();
  await expect(bar).toContainText('3 unsaved changes');
  await expect(page).toHaveURL(/\/pipelines\?file=/); // the drag didn't open the card
  expect((await lint.boundingBox())!.y).toBeGreaterThan(box.y + 100);
  const card = (id: string) => page.locator('.pb-node').filter({has: page.locator('b', {hasText: new RegExp(`^${id}$`)})});
  const [a, b] = [card('a'), card('b')];
  const [ax, bx] = [(await a.boundingBox())!.x, (await b.boundingBox())!.x];
  await a.focus();
  await page.keyboard.press('Shift+ArrowRight');
  await b.focus(); // before a's move saves: it saves first
  await page.keyboard.press('Shift+ArrowLeft');
  await expect(bar).toContainText('5 unsaved changes');
  expect((await a.boundingBox())!.x).toBeGreaterThan(ax);
  expect((await b.boundingBox())!.x).toBeLessThan(bx);
  await page.getByRole('tab', {name: 'YAML'}).click();
  await expect(page.locator('#pb-pane-yaml')).toContainText(/needs: \[?lint\]?\n/);
  await expect(page.locator('#pb-pane-yaml')).toContainText(/# anorak:at -?\d+,\d+\n {2}lint:/);
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('a new blank file gets two nodes and Save puts it live', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const file = 'pipelines/deploy.yaml';
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines`);
  await page.getByRole('button', {name: 'New pipeline', exact: true}).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Name').fill(file);
  await expect(dialog.getByLabel('Blank', {exact: true})).toBeChecked();
  await dialog.getByRole('button', {name: 'Create'}).click();
  await expect(page).toHaveURL(new RegExp(`file=${encodeURIComponent(file)}`));
  await expect(page.getByText('No nodes yet.')).toBeVisible();
  await expect(page.locator('.pb-f.on', {hasText: 'deploy.yaml'})).toContainText('new');

  const addApproval = async (id: string) => {
    await page.locator('#pb-add-nodes').getByRole('button', {name: /Approval/}).click();
    await expect(page.locator('.pb-node b').filter({hasText: new RegExp(`^${id}$`)})).toBeVisible();
  };
  await addApproval('approval');
  await addApproval('approval-2');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('3 unsaved changes');
  await saveLive(bar);
  const saved = await fileOn(request, ci, file);
  expect(saved).toContain('  approval-2:\n');
  expect(saved).not.toContain('needs:'); // + Add node wires nothing
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('renaming a called file rewrites its caller, and a called file cannot be deleted', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/deploy.yaml', content: 'on: workflow_call\njobs:\n  d:\n    runs-on: anorak\n    steps:\n      - uses: anorak/approval@v1\n        with:\n          approvers: x\n'},
    {path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  ship:\n    uses: ./pipelines/deploy.yaml\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines?file=pipelines/deploy.yaml`);
  await page.getByRole('button', {name: 'File actions'}).click();
  await page.getByRole('menuitem', {name: 'Rename…'}).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('pipelines/build.yaml: uses: changes to the new name');
  await dialog.getByLabel('New name').fill('pipelines/ops/deploy.yaml');
  await dialog.getByRole('button', {name: 'Rename'}).click();
  await expect(page).toHaveURL(/file=pipelines%2Fops%2Fdeploy\.yaml/);
  await expect(page.locator('.pb-f.on')).toContainText('renamed');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('2 unsaved changes in 2 files');

  await page.getByRole('button', {name: 'File actions'}).click();
  await page.getByRole('menuitem', {name: 'Delete'}).click();
  await expect(dialog).toContainText('pipelines/build.yaml calls it (node ship): remove that node first');
  await expect(dialog.getByRole('button', {name: 'Delete'})).toBeDisabled();
  await dialog.getByRole('button', {name: 'Cancel'}).click();

  await saveLive(bar);
  expect(await fileOn(request, ci, 'pipelines/deploy.yaml')).toBeNull();
  expect(await fileOn(request, ci, 'pipelines/ops/deploy.yaml')).toContain('uses: anorak/approval@v1');
  expect(await fileOn(request, ci, 'pipelines/build.yaml')).toContain('    uses: ./pipelines/ops/deploy.yaml\n');
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('your own nodes: add one from nodes/, set an input, edit its node file in the form and YAML, save both', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  const nodeFile = (name: string) => readFileSync(new URL(`../../modules/anorak/pipeline/testdata/nodes/${name}.yaml`, import.meta.url), 'utf8');
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/review.yaml', content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n'},
    ...['security-review', 'release-notes', 'comment-findings'].map((name) => ({path: `nodes/${name}.yaml`, content: nodeFile(name)})),
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines?file=pipelines/review.yaml`);
  const addNodes = page.locator('#pb-add-nodes');
  await expect(addNodes.locator('.pb-sh')).toHaveText(['Built in', 'Your nodes', 'Blank']);
  await expect(addNodes.locator('.pb-ai b.tw-font-mono')).toHaveText(['security-review', 'release-notes', 'comment-findings']);
  await addNodes.getByRole('button', {name: /security-review/}).click();
  await page.locator('.pb-node', {hasText: 'security-review'}).click();
  await expect(page).toHaveURL(/\/pipelines\/pipelines\/review\.yaml\/security-review/);
  for (const input of ['pr', 'focus', 'fail-on']) await expect(page.getByLabel(input, {exact: true})).toBeVisible();
  await page.getByLabel('fail-on', {exact: true}).selectOption('medium');
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('2 unsaved changes');

  await page.getByRole('link', {name: 'Open nodes/security-review.yaml →'}).click();
  await expect(page).toHaveURL(/\/pipelines\/nodes\/security-review\.yaml/);
  await page.getByRole('button', {name: 'File actions'}).click();
  await page.getByRole('menuitem', {name: 'Delete'}).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('pipelines/review.yaml uses it (node security-review): remove that node first'); // the step in your changes
  await expect(dialog.getByRole('button', {name: 'Delete'})).toBeDisabled();
  await dialog.getByRole('button', {name: 'Cancel'}).click();
  const usedBy = page.locator('.pb-ub'); // Used by reads your changes: the step that uses it is only there
  await expect(usedBy).toHaveText(/review\.yaml\s*›\s*security-review\s*sets fail-on/);
  const failOn = page.getByRole('textbox', {name: 'Name', exact: true}).nth(3); // the node file opens on its form: Name, then pr, focus, fail-on
  await expect(failOn).toHaveValue('fail-on');
  await failOn.fill('severity');
  await failOn.blur();
  await expect(usedBy).toContainText('defaults only'); // the step's fail-on is no input any more
  await page.getByRole('textbox', {name: 'Name', exact: true}).nth(3).fill('fail-on');
  await page.getByRole('textbox', {name: 'Name', exact: true}).nth(3).blur();
  await expect(usedBy).toContainText('sets fail-on');
  const focus = page.getByLabel('focus Default', {exact: true});
  await focus.fill('secrets first');
  await focus.blur();
  await expect(bar).toContainText('3 unsaved changes in 2 files');
  await page.getByRole('tab', {name: 'Edit in YAML'}).click();
  const yaml = page.getByRole('textbox', {name: 'Edit in YAML'});
  await expect(yaml).toHaveValue(/default: secrets first/);
  await yaml.fill((await yaml.inputValue()).replace('fails on one', 'fails on the first one'));
  await yaml.blur();
  await expect(bar).toContainText('4 unsaved changes in 2 files');
  await saveLive(bar);
  const node = await fileOn(request, ci, 'nodes/security-review.yaml');
  expect(node).toContain('description: Reviews a pull request\'s changes for security problems and fails on the first one');
  expect(node).toContain('    default: secrets first');
  const pipeline = await fileOn(request, ci, 'pipelines/review.yaml');
  expect(pipeline).toContain('      - uses: ./nodes/security-review.yaml');
  expect(pipeline).toContain('          fail-on: medium');
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});

test('+ Add server makes an MCP server, its page adds a header, and Save puts it live', async ({page, request}) => {
  const user = env.GITEA_TEST_E2E_USER;
  const ci = `e2e-node-${randomString(6)}`;
  await apiCreateRepo(request, {name: ci});
  await apiCreateFiles(request, user, ci, [
    {path: 'pipelines/build.yaml', content: 'on: workflow_call\njobs:\n  build:\n    runs-on: pmox-runner\n    steps:\n      - run: make build\n'},
  ]);
  await login(page);
  await page.goto(`/${user}/${ci}/settings/pipelines`);
  await page.locator('input[name="pipeline_repo"] + label').click();
  await page.getByRole('button', {name: 'Update Settings'}).click();
  await expect(page.locator('.flash-success')).toBeVisible();

  await page.goto(`/${user}/${ci}/pipelines`);
  await page.getByRole('button', {name: '+ Add server'}).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Name').fill('slack');
  await expect(dialog).toContainText('Saved as mcp/slack.yaml');
  await dialog.getByLabel(/^Address/).fill('https://mcp.example.com/slack/mcp');
  await dialog.getByLabel('Signs in with').fill('SLACK_BOT_TOKEN');
  await dialog.getByLabel(/^Description/).fill('Team Slack');
  await dialog.getByRole('button', {name: 'Add', exact: true}).click();
  await expect(page).toHaveURL(/\/pipelines\/mcp\/slack\.yaml/);
  await expect(page.getByLabel('Authorization Then the secret')).toHaveValue('SLACK_BOT_TOKEN');
  await page.getByRole('button', {name: '+ Add header'}).click();
  await page.locator('[data-field="new-header"]').fill('X-Team');
  await page.locator('[data-field="new-header"]').blur();
  const text = page.getByLabel('X-Team Text');
  await text.fill('ops');
  await text.blur();
  const bar = page.locator('.pb-save');
  await expect(bar).toContainText('3 unsaved changes');

  await saveLive(bar);
  const saved = await fileOn(request, ci, 'mcp/slack.yaml');
  expect(saved).toContain(`  Authorization: Bearer \${{ secrets.SLACK_BOT_TOKEN }}`);
  expect(saved).toContain('  X-Team: ops');
  await assertNoJsError(page);

  await apiDeleteRepo(request, user, ci);
});
