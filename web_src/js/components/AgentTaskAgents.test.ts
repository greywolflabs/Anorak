import AgentTaskAgents from './AgentTaskAgents.vue';
import {createApp, h, nextTick, reactive} from 'vue';
import {localUserSettings} from '../modules/user-settings.ts';
import type {AgentsUsed, SubAgent, UsedAgent} from '../features/agents/agents-used.ts';

const fetched = vi.hoisted(() => ({pages: [] as Array<{total: number, tops: unknown[]}>, urls: [] as string[], hold: null as Promise<void> | null}));
vi.mock('../modules/fetch.ts', () => ({
  GET: async (url: string) => {
    fetched.urls.push(url);
    const a = fetched.pages.shift()!;
    if (fetched.hold) await fetched.hold;
    return Response.json({agents: [], sub_agents: {running: [], previous: a.tops, previous_total: a.total, total: a.total}}, {headers: {'X-Total-Count': String(a.total)}});
  },
}));

const texts: Record<string, string> = {
  agents_title: 'Agents', agents_working: '%[1]d working', agents_used: '%[1]d used', agents_working_now: 'Working now', agents_this_task: "This task's agents",
  agents_previous: 'Previous sub-agents', agents_none: 'No sub-agents in this task.', agents_sub_agent: 'Sub-agent', agents_role_coding: 'coding',
  agents_role_reviewer: 'reviewer', agents_role_node: 'node', agents_turns: '%[1]d turn', agents_turns_n: '%[1]d turns', agents_reviews: '%[1]d review',
  agents_reviews_n: '%[1]d reviews', agents_signed_off: 'signed off', agents_changes_needed: 'changes needed · %[1]d finding',
  agents_changes_needed_n: 'changes needed · %[1]d findings', agents_steps: '%[1]d step', agents_steps_n: '%[1]d steps', agents_failed_after: 'failed after %[1]d step',
  agents_failed_after_n: 'failed after %[1]d steps', agents_denied: 'denied', agents_unanswered: 'no answer: its turn ended', agents_turn: 'Turn %[1]d',
  agents_turn_review: 'review', agents_more: '%[1]d more', agents_show_all: 'Show all', agents_now: 'now',
  agents_load_failed: "The rest couldn't be loaded", agents_state_running: 'running', agents_state_ok: 'done', agents_state_failed: 'failed', agents_state_none: 'no answer',
  agent_deleted: '%[1]s (deleted)',
};
const opus = {id: 1, name: 'Opus 5.5 · high', engine: 'claude', model: 'claude-opus-5-5', effort: 'high'};
const sub = (seq: number, more: Partial<SubAgent> = {}): SubAgent => ({
  seq, parent_seq: 0, depth: 1, turn: 1, turn_mode: 'build', turn_agent: opus, name: `Sub ${seq}`, type: 'Explore', engine: 'claude', model: '', effort: '',
  background: false, status: 'ok', started: '2026-12-20T10:00:00Z', ended: '2026-12-20T10:00:40Z', steps: 4, failed_steps: 0, last_step: '', children: [], ...more,
});
const coding = (more: Partial<UsedAgent> = {}): UsedAgent => ({
  ...opus, model_server: '', roles: ['coding'], turns: 6, worked_seconds: 4320, last_active: '2026-12-20T10:00:00Z', running: false, ...more,
});
const answer = (more: Partial<AgentsUsed['sub_agents']> = {}, agents = [coding()]): AgentsUsed => ({agents, sub_agents: {running: [], previous: [], previous_total: 0, total: 0, ...more}});

function mount(agents: AgentsUsed) {
  const opened: Array<[number, HTMLElement]> = [];
  const props = reactive({agents, texts, agentsUrl: '/o/r/agents/1/agents', unfold: false, onOpen: (seq: number, from: HTMLElement) => { opened.push([seq, from]) }});
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp({render: () => h(AgentTaskAgents, props)});
  app.mount(root);
  const rows = () => [...root.querySelectorAll('.agent-used-row')].map((r) => (r.querySelector('.agent-used-name > .gt-ellipsis') ?? r.querySelector('.agent-used-name'))!.textContent.trim()); // without an agent's badges
  const button = (text: string) => [...root.querySelectorAll('button')].find((b) => b.textContent.includes(text))!;
  return {root, props, opened, rows, button, unmount: () => { app.unmount(); root.remove() }};
}

beforeEach(() => {
  localUserSettings.setBoolean('agent-task-agents-open', true);
  fetched.pages = [];
  fetched.urls = [];
  fetched.hold = null;
});

test('a running turn with two sub-agents: working on top, one started by the other a step in', () => {
  const c = mount(answer({running: [sub(5, {status: 'running', ended: null, children: [sub(6, {status: 'running', ended: null, depth: 2, parent_seq: 5})]})], total: 2}, [coding({running: true})]));
  expect(c.root.querySelector('summary')!.textContent).toContain('2 working');
  expect(c.root.textContent).toContain('Working now');
  expect(c.rows()).toEqual(['Sub 5', 'Sub 6', 'Opus 5.5 · high']);
  expect((c.root.querySelectorAll<HTMLElement>('.agent-used-row')[1]).style.getPropertyValue('--depth')).toBe('1');
  expect(c.root.querySelector('.agent-used-row')!.textContent).toContain('Sub-agent · Explore · 4 steps');
  expect(c.root.querySelectorAll('.agent-used-row')[2].textContent).toContain('now');
  c.unmount();
});

