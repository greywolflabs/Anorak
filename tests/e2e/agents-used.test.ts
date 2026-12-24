import {test, expect, type Page} from '@playwright/test';
import {apiUserHeaders, baseUrl, loginUser, randomString} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// The task page's Agents card against a real agent host (./agents-host.ts), whose engine plays a Claude Code turn with
// a sub-agent that starts one of its own, whose command waits on the driver's answer.
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

test.describe.configure({mode: 'default'}); // in turn, on one host

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'used');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

async function signInClaude(page: Page) {
  await page.goto('/user/settings/agents');
  const claude = page.locator('.agent-engine[data-engine="claude"]');
  const connect = claude.getByRole('button', {name: 'Connect Claude on e2e', exact: true});
  const disconnect = claude.getByRole('button', {name: 'Disconnect Claude on e2e', exact: true});
  await expect(connect.or(disconnect)).toBeVisible();
  if (await disconnect.isVisible()) return; // an earlier test signed in
  await connect.click();
  await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
  await page.getByLabel('Terminal input').focus();
  await page.keyboard.type('e2e-code\n');
  await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
}

test('the Agents card follows a turn\'s sub-agents live, and one opens beside the chat', async ({page}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(90000 * timeoutFactor);
  await loginUser(page, host!.username);
  await signInClaude(page);

  await page.goto(`/?repo=${host!.username}/${host!.repo}`);
  await page.getByLabel('What an agent should do').fill('Map the code\nMap the code with a sub-agent.');
  await page.getByRole('button', {name: 'Start task'}).click();
  await page.waitForURL(/\/agents\/\d+$/);

  const card = page.getByRole('complementary', {name: 'Agents'});
  await expect(card.locator('summary')).toContainText('2 working', {timeout: 30000 * timeoutFactor}); // both run while the command waits
  await card.locator('summary').click();
  const mapRow = card.getByRole('button', {name: /^Map the code/});
  await expect(mapRow).toContainText('Sub-agent · Explore');
  const innerRow = card.getByRole('button', {name: /^Check the tests/});
  await expect(innerRow).toContainText('Sub-agent · general-purpose · 1 step');
  expect(await innerRow.evaluate((el) => el.style.getPropertyValue('--depth'))).toBe('1'); // a step in under the one that started it
  await expect(card).toContainText("This task's agents");

  // a row opens its sub-agent beside the chat, the one that started it a click away, and Esc gives the column back
  const mapView = page.getByRole('region', {name: 'Map the code', exact: true}), innerView = page.getByRole('region', {name: 'Check the tests', exact: true});
  const side = page.locator('#agent-task-side'), handle = page.getByRole('separator', {name: 'Resize the side panel'});
  const width = await handle.getAttribute('aria-valuenow');
  await innerRow.click();
  await expect(innerView.getByRole('heading', {name: 'Check the tests'})).toBeFocused();
  await expect(page).toHaveURL(/\?sub=\d+$/);
  await expect(innerView.getByText('Still working.')).toBeVisible();
  await expect(card).toBeHidden();
  expect(Number(await handle.getAttribute('aria-valuenow'))).toBeGreaterThan(Number(width));
  await innerView.getByRole('button', {name: 'Started by sub-agent Map the code'}).click();
  await expect(mapView.locator('.agent-step', {hasText: 'README.md'})).toHaveCount(5); // all of them, none folded
  await mapView.getByRole('button', {name: /^Check the tests/}).click();
  await expect(innerView.getByRole('heading', {name: 'Check the tests'})).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(innerView).toBeHidden();
  await expect(innerRow).toBeFocused();
  await expect(handle).toHaveAttribute('aria-valuenow', width!);
  expect(new URL(page.url()).search).toBe('');

  // the card names the sub-agent that asks, and the lists count the running ones, live: this page's, Home and All tasks
  const ask = page.locator('.agent-approval');
  await expect(ask).toContainText('Asked by sub-agent Check the tests');
  await ask.getByRole('button', {name: 'Check the tests'}).click();
  await expect(innerView.getByRole('heading', {name: 'Check the tests'})).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(innerView).toBeHidden();
  const pill = page.locator('.agent-sidebar-task[aria-current="page"] .agent-sub-pill').first();
  await expect(pill).toHaveText('2 sub-agents');
  const home = await page.context().newPage(), all = await page.context().newPage();
  await home.goto('/');
  await all.goto(`/${host!.username}/${host!.repo}/agents/all`);
  const homePill = home.locator('#agent-sidebar .agent-sidebar-task .agent-sub-pill').first(), allPill = all.locator('#repo-agent-tasks-wrap .agent-sub-pill');
  await expect(homePill).toHaveText('2 sub-agents');
  await expect(allPill).toHaveText('2 sub-agents');

  // in the chat each is one folded row, the inner one inside the one that started it
  const chat = page.locator('.agent-chat');
  await expect(chat.locator('.agent-working')).toHaveCount(0); // the task waits for the answer
  const run = chat.locator('.agent-work').first();
  await expect(run.locator('> summary')).toContainText('2 sub-agents');
  await run.locator('> summary').click();
  const mapped = chat.locator('.agent-sub').first(), tested = mapped.locator('.agent-sub');
  await expect(mapped.locator('> summary')).toContainText(/Map the code.*Sub-agent · Explore · \d+s · 7 steps · /);
  await expect(tested).toBeHidden();
  await mapped.locator('> summary').press('Enter');
  await expect(mapped.getByText('Asked', {exact: true}).first()).toBeVisible();
  await expect(mapped.locator('.agent-step', {hasText: 'README.md'}).first()).toBeVisible();
  await expect(tested).toBeHidden();
  await mapped.getByText('… 1 more step', {exact: true}).press('Enter');
  await tested.locator('> summary').press('Enter');

  // opened from the chat, it gets its answer while it is open
  const openMapped = mapped.getByRole('button', {name: 'Open: Map the code'});
  await openMapped.click();
  await expect(mapView.getByText('Still working.')).toBeVisible();
  await page.locator('.agent-approval').getByRole('button', {name: 'Allow once'}).click();
  await expect(mapView.getByText('It is a small repo.')).toBeVisible({timeout: 30000 * timeoutFactor});
  await expect(mapView.getByText('1k tokens')).toBeVisible();
  for (const ended of [pill, homePill, allPill]) await expect(ended).toBeHidden(); // gone with them, without a reload
  await home.close();
  await all.close();
  await expect(mapView.getByText(/^Started by .* in turn 1$/)).toBeVisible();

  // a reload, Back and Forward show what the address names
  await page.reload();
  await expect(mapView.getByText('It is a small repo.')).toBeVisible();
  await expect(mapView.locator('.agent-step', {hasText: 'README.md'})).toHaveCount(5);
  await page.goBack();
  await expect(mapView).toBeHidden();
  await page.goForward();
  await expect(mapView).toBeVisible();

  // Show in chat finds its row with the turn's work folded, and the view stays beside it
  await mapView.getByRole('button', {name: /^Check the tests/}).click();
  await expect(tested).toBeHidden();
  await innerView.getByRole('button', {name: 'Show in chat'}).click();
  await expect(tested.locator('> summary')).toBeInViewport();
  await expect(tested.locator('> summary')).toBeFocused();
  await expect(innerView).toBeVisible();
  await innerView.getByRole('button', {name: 'Close sub-agent'}).click();
  await expect(innerView).toBeHidden();

  // both ended: they moved to Previous
  await expect(card.locator('summary')).toContainText('3 used', {timeout: 30000 * timeoutFactor}); // the task's agent and its two sub-agents
  await expect(card.getByText('Working now')).toBeHidden();
  await card.getByRole('button', {name: /Previous sub-agents · 1/}).click();
  await expect(card.getByText(/^Turn 1 · /)).toBeVisible();
  await expect(mapRow).toContainText('Explore · 7 steps');
  await expect(innerRow).toContainText('general-purpose · 1 step');

  // the chat's rows have the answers and the step that asked
  const asked = tested.locator('.agent-step', {hasText: 'pnpm test'});
  await expect(asked).toContainText('allowed once');
  await expect(asked.locator('.agent-step-tag')).toHaveAttribute('title', 'Asked by sub-agent Check the tests');
  await asked.locator('summary').click();
  await expect(asked).toContainText('pnpm test · Allowed once. · Asked by sub-agent Check the tests');
  await expect(tested.getByText('The tests pass.')).toBeVisible();
  await expect(mapped.getByText('It is a small repo.')).toBeVisible();

  // a file and a sub-agent take each other's place, and Back undoes the last one opened
  await page.getByRole('tab', {name: 'Files'}).click();
  await side.getByRole('treeitem', {name: /README\.md/}).click();
  await expect(page).toHaveURL(/\?file=README\.md$/);
  await openMapped.click();
  await expect(mapView).toBeVisible();
  await expect(page).toHaveURL(/\?sub=\d+$/);
  await page.goBack();
  await expect(mapView).toBeHidden();
  await expect(side.locator('.agent-file-code')).toBeVisible();
  await expect(page).toHaveURL(/\?file=README\.md$/);

  // on a phone it is the whole screen
  await page.setViewportSize({width: 390, height: 844});
  await page.goto(new URL(page.url()).pathname);
  await expect(innerRow).toBeHidden();
  await card.getByRole('button', {name: /Previous sub-agents · 1/}).click();
  await innerRow.click();
  await expect(page.getByRole('dialog').getByRole('region', {name: 'Check the tests'})).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('dialog')).toBeHidden();
  await expect(innerRow).toBeFocused();
  await innerRow.click();
  await page.getByRole('dialog').getByRole('button', {name: 'Show in chat'}).click();
  await expect(page.getByRole('dialog')).toBeHidden();
  await expect(tested.locator('> summary')).toBeInViewport();

  // also with the Preview tab kept from a wider window, which a phone shows as a line, and so does a file its address names
  await page.setViewportSize({width: 1280, height: 720});
  await page.getByRole('tab', {name: 'Preview'}).click();
  await page.setViewportSize({width: 390, height: 844});
  await openMapped.click();
  await expect(page.getByRole('dialog').getByText('It is a small repo.')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('dialog')).toBeHidden();
  await expect(page.getByRole('button', {name: 'Preview · no app running'})).toBeVisible();
  await page.goto(`${new URL(page.url()).pathname}?file=README.md`);
  await expect(page.getByRole('dialog').locator('.agent-file-code')).toBeVisible();

  // an address naming one the task doesn't have says so, over the card
  await page.setViewportSize({width: 1280, height: 720});
  await page.goto(`${new URL(page.url()).pathname}?sub=999999`);
  await expect(page.getByText("That sub-agent isn't in this task, so here are its agents.")).toBeVisible();
  await expect(card.getByText("This task's agents")).toBeVisible();
  expect(new URL(page.url()).search).toBe('');
});

