import AgentTaskSubAgentView from './AgentTaskSubAgentView.vue';
import {createApp, h, nextTick, reactive} from 'vue';
import {ChatModel, allSteps, chatRows, type AgentEvent} from '../features/agents/chat-model.ts';
import type {SubAgentDetail} from '../features/agents/sub-agent-view.ts';

const server = vi.hoisted(() => ({urls: [] as string[], answers: [] as Array<unknown>})); // an answer, or a status
vi.mock('../modules/fetch.ts', () => ({
  GET: (url: string) => {
    server.urls.push(url);
    const a = server.answers.shift();
    return Promise.resolve(typeof a === 'number' ? new Response('', {status: a}) : Response.json(a));
  },
}));

const texts = new Proxy<Record<string, string>>({agents_steps: '%[1]d step', agents_steps_n: '%[1]d steps', agents_show_more: 'Show %[1]d more', agents_asked_unknown: "%[1]s doesn't say"}, {get: (own, key) => own[String(key)] ?? String(key)});
const at = (s: number) => new Date(Date.parse('2026-12-20T10:00:00Z') + s * 1000).toISOString();
const row = (status: string, more: Record<string, unknown> = {}): SubAgentDetail => ({
  sub_agent: {
    seq: 1, parent_seq: 0, depth: 1, turn: 1, turn_mode: 'build', turn_agent: {id: 0, name: 'Opus', engine: 'claude', model: '', effort: ''}, name: 'Map code', type: 'Explore', engine: 'claude',
    model: '', model_source: '', effort: '', background: false, status: status as any, started: at(0), ended: status === 'running' ? null : at(9), steps: 0, failed_steps: 0, last_step: '', children: [],
  },
  asked: {prompt: 'Map it', state: 'given'}, answered: null, answer_html: '', ...more,
});

let seq = 0;
const ev = (kind: string, data: any): AgentEvent => ({seq: ++seq, kind, time: at(seq), turn: 't', attempt: 'a', actor: {type: 'agent'}, data});
const start = (id: string, parent?: string, input: any = {prompt: 'Map it'}) => ev('tool.call', {call_id: id, tool: 'Agent', title: id, parent, input, sub_agent: {name: id, type: 'Explore'}});
const read = (id: string, parent: string) => ev('tool.call', {call_id: id, tool: 'Read', title: `${id}.go`, parent});
const result = (id: string, status: string, output: string, more: any = {}) => ev('tool.result', {call_id: id, status, output, ...more});

const mounted: Array<() => void> = [];
async function mount(events: AgentEvent[], answers: unknown[], more: Record<string, unknown> = {}) {
  server.answers = answers;
  const model = new ChatModel();
  const step = () => allSteps(chatRows(model.items()).flatMap((r) => (r.type === 'work' ? r.steps : []))).find((s) => s.key === 'e1');
  model.addEvents(events);
  const opened: number[] = [], missing: number[] = [];
  const props = reactive({
    seq: 1, step: step(), history: 'in' as const, taskUrl: '/o/r/agents/1', head: 9, choices: [], texts, repo: 'o/r', checks: new Map(), memoryUrl: () => '',
    nameOf: () => 'Outer', openSub: (n: number) => { opened.push(n) }, showInChat: () => Promise.resolve(false), onMissing: (n: number) => { missing.push(n) }, ...more,
  });
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp({render: () => h(AgentTaskSubAgentView, props)});
  app.mount(root);
  mounted.push(() => { app.unmount(); root.remove() });
  const add = async (next: AgentEvent[]) => {
    model.addEvents(next);
    props.step = step();
    await nextTick();
  };
  await vi.waitFor(() => expect(server.answers).toHaveLength(0));
  await nextTick();
  return {root, props, add, opened, missing, text: () => root.textContent, labels: () => [...root.querySelectorAll('.agent-sub-view-label')].map((e) => e.textContent.trim())};
}
beforeEach(() => {
  seq = 0;
  server.urls = [];
});
afterEach(() => {
  while (mounted.length) mounted.pop()!();
});

test('a running one follows its steps, and reads the server again once it ends', async () => {
  const c = await mount([start('Map code'), read('a', 'Map code')], [row('running')]);
  expect(document.activeElement).toBe(c.root.querySelector('h3'));
  expect(c.text()).toContain('agents_still_working');
  expect(c.labels()).toEqual(['agents_what_asked', 'agents_what_answered', 'agents_what_did · 1 step']);
  server.answers = [row('ok', {answered: {status: 'ok', output: '**Three** places', omitted_bytes: 0}, answer_html: '<p><strong>Three</strong> places</p>'})];
  await c.add([read('b', 'Map code'), result('Map code', 'ok', '**Three** places')]);
  expect(c.root.querySelectorAll('.agent-step')).toHaveLength(2);
  expect(c.text(), 'as it is until the server has drawn it').toContain('**Three** places');
  await vi.waitFor(() => expect(c.root.querySelector('.agent-sub-view-answer strong')?.textContent).toBe('Three'));
  expect(server.urls).toEqual(['/o/r/agents/1/sub-agents/1?after=9', '/o/r/agents/1/sub-agents/1?after=9']);
  expect(c.root.querySelector('[id]'), 'the chat has the ids').toBeNull();
});

