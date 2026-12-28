import {test, expect, type Page} from '@playwright/test';
import {apiCreateRepo, apiCreateUser, apiUserHeaders, loginUser, randomString} from './utils.ts';

// The usage button in the task list's footer, its Limits and Tokens popup, the All usage page and the line under the
// prompt box (issue 1687, issue 1688,
// issue 1689).
// The limits and tokens answers are faked here as an agent host's reports would make them; the server side has its
// own tests.
const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString();

function win(o: Record<string, unknown>) {
  return {name: 'seven_day', label: '', minutes: 10080, resets_at: at(43 * 60 + 30), checked: at(-2), reset_since_check: false, limited: false, pace: 'under_pace', pace_percent: 75, ...o};
}
const claude = (windows: unknown[]) => ({engine: 'claude', hosts: [{id: 1, name: 'one'}, {id: 2, name: 'two'}], limited: false, windows});
const codex = (windows: unknown[]) => ({engine: 'codex', hosts: [{id: 1, name: 'one'}], limited: false, windows});

type Tok = {fail?: boolean, scale?: number, gate?: Promise<void>};

// tokensAnswer is an answer of range in the browser's time zone: each day Claude 300k and Codex 100k (times scale)
function tokensAnswer(url: URL, scale: number) {
  const range = url.searchParams.get('range')!, timeZone = url.searchParams.get('tz')!;
  const n = {today: 1, '7d': 7, '30d': 30}[range]!;
  const day = (back: number) => new Intl.DateTimeFormat('en-CA', {timeZone, year: 'numeric', month: '2-digit', day: '2-digit'}).format(Date.now() - back * 86400000);
  const claude = 300_000 * scale, codex = 100_000 * scale;
  const task = (index: number, title: string, repo: string) => ({index, title, repository: `admin1/${repo}`, html_url: `/explore/repos?task=${index}`});
  return {
    range, time_zone: timeZone, from: '', total: {input: 0, output: 0, cache_read: 0, sub_agents: 0, tokens: n * (claude + codex)},
    days: Array.from({length: n}, (_, i) => ({day: day(n - 1 - i), tokens: claude + codex, engines: [{engine: 'claude', tokens: claude}, {engine: 'codex', tokens: codex}]})),
    models: [
      {engine: 'claude', model: 'claude-opus-5-5', input: 0, output: 0, cache_read: 0, tokens: n * claude, sub_agents: 0, cached_percent: 88},
      {engine: 'codex', model: 'gpt-6.1-terra', input: 0, output: 0, cache_read: 0, tokens: n * codex - 50_000, sub_agents: 50_000, cached_percent: 71},
      {engine: 'gemini', model: '', input: 0, output: 0, cache_read: 0, tokens: 212_000, sub_agents: 0, cached_percent: 0},
    ],
    tasks: [
      {tokens: 1_400_000, task: task(1, 'Pipeline failures visibility', 'pipeline-repo')},
      {tokens: 900_000, task: null},
      {tokens: 600_000, task: task(2, 'Summarize calc Go files', 'example-go-app')},
      {tokens: 100_000, task: task(3, 'Create hello.txt', 'example-go-app')},
    ],
  };
}

async function fake(page: Page, limits: () => unknown, tok: Tok = {}) {
  await page.route('**/user/agents/usage/limits', (route) => {
    const answer = limits();
    return answer === 'fail' ? route.fulfill({status: 500, body: ''}) : route.fulfill({json: answer});
  });
  await page.route('**/user/agents/usage/tokens?*', async (route) => {
    await tok.gate;
    return tok.fail ? route.fulfill({status: 500, body: ''}) : route.fulfill({json: tokensAnswer(new URL(route.request().url()), tok.scale ?? 1)});
  });
}

async function signIn(page: Page) {
  const username = `usage-${randomString(8)}`;
  await apiCreateUser(page.request, username);
  await loginUser(page, username);
  return username;
}