test('a sub-agent in the background that the engine can\'t follow is grey and says so, with no time', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(60000 * timeoutFactor);
  const {username, repo} = host!;
  await loginUser(page, username);
  await signInClaude(page);
  const created = await request.post(`${baseUrl()}/api/v1/repos/${username}/${repo}/agents/tasks`, {
    headers: {...apiUserHeaders(username), 'Idempotency-Key': randomString(10)},
    data: {title: 'Watch the build', base_branch: 'main', engine: 'claude', text: 'Watch the build with a sub-agent in the background.', mode: 'build'},
  });
  expect(created.status()).toBe(201);
  await page.goto(`/${username}/${repo}/agents/${(await created.json()).index}`);

  const card = page.getByRole('complementary', {name: 'Agents'});
  await expect(card.locator('summary')).toContainText('2 used', {timeout: 30000 * timeoutFactor}); // never working: its launch was all the host saw
  await card.locator('summary').click();
  await card.getByRole('button', {name: /Previous sub-agents · 1/}).click();
  const row = card.getByRole('button', {name: /^Watch the build/});
  await expect(row).toContainText('general-purpose · in the background');
  await expect(row.locator('.agent-used-time')).toHaveCount(0);
  await expect(row.locator('i.none')).toHaveCount(1); // grey

  const chat = page.locator('.agent-chat'), run = chat.locator('.agent-work').first();
  await run.locator('> summary').click(); // folded to start
  const sub = chat.locator('.agent-sub').first();
  await expect(sub.locator('> summary')).toContainText('Sub-agent · general-purpose · in the background');
  await sub.locator('> summary').click();
  await expect(sub).not.toContainText('Async agent launched'); // its launch is no answer
  await sub.getByRole('button', {name: 'Open: Watch the build'}).click();
  const view = page.getByRole('region', {name: 'Watch the build', exact: true});
  await expect(view.getByText("Runs in the background; this engine doesn't say when it finishes.")).toBeVisible();
  await expect(view.getByText('in the background', {exact: true})).toBeVisible();
  await expect(view).not.toContainText('Async agent launched');
});
