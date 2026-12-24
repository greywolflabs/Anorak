import {addressOf, facts, story, subInAddress, type SubAgentDetail} from './sub-agent-view.ts';
import {ChatModel, allSteps, chatRows, type AgentEvent} from './chat-model.ts';

const texts: Record<string, string> = {
  agents_sub_agent: 'Sub-agent', agents_steps: '%[1]d step', agents_steps_n: '%[1]d steps', agents_denied: 'denied', agents_state_running: 'running', agents_state_ok: 'done',
  agents_state_failed: 'failed', agents_state_none: 'no answer', agents_in_background: 'in the background', agents_asked_for: '%[1]s, asked for', agents_tokens: '%[1]s tokens', agents_reported: 'As %[1]s reported it',
  agents_started_by: 'Started by %[1]s in turn %[2]d', agents_started_by_sub: 'Started by sub-agent %[1]s', agents_started_by_another: 'Started by another sub-agent', agent_deleted: '%[1]s (deleted)',
};
const at = (s: number) => new Date(Date.parse('2026-12-20T10:00:00Z') + s * 1000).toISOString();
const detail = (row: Partial<SubAgentDetail['sub_agent']> = {}, more: Partial<SubAgentDetail> = {}): SubAgentDetail => ({
  sub_agent: {
    seq: 5, parent_seq: 0, depth: 1, turn: 6, turn_mode: 'build', turn_agent: {id: 1, name: 'Opus 5.5 · high', engine: 'claude', model: 'claude-opus-5-5', effort: 'high'},
    name: 'Map code', type: 'Explore', engine: 'claude', model: 'claude-haiku-4-5', model_source: 'ran', effort: '', background: false,
    status: 'ok', started: at(0), ended: at(482), steps: 41, failed_steps: 0, last_step: '', children: [], ...row,
  },
  asked: {prompt: 'Map it', state: 'given'}, answered: {status: 'ok', output: 'Three places', omitted_bytes: 0}, answer_html: '<p>Three places</p>', ...more,
});
const lines = (d: SubAgentDetail | null, starter = '') => facts(undefined, d, texts, [{name: 'claude', efforts: [], models: [{id: 'claude-haiku-4-5', name: 'Haiku 4.5', efforts: []}]}], Date.parse(at(500)), starter).map((f) => f.text);

test('the facts of a finished one, the engine\'s own numbers marked as the engine\'s', () => {
  expect(lines(detail({tokens: 38000}))).toEqual(['done', 'Sub-agent · Explore', 'Claude · Haiku 4.5', '8m 2s', '41 steps', '38k tokens', 'Started by Opus 5.5 · high in turn 6']);
  const claimed = facts(undefined, detail({steps: 0, steps_claimed: 7, duration_ms: 5000, tokens: 1200}), texts, [], 0, '');
  expect(claimed.filter((f) => f.tip).map((f) => [f.key, f.text, f.tip])).toEqual([
    ['time', '5s', 'As Claude reported it'], ['steps', '7 steps', 'As Claude reported it'], ['tokens', '1k tokens', 'As Claude reported it'],
  ]);
});

test('what is unknown is left out, and a model only asked for says so', () => {
  expect(lines(detail({type: '', model: '', model_source: ''})).slice(1, 3)).toEqual(['Sub-agent', 'Claude']);
  expect(lines(detail({model_source: 'asked'}))[2]).toBe('Claude · Haiku 4.5, asked for');
  expect(lines(detail({status: 'denied', steps: 0}))).toEqual(['denied', 'Sub-agent · Explore', 'Claude · Haiku 4.5', 'Started by Opus 5.5 · high in turn 6']);
  expect(lines(detail({status: 'running', ended: null}))[3]).toBe('8m 20s');
  expect(lines(detail({status: 'unanswered'}))[0]).toBe('no answer');
  expect(lines(detail({status: 'launched', steps: 0})), 'no end seen, so no time').toEqual(['in the background', 'Sub-agent · Explore', 'Claude · Haiku 4.5', '0 steps', 'Started by Opus 5.5 · high in turn 6']);
  expect(lines(null)).toEqual([]);
});

test('one started by another names and opens it', () => {
  expect(facts(undefined, detail({parent_seq: 3}), texts, [], 0, 'Map code').at(-1)).toMatchObject({text: 'Started by sub-agent Map code', opens: 3});
  expect(lines(detail({parent_seq: 3})).at(-1)).toBe('Started by another sub-agent');
});

test('the chat\'s step wins over an older answer of the server, which draws only the same text', () => {
  const model = new ChatModel();
  const ev = (seq: number, kind: string, data: any): AgentEvent => ({seq, kind, time: at(seq), turn: 't', attempt: 'a', actor: {type: 'agent'}, data});
  const call = ev(5, 'tool.call', {call_id: 'a', tool: 'Agent', title: 'Map code', input: {prompt: 'Map it'}, sub_agent: {name: 'Map code', type: 'Explore'}});
  const step = () => allSteps(chatRows(model.items()).flatMap((r) => (r.type === 'work' ? r.steps : []))).find((s) => s.key === 'e5')!;
  model.addEvents([call, ev(6, 'tool.call', {call_id: 'r', tool: 'Read', title: 'a.go', parent: 'a'})]);
  const old = detail({status: 'running', ended: null, steps: 0}, {answered: null, answer_html: ''});
  expect(story(step(), old)).toMatchObject({status: 'running', asked: 'Map it', answer: ''});
  expect(facts(step(), old, texts, [], Date.parse(at(20)), '').map((f) => f.text)).toContain('1 step');
  model.addEvents([ev(7, 'tool.result', {call_id: 'r', status: 'ok'}), ev(8, 'tool.result', {call_id: 'a', status: 'ok', output: 'Three places'})]);
  expect(story(step(), old)).toMatchObject({status: 'ok', answer: 'Three places', html: ''});
  expect(story(step(), detail())).toMatchObject({html: '<p>Three places</p>'});
});

test('the address names one sub-agent, in place of an open file', () => {
  expect(subInAddress('')).toEqual({seq: null, wrong: false});
  expect(subInAddress('?find=x&sub=12')).toEqual({seq: 12, wrong: false});
  for (const sub of ['', '0', '-1', '1.5', 'x', '1e3']) expect(subInAddress(`?sub=${sub}`), sub).toEqual({seq: null, wrong: true});
  expect(addressOf('https://a.example/o/r/agents/1?file=a.go&find=x#agent-e3', 12)).toBe('https://a.example/o/r/agents/1?find=x&sub=12#agent-e3');
  expect(addressOf('https://a.example/o/r/agents/1?sub=12', null)).toBe('https://a.example/o/r/agents/1');
});
