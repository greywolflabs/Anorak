import {contextTurns, sessionDetail, sessionLine, splitContext} from './context-model.ts';
import type {AgentEvent} from './chat-model.ts';

const ev = (seq: number, kind: string, turn: string, data?: any): AgentEvent => ({seq, kind, turn, time: '', actor: {type: 'runner'}, data});

test('contextTurns', () => {
  const turns = contextTurns([
    ev(1, 'turn.started', 't1'),
    ev(2, 'context.loaded', 't1', {items: [
      {kind: 'instructions', path: 'AGENTS.md', scope: 'repo', confirmed: true, reason: 'session_start', order: 1},
      {kind: 'skill', scope: 'user', count: 7},
      {kind: 'skill', name: 'release', scope: 'repo'},
      {kind: 'mcp', name: 'github', scope: 'user', status: 'connected', confirmed: true},
      {kind: 'tasks_snapshot', count: 30, left_out: 4},
      {kind: 'unknown'},
    ]}),
    ev(3, 'turn.started', 't2'),
    ev(4, 'context.loaded', 't2', {items: [{kind: 'instructions', path: 'CLAUDE.md', confirmed: false}]}),
    ev(5, 'context.loaded', 't2', {items: [ // a second attempt of the turn
      {kind: 'instructions', path: 'CLAUDE.md', confirmed: true},
      {kind: 'task_conversation', task: 12, from_seq: 40, to_seq: 88, confirmed: true},
    ]}),
    ev(6, 'turn.started', 't3'), // reported nothing
  ]);
  expect(turns.map((t) => [t.turn, t.number])).toEqual([['t1', 1], ['t2', 2]]);
  const [first, second] = turns;
  expect(first.groups.instructions.map((r) => [r.path, r.scope, r.loaded, r.reason])).toEqual([['AGENTS.md', 'repo', true, 'session_start']]);
  expect(first.groups.skills.map((r) => [r.name, r.count])).toEqual([['release', 0], ['', 7]]); // the named first
  expect(first.groups.mcp[0]).toMatchObject({name: 'github', status: 'connected', loaded: true});
  expect(first.groups.tasks[0]).toMatchObject({kind: 'tasks_snapshot', count: 30, leftOut: 4});
  expect(second.groups.instructions).toHaveLength(1);
  expect(second.groups.instructions[0].loaded).toBe(true);
  expect(second.groups.tasks[0]).toMatchObject({task: 12, fromSeq: 40, toSeq: 88});
});

test('contextTurns: the earlier turns the replay gave as a summary or left out', () => {
  const [turn] = contextTurns([
    ev(1, 'turn.started', 't1'),
    ev(9, 'context.loaded', 't1', {items: [
      {kind: 'history_left_out', from_seq: 2, to_seq: 4, from_turn: 1, to_turn: 1},
      {kind: 'history_summary', from_seq: 5, to_seq: 40, from_turn: 2, to_turn: 14, summary_seq: 60},
    ]}),
    ev(10, 'context.loaded', 't1', {items: [{kind: 'history_summary', from_seq: 5, to_seq: 40, from_turn: 2, to_turn: 14, summary_seq: 60}]}), // a second attempt
  ]);
  expect(turn.groups.history.map((r) => [r.kind, r.fromTurn, r.toTurn, r.summarySeq])).toEqual([['history_left_out', 1, 1, 0], ['history_summary', 2, 14, 60]]);
  const split = splitContext(turn);
  expect(split.main.history).toHaveLength(2);
  expect(split.loaded).toBe(0); // given, not loaded
});

test('contextTurns counts', () => {
  const counted = (attempt: string, count: number): AgentEvent => ({...ev(0, 'context.loaded', 't1', {items: [{kind: 'skill', scope: 'user', count}]}), attempt});
  const [turn] = contextTurns([
    ev(1, 'turn.started', 't1'),
    counted('a1', 40), counted('a1', 30), // one attempt's chunks hold different items
    counted('a2', 50), // another attempt reports them again
    ev(2, 'context.loaded', 't1', {items: [{kind: 'constructor'}, {kind: 'toString'}]}),
  ]);
  expect(turn.groups.skills.map((r) => r.count)).toEqual([70]);
});

