import {test, expect} from '@playwright/test';
import {apiCreateFiles, apiUserHeaders, baseUrl, loginUser} from './utils.ts';
import {canRunAgentHost as canRun, requireAgentHost, startAgentHost, stopAgentHost, terminalShows, timeoutFactor, type AgentHost} from './agents-host.ts';

// A task from Home's box to the chat against a real agent host (./agents-host.ts), whose engine answers a planning
// turn with streamed text, a message and a plan, or only an answer to a question, and a Work turn with a command it
// asks to run, or, for a font size switch, that runs until it's stopped.
test.use({trace: 'off', video: 'off', screenshot: 'off'}); // the sign-in terminal stays out of reports

let host: AgentHost | undefined;

test.beforeAll(async ({request}) => {
  if (!requireAgentHost()) return;
  test.setTimeout(90000 * timeoutFactor);
  host = await startAgentHost(request, 'chat');
});

test.afterAll(async () => {
  test.setTimeout(60000 * timeoutFactor);
  await stopAgentHost(host);
});

test('a task started from Home\'s box plans, builds and takes replies, live', async ({page, request}) => {
  test.skip(!canRun, 'needs tmux and the agent host of tests/e2e/terminalhost, which `make test-e2e` builds on Linux'); // eslint-disable-line playwright/no-skipped-test -- conditional skip, the reason is in the message
  test.setTimeout(120000 * timeoutFactor);
  try {
    await loginUser(page, host!.username);
    await page.goto('/user/settings/agents');
    const claude = page.locator('.agent-engine[data-engine="claude"]');
    await claude.getByRole('button', {name: 'Connect Claude on e2e'}).click();
    await expect.poll(terminalShows(page.locator('.xterm-rows'), 'Paste code here'), {timeout: 30000 * timeoutFactor}).toBe(true);
    await page.getByLabel('Terminal input').focus();
    await page.keyboard.type('e2e-code\n');
    await expect(claude.getByText('Connected', {exact: true})).toBeVisible({timeout: 20000 * timeoutFactor});
    const commands = () => page.getByRole('group', {name: "Run commands and edit files in the task's copy"});
    await commands().getByText('Do it', {exact: true}).click();
    await page.locator('form', {has: commands()}).getByRole('button', {name: 'Save'}).click();
    await expect(commands().getByRole('radio', {name: 'Do it'})).toBeChecked(); // saved, after the page reloaded

    await page.goto(`/?repo=${host!.username}/${host!.repo}`); // Home's box, on the repo
    await expect(page.getByLabel('Agent', {exact: true}).locator('.text')).toContainText('Claude'); // the starter agent of the signed-in engine
    const modes = page.getByRole('group', {name: 'How the first turn runs'});
    await expect(modes.getByRole('button', {name: 'Work'})).toHaveAttribute('aria-pressed', 'true'); // new tasks start in Work
    await page.getByRole('button', {name: /^Ask How is .+ put together\?$/}).click(); // a suggestion fills the composer in, and doesn't send
    await expect(modes.getByRole('button', {name: 'Plan'})).toHaveAttribute('aria-pressed', 'true'); // it asks a question, so it plans
    await expect(page.getByLabel('What an agent should do')).toHaveValue(/^How is .+ put together\? /);
    await expect(page.getByRole('group', {name: 'Suggestions'})).toBeHidden();
    await page.getByLabel('What an agent should do').fill('Add dark mode\nAdd a dark mode toggle and remember the choice.'); // named after its first line
    await page.getByRole('button', {name: 'Start task'}).click();
    await page.waitForURL(/\/agents\/\d+$/);
    const chat = page.locator('.agent-chat');
    await expect(chat.getByText('Add a dark mode toggle and remember the choice.')).toBeVisible();
    await expect(page.getByRole('button', {name: 'Agent for the next turns Claude'})).toBeVisible(); // the task runs as the form's agent
    await expect(chat.getByText(/settings allow every tool in this task; planning never uses the file-editing tools/)).toBeVisible(); // the setting, recorded with the task
    // the host runs the turn and the page follows without a reload: the agent's markdown rendered, then the plan
    await expect(chat.locator('.markup strong', {hasText: 'plan'})).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(chat.locator('.agent-plan')).toContainText('Remember the choice');
    const head = page.locator('.agent-task-head');
    await expect(head.getByText('Plan ready')).toBeVisible();
    const taskUrl = page.url(); // a conversation search hit opens its task with a find bar for its words
    await page.goto(`${taskUrl}?find=${encodeURIComponent('remember the choice')}`);
    const find = page.getByRole('search', {name: 'Find in this task'});
    await expect(find).toContainText(/match 1 of [1-9]/);
    await expect(chat.locator('.agent-found')).toBeVisible();
    await find.getByRole('button', {name: 'Next match'}).press('Escape');
    await expect(find).toBeHidden();
    await expect(page).toHaveURL(taskUrl);
    await expect(page.locator('.repo-header')).toHaveCount(0); // the task fills the page under the top bar
    await expect(head.locator('.agent-where')).toHaveText(`${host!.username}/${host!.repo}`); // the repo, linking to its Code
    const sidebar = page.locator('#agent-sidebar'); // the sidebar moved the task from Running to Needs you without a reload
    const waiting = sidebar.locator('.agent-sidebar-group', {hasText: 'Needs you'}).locator('.agent-sidebar-task.active');
    await expect(waiting).toContainText('Add dark mode');
    await expect(waiting).toHaveAttribute('data-tooltip-content', 'plan'); // what it waits for
    const side = page.locator('.agent-git'); // the task's git, beside the chat
    await expect(side.locator('.agent-git-card').first()).toContainText('No branch yet');
    const used = page.locator('.agent-ctx'); // what the turn's engine had, the account's own named to its driver, folded
    const github = used.locator('.agent-ctx-row', {hasText: 'github'});
    await expect(used.locator('summary').first()).toContainText('Turn 1 · 3 loaded');
    await expect(github).toBeHidden();
    await used.locator('summary').first().press('Enter');
    await expect(used.locator('.agent-ctx-row', {hasText: 'AGENTS.md'})).toBeVisible();
    await expect(github).toContainText('loaded');
    const atHand = used.locator('.agent-ctx-row', {hasText: 'release-notes'}); // only at hand: folded again
    await expect(atHand).toBeHidden();
    await used.getByText('1 more available').click();
    await expect(atHand).toBeVisible();
    await page.getByRole('button', {name: 'Agent for the next turns Claude'}).click(); // the driver picks the next turns' model from the list, found by typing
    await page.getByLabel('Filter agents and models').fill('son');
    await page.getByRole('option', {name: 'sonnet', exact: true}).click();
    await expect(chat.getByText(/set the next turns to Claude · sonnet · default effort/)).toBeVisible(); // a one-off pick runs at the engine's effort

    // Home's task list follows the task without a reload, its hover text saying what it waits for
    const home = await page.context().newPage();
    await home.goto('/');
    const homeRow = home.locator('#agent-sidebar .agent-sidebar-task', {hasText: 'Add dark mode'}).first();
    await expect(homeRow).toHaveAttribute('data-tooltip-content', /^plan/);
    await expect(home.locator('html')).toHaveAttribute('data-user-events-connected', 'true'); // so only the event refreshes it in time

    // a question while planning gets an answer, not a plan, and the plan stays to work on
    const composer = page.getByLabel('Reply to Anorak');
    await composer.fill('Where is the choice kept?');
    await composer.press('Enter');
    await expect(chat.getByText('In local storage, under the theme key.')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(head.getByText('Your turn')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(chat.locator('.agent-plan')).toHaveCount(1);
    await expect(side).toContainText('No task branch yet. These are the files on'); // Files, before the first Work turn

    // working on the plan starts a Work turn, whose command waits on the driver's answer
    await chat.locator('.agent-plan').getByRole('button', {name: 'Work on this plan'}).click();
    await expect(side).toContainText(/task\/\d+-add-dark-mode ← /, {timeout: 30000 * timeoutFactor}); // without a reload
    await expect(side).toContainText('No commits yet');
    const approval = chat.locator('.agent-approval').last();
    await expect(approval).toContainText('pnpm test', {timeout: 30000 * timeoutFactor});
    await expect(head.getByText('Needs you')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(homeRow).toHaveAttribute('data-tooltip-content', /^approval/, {timeout: 30000 * timeoutFactor});
    await home.close();
    await expect(approval.getByRole('button', {name: 'Allow once'})).toBeVisible(); // this test host's engine asks whatever the grants
    // the agent pushes to its branch while the turn runs, here through the API, which the host records as a checkpoint
    const headers = apiUserHeaders(host!.username);
    const branch = /task\/\d+-add-dark-mode/.exec(await side.textContent() ?? '')?.[0];
    expect(branch, 'the side column names the task branch').toBeTruthy();
    await apiCreateFiles(request, host!.username, host!.repo, [{path: 'dark-mode.txt', content: 'dark'}], {branch: branch!, headers});
    const pushed = (await (await request.get(`${baseUrl()}/api/v1/repos/${host!.username}/${host!.repo}/branches/${branch}`, {headers})).json()).commit.id;
    await approval.getByRole('button', {name: 'Allow all tools'}).click();
    await expect(chat.locator('.agent-approval')).toHaveCount(0, {timeout: 30000 * timeoutFactor}); // answered, it folds into the agent's work, on its call
    const ran = chat.locator('.agent-step', {hasText: 'Ran pnpm test'}).first();
    await expect(ran).toContainText('all tools allowed');
    await expect(ran).toContainText('done', {timeout: 30000 * timeoutFactor});
    await expect(chat.getByText('The toggle is in, and the tests pass.')).toBeVisible({timeout: 30000 * timeoutFactor});
    const checkpointLine = page.locator('.agent-step-line', {hasText: `checkpoint ${pushed.slice(0, 10)} pushed`});
    const checkpoint = chat.locator(checkpointLine);
    await expect(checkpoint).toBeAttached({timeout: 30000 * timeoutFactor});
    await chat.locator('.agent-work', {has: checkpointLine}).locator('summary').first().click(); // the agent's work is folded
    await expect(checkpoint).toBeVisible();
    await expect(side).toContainText(/1 ahead, 0 behind/, {timeout: 30000 * timeoutFactor});
    await expect(side.getByText('A pull request waits for the first checkpoint.')).toBeHidden();
    const status = await request.post(`${baseUrl()}/api/v1/repos/${host!.username}/${host!.repo}/statuses/${pushed}`, {headers, data: {state: 'success', context: 'anorak/build'}});
    expect(status.ok()).toBe(true);
    await expect(checkpoint).toContainText('anorak/build', {timeout: 45000 * timeoutFactor}); // its checks follow without a reload, at the 15 s poll of a fresh head
    await expect(head.getByText('Your turn')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(head.getByText('Claude · claude-sonnet-5-5 · subscription')).toBeVisible(); // what the turn ran on
    await expect(page.locator('.agent-meter')).toHaveText('61% · 122k / 200k'); // and how full its context got

    // the side panel widens by its handle, with the mouse or the keys, keeps its width, and Expand widens it at once
    const changes = side.locator('.agent-git-card', {has: page.getByRole('tablist', {name: 'Changes and files'})});
    await expect(changes).toContainText('dark-mode.txt', {timeout: 30000 * timeoutFactor});
    const resize = page.getByRole('separator', {name: 'Resize the side panel'});
    const panel = page.locator('#agent-task-side');
    const main = page.locator('.agent-task-main');
    const width = async (el: typeof panel) => (await el.boundingBox())!.width;
    await expect(resize).toHaveAttribute('aria-valuenow', '300');
    await resize.hover({position: {x: 8, y: 40}});
    const grip = (await resize.boundingBox())!;
    await page.mouse.down();
    await page.mouse.move(grip.x + 8 - 100, grip.y + 40, {steps: 5});
    await page.mouse.up();
    await expect(resize).toHaveAttribute('aria-valuenow', '400'); // from where it was grabbed, without a jump
    await resize.press('ArrowLeft');
    await expect(resize).toHaveAttribute('aria-valuenow', '416');
    await resize.press('Shift+ArrowRight');
    await expect(resize).toHaveAttribute('aria-valuenow', '352');
    await changes.getByRole('button', {name: 'Widen the panel'}).click();
    await expect.poll(async () => await width(panel) - await width(main)).toBeGreaterThan(0);
    const file = changes.locator('.agent-changes-files').getByRole('button', {name: /dark-mode\.txt/});
    await expect(file).toHaveAttribute('aria-expanded', 'true'); // the only changed file opens by itself
    const added = changes.locator('.agent-patch-code.agent-patch-add').first();
    await expect(changes.locator('.agent-patch-num.agent-patch-add').nth(1)).toHaveText('1'); // the new file's line number
    await expect(changes.getByRole('link', {name: 'Open full diff'})).toHaveAttribute('href', /\/compare\/[\da-f]+\.\.\.[\da-f]+$/);
    const wrapLines = changes.getByRole('button', {name: 'Wrap lines', exact: true});
    await wrapLines.click();
    await expect(wrapLines).toHaveAttribute('aria-pressed', 'true');
    await expect(added).toHaveCSS('white-space', 'pre-wrap');
    await wrapLines.click();
    await expect(added).toHaveCSS('white-space', 'pre');
    await file.click(); // folds, and opens again
    await expect(added).toBeHidden();
    await file.click();
    await expect(added).toBeVisible();
    await changes.getByRole('button', {name: "Restore the panel's width"}).click();
    await expect(resize).toHaveAttribute('aria-valuenow', '352');
    const fullScreenWide = changes.getByRole('button', {name: 'Show full screen'}); // room for side by side
    await fullScreenWide.click();
    const wideDialog = page.getByRole('dialog', {name: 'Changes'});
    await wideDialog.getByRole('button', {name: 'Side by side'}).click();
    await expect(wideDialog.locator('.agent-patch.split')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(fullScreenWide).toBeFocused();
    await page.reload();
    await expect(resize).toHaveAttribute('aria-valuenow', '352');
    await expect(changes).toContainText('dark-mode.txt', {timeout: 30000 * timeoutFactor});

    // Files: the whole branch with the task's file marked, the filter finds a file, and the tab is kept
    await changes.getByRole('tab', {name: 'Files'}).click();
    const tree = changes.getByRole('tree');
    await expect(tree.getByRole('treeitem', {name: /README\.md/})).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(tree.getByRole('treeitem', {name: /dark-mode\.txt/})).toContainText('Added');
    await changes.getByRole('searchbox', {name: 'Filter files'}).fill('dark');
    await expect(tree.getByRole('treeitem')).toHaveCount(1);
    await expect(tree.getByRole('treeitem')).toHaveAttribute('href', /\/src\/commit\/[\da-f]{40}\/dark-mode\.txt$/);
    await page.reload();
    await expect(changes.getByRole('tab', {name: 'Files'})).toHaveAttribute('aria-selected', 'true');

    // a file opens next to the chat in the widened panel, stays open over a reload, and Escape goes back to its row
    const readme = tree.getByRole('treeitem', {name: /README\.md/});
    await readme.click();
    const opened = changes.getByRole('region', {name: 'README.md', exact: true});
    await expect(opened).toContainText('Not changed in this task');
    await expect(opened.locator('.agent-file-line').first()).toBeVisible();
    await expect(page).toHaveURL(/[?&]file=README\.md/);
    await expect.poll(async () => await width(panel)).toBeGreaterThan(352);
    await page.reload();
    await expect(opened.locator('.agent-file-line').first()).toBeVisible();
    await expect(opened.getByRole('link', {name: 'Edit', exact: true})).toHaveAttribute('href', new RegExp(`/_edit/${branch}/README\\.md$`));
    // Ask about this file: its path under what was typed, the cursor after it, nothing sent, the file still open
    await composer.fill('Look at the intro.');
    await opened.getByRole('button', {name: 'Ask about this file'}).click();
    await expect(composer).toHaveValue('Look at the intro.\nAbout `README.md`: ');
    await expect(composer).toBeFocused();
    expect(await composer.evaluate((el: HTMLTextAreaElement) => el.selectionStart === el.value.length)).toBe(true);
    await expect(opened).toBeVisible();
    await composer.fill('');
    await opened.getByRole('region', {name: 'Lines of README.md'}).press('Escape');
    await expect(readme).toBeFocused();
    await expect(resize).toHaveAttribute('aria-valuenow', '352');
    await expect(page).not.toHaveURL(/[?&]file=/);
    await changes.getByRole('tab', {name: 'Changes'}).click();
    // Open file on a row of Changes opens it in Files
    await changes.locator('.agent-changes-files .agent-changes-head').first().hover();
    await changes.getByRole('button', {name: 'Open file'}).click();
    await expect(changes.getByRole('tab', {name: 'Files'})).toHaveAttribute('aria-selected', 'true');
    const darkMode = changes.getByRole('region', {name: 'dark-mode.txt', exact: true});
    await expect(darkMode).toContainText('Added');
    await darkMode.getByRole('button', {name: 'See changes'}).click(); // and back to it in Changes, unfolded
    await expect(changes.getByRole('tab', {name: 'Changes'})).toHaveAttribute('aria-selected', 'true');
    await expect(file).toHaveAttribute('aria-expanded', 'true');
    await changes.getByRole('tab', {name: 'Files'}).click();
    await darkMode.getByRole('region', {name: 'Lines of dark-mode.txt'}).press('Escape');
    await changes.getByRole('tab', {name: 'Changes'}).click();

    // stacked, the changes open full screen and close with Escape or when the page widens, focus back on the button
    const viewport = page.viewportSize()!;
    await page.setViewportSize({width: 400, height: viewport.height});
    await side.locator('.agent-side-fold-line').click(); // the panel folds into one line
    const fullScreen = changes.getByRole('button', {name: 'Show full screen'});
    const dialog = page.getByRole('dialog', {name: 'Changes'});
    await fullScreen.click();
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText('dark-mode.txt');
    await expect(dialog.getByRole('link', {name: 'Open full diff'})).toBeVisible();
    await expect(dialog.getByRole('button', {name: 'Wrap lines', exact: true})).toBeVisible();
    await expect(dialog.getByRole('button', {name: 'Side by side'})).toHaveAttribute('aria-disabled', 'true'); // too narrow for two columns
    await expect(dialog.getByRole('button', {name: 'Close full screen'})).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await expect(fullScreen).toBeFocused();
    await expect(changes).toContainText('dark-mode.txt');
    // a phone's file opens full screen; See changes in the line under its path goes to Changes in the same dialog, the
    // file unfolded, and closing it stays on Changes
    const fullCard = page.locator('dialog.agent-git-changes-dialog');
    await changes.getByRole('tab', {name: 'Files'}).click();
    await changes.getByRole('treeitem', {name: /dark-mode\.txt/}).click();
    const phoneFile = fullCard.getByRole('region', {name: 'dark-mode.txt', exact: true});
    await expect(phoneFile).toContainText('Added');
    await phoneFile.getByRole('button', {name: 'See changes'}).click();
    await expect(fullCard.getByRole('tab', {name: 'Changes'})).toHaveAttribute('aria-selected', 'true');
    const fullRow = fullCard.locator('.agent-changes-files').getByRole('button', {name: /dark-mode\.txt/});
    await expect(fullRow).toHaveAttribute('aria-expanded', 'true');
    await expect(fullRow).toBeFocused();
    await fullCard.getByRole('button', {name: 'Close full screen'}).click();
    await expect(fullCard).toBeHidden();
    await expect(fullScreen).toBeFocused();
    await expect(changes.getByRole('tab', {name: 'Changes'})).toHaveAttribute('aria-selected', 'true');
    await fullScreen.click();
    await expect(dialog).toContainText('dark-mode.txt');
    await page.setViewportSize(viewport);
    await expect(dialog).toBeHidden();
    await expect(changes.getByRole('button', {name: 'Widen the panel'})).toBeFocused();

    // the page never scrolls beside the task list: the chat scrolls by itself, and the composer under it stays put,
    // also when the side panel stacks under the chat and scrolls with it
    const reply = page.getByLabel('Reply to Anorak');
    const replyAt = await reply.boundingBox();
    await page.locator('.agent-task-main').evaluate((el) => el.scrollTo(0, 0));
    await page.evaluate(() => window.scrollTo(0, 9999));
    expect(await page.evaluate(() => window.scrollY)).toBe(0);
    expect(await reply.boundingBox()).toEqual(replyAt);
    await expect(reply).toBeInViewport();
    await page.setViewportSize({width: 900, height: viewport.height});
    const stackedAt = await reply.boundingBox();
    await page.locator('.agent-task-pane').evaluate((el) => el.scrollTo(0, el.scrollHeight));
    expect(await reply.boundingBox()).toEqual(stackedAt);
    await expect(reply).toBeInViewport();
    await page.setViewportSize(viewport);

    // a reply, sent with Enter after a new line with Shift+Enter, starts the next Work turn; denying its command leaves it unrun
    await page.locator('.agent-composer input[type=file]').setInputFiles({name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('use pnpm')});
    await expect(page.locator('.agent-upload', {hasText: 'notes.txt'})).toBeVisible();
    await reply.fill('Run the tests');
    await reply.press('Shift+Enter');
    await reply.pressSequentially('once more.');
    await reply.press('Enter');
    await expect(reply).toHaveValue('');
    const sent = chat.locator('.agent-bubble', {hasText: 'once more.'});
    await expect(sent).toBeVisible();
    await expect(sent).toHaveJSProperty('textContent', 'Run the tests\nonce more.'); // Shift+Enter made a new line
    await expect(chat.locator('.agent-attachment', {hasText: 'notes.txt'})).toBeVisible(); // sent with it
    await expect(page.locator('.agent-upload')).toHaveCount(0);
    await expect(chat.locator('.agent-approval')).toHaveCount(1, {timeout: 30000 * timeoutFactor});
    await chat.locator('.agent-approval').getByRole('button', {name: 'Deny'}).click();
    await expect(chat.locator('.agent-step', {hasText: 'Ran pnpm test'}).last()).toContainText('denied', {timeout: 30000 * timeoutFactor});
    await expect(chat.getByText('Left the tests alone, as asked.')).toBeVisible({timeout: 30000 * timeoutFactor});
    await expect(head.getByText('Your turn')).toBeVisible({timeout: 30000 * timeoutFactor});

    // a task starts working right away, on a branch of its own, without a plan
    await page.keyboard.press('Control+k');
    await expect(page.getByRole('dialog', {name: 'Jump box'}).getByRole('option', {name: 'New task'})).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/\?repo=[^&]+$/); // Home's box, on the task's repo
    await page.getByLabel('What an agent should do').fill('Add a font switch\nAdd a font size switch.');
    await expect(page.getByRole('group', {name: 'How the first turn runs'}).getByRole('button', {name: 'Work'})).toHaveAttribute('aria-pressed', 'true');
    await page.getByRole('button', {name: 'Start task'}).click();
    await page.waitForURL(/\/agents\/\d+$/);
    await expect(page.locator('.agent-git')).toContainText(/task\/\d+-add-a-font-switch ← /, {timeout: 30000 * timeoutFactor});
    const taskStatus = head.locator('.agent-task-status');
    await expect(page.locator('.agent-chat').getByText('Switching the font sizes')).toBeVisible({timeout: 30000 * timeoutFactor}); // its turn runs until it's stopped
    await expect(taskStatus).toHaveText('Running');

    // a message sent while the turn runs waits for it, until its driver stops the turn for it; with the box empty, the
    // send button is Stop
    const box = page.locator('.agent-composer');
    const stopSend = box.getByRole('button', {name: 'Stop', exact: true});
    const stoppedLines = page.locator('.agent-chat').getByText('Stopped (by its driver)');
    await expect(stopSend).toBeVisible();
    await reply.fill('Use rem units');
    await expect(box).toContainText('Enter queues it');
    await expect(stopSend).toBeHidden();
    await reply.press('Enter');
    const queuedCard = box.getByRole('group', {name: 'Queued'});
    await expect(queuedCard).toContainText('Use rem units');
    await expect(taskStatus).toHaveText('Running');
    await queuedCard.getByRole('button', {name: 'Edit'}).click(); // back in the box
    await expect(queuedCard).toBeHidden();
    await expect(reply).toHaveValue('Use rem units');
    await reply.press('Enter');
    await expect(queuedCard).toContainText('Use rem units');
    const more = page.getByRole('textbox', {name: 'Add to your queued message'});
    await more.fill('instead.');
    await more.press('Control+Enter'); // on a Mac too
    await expect(page.locator('.agent-chat .agent-bubble', {hasText: 'Use rem units'})).toContainText('instead.');
    await expect(queuedCard).toBeHidden();
    await expect(stoppedLines).toHaveCount(1);
    await expect(page.locator('.agent-chat').getByText('Switching to rem units')).toBeVisible({timeout: 30000 * timeoutFactor}); // the message's turn runs
    await expect(taskStatus).toHaveText('Running');
    await stopSend.click();
    await expect(taskStatus).toHaveText('Stopped', {timeout: 30000 * timeoutFactor});
    await expect(stoppedLines).toHaveCount(2);
    await expect(stopSend).toBeHidden();

    // the repo opens on Code; the top bar's AI button opens Home's box on it, which starts a task in Work with Enter,
    // named after its instruction
    await page.goto(`/${host!.username}/${host!.repo}`);
    await expect(page.locator('#repo-files-table')).toBeVisible();
    await page.locator('.navbar-ai.not-mobile').click();
    await page.waitForURL(/\/\?repo=[^&]+$/);
    const ask = page.getByLabel('What an agent should do');
    await ask.fill('Add a dark mode toggle.\nKeep the default.');
    await ask.press('Enter');
    await page.waitForURL(/\/agents\/\d+$/);
    await expect(head).toContainText('Add a dark mode toggle.');
    const row = page.locator('#agent-sidebar [aria-current="page"]').first(); // its group's row, above its repository's
    await expect(row).toHaveAttribute('data-title', 'Add a dark mode toggle.');

    // the sidebar renames the task from its menu, and the task's header follows without a reload
    await row.click({button: 'right'});
    await page.getByRole('menuitem', {name: 'Rename'}).click();
    const field = page.getByRole('textbox', {name: 'Task title'});
    await field.fill('Dark mode toggle');
    await field.press('Enter');
    await expect(head.locator('h2')).toHaveText('Dark mode toggle');
    await expect(row).toHaveAttribute('data-title', 'Dark mode toggle');
  } finally {
    await page.close();
  }
});