test('the button opens the Limits popup, and Esc or a click outside closes it', async ({page}) => {
  await fake(page, () => ({checked: at(-2), engines: [
    claude([win({used_percent: 61, left_percent: 39}), win({label: 'Fable', used_percent: 42, left_percent: 58})]),
    codex([win({name: 'codex.primary', minutes: 300, used_percent: 5, left_percent: 95, resets_at: at(86.5), pace_percent: 71}), win({name: 'codex.secondary', used_percent: 2, left_percent: 98, pace: 'on_pace', pace_percent: 6})]),
  ]}));
  await signIn(page);
  await page.goto('/');
  const button = page.getByRole('button', {name: 'Usage: Claude, 39% left of the weekly limit; Codex, 95% left of the 5-hour session'});
  await expect(button).toHaveAttribute('aria-expanded', 'false');
  await expect(page.locator('#agent-sidebar .agent-side-cz')).not.toHaveClass(/\bagent-usage-fold\b/); // grey bars leave Customize its words

  await button.click();
  const pop = page.getByRole('dialog', {name: 'Usage'});
  await expect(pop).toBeVisible();
  await expect(button).toHaveAttribute('aria-expanded', 'true');
  const claudeCard = pop.locator('.agent-usage-card[data-engine="claude"]');
  await expect(claudeCard).toContainText('on 2 hosts');
  await expect(claudeCard.getByRole('img', {name: 'Claude, 58% left of the weekly limit for Fable'})).toBeVisible();
  await expect(claudeCard).toContainText('Weekly · Fable58% left');
  await expect(claudeCard).toContainText('Under pace');
  await expect(pop.locator('.agent-usage-card[data-engine="codex"]')).toContainText('5-hour session95% left↻ resets in 1h 26m');
  await expect(pop.locator('.agent-usage-card[data-engine="codex"]')).toContainText('On pace');
  await expect(pop.locator('.agent-usage-card[data-engine="gemini"]')).toHaveText('GGemini CLINo plan limits reported. 212k tokens in 7 days.');
  await expect(pop).toContainText('Checked 2 min ago');
  const box = (await pop.boundingBox())!, bar = (await button.boundingBox())!;
  expect(box.y + box.height).toBeLessThanOrEqual(bar.y); // opens upward
  expect(box.width).toBe(316);

  await page.keyboard.press('Escape');
  await expect(pop).toBeHidden();
  await expect(button).toHaveAttribute('aria-expanded', 'false');

  await button.click();
  await expect(pop).toBeVisible();
  await page.locator('#agents-home-ask').click({position: {x: 5, y: 5}});
  await expect(pop).toBeHidden();
});

test('the button turns amber, then red with the wait when a new report comes, without a reload', async ({page}) => {
  let limits: unknown = {checked: at(-2), engines: [claude([win({used_percent: 88, left_percent: 12})]), codex([win({used_percent: 30, left_percent: 70})])]};
  await fake(page, () => limits);
  await signIn(page);
  await page.goto('/');
  await page.evaluate(() => { (window as unknown as {stayed: boolean}).stayed = true }); // gone after a reload
  const foot = page.locator('#agent-sidebar .agent-side-cz');
  const button = foot.locator('.agent-usage-btn');
  await expect(button).toHaveText('CClaude 12% left');
  await expect(button).toHaveClass(/\blow\b/);
  await expect(foot).toHaveClass(/\bagent-usage-fold\b/); // Customize gives its words to the warning
  await expect(foot.getByRole('button', {name: 'Customize'})).toBeVisible();
  limits = {checked: at(-2), engines: [claude([win({used_percent: 50, left_percent: 50}), win({label: 'Fable', used_percent: 91, left_percent: 9})])]};
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed')));
  await expect(button).toHaveText('CClaude · Fable 9% left'); // one model's limit, named

  limits = {checked: at(-1), engines: [
    claude([win({used_percent: 100, left_percent: 0, limited: true, resets_at: at(130.5)})]),
    codex([win({used_percent: null, left_percent: null, reset_since_check: true, resets_at: at(-5), pace: '', pace_percent: null})]),
  ]};
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed'))); // the task list's refresh
  await expect(button).toHaveText(/^CClaude back in 2h (9|10)m$/);
  await expect(button).toHaveClass(/\bout\b/);
  expect(await page.evaluate(() => (window as unknown as {stayed?: boolean}).stayed)).toBe(true);

  await button.click();
  const codexCard = page.getByRole('dialog', {name: 'Usage'}).locator('.agent-usage-card[data-engine="codex"]');
  await expect(codexCard).toContainText('Reset since the last check');
  await expect(codexCard).not.toContainText('% left');
  await expect(codexCard.getByRole('img', {name: 'Codex, the weekly limit reset since the last check'})).toBeVisible();
});