test('one whose launch comes while it is open, also after its turn ended, reads the server once and says it isn\'t followed', async () => {
  for (const before of [[] as AgentEvent[], [ev('task.stopped', {})]]) {
    seq = 0;
    server.urls = [];
    const c = await mount([start('Map code'), ...before], [row(before.length ? 'unanswered' : 'running')]);
    server.answers = [row('launched')];
    await c.add([result('Map code', 'ok', 'Async agent launched successfully.', {sub_agent: {launched_only: true}})]);
    await vi.waitFor(() => expect(server.urls).toHaveLength(2));
    await nextTick();
    expect(c.text()).toContain('agents_not_followed');
    expect(c.text()).toContain('agents_in_background');
    expect(server.urls, 'the chat and the server agree, so no more reads').toHaveLength(2);
  }
});

test('each way one ends has its own parts', async () => {
  const failed = await mount([start('Map code'), result('Map code', 'error', '<b>no</b> such file', {omitted_bytes: 40})], [row('error')]);
  expect(failed.root.querySelector('.agent-sub-view-answer')!.textContent).toBe('<b>no</b> such file');
  expect(failed.text()).toContain('tool_omitted');
  expect(failed.text()).toContain('agents_no_steps');
  seq = 0;
  const denied = await mount([start('Map code'), result('Map code', 'denied', 'no')], [row('denied')]);
  expect(denied.labels()).toEqual(['agents_what_asked']);
  seq = 0;
  const codex = row('unanswered');
  codex.sub_agent.engine = 'codex';
  const unanswered = await mount([start('Map code', undefined, {}), ev('task.stopped', {})], [codex]);
  expect(unanswered.text()).toContain('agents_never_answered');
  await vi.waitFor(() => expect(unanswered.text()).toContain("Codex doesn't say"));
  expect(unanswered.root.querySelector('.octicon-copy')).toBeNull();
  seq = 0;
  const launched = await mount([start('Map code'), result('Map code', 'ok', 'Async agent launched successfully.', {sub_agent: {launched_only: true}})], [row('launched', {answered: {status: 'ok', output: 'Async agent launched successfully.', omitted_bytes: 0}})]);
  expect(launched.labels(), 'asked, and that it is not followed').toEqual(['agents_what_asked', 'agents_what_answered']);
  expect(launched.text()).toContain('agents_not_followed');
  expect(launched.text(), 'its launch is no answer').not.toContain('launched successfully');
  expect(launched.text()).toContain('agents_in_background');
});

test('200 steps at a time, and one it started is a row that opens that one', async () => {
  const c = await mount([start('Map code'), start('Inner', 'Map code'), read('in', 'Inner'), ...Array.from({length: 250}, (_, i) => read(`s${i}`, 'Map code'))], [row('running')]);
  const shown = () => c.root.querySelectorAll('.agent-steps > *').length;
  expect(shown()).toBe(200);
  c.root.querySelector<HTMLElement>('.agent-sub-view-more')!.click();
  await nextTick();
  expect(shown()).toBe(251);
  expect(c.root.querySelector('.agent-sub-view-more')).toBeNull();
  const inner = c.root.querySelector<HTMLElement>('button.agent-sub')!;
  expect(inner.textContent).toContain('Inner');
  inner.click();
  expect(c.opened).toEqual([2]);
});

test('before the history is in the server\'s answer stands, a chat that can\'t show it says so, and a wrong one is told', async () => {
  const c = await mount([], [row('ok', {answered: {status: 'ok', output: 'Three', omitted_bytes: 0}})], {history: 'loading'});
  await vi.waitFor(() => expect(c.root.querySelector('h3')!.textContent).toBe('Map code'));
  expect(c.text()).toContain('Map it');
  expect(c.text()).toContain('Three');
  expect(c.text()).toContain('git_loading');
  c.root.querySelector<HTMLElement>('.agent-sub-view-chat')!.click();
  await vi.waitFor(() => expect(c.root.querySelector('[role="status"]')!.textContent).toBe('agents_not_in_chat'));
  server.answers = [404];
  c.props.seq = 7;
  await vi.waitFor(() => expect(c.missing).toEqual([7]));
});

test('a failed read keeps what the chat knows and tries again', async () => {
  const c = await mount([start('Map code')], [500]);
  await vi.waitFor(() => expect(c.text()).toContain('agents_view_failed'));
  expect(c.text()).toContain('Map it');
  server.answers = [row('running')];
  [...c.root.querySelectorAll('button')].find((b) => b.textContent === 'agents_try_again')!.click();
  await vi.waitFor(() => expect(c.text()).toContain('agents_started_by'));
  expect(c.text()).not.toContain('agents_view_failed');
});
