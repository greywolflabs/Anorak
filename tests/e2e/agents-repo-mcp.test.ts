import {test, expect} from '@playwright/test';
import {apiCreateFiles, apiUserHeaders, loginUser} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// A repo's own MCP servers stay off in a Claude Code task until its driver allows them, as they stand, on the task page.
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'mcp');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

test('the driver allows the repo MCP servers for a task, and turns them off', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(120000 * timeoutFactor);
  await apiCreateFiles(request, host!.username, host!.repo, [
    {path: '.mcp.json', content: '{"mcpServers":{"github":{"command":"gh-mcp"},"docs":{"url":"https://docs.example.com"}}}'},
  ], {headers: apiUserHeaders(host!.username)});
  await loginUser(page, host!.username);
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});

  await page.goto(`/${host!.username}/${host!.repo}/agents`);
  await page.getByLabel('Describe a task or ask a question').fill('Use the docs\nLook something up in the docs.');
  await page.getByRole('group', {name: 'How the first turn runs'}).getByRole('button', {name: 'Plan'}).click();
  await page.getByRole('button', {name: 'Start task'}).click();
  await page.waitForURL(/\/agents\/\d+$/);
  const card = page.locator('.agent-mcp');
  await expect(card).toContainText('docs, github');
  await expect(card).toContainText('Off in this task');
  await card.getByRole('button', {name: 'Allow for this task'}).click();
  await expect(card).toContainText('Allowed for this task');
  const chat = page.locator('.agent-chat');
  await expect(chat.getByText(/allowed the repo's MCP servers for this task/)).toBeVisible({timeout: 30000 * timeoutFactor});
  await card.getByRole('button', {name: 'Turn off'}).click();
  await expect(card).toContainText('Off in this task');
  await expect(chat.getByText(/turned the repo's MCP servers off for this task/)).toBeVisible({timeout: 30000 * timeoutFactor});
});