test('splitContext', () => {
  const [turn] = contextTurns([
    ev(1, 'turn.started', 't1'),
    ev(2, 'context.loaded', 't1', {items: [
      {kind: 'instructions', path: 'AGENTS.md', confirmed: true},
      {kind: 'skill', name: 'release', scope: 'user'},
      {kind: 'skill', name: 'deploy', scope: 'plugin'},
      {kind: 'skill', scope: 'user', count: 5, confirmed: true},
      {kind: 'plugin', scope: 'user', count: 2},
      {kind: 'mcp', name: 'github', status: 'connected'},
      {kind: 'mcp', name: 'jira', status: 'failed', confirmed: true},
      {kind: 'mcp', name: 'docs', status: 'connected', confirmed: true},
      {kind: 'task_conversation', task: 3, from_seq: 1, to_seq: 9, confirmed: true},
      {kind: 'tasks_snapshot', count: 30},
      {kind: 'issue', issue: 4},
      {kind: 'issue', issue: 9},
    ]}),
    ev(3, 'context.loaded', 't1', {items: [{kind: 'issue', issue: 4}]}), // another attempt gives it again
  ]);
  const split = splitContext(turn);
  expect(split.main.instructions.map((r) => r.path)).toEqual(['AGENTS.md']);
  expect(split.main.skills.map((r) => r.count)).toEqual([5]); // a count isn't named, so it stays
  expect(split.main.plugins.map((r) => r.count)).toEqual([2]);
  expect(split.atHand.skills.map((r) => r.name)).toEqual(['release', 'deploy']);
  expect(split.main.mcp.map((r) => r.name)).toEqual(['jira', 'docs']); // one that failed matters
  expect(split.atHand.mcp.map((r) => r.name)).toEqual(['github']);
  expect(split.main.tasks).toHaveLength(2);
  expect(split.main.issues.map((r) => r.issue)).toEqual([4, 9]); // given, so never folded away
  expect([split.loaded, split.atHandCount]).toEqual([2, 3]); // AGENTS.md and docs: not counts, tasks or a failed server
});

test('contextTurns: how the session started, and its compactions', () => {
  const texts: Record<string, string> = {
    context_session_continued: 'Continued its session', context_session_new: 'New session', context_session_shortened: 'Shortened its session',
    context_session_shortened_at: 'at %[1]s tokens', context_session_continued_title: 'Continued.', context_session_new_title: 'New.',
    context_session_new_why_title: 'New: %[1]s', context_session_shortened_title: 'Shortened.', context_session_shortened_at_title: 'Shortened at %[1]s.',
    context_session_why_unfinished: "the last message didn't finish", context_session_why_engine: 'switched to %[1]s', context_session_why_pause: 'after a long pause',
  };
  const engineName = (e: string) => ({codex: 'Codex'})[e] ?? e;
  const turns = contextTurns([
    ev(1, 'turn.started', 't1', {identity: {engine: 'claude'}}),
    ev(2, 'context.loaded', 't1', {items: [{kind: 'session', reason: 'new', why: ['first']}, {kind: 'tasks_snapshot', count: 6}]}),
    ev(3, 'turn.started', 't2', {identity: {engine: 'claude'}}),
    ev(4, 'context.loaded', 't2', {items: [{kind: 'session', reason: 'continued'}, {kind: 'tasks_snapshot', count: 6, reason: 'kept'}, {kind: 'issue', issue: 17, reason: 'kept'}]}),
    ev(5, 'context.loaded', 't2', {items: [{kind: 'compaction', trigger: 'auto', before_tokens: 967_000, after_tokens: 31_000}]}),
    ev(6, 'turn.started', 't3', {identity: {engine: 'codex'}}),
    ev(7, 'context.loaded', 't3', {items: [{kind: 'session', reason: 'continued'}, {kind: 'tasks_snapshot', count: 6, reason: 'kept'}]}),
    ev(8, 'context.loaded', 't3', {items: [ // a second attempt started over
      {kind: 'session', reason: 'new', why: ['unfinished', 'engine', 'later_code']},
      {kind: 'history_summary', from_seq: 2, to_seq: 3, from_turn: 1, to_turn: 1, summary_seq: 4},
      {kind: 'tasks_snapshot', count: 6},
    ]}),
    ev(9, 'context.loaded', 't3', {items: [{kind: 'compaction'}]}),
    ev(10, 'turn.started', 't4'), // an older host's, or the switch off
    ev(11, 'context.loaded', 't4', {items: [{kind: 'tasks_snapshot', count: 6}]}),
  ]);
  const [first, continued, again, older] = turns;
  expect(sessionLine(first, texts, engineName)).toEqual({line: 'New session', title: 'New.'});
  expect(first.groups.tasks[0].reason).toBe('');

  expect(continued.groups.history.map((r) => r.kind)).toEqual(['session', 'compaction']);
  expect(sessionLine(continued, texts, engineName)).toEqual({line: 'Continued its session · Shortened its session', title: 'Continued.\nShortened at 967k.'});
  expect(sessionDetail(continued.groups.history[1], continued, texts, engineName)).toBe('at 967k tokens');
  expect([continued.groups.tasks[0].reason, continued.groups.issues[0].reason]).toEqual(['kept', 'kept']);
  const split = splitContext(continued);
  expect([split.main.history.length, split.loaded, split.atHandCount]).toEqual([2, 0, 0]);

  expect(again.groups.history.map((r) => r.kind)).toEqual(['session', 'compaction', 'history_summary']); // the latest attempt's, first
  expect(sessionLine(again, texts, engineName)).toEqual({
    line: "New session · the last message didn't finish · Shortened its session",
    title: "New: the last message didn't finish, switched to Codex\nShortened.", // a later host's code left out
  });
  expect(sessionDetail(again.groups.history[0], again, texts, engineName)).toBe("the last message didn't finish, switched to Codex");
  expect(again.groups.tasks[0].reason).toBe(''); // the latest attempt gave the task list again

  expect(sessionLine(older, texts, engineName)).toBeNull();
  expect(sessionLine(undefined, texts, engineName)).toBeNull();
});