test('a window shows as reset when its time comes, even when that read fails, and recovers; a failed token read leaves the limits', async ({page}) => {
  const fiveHour = (o: Record<string, unknown>) => claude([win({name: 'five_hour', minutes: 300, ...o})]);
  let phase: 'start' | 'soon' | 'fail' | 'after' = 'start';
  await fake(page, () => {
    if (phase === 'fail') return 'fail';
    if (phase === 'after') return {checked: at(0), engines: [fiveHour({used_percent: 0, left_percent: 100, resets_at: at(300), pace_percent: 0})]};
    return {checked: at(-1), engines: [fiveHour({used_percent: 95, left_percent: 5, resets_at: at(phase === 'soon' ? 0.05 : 60)})]}; // soon: resets 3 seconds after it is read
  }, {fail: true});
  await signIn(page);
  await page.goto('/');
  const button = page.locator('#agent-sidebar .agent-usage-btn');
  await expect(button).toHaveText('CClaude 5% left');

  phase = 'soon';
  const read = page.waitForResponse('**/user/agents/usage/limits');
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed'))); // the task list's refresh
  await read;
  phase = 'fail'; // the read at the reset time fails: the page still shows the window as reset
  await expect(button).toHaveAccessibleName('Usage: Claude, the limit reset since the last check', {timeout: 10000});

  phase = 'after';
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed')));
  await expect(button).toHaveAccessibleName('Usage: Claude, 100% left of the 5-hour session');

  await button.click();
  const pop = page.getByRole('dialog', {name: 'Usage'});
  await expect(pop.locator('.agent-usage-card[data-engine="claude"]')).toContainText('100% left');
  await expect(pop.locator('.agent-usage-card')).toHaveCount(1); // no token cards without their answer
});

test('on a phone the popup is a sheet from the bottom', async ({browser, browserName}) => {
  const context = await browser.newContext({viewport: {width: 360, height: 740}, hasTouch: true, isMobile: browserName === 'chromium'}); // Firefox has no isMobile
  const page = await context.newPage();
  try {
    await fake(page, () => ({checked: at(-2), engines: [claude([win({used_percent: 61, left_percent: 39})])]}));
    await signIn(page);
    await page.goto('/');
    await page.getByRole('button', {name: 'Tasks', exact: true}).tap();
    await page.locator('#agent-sidebar .agent-usage-btn').tap();
    const pop = page.getByRole('dialog', {name: 'Usage'});
    await expect(pop).toBeVisible();
    const box = (await pop.boundingBox())!;
    expect([box.x, box.width, Math.round(box.y + box.height)]).toEqual([0, 360, 740]);
    await page.keyboard.press('Escape');
    await expect(pop).toBeHidden();
    await expect(page.locator('#agent-sidebar')).toHaveClass(/\bopen\b/); // the drawer stays
  } finally {
    await context.close();
  }
});

const oneClaude = () => ({checked: at(-2), engines: [claude([win({used_percent: 61, left_percent: 39})])]});

