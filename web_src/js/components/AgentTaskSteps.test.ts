import AgentTaskSteps from './AgentTaskSteps.vue';
import {createApp, h, nextTick, reactive} from 'vue';
import {ChatModel, chatRows, runningCall, runningSubAgents, type AgentEvent} from '../features/agents/chat-model.ts';
import {workSummary, workingLine} from '../features/agents/work-step.ts';

const texts: Record<string, string> = {
  agents_sub_agent: 'Sub-agent', agents_steps: '%[1]d step', agents_steps_n: '%[1]d steps', agents_denied: 'denied', agents_unanswered: 'no answer: its turn ended', agents_in_background: 'in the background',
  agents_state_none: 'no answer', agents_asked: 'Asked', agents_did: 'Did', agents_answered: 'Answered', agents_more_steps: '%[1]d more step', agents_more_steps_n: '%[1]d more steps',
  agents_left_out: 'Anorak left this out', agents_text_more: 'more', agents_text_less: 'less', agents_text_open: 'Open', tool_running: 'running…', tool_ok: 'done', tool_error: 'failed', tool_denied: 'denied', step_read: 'Read %[1]s', tag_allow_once: 'allowed once',
  approval_allow_once: 'Allowed once.', approval_asked_by: 'Asked by sub-agent %[1]s', memory_tag_repo: 'Repo', memory_reach_repo: 'for everyone', work: 'Worked', work_for: 'Worked for %[1]s', work_read: '%[1]d read', work_sub_agent: '%[1]d sub-agent',
  work_sub_agent_n: '%[1]d sub-agents', working: 'Anorak is working…', working_on: 'Anorak is working: %[1]s', working_sub_agents: 'Anorak is working · %[1]d sub-agent running',
};

let seq = 0;
const time = (s: number) => new Date(Date.parse('2026-12-20T10:00:00Z') + s * 1000).toISOString();
const ev = (kind: string, data: any, s: number): AgentEvent => ({seq: ++seq, kind, time: time(s), turn: 't1', attempt: 'a1', actor: {type: 'agent'}, data});
const start = (id: string, name: string, s: number, parent?: string) => ev('tool.call', {call_id: id, tool: 'Agent', title: name, parent, input: {prompt: `Do ${name}`}, sub_agent: {name, type: 'Explore'}}, s);
const read = (id: string, s: number, parent: string) => ev('tool.call', {call_id: id, tool: 'Read', title: `${id}.go`, parent}, s);
const result = (id: string, s: number, status = 'ok') => ev('tool.result', {call_id: id, status, output: `${id} says`}, s);

const mounted: Array<() => void> = [];
function mount(events: AgentEvent[]) {
  const m = new ChatModel();
  const rows = () => chatRows(m.items());
  const steps = () => rows().flatMap((r) => (r.type === 'work' ? r.steps : []));
  m.addEvents(events);
  const opened = reactive(new Set<string>());
  const setOpen = (key: string, open: boolean) => { opened[open ? 'add' : 'delete'](key) };
  const views: number[] = [];
  const props = reactive({steps: steps(), texts, repo: 'o/r', foundKey: '', checks: new Map(), memoryUrl: () => '', opened, setOpen, openSub: (n: number) => { views.push(n) }});
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp({render: () => h(AgentTaskSteps, props)});
  app.mount(root);
  mounted.push(() => { app.unmount(); root.remove() });
  const row = (name: string) => [...root.querySelectorAll<HTMLDetailsElement>('.agent-sub')].find((r) => r.querySelector('b')!.textContent === name)!;
  const toggle = async (el: HTMLDetailsElement, open: boolean) => {
    el.open = open;
    el.dispatchEvent(new Event('toggle')); // as the browser does
    await nextTick();
  };
  const add = async (more: AgentEvent[]) => {
    m.addEvents(more);
    props.steps = steps();
    await nextTick();
  };
  return {root, row, toggle, add, rows, views, line: (name: string) => row(name).querySelector('.agent-sub-meta')!.textContent};
}

beforeEach(() => {
  seq = 0;
  vi.useFakeTimers({now: Date.parse(time(40))});
});
afterEach(() => {
  while (mounted.length) mounted.pop()!();
  vi.useRealTimers();
});

test('a running sub-agent is one folded row that follows its steps, and stays open once the reader opened it', async () => {
  const c = mount([start('a', 'Map code', 0), read('a1', 1, 'a')]);
  expect(c.row('Map code').open).toBe(false);
  expect(c.line('Map code')).toBe('Sub-agent · Explore · 40s · 1 step · Read a1.go');
  vi.advanceTimersByTime(2000);
  await nextTick();
  expect(c.line('Map code'), 'its time counts up').toContain('42s');
  await c.toggle(c.row('Map code'), true);
  await c.add([result('a1', 2), ...Array.from({length: 6}, (_, i) => read(`b${i}`, 3 + i, 'a'))]);
  const row = c.row('Map code');
  expect(row.open).toBe(true);
  expect([...row.querySelectorAll('.agent-sub-label')].map((e) => e.textContent), 'no answer yet').toEqual(['Asked', 'Did']);
  expect(row.textContent).toContain('Do Map code');
  expect(row.querySelectorAll(':scope > .agent-steps > .agent-step'), 'its first five steps').toHaveLength(5);
  const more = row.querySelector<HTMLDetailsElement>('.agent-steps-more')!;
  expect(more.querySelector('summary')!.textContent).toBe('… 2 more steps');
  expect(more.open).toBe(false);
  expect(more.querySelectorAll('.agent-step'), 'in the page, so the browser finds them').toHaveLength(2);

  const asked = row.querySelector('.agent-clamp-text')!;
  asked.dispatchEvent(new Event('scroll')); // the browser's find showing a match past the third line
  await nextTick();
  expect(asked.classList.contains('cut')).toBe(false);
  const less = row.querySelector<HTMLButtonElement>('.agent-clamp-more')!;
  expect(less.getAttribute('aria-label')).toBe('less: Asked');
  less.click();
  await nextTick();
  expect(asked.classList.contains('cut')).toBe(true);

  expect(workSummary(c.rows()[0] as any, texts)).toBe('Worked for 8s · 1 sub-agent');
  expect(workingLine(runningSubAgents(c.rows()).length, runningCall(c.rows()), texts)).toBe('Anorak is working · 1 sub-agent running · Read b5.go');
  await c.add([result('a', 125)]);
  expect(c.line('Map code')).toBe('Sub-agent · Explore · 2m · 7 steps');
  expect(c.row('Map code').textContent).toContain('Answereda says');
  expect(c.row('Map code').querySelector('.tw-text-green'), 'done').not.toBeNull();
});