test('an idle task with previous ones in several turns, a reviewer and a deleted agent', async () => {
  const reviewer = coding({id: 2, name: 'Codex reviewer', engine: 'codex', roles: ['reviewer'], turns: 2, reviews: 2, verdict: 'sign_off'});
  const c = mount(answer({
    previous: [sub(20, {turn: 6, children: [sub(21, {depth: 2, status: 'error', steps: 2})]}), sub(5, {turn: 5, turn_mode: 'review', turn_agent: {...reviewer}, engine: 'codex', status: 'unanswered'})],
    previous_total: 2, total: 3,
  }, [coding({deleted: true}), reviewer]));
  expect(c.root.querySelector('summary')!.textContent).toContain('5 used');
  expect(c.root.textContent).not.toContain('Working now');
  expect(c.root.textContent).toContain('Opus 5.5 · high (deleted)');
  expect(c.root.textContent).toContain('Codex · 2 reviews · signed off');
  expect([...c.root.querySelectorAll('.agent-used-role')].map((r) => r.textContent)).toEqual(['coding', 'reviewer']);
  c.button('Previous sub-agents').click();
  await nextTick();
  expect([...c.root.querySelectorAll('.agent-used-turn')].map((t) => t.textContent)).toEqual(['Turn 6 · Opus 5.5 · high', 'Turn 5 · review · Codex reviewer']);
  expect(c.rows().slice(2)).toEqual(['Sub 20', 'Sub 21', 'Sub 5']);
  expect([...c.root.querySelectorAll('.agent-eng > i')].map((i) => i.className)).toEqual(['ok', 'failed', 'none']);
  expect(c.root.textContent).toContain('Explore · failed after 2 steps');
  expect(c.root.textContent).toContain('Explore · no answer: its turn ended');
  c.unmount();
});

test('a node\'s agent, a task with none, and one from before the feature say they had no sub-agents', () => {
  const node = mount(answer({}, [coding({roles: ['node']})]));
  expect(node.root.querySelector('.agent-used-role')!.textContent).toBe('node');
  expect(node.root.textContent).toContain('No sub-agents in this task.');
  expect(node.root.querySelector('summary')!.textContent).toContain('1 used');
  node.unmount();
  const fresh = mount(answer({}, []));
  expect(fresh.root.querySelector('aside')).toBeNull(); // a task no turn ran yet has no card
  fresh.unmount();
});

test('Show all pages to the end while one runs, and reads them again when one more finished', async () => {
  const first = Array.from({length: 20}, (_, i) => sub(100 - i, {turn: 3}));
  const c = mount(answer({running: [sub(200, {status: 'running', ended: null, turn: 3})], previous: first, previous_total: 22, total: 23}));
  c.button('Previous sub-agents').click();
  await nextTick();
  expect(c.root.textContent).toContain('2 more · Show all');
  fetched.pages = [{total: 22, tops: [...first, sub(2, {turn: 1}), sub(1, {turn: 1})]}];
  c.button('Show all').click();
  await vi.waitFor(() => expect(c.rows()).toHaveLength(1 + 1 + 22));
  expect(c.root.textContent).not.toContain('more · Show all');
  expect(fetched.urls).toEqual(['/o/r/agents/1/agents?page=1&limit=50']);

  // the running one ends: the state's first page has it, and every page is read again
  const ended = sub(200, {turn: 3});
  fetched.pages = [{total: 23, tops: [...first, ended, sub(2, {turn: 1}), sub(1, {turn: 1})]}];
  c.props.agents = answer({previous: [...first.slice(1).reverse(), ended].slice(0, 20), previous_total: 23, total: 23});
  await vi.waitFor(() => expect(fetched.urls).toHaveLength(2));
  await vi.waitFor(() => expect(c.rows()).toHaveLength(1 + 23));
  expect(c.rows().slice(1, 3)).toEqual(['Sub 81', 'Sub 82']); // the server's order: newest turn first, then by start
  expect(c.rows()[21]).toBe('Sub 200');
  c.unmount();
});

test('a change while Show all still loads reads the pages again', async () => {
  const c = mount(answer({previous: [sub(30, {turn: 2})], previous_total: 21, total: 21}));
  c.button('Previous sub-agents').click();
  await nextTick();
  const {promise, resolve: release} = Promise.withResolvers<void>();
  fetched.hold = promise;
  fetched.pages = [{total: 21, tops: [sub(30, {turn: 2})]}, {total: 22, tops: [sub(31, {turn: 2}), sub(30, {turn: 2}), sub(1)]}];
  c.button('Show all').click();
  await vi.waitFor(() => expect(fetched.urls).toHaveLength(1));
  c.props.agents = answer({previous: [sub(31, {turn: 2}), sub(30, {turn: 2})], previous_total: 22, total: 22}); // one ended meanwhile
  await vi.waitFor(() => expect(fetched.urls).toHaveLength(2));
  release();
  await vi.waitFor(() => expect(c.rows()).toEqual(['Opus 5.5 · high', 'Sub 30', 'Sub 31', 'Sub 1']));
  c.unmount();
});

test('a row opens its sub-agent, and a link to one the task doesn\'t have unfolds the card', async () => {
  localUserSettings.setBoolean('agent-task-agents-open', false);
  const c = mount(answer({running: [sub(5, {status: 'running', ended: null})], total: 1}));
  expect(c.root.querySelector('details')!.open).toBe(false);
  c.props.unfold = true;
  await nextTick();
  expect(c.root.querySelector('details')!.open).toBe(true);
  c.button('Sub 5').click();
  expect(c.opened).toEqual([[5, c.button('Sub 5')]]);
  c.unmount();
});