test('the Tokens tab: ranges change the numbers, a day reads by keys or a tap, and a top task opens its task', async ({page}) => {
  const tok: Tok = {};
  await fake(page, oneClaude, tok);
  await signIn(page);
  await page.goto('/');
  const button = page.locator('#agent-sidebar .agent-usage-btn');
  await button.click();
  const pop = page.getByRole('dialog', {name: 'Usage'});
  await expect(pop.getByRole('tab', {name: 'Limits'})).toHaveAttribute('aria-selected', 'true');
  await pop.getByRole('tab', {name: 'Tokens'}).click();
  const tab = pop.getByRole('tabpanel', {name: 'Tokens'});
  await expect(tab.locator('.agent-usage-tot')).toHaveText('2.8Mtokens · last 7 days');
  await expect(tab.locator('.agent-usage-col')).toHaveCount(7);
  await expect(tab.locator('.agent-usage-keyl')).toHaveText('Claude 2.1MCodex 700k');
  await expect(tab.locator('.agent-usage-row').filter({hasText: 'claude-opus-5-5'})).toContainText('2.1M88% cached');
  await expect(tab.locator('.agent-usage-row').filter({hasText: 'sub-agents'})).toContainText('Codex · gpt-6.1-terra50k');
  await expect(tab.locator('a.agent-usage-row, .hidden-task')).toHaveCount(3); // the top 3
  await expect(tab.locator('.hidden-task')).toHaveText('A deleted or hidden task900k');
  await expect(tab.locator('.hidden-task a, a.hidden-task')).toHaveCount(0);
  await expect(pop.locator('.agent-usage-foot')).toContainText('Counted by Anorak from each turnAll usage');

  await tab.getByRole('button', {name: '30d'}).click();
  await expect(tab.locator('.agent-usage-tot')).toHaveText('12Mtokens · 30 days');
  await expect(tab.locator('.agent-usage-col')).toHaveCount(30);
  await tab.getByRole('button', {name: 'Today'}).click();
  await expect(tab.locator('.agent-usage-tot')).toHaveText('400ktokens · today');
  await expect(tab.locator('.agent-usage-col')).toHaveCount(0); // one day: no bars

  const {promise, resolve: open} = Promise.withResolvers<void>();
  tok.gate = promise;
  await tab.getByRole('button', {name: '7d'}).click(); // shown before: the old answer, refreshing
  await expect(tab).toContainText('Refreshing…');
  await expect(tab).toHaveAttribute('aria-busy', 'true');
  open();
  await expect(tab).not.toContainText('Refreshing…');

  await tab.locator('.agent-usage-col').last().focus();
  await page.keyboard.press('ArrowLeft');
  await expect(tab.locator('.agent-usage-col').nth(5)).toBeFocused();
  await expect(tab.locator('.agent-usage-keyl')).toHaveClass(/\bpicked\b/); // the legend reads that day
  await expect(tab.locator('.agent-usage-keyl')).toContainText('Claude 300kCodex 100k');
  await tab.locator('.agent-usage-tot').hover();
  await expect(tab.locator('.agent-usage-keyl')).toContainText('Claude 300k'); // focus keeps the day
  await tab.locator('.agent-usage-col').nth(2).click();
  await expect(tab.locator('.agent-usage-col').nth(2)).toHaveClass(/\bpicked\b/);
  await page.keyboard.press('Escape'); // the day first, then the popup
  await expect(tab.locator('.agent-usage-keyl')).not.toHaveClass(/\bpicked\b/);
  await expect(pop).toBeVisible();

  await pop.getByRole('tab', {name: 'Tokens'}).focus();
  await page.keyboard.press('ArrowLeft');
  await expect(pop.getByRole('tab', {name: 'Limits'})).toBeFocused();
  await expect(pop.getByRole('tab', {name: 'Limits'})).toHaveAttribute('aria-selected', 'true');
  await pop.getByRole('tab', {name: 'Tokens'}).click();
  await page.keyboard.press('Escape');
  await button.click();
  await expect(pop.getByRole('tab', {name: 'Limits'})).toHaveAttribute('aria-selected', 'true'); // each open starts on Limits

  await pop.getByRole('tab', {name: 'Tokens'}).click();
  await tab.getByRole('link', {name: /Pipeline failures visibility/}).click();
  await expect(page).toHaveURL(/\/explore\/repos\?task=1$/);
});

test('All usage: the cards and 30 days at full width, kept fresh without a reload, and no sideways scroll on a phone', async ({page}) => {
  const tok: Tok = {};
  await fake(page, oneClaude, tok);
  await page.clock.install();
  await signIn(page);
  await page.goto('/');
  await page.locator('#agent-sidebar .agent-usage-btn').click();
  await page.getByRole('dialog', {name: 'Usage'}).getByRole('link', {name: 'All usage'}).click();
  await expect(page).toHaveURL(/\/user\/settings\/agents\/usage$/);
  await expect(page.locator('.flex-container-nav .active.item')).toHaveText('Usage');
  const usage = page.locator('#user-settings-agent-usage');
  await expect(usage.locator('.agent-usage-card[data-engine="claude"]')).toContainText('39% left');
  await expect(usage.locator('.agent-usage-card[data-engine="gemini"]')).toContainText('212k tokens in 7 days');
  await expect(usage).toContainText('Checked 2 min ago');
  const tokens = usage.locator('.agent-usage-tokens');
  await expect(tokens.locator('.agent-usage-tot')).toHaveText('12Mtokens · 30 days');
  await expect(tokens.locator('.agent-usage-col')).toHaveCount(30);
  await expect(tokens.locator('a.agent-usage-row, .hidden-task')).toHaveCount(4); // all of them

  await page.evaluate(() => { (window as unknown as {stayed: boolean}).stayed = true });
  tok.scale = 2;
  await page.clock.runFor(60000); // the page's own refresh
  await expect(tokens.locator('.agent-usage-tot')).toHaveText('24Mtokens · 30 days');
  tok.fail = true;
  await page.clock.runFor(60000);
  await expect(tokens).toContainText("Couldn't refresh. These numbers are from 1m ago.");
  await expect(tokens.locator('.agent-usage-tot')).toHaveText('24Mtokens · 30 days');
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  tok.gate = promise;
  tok.fail = false;
  await page.clock.runFor(60000); // the retry, held: its numbers are 2 minutes old now
  await expect(tokens).toContainText('Refreshing…');
  await expect(tokens).not.toContainText("Couldn't refresh");
  answer();
  await expect(tokens).not.toContainText('Refreshing…');
  await tokens.getByRole('button', {name: '7d'}).click();
  await expect(tokens.locator('.agent-usage-tot')).toHaveText('5.6Mtokens · last 7 days');
  expect(await page.evaluate(() => (window as unknown as {stayed?: boolean}).stayed)).toBe(true);

  await page.setViewportSize({width: 360, height: 740});
  await expect(usage.locator('.agent-usage-card[data-engine="claude"]')).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
});

