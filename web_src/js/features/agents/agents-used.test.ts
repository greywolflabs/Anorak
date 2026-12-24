import {agentLabel, agentLine, ago, dot, flatten, groups, headline, loadPrevious, mergePrevious, metaLine, minutes, ranFor, stateWord, subAgentName, turnHead, type AgentsUsed, type SubAgent, type UsedAgent} from './agents-used.ts';
import {runOfStep, type ChatRow} from './chat-model.ts';

const usedTexts: Record<string, string> = {
  agents_sub_agent: 'Sub-agent', agents_steps: '%[1]d step', agents_steps_n: '%[1]d steps', agents_failed_after: 'failed after %[1]d step',
  agents_failed_after_n: 'failed after %[1]d steps', agents_denied: 'denied', agents_unanswered: 'no answer: its turn ended', agents_turn: 'Turn %[1]d',
  agents_in_background: 'in the background', agents_state_none: 'no answer', agents_turn_review: 'review', agents_turns: '%[1]d turn', agents_turns_n: '%[1]d turns', agents_reviews: '%[1]d review', agents_reviews_n: '%[1]d reviews',
  agents_signed_off: 'signed off', agents_changes_needed: 'changes needed · %[1]d finding', agents_changes_needed_n: 'changes needed · %[1]d findings',
  agent_deleted: '%[1]s (deleted)',
};
const engineName = (e: string) => ({claude: 'Claude', codex: 'Codex'})[e] ?? e;
const opus = {id: 1, name: 'Opus 5.5 · high', engine: 'claude', model: 'claude-opus-5-5', effort: 'high'};

function sub(seq: number, more: Partial<SubAgent> = {}): SubAgent {
  return {
    seq, parent_seq: 0, depth: 1, turn: 1, turn_mode: 'build', turn_agent: opus, name: `Sub ${seq}`, type: 'Explore', engine: 'claude', model: '', effort: '',
    background: false, status: 'ok', started: '2026-12-20T10:00:00Z', ended: '2026-12-20T10:00:40Z', steps: 4, failed_steps: 0, last_step: '', children: [], ...more,
  };
}
function used(more: Partial<UsedAgent> = {}): UsedAgent {
  return {...opus, model_server: '', roles: ['coding'], turns: 6, worked_seconds: 4320, last_active: '2026-12-20T10:00:00Z', running: false, ...more};
}

test('the folded line counts the running sub-agents, nested ones too, else every agent and sub-agent', () => {
  const u: AgentsUsed = {agents: [used()], sub_agents: {running: [sub(5, {status: 'running', children: [sub(6, {status: 'running', depth: 2})]})], previous: [], previous_total: 0, total: 9}};
  expect(headline(u)).toEqual({working: 2});
  u.sub_agents.running = [];
  expect(headline(u)).toEqual({used: 10});
});

test('a sub-agent another started is a step in, under it', () => {
  const tree = [sub(5, {children: [sub(6, {children: [sub(7)]})]}), sub(8)];
  expect(flatten(tree).map((r) => [r.sa.seq, r.depth])).toEqual([[5, 0], [6, 1], [7, 2], [8, 0]]);
});

test('pages shown all merge under the state\'s newer first page, without doubles, in the server\'s order', () => {
  const stale = sub(10, {turn: 3, children: []});
  const fresh = sub(10, {turn: 3, children: [sub(11)]});
  const merged = mergePrevious([sub(20, {turn: 4}), fresh], [stale, sub(12, {turn: 3}), sub(3, {turn: 1})]);
  expect(merged.map((s) => s.seq)).toEqual([20, 10, 12, 3]);
  expect(merged[1].children).toHaveLength(1);
});

test('previous ones group by turn with a head naming the turn and its agent', () => {
  const g = groups([sub(20, {turn: 6, children: [sub(21)]}), sub(22, {turn: 6}), sub(5, {turn: 5, turn_mode: 'review', turn_agent: {id: 2, name: 'Codex reviewer', engine: 'codex', model: '', effort: ''}})]);
  expect(g.map((x) => [x.turn, x.rows.map((r) => r.sa.seq)])).toEqual([[6, [20, 21, 22]], [5, [5]]]);
  expect(turnHead(g[0], usedTexts, engineName)).toBe('Turn 6 · Opus 5.5 · high');
  expect(turnHead(g[1], usedTexts, engineName)).toBe('Turn 5 · review · Codex reviewer');
});

