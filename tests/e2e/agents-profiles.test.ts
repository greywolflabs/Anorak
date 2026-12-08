import {test, expect} from '@playwright/test';
import {apiUserHeaders, baseUrl, loginUser} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, timeoutFactor, type AgentHost} from './agents-host.ts';

// Settings → Agents' Your agents card with an engine a real agent host offers (./agents-host.ts): an agent in no list is
// edited, put in Reviewers and saved, made a repository's own reviewer in the Repository defaults card, and deleted
// through the dialog, both cards updating without a reload. The host's person isn't signed in, so + Add offers no
// models and the agent comes from the API.
let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'profiles');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

test('an agent is edited, saved into Reviewers, used by a repository and deleted', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  const created = await request.post(`${baseUrl()}/api/v1/user/agents/profiles`, {headers: apiUserHeaders(host!.username), data: {name: 'Security', engine: 'claude'}});
  expect(created.status()).toBe(201);
  await loginUser(page, host!.username);
  await page.goto('/user/settings/agents');
  const card = page.locator('#user-settings-agent-profiles');

  const chip = card.getByRole('group', {name: 'Agent details'}).getByRole('button', {name: /Security/});
  await expect(chip).toContainText('In no list');
  await chip.click();
  await expect(chip).toHaveAttribute('aria-pressed', 'true');
  await card.getByLabel('Name').fill('Security reviewer');
  await card.getByLabel('Instructions').fill('Review for security only.');
  await expect(card.getByText('25 / 8,000')).toBeVisible();
  await card.getByRole('button', {name: 'Add to Reviewers'}).click();
  await page.getByRole('menuitem', {name: /Security reviewer/}).click();
  await expect(card.getByRole('listitem').filter({hasText: 'Security reviewer'})).toBeVisible();
  await expect(chip).toContainText('Reviewer');
  await expect(card.getByText('In: Reviewers (1st)')).toBeVisible();
  await expect(card.getByText('1 agent changed, Reviewers changed')).toBeVisible();
  await card.getByRole('button', {name: 'Save'}).click();
  await expect(page.getByText('Your agents were saved.')).toBeVisible();

  const repos = page.locator('#user-settings-agent-repos');
  const repoName = `${host!.username}/${host!.repo}`;
  await repos.getByRole('button', {name: '+ Add repository'}).click();
  await repos.getByLabel('Find a repository').fill(host!.repo);
  await repos.getByRole('menuitem', {name: repoName}).click();
  await repos.getByRole('radio', {name: 'Only these here:'}).check();
  await expect(repos.getByRole('checkbox', {name: /Security reviewer/})).toBeChecked();
  await repos.getByRole('button', {name: 'Save'}).click();
  await expect(page.getByText('Your repository defaults were saved.')).toBeVisible();

  await page.reload();
  await expect(repos.getByRole('button', {name: new RegExp(repoName)})).toContainText('1 reviewer');
  await expect(chip).toContainText('Reviewer');
  await card.getByRole('listitem').filter({hasText: 'Security reviewer'}).getByRole('button', {name: /^Security reviewer/}).click();
  await expect(card.getByLabel('Instructions')).toHaveValue('Review for security only.');
  await card.getByRole('button', {name: 'Delete', exact: true}).click();
  const dialog = page.locator('.agent-profiles-delete');
  await expect(dialog).toContainText('Delete Security reviewer?');
  await expect(dialog).toContainText('Your Reviewers list (1st): the list is left empty, so new tasks get no reviewers');
  await expect(dialog).toContainText(`Reviewers for ${repoName}: the list is left empty, so tasks there use Your reviewers`);
  await dialog.getByRole('button', {name: 'Delete'}).click();
  await expect(card.getByText('Security reviewer')).toHaveCount(0);
  await expect(repos.getByRole('status')).toHaveText("You deleted Security reviewer, the last of this repository's reviewers, so tasks here use Your reviewers.");
  await expect(repos.getByRole('button', {name: new RegExp(repoName)})).toContainText('Your reviewers');
  await expect(card.getByText('Agent details', {exact: true})).toBeFocused(); // no agent left and nothing + Add offers
});