test('a line under the prompt box when the picked engine runs low, with a swap to one that has more left', async ({page}) => {
  let limits = {checked: at(-2), engines: [claude([win({used_percent: 92, left_percent: 8})]), codex([win({used_percent: 40, left_percent: 60})])]};
  await fake(page, () => limits);
  const agent = (id: number, name: string, engine: string, model = '') => ({id, name, engine, model, effort: '', model_server: '', model_server_source: ''});
  const engine = (name: string) => ({name, connected: true, signed_in: true, models: [], efforts: []});
  await page.route('**/agents/start*', (route) => route.fulfill({json: { // the repo's host, signed in to both engines
    engines: [engine('claude'), engine('codex')], agents: [agent(1, 'Go backend', 'claude'), agent(2, 'Reviewer', 'codex'), agent(3, 'Writer', 'claude', 'claude-fable-5-2')],
    repo: 'r', default_agent: 0, base_branch: 'main', branches: ['main'], suggestions: [], error: '',
  }}));
  const username = await signIn(page);
  const [first, repo] = [`usage-${randomString(8)}`, `usage-${randomString(8)}`];
  for (const name of [first, repo]) await apiCreateRepo(page.request, {name, headers: apiUserHeaders(username)});
  await page.goto(`/?repo=${username}/${first}`);
  const box = page.locator('.agents-home-compose');
  await box.getByLabel('Repository', {exact: true}).click(); // a repo picked here reads its start answer, which is faked above
  await box.locator('.agents-home-repo .item', {hasText: repo}).click();
  const chip = box.locator('.agent-pick > .text');
  const line = box.locator('.agent-usage-line');
  await expect(chip).toContainText('Go backend');
  await expect(line).toHaveText('Claude has 8% of its weekly limit left, back to full in 1d 19h.Use Codex');
  await expect(page.getByRole('status').filter({hasText: 'Claude has 8%'})).toBeAttached(); // what a screen reader hears

  await line.getByRole('button', {name: 'Use Codex'}).click();
  await expect(chip).toContainText('Reviewer'); // as picking it in the box would
  await expect(line).toBeHidden(); // Codex has 60% left

  await box.getByLabel('Agent', {exact: true}).click();
  await box.locator('.agent-pick .item', {hasText: 'Go backend'}).click();
  await expect(line).toBeVisible();
  limits = {checked: at(0), engines: [claude([win({used_percent: 100, left_percent: 0, limited: true, resets_at: at(130.5)})]), codex([win({used_percent: 100, left_percent: 0, limited: true})])]};
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed'))); // the task list's refresh
  await expect(line).toHaveText(/^Claude has used all of its weekly limit\. It resets in 2h (9|10)m\.$/); // Codex is at its limit too: no swap
  limits = {checked: at(0), engines: [claude([win({used_percent: 30, left_percent: 70})]), codex([win({used_percent: 95, left_percent: 5})])]};
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed')));
  await expect(line).toBeHidden(); // the window reset: the line goes with no reload

  // Claude's weekly limit for Fable counts only for an agent on Fable
  limits = {checked: at(0), engines: [claude([win({used_percent: 30, left_percent: 70}), win({label: 'Fable', used_percent: 95, left_percent: 5})]), codex([win({used_percent: 40, left_percent: 60})])]};
  await page.evaluate(() => window.dispatchEvent(new Event('agent-task-listed')));
  await box.getByLabel('Agent', {exact: true}).click();
  await box.locator('.agent-pick .item', {hasText: 'Writer'}).click();
  await expect(line).toHaveText('Claude has 5% of its weekly limit for Fable left, back to full in 1d 19h.Use Codex');
  await box.getByLabel('Agent', {exact: true}).click();
  await box.locator('.agent-pick .item', {hasText: 'Go backend'}).click();
  await expect(line).toBeHidden();
});