test('each state has its dot and its line', () => {
  const states = (['running', 'ok', 'error', 'denied', 'unanswered', 'launched'] as const).map((status) => sub(1, {status, steps: 2}));
  expect(states.map(dot)).toEqual(['running', 'ok', 'failed', 'failed', 'none', 'none']);
  expect(states.map((s) => metaLine(s, usedTexts, false))).toEqual([
    'Explore · 2 steps', 'Explore · 2 steps', 'Explore · failed after 2 steps', 'Explore · denied', 'Explore · no answer: its turn ended', 'Explore · in the background',
  ]);
  expect(stateWord(states[4], usedTexts)).toBe('no answer');
  expect(stateWord(states[5], usedTexts)).toBe('in the background');
  expect(metaLine(sub(1, {status: 'running', steps: 1}), usedTexts, true)).toBe('Sub-agent · Explore · 1 step');
  expect(metaLine(sub(1, {type: '', steps: 0, steps_claimed: 12}), usedTexts, false)).toBe('12 steps'); // the engine's count when the journal has none
  expect(subAgentName(sub(1, {name: ''}), usedTexts)).toBe('Sub-agent'); // left out by the size limit
});

test('how long one ran: counting up while it runs, the engine\'s report, else its start to its end', () => {
  const now = Date.parse('2026-12-20T10:02:14Z');
  expect(ranFor(sub(1, {status: 'running', ended: null}), now)).toBe(134000);
  expect(ranFor(sub(1, {duration_ms: 482000}), now)).toBe(482000);
  expect(ranFor(sub(1), now)).toBe(40000);
  expect([ago(30000), ago(21 * 60000), ago(70 * 60000), ago(50 * 3600000)]).toEqual(['30s', '21m', '1h', '2d']);
  expect([minutes(12000), minutes(482000), minutes(4320000)]).toEqual(['12s', '8m', '1h 12m']);
});

test('an agent\'s line: turns and time, a reviewer\'s reviews and last answer, deleted and one-off agents named as the chat does', () => {
  expect(agentLine(used(), usedTexts, engineName, 4320)).toBe('Claude · 6 turns · 1h 12m');
  const reviewer = used({id: 2, engine: 'codex', roles: ['reviewer'], turns: 2, reviews: 2, verdict: 'sign_off'});
  expect(agentLine(reviewer, usedTexts, engineName, 60)).toBe('Codex · 2 reviews · signed off');
  expect(agentLine({...reviewer, roles: ['coding', 'reviewer'], reviews: 1, verdict: 'changes_needed', findings: 3}, usedTexts, engineName, 60)).toBe('Codex · 2 turns · 1m · 1 review · changes needed · 3 findings');
  expect(agentLine({...reviewer, reviews: 0, verdict: undefined}, usedTexts, engineName, 60)).toBe('Codex · 2 turns · 1m'); // no answer yet
  expect(agentLabel({...opus, deleted: true}, usedTexts, engineName)).toBe('Opus 5.5 · high (deleted)');
  expect(agentLabel({name: '', engine: 'codex', model: '', effort: ''}, usedTexts, engineName)).toBe('Codex');
  expect(agentLabel({name: '', engine: 'claude', model: 'claude-sonnet-5-5', effort: 'low'}, usedTexts, engineName)).toBe('claude-sonnet-5-5 · low');
});

function pages(answers: Array<{total: number, tops: SubAgent[]}>) {
  const asked: string[] = [];
  const get = (url: string) => {
    asked.push(url);
    const a = answers.shift()!;
    return Promise.resolve(Response.json({agents: [], sub_agents: {running: [], previous: a.tops, previous_total: a.total, total: a.total}}, {headers: {'X-Total-Count': String(a.total)}}));
  };
  return {get, asked};
}

test('Show all reads every page, and starts over when one ended between two pages', async () => {
  const p = pages([{total: 3, tops: [sub(9), sub(8)]}, {total: 4, tops: [sub(8), sub(7)]}, {total: 4, tops: [sub(10), sub(9)]}, {total: 4, tops: [sub(8), sub(7)]}]);
  const tops = await loadPrevious(p.get, '/o/r/agents/1/agents', 2);
  expect(tops!.map((s) => s.seq)).toEqual([10, 9, 8, 7]);
  expect(p.asked).toEqual(['/o/r/agents/1/agents?page=1&limit=2', '/o/r/agents/1/agents?page=2&limit=2', '/o/r/agents/1/agents?page=1&limit=2', '/o/r/agents/1/agents?page=2&limit=2']);
  const moving = pages([{total: 3, tops: [sub(1), sub(2)]}, {total: 4, tops: []}, {total: 4, tops: [sub(1), sub(2)]}, {total: 5, tops: []}]);
  expect(await loadPrevious(moving.get, '/u', 2, 2)).toBeNull(); // never held still
});

test('a sub-agent\'s call is found in the work run it is a step of', () => {
  const rows = [{type: 'user', key: 'e1'}, {type: 'work', key: 'w1', steps: [{key: 'e2'}, {key: 'e3'}]}] as unknown as ChatRow[];
  expect([runOfStep(rows, 'e3'), runOfStep(rows, 'e1'), runOfStep(rows, 'e9')]).toEqual([1, 0, -1]);
});