test('how a sub-agent ended: failed, denied, and no answer when its turn ended', () => {
  const c = mount([
    start('f', 'Failed', 0), result('f', 5, 'error'), start('d', 'Denied', 6), result('d', 7, 'denied'),
    start('u', 'Unanswered', 8), start('n', 'Nested', 9, 'u'), ev('task.stopped', {}, 20),
  ]);
  expect(c.line('Failed')).toBe('Sub-agent · Explore · 5s · 0 steps');
  expect(c.row('Failed').textContent, 'the error is its answer').toContain('Answeredf says');
  expect(c.line('Denied')).toBe('Sub-agent · Explore · denied');
  expect(c.row('Denied').textContent).not.toContain('Answered');
  expect(c.line('Unanswered')).toBe('Sub-agent · Explore · 12s · 1 step · no answer: its turn ended');
  expect(c.row('Unanswered').contains(c.row('Nested')), 'one it started is inside its row').toBe(true);
  const states = ['Failed', 'Denied', 'Unanswered'].map((name) => c.row(name).querySelector('summary .tw-sr-only')!.textContent);
  expect(states).toEqual(['failed', 'denied', 'no answer']);
});

test('a background sub-agent whose end the engine never tells reads as launched, grey, with no answer', () => {
  const c = mount([
    start('b', 'Watch', 0), ev('tool.result', {call_id: 'b', status: 'ok', output: 'Async agent launched successfully.', sub_agent: {launched_only: true}}, 1),
    start('f', 'Followed', 2), ev('tool.result', {call_id: 'f', status: 'ok', output: 'f says', sub_agent: {launched_only: false, steps: 1}}, 4),
    start('e', 'Launch failed', 5), ev('tool.result', {call_id: 'e', status: 'error', output: 'no', sub_agent: {launched_only: true}}, 6),
  ]);
  expect(c.line('Watch')).toBe('Sub-agent · Explore · in the background');
  expect(c.row('Watch').querySelector('summary .tw-sr-only')!.textContent).toBe('in the background');
  expect(c.row('Watch').querySelector('.tw-text-green'), 'not done').toBeNull();
  expect(c.row('Watch').textContent, 'its launch is no answer').not.toContain('Answered');
  expect(c.row('Watch').querySelector('.agent-sub-open'), 'Open still opens it').not.toBeNull();
  expect(c.line('Followed'), 'a followed one keeps its time').toBe('Sub-agent · Explore · 2s · 1 step');
  expect(c.row('Launch failed').querySelector('summary .tw-sr-only')!.textContent, 'the mark counts only on ok').toBe('failed');
});

test('an answered approval shows on its step inside the row, a memory save also while the row is folded', async () => {
  const c = mount([
    start('a', 'Map code', 0), read('a1', 1, 'a'), ev('approval.requested', {request_id: 'q', call_id: 'a1', parent: 'a', tool: 'Read', summary: 'a1.go'}, 1),
    ev('approval.answered', {request_id: 'q', decision: 'allow_once'}, 2), ev('tool.call', {call_id: 'm', tool: 'memory', parent: 'a'}, 3), result('m', 4),
    ev('x.memory.shared', {action: 'add', added: ['Run e2e.'], call: 'm'}, 5),
  ]);
  expect(c.row('Map code').querySelector('.agent-step')!.textContent).toContain('allowed once');
  expect(c.row('Map code').querySelector('.agent-step-tag')!.getAttribute('title'), 'the sub-agent that asked').toBe('Asked by sub-agent Map code');
  const outside = () => [...c.root.querySelectorAll('.agent-memory-card')].filter((card) => !card.closest('.agent-sub'));
  expect(outside()).toHaveLength(1);
  await c.toggle(c.row('Map code'), true);
  expect(outside(), 'then it shows at its step').toHaveLength(0);
  expect(c.row('Map code').querySelectorAll('.agent-memory-card')).toHaveLength(1);
});

test('Open is always there in an open row, and an answer the browser\'s find lands in still unfolds', async () => {
  const c = mount([start('a', 'Running', 0), start('b', 'Done', 1), result('b', 5), start('i', 'Inner', 6, 'a')]);
  const open = (name: string) => [...c.row(name).querySelectorAll<HTMLButtonElement>('button')].filter((b) => b.getAttribute('aria-label') === `Open: ${name}`);
  expect(open('Running')).toHaveLength(1);
  expect(open('Done'), 'after its answer, also when it fits').toHaveLength(1);
  open('Running')[0].click();
  open('Done')[0].click();
  open('Inner')[0].click();
  expect(c.views).toEqual([1, 2, 4]);
  const answered = [...c.row('Done').querySelectorAll('.agent-clamp-text')].at(-1)!;
  answered.dispatchEvent(new Event('scroll'));
  await nextTick();
  expect(answered.classList.contains('cut')).toBe(false);
});
