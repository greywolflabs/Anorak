import replyVectors from './suggested-replies.vectors.json' with {type: 'json'};
import {ChatModel, agentName, approvalCalls, askedBy, askedMode, allSteps, chatRows, failedLine, firstShownRow, latestStep, memorySteps, runOfStep, runningCall, runningSubAgents, stepCount, turnsShown, shortPath, statusView, suggestedReplies, toolKind, type AgentEvent, type ChatRow, type WorkStep, inReviewLoop, reviewFindings} from './chat-model.ts';

let seq = 0;
function ev(kind: string, data: any = {}, more: Partial<AgentEvent> = {}): AgentEvent {
  seq++;
  return {seq, id: `id${seq}`, kind, time: '2026-11-21T10:00:00Z', attempt: 'a1', actor: {type: 'agent'}, data, ...more};
}
function delta(kind: string, text: string, offset: number, after: number, callId?: string): AgentEvent {
  return {kind, time: '', stream: 'a1', offset, after, actor: {type: 'agent'}, data: {text, ...(callId && {call_id: callId})}};
}

beforeEach(() => {
  seq = 0;
});

test('durable events show once, in order', () => {
  const m = new ChatModel();
  const created = ev('task.created', {text: 'plan it'}, {actor: {type: 'user', user_id: 2}});
  const started = ev('turn.started');
  const said = ev('message.agent', {text: 'Here is a plan'});
  expect(m.addEvents([created, started, said])).toBe(true);
  expect(m.addEvents([said])).toBe(false);
  expect(m.head).toBe(3);
  expect(m.items().map((i) => i.type)).toEqual(['user', 'agent']); // turn.started is bookkeeping
  expect(m.items()[0], 'by its event, which the page\'s drawn text is keyed by').toMatchObject({id: 'id1', mode: 'plan', attachments: []});
  const building = new ChatModel();
  const logo = {id: 'u1', name: 'logo.png', size: 3};
  building.addEvents([ev('task.created', {text: 'build it', mode: 'build', attachments: [logo]})]);
  expect(building.items()[0], 'a task can start building, with files').toMatchObject({mode: 'build', attachments: [logo]});
});

test('completed turns show when the reported effort differs from the requested effort', () => {
  const model = new ChatModel();
  for (const [turn, requested, reported] of [['t1', 'ultra', 'medium'], ['t2', 'medium', 'medium'], ['t3', 'high', ''], ['t4', '', 'medium']]) {
    model.addEvents([
      ev('turn.started', {identity: {effort_requested: requested}}, {turn}),
      ev('turn.completed', {claims: {effort_reported: reported}}, {turn}),
    ]);
  }
  expect(model.items()).toMatchObject([{type: 'system', kind: 'effort_changed', data: {requested: 'ultra', reported: 'medium'}}]);
});

test('a memory save names its note: the shared note only when its x.memory.shared names the call', () => {
  const m = new ChatModel();
  const shared = {action: 'add', added: ['Run e2e before every push.'], removed: [], commit: 'c0ffee', by: 2};
  m.addEvents([
    ev('tool.call', {call_id: 'm1', tool: 'mcp__anorak__memory', input: {action: 'add', note: 'repo'}}),
    ev('tool.result', {call_id: 'm1', status: 'ok', output: '{"changed":true,"gauge":"REPO 1% — 26/5,000"}'}),
    ev('tool.call', {call_id: 'm2', tool: 'memory', input: {action: 'add', note: 'mine', content: 'One-line summary.'}}),
    ev('tool.result', {call_id: 'm2', status: 'ok', output: '{}'}),
    ev('tool.call', {call_id: 'm3', tool: 'memory', input: {action: 'add', note: 'repo'}}), // an older host's: neutral
    ev('tool.result', {call_id: 'm3', status: 'ok', output: '{}'}),
    ev('tool.call', {call_id: 'm4', tool: 'memory', input: {action: 'read', note: 'mine'}}),
    ev('tool.result', {call_id: 'm4', status: 'ok', output: '{}'}),
    ev('x.memory.shared', {...shared, call: 'm1'}, {actor: {type: 'system'}}), // after its result, as it may land
    ev('memory.reviewed', {note: 'repo', action: 'add'}, {id: 'rev1', actor: {type: 'system'}}),
    ev('x.memory.shared', {...shared, review: true, call: 'rev1'}, {actor: {type: 'system'}}),
    ev('x.memory.shared', {...shared, call: 'gone'}, {actor: {type: 'system'}}),
  ]);
  const items = m.items();
  const tool = (id: string) => items.find((i) => i.type === 'tool' && i.callId === id) as Extract<typeof items[number], {type: 'tool'}>;
  expect(tool('m1').memory).toEqual({note: 'repo', added: ['Run e2e before every push.'], removed: [], commit: 'c0ffee'});
  expect(tool('m2').memory).toEqual({note: 'mine', added: ['One-line summary.'], removed: [], commit: ''});
  expect(tool('m3').memory).toBeUndefined();
  expect(tool('m4').memory).toBeUndefined();
  expect(items.filter((i) => i.type === 'system').map((i) => i.type === 'system' && i.kind)).toEqual(['memory.reviewed', 'x.memory.shared']); // the unjoined one keeps its line
  expect(items.find((i) => i.type === 'system' && i.kind === 'memory.reviewed')).toMatchObject({data: {shared: {note: 'repo', added: ['Run e2e before every push.']}}});
});

test('live text streams until the durable event replaces it, never older than the head', () => {
  const m = new ChatModel();
  m.addEvents([ev('task.created', {text: 'go'})]);
  expect(m.addDelta(delta('delta.message', 'Hel', 0, 1))).toBe(true);
  expect(m.addDelta(delta('delta.message', 'lo', 1, 1))).toBe(true);
  expect(m.addDelta(delta('delta.message', 'lo', 1, 1))).toBe(false); // seen
  expect(m.items().at(-1)).toMatchObject({type: 'streaming', kind: 'message', text: 'Hello'});
  m.addEvents([ev('message.agent', {text: 'Hello'})]);
  expect(m.items().map((i) => i.type)).toEqual(['user', 'agent']);
  expect(m.addDelta(delta('delta.message', 'old', 2, 1))).toBe(false); // sent before the head the chat has
});

test('a tool call pairs with its result, showing output as it streams', () => {
  const m = new ChatModel();
  m.addEvents([ev('tool.call', {call_id: 'c1', tool: 'Bash', title: 'Ran pnpm test', input: {command: 'pnpm test'}})]);
  m.addDelta(delta('delta.tool_output', '3 passed', 0, 1, 'c1'));
  expect(m.items()[0]).toMatchObject({type: 'tool', title: 'Ran pnpm test', status: '', output: '3 passed'});
  m.addEvents([ev('tool.result', {call_id: 'c1', status: 'ok', output: '42 passed', omitted_bytes: 10})]);
  expect(m.items()).toEqual([expect.objectContaining({type: 'tool', status: 'ok', output: '42 passed', omitted: 10})]);
});

test('plans, their approval, and approval prompts follow their later events', () => {
  const m = new ChatModel();
  m.addEvents([
    ev('plan.revised', {revision_id: 'r1', number: 1, text: '1. one'}),
    ev('plan.revised', {revision_id: 'r2', number: 2, text: '1. two', based_on: 'r1'}, {actor: {type: 'user', user_id: 2}}),
    ev('plan.approved', {revision_id: 'r2', number: 2, branch: 'task/1-two'}, {actor: {type: 'user', user_id: 2}}),
    ev('approval.requested', {request_id: 'q1', tool: 'Bash', summary: 'pnpm add x', options: ['allow_once', 'deny']}),
    ev('approval.requested', {request_id: 'q2', tool: 'Bash', summary: 'rm -rf build'}),
    ev('approval.requested', {request_id: 'q3', tool: 'ask_permission', summary: 'Delete repository tj/old', permission: {group: 'delete', sentence: 'Delete repository tj/old'}}),
    ev('approval.answered', {request_id: 'q1', decision: 'allow_once'}),
    ev('approval.voided', {request_id: 'q2', reason: 'stopped'}),
    ev('approval.voided', {request_id: 'q1', reason: 'given_up'}),
  ]);
  const [first, second, answered, voided, asked] = m.items();
  expect(first).toMatchObject({type: 'plan', latest: false, approvedBy: 0});
  expect(second).toMatchObject({type: 'plan', latest: true, approvedBy: 2, branch: 'task/1-two'});
  expect(answered).toMatchObject({type: 'approval', state: 'answered', decision: 'allow_once'});
  expect(voided).toMatchObject({type: 'approval', state: 'voided', reason: 'stopped', permission: null});
  expect(asked).toMatchObject({type: 'approval', state: 'pending', permission: {group: 'delete', sentence: 'Delete repository tj/old'}});
});

test("an agent's plan drops its own repeated message, only in its exchange", () => {
  const m = new ChatModel();
  const driver = {actor: {type: 'user', user_id: 2}};
  m.addEvents([
    ev('message.user', {text: 'what is it?', mode: 'plan'}, driver),
    ev('message.agent', {text: '1. one'}),
    ev('message.user', {text: 'plan it', mode: 'plan'}, driver),
    ev('message.agent', {text: 'Steps:\n1. two'}),
    ev('message.agent', {text: 'Steps:\n1. two'}), // sent again by a resumed attempt
    ev('plan.revised', {revision_id: 'r1', number: 1, text: '1. one'}),
    ev('plan.revised', {revision_id: 'r2', number: 2, text: 'Steps:\n1. two\n'}),
    ev('message.user', {text: 'edit it', mode: 'plan'}, driver),
    ev('message.agent', {text: '1. three'}),
    ev('plan.revised', {revision_id: 'r3', number: 3, text: '1. three'}, driver),
  ]);
  expect(m.items().map((i) => i.type)).toEqual(['user', 'agent', 'user', 'plan', 'plan', 'user', 'agent', 'plan']);
});

test('a plan lists its steps, also when set_steps came after the revision', () => {
  const m = new ChatModel();
  m.addEvents([
    ev('plan.revised', {revision_id: 'r1', number: 1, text: 'one', steps: [{title: 'A'}, {title: 'B'}]}),
    ev('plan.revised', {revision_id: 'r2', number: 2, text: 'two'}),
    ev('turn.completed', {plan_revision: 'r2', steps: [{title: 'C', text: 'c'}, {title: 'D'}]}),
  ]);
  const [first, second] = m.items();
  expect(first).toMatchObject({type: 'plan', steps: [{title: 'A'}, {title: 'B'}]});
  expect(second).toMatchObject({type: 'plan', steps: [{title: 'C', text: 'c'}, {title: 'D'}]});
});

test('the composer keeps the mode the latest turn asked for', () => {
  const driver = {actor: {type: 'user', user_id: 2}};
  expect(askedMode([])).toBe('plan');
  expect(askedMode([ev('task.created', {text: 'go'}, driver)])).toBe('plan');
  expect(askedMode([ev('task.created', {text: 'go', mode: 'build'}, driver)])).toBe('build');
  const approved = [ev('task.created', {text: 'go'}, driver), ev('plan.revised', {revision_id: 'r1'}), ev('plan.approved', {revision_id: 'r1'}, driver)];
  expect(askedMode(approved)).toBe('build');
  expect(askedMode([...approved, ev('message.user', {text: 'plan the rest', mode: 'plan'}, driver), ev('plan.revised', {revision_id: 'r2'})]),
    'a task that built and planned again keeps planning').toBe('plan');
});

test('lines of their own, and nothing for bookkeeping or what another issue shows', () => {
  const m = new ChatModel();
  m.addEvents([
    ev('comment', {text: 'looks good'}, {actor: {type: 'user', user_id: 4}}),
    ev('checkpoint', {sha: 'a1b2c3d4', branch: 'task/1-x', adopted: true}),
    ev('context.loaded', {items: []}),
    ev('turn.failed', {reason: 'engine_error', retryable: false}),
    ev('command.noop', {operation: 'stop'}),
    ev('x.lint.reported', {count: 2}),
    ev('task.settings', {engine: 'claude', model: 'sonnet', effort: ''}, {actor: {type: 'user', user_id: 4}}),
    ev('memory.reviewed', {note: 'user', action: 'add', entry: 'Prefers small PRs.'}, {actor: {type: 'system'}}),
    ev('task.renamed', {title: 'Dark mode'}, {actor: {type: 'user', user_id: 4}}),
    ev('task.renamed', {title: 'Dark mode toggle'}, {actor: {type: 'system'}}),
  ]);
  expect(m.items().map((i) => (i.type === 'system' ? i.kind : i.type))).toEqual(['comment', 'checkpoint', 'turn.failed', 'x.lint.reported', 'task.settings', 'memory.reviewed', 'task.renamed']);
  expect(m.items()[1]).toMatchObject({sha: 'a1b2c3d4', adopted: true});
  expect(m.items()[0]).toMatchObject({id: 'id1', text: 'looks good'});
});

test('a failed turn says why in words for the workspace reasons, the blocked one with its cause', () => {
  const texts = {failed_workspace_busy: 'Busy.', failed_workspace_blocked: 'Blocked: %[1]s.', blocked_unattributed: 'nobody owns it', blocked_unknown: 'something', failed_engine_detail: 'The host says: %[1]s'};
  expect(failedLine(texts, {reason: 'engine_failed', detail: 'a $& b'}), 'to the turn\'s person and site admins').toBe('The host says: a $& b');
  expect(failedLine(texts, {reason: 'engine_failed'}), 'anyone else').toBe('');
  expect(failedLine(texts, {reason: 'workspace_busy'})).toBe('Busy.');
  expect(failedLine(texts, {reason: 'workspace_blocked', blocker: 'unattributed'})).toBe('Blocked: nobody owns it.');
  expect(failedLine(texts, {reason: 'workspace_blocked'}), 'an older host names no cause').toBe('Blocked: something.');
  expect(failedLine(texts, {reason: 'workspace_blocked', blocker: 'spool_full'})).toBe('Blocked: something.');
  expect(failedLine(texts, {reason: 'engine_error'}), 'other reasons keep their code').toBe('');
  const m = new ChatModel();
  m.addEvents([ev('turn.failed', {reason: 'workspace_blocked', blocker: 'unattributed'}, {turn: 't1'})]);
  expect(m.items()[0]).toMatchObject({kind: 'turn.failed', data: {reason: 'workspace_blocked', turn: 't1'}});
});

test('a turn whose model server stopped answering is one banner when it moved to the next agent, else a line', () => {
  const system = {actor: {type: 'system' as const}};
  const local = {id: 3, name: 'Local', engine: 'claude', model: 'qwen3-coder:30b'};
  const sonnet = {id: 4, name: 'Sonnet', engine: 'claude', model: 'sonnet'};
  const onServer = (turn: string, mode: string, more = {}) => ev('turn.started', {mode, identity: {agent: local, model_server: 'home-ollama'}, ...more}, {...system, turn});
  const failed = (turn: string) => ev('turn.failed', {reason: 'model_server_unreachable', retryable: true}, {actor: {type: 'runner'}, turn});
  const m = new ChatModel();
  m.addEvents([
    onServer('t1', 'build'), failed('t1'),
    ev('approval.voided', {request_id: 'r1', reason: 'failed'}, system),
    ev('task.resumed', {}, {...system, turn: 't2'}),
    ev('task.settings', {engine: 'claude', model: 'sonnet', agent: sonnet}, system),
    ev('turn.started', {mode: 'build', identity: {agent: sonnet, fallback: {from_turn: 't1', from: local, server: 'home-ollama', server_source: 'own', reason: 'model_server_unreachable', tried: [3]}}}, {...system, turn: 't2'}),
  ]);
  expect(m.items()).toMatchObject([{type: 'system', kind: 'turn.fallback', data: {from_turn: 't1', server: 'home-ollama', to: {name: 'Sonnet'}}}]);

  const left = new ChatModel();
  left.addEvents([onServer('t1', 'plan'), failed('t1'), onServer('t2', 'review', {review: {index: 0}}), failed('t2')]);
  expect(left.items().map((i) => i.type === 'system' && i.data)).toMatchObject([
    {server: 'home-ollama', none_left: true},
    {server: 'home-ollama', none_left: false}, // a review turn doesn't move
  ]);
});

test('a history summary is a line in the turn that wrote it, saying when it took in an earlier one', () => {
  const m = new ChatModel();
  m.addEvents([
    ev('history.summarized', {text: 'one', from_seq: 3, to_seq: 40, from_turn: 1, to_turn: 4, model: 'm'}, {actor: {type: 'runner'}}),
    ev('history.summarized', {text: 'two', from_seq: 3, to_seq: 90, from_turn: 1, to_turn: 9, model: 'm'}, {actor: {type: 'runner'}}),
    ev('history.summarized', {text: 'three', from_seq: 120, to_seq: 200, from_turn: 12, to_turn: 15, model: 'm'}, {actor: {type: 'runner'}}),
  ]);
  expect(m.items().map((i) => i.type === 'system' && [i.kind, i.data.text, i.data.folds])).toEqual([
    ['history.summarized', 'one', false],
    ['history.summarized', 'two', true],
    ['history.summarized', 'three', false], // the previous one was too big to take in
  ]);
});

test('issue links and made issues as lines, a change of closes as its own, and nothing for an issue the reader cannot read', () => {
  const m = new ChatModel();
  const user = {actor: {type: 'user', user_id: 2}};
  m.addEvents([
    ev('task.created', {text: 'fix it', issues: [{issue_id: 7, closes: true}]}, user),
    ev('issue.linked', {issue_id: 7, closes: false}, user),
    ev('issue.linked', {issue_id: 8, closes: true}, user),
    ev('issue.linked', {}, user),
    ev('issue.linked', {issue_id: 7, closes: true}, user),
    ev('issue.unlinked', {}, user),
    ev('issue.unlinked', {issue_id: 8, reason: 'transferred'}, {actor: {type: 'system'}}),
    ev('issue.linked', {issue_id: 8, closes: true}, user),
    ev('issue.created', {issue_id: 9, kind: 'tool', closes: false}, {actor: {type: 'system'}}),
    ev('issue.created', {}, {actor: {type: 'system'}}),
    ev('issue.linked', {issue_id: 9, closes: true}, user),
  ]);
  const lines = m.items().filter((i) => i.type === 'system').map((i) => [i.kind, i.data.issue_id, i.data.change ?? i.data.reason ?? i.data.kind]);
  expect(lines).toEqual([
    ['issue.linked', 7, 'closes_off'],
    ['issue.linked', 8, 'linked'],
    ['issue.linked', 7, 'closes_on'],
    ['issue.unlinked', 8, 'transferred'],
    ['issue.linked', 8, 'linked'],
    ['issue.created', 9, 'tool'],
    ['issue.linked', 9, 'closes_on'], // the made issue's link was Refs
  ]);
});

test('a lease that ends, or a new attempt, ends every live text; a completed turn its own', () => {
  for (const ending of ['task.stopped', 'lease.lost', 'task.takeover', 'task.closed', 'turn.failed', 'attempt.started']) {
    seq = 0;
    const m = new ChatModel();
    m.addEvents([ev('task.created', {text: 'go'})]);
    m.addDelta(delta('delta.message', 'Reading the repo', 0, 1));
    m.addEvents([ev(ending, {}, {attempt: undefined})]);
    expect(m.items().some((i) => i.type === 'streaming'), ending).toBe(false);
  }
  seq = 0;
  const m = new ChatModel();
  m.addEvents([ev('task.created', {text: 'go'})]);
  m.addDelta(delta('delta.thinking', 'hmm', 0, 1));
  m.addEvents([ev('turn.completed')]);
  expect(m.items().map((i) => i.type)).toEqual(['user']);
});

test('streaming text reuses the items of the events, which only new events rebuild', () => {
  const m = new ChatModel();
  m.addEvents([ev('task.created', {text: 'go'}), ev('tool.call', {call_id: 'c1', title: 't'})]);
  const before = m.items();
  m.addDelta(delta('delta.message', 'Hel', 0, 2));
  const after = m.items();
  expect(after[0]).toBe(before[0]);
  expect(after.at(-1)).toMatchObject({type: 'streaming', text: 'Hel'});
});

test('suggestedReplies come from the latest completed turn, until the driver answers', () => {
  const suggest = (replies: unknown, tool = 'mcp__anorak__suggest_replies') => ev('tool.call', {call_id: 'c', tool, input: {replies}});
  const done = ev('turn.completed', {});
  expect(suggestedReplies([suggest(['Yes, close it', ' ', 'No']), done]).replies).toEqual(['Yes, close it', 'No']);
  expect(suggestedReplies([suggest(['a', 'b', 'c', 'd'], 'suggest_replies'), done]).replies).toEqual(['a', 'b', 'c']);
  expect(suggestedReplies([suggest(['Yes'])]).replies).toEqual([]); // the turn still runs
  expect(suggestedReplies([suggest(['Yes']), done, ev('message.user', {text: 'Yes'})]).replies).toEqual([]);
  expect(suggestedReplies([suggest('Yes'), done]).replies).toEqual([]);
  expect(suggestedReplies([suggest(['Yes', 'Yes', 'x'.repeat(200)]), done]).replies).toEqual(['Yes', 'x'.repeat(120)]);
  expect(suggestedReplies([suggest(['Yes']), ev('turn.failed', {reason: 'x'})]).replies).toEqual([]);
  expect(suggestedReplies([suggest(['Yes']), done, ev('task.takeover', {})]).replies).toEqual([]);
  expect(suggestedReplies([suggest(['Yes'], 'mcp__github__suggest_replies'), done]).replies).toEqual([]); // only the runner's
  const clash = ev('x.project.unsaved', {reason: 'clash', paths: ['plan.md']});
  expect(suggestedReplies([clash, done], 'Merge them').replies).toEqual(['Merge them']);
  expect(suggestedReplies([clash], 'Merge them').replies).toEqual([]); // the turn still runs
  expect(suggestedReplies([clash, done, ev('message.user', {text: 'Merge them'})], 'Merge them').replies).toEqual([]);
  expect(suggestedReplies([ev('x.project.unsaved', {reason: 'busy'}), done], 'Merge them').replies).toEqual([]); // saves with the next turn by itself
  const first = suggest(['Yes']);
  const again = suggest(['Yes']);
  expect(suggestedReplies([first, done]).seq).toBe(first.seq);
  expect(suggestedReplies([first, done, ev('message.user', {text: 'Yes'}), again, ev('turn.completed', {})]).seq).toBe(again.seq); // the same replies from a later turn are new ones
  expect(suggestedReplies([first]).seq).toBe(0);
  const model = new ChatModel();
  model.addEvents([suggest(['Yes']), ev('turn.completed', {})]);
  expect(model.items().some((i) => i.type === 'tool')).toBe(false); // not shown as a tool
});

test('the review loop: whether it runs, and the findings to send back', () => {
  const started = (data: any) => ev('turn.started', data, {actor: {type: 'system'}});
  expect(inReviewLoop([started({mode: 'build'})])).toBe(false);
  expect(inReviewLoop([started({mode: 'review'})])).toBe(true);
  expect(inReviewLoop([started({mode: 'build', fix: {round: 1, findings: 1}}), ev('message.agent', {text: 'x'})])).toBe(true);
  expect(reviewFindings([ev('review.completed', {verdict: 'changes_needed', summary: 's', findings: [{severity: 'high', file: 'a.go', line: 3, text: 'nil map'}, {severity: 'low', text: 'typo'}]})]))
    .toBe('1. [high] a.go:3 nil map\n2. [low] typo');
  expect(reviewFindings([])).toBe('');
  expect(reviewFindings([ev('review.completed', {verdict: 'changes_needed', summary: 'Rename it.'})])).toBe('Rename it.');
  expect(inReviewLoop([started({mode: 'build', fix: {round: 1, findings: 1}}), ev('task.stopped'), ev('task.resumed'), started({mode: 'build', fix: {round: 1, findings: 1}})])).toBe(true);
  expect(inReviewLoop([started({mode: 'review'}), ev('message.user', {mode: 'build'}), started({mode: 'build'})])).toBe(false);
});

test('a review turn: its request and skips as lines, its answer as a card, its words as the reviewer\'s', () => {
  const m = new ChatModel();
  const reviewer = {engine: 'claude', model: 'sonnet'};
  m.addEvents([
    ev('message.agent', {text: 'Built it.'}, {turn: 't1'}),
    ev('review.requested', {reviewer, base_sha: 'a', head_sha: 'b'}, {turn: 't2', actor: {type: 'system'}}),
    ev('message.agent', {text: 'Looking.'}, {turn: 't2'}),
    ev('review.completed', {verdict: 'changes_needed', summary: 'One bug.', findings: [{severity: 'high', file: 'a.go', line: 3, text: 'nil map'}]}, {turn: 't2'}),
    ev('review.skipped', {reviewer, reason: 'no_verdict'}, {actor: {type: 'system'}}),
  ]);
  const items = m.items();
  expect(items.map((i) => (i.type === 'system' ? i.kind : i.type))).toEqual(['agent', 'review.requested', 'agent', 'review', 'review.skipped']);
  expect(items[0]).toMatchObject({reviewer: undefined});
  expect(items[2]).toMatchObject({reviewer});
  expect(items[3]).toMatchObject({type: 'review', reviewer, verdict: 'changes_needed', summary: 'One bug.', findings: [{severity: 'high', file: 'a.go', line: 3, text: 'nil map'}]});
});

test("replies are named by their turn's agent copy, as it was then; a turn without one by its model", () => {
  const m = new ChatModel();
  const coder = {id: 4, name: 'Go backend', engine: 'claude', model: 'opus', effort: 'medium'};
  const reviewer = {id: 5, name: 'Security reviewer', engine: 'claude', model: 'sonnet'};
  m.addEvents([
    ev('turn.started', {identity: {engine: 'codex', model_requested: 'gpt-6', effort_requested: 'low'}}, {turn: 't0', actor: {type: 'system'}}), // from before agents
    ev('message.agent', {text: 'Old.'}, {turn: 't0'}),
    ev('turn.started', {identity: {engine: 'claude', model_requested: 'opus', agent: {...coder, instructions: 'Idiomatic Go.'}}}, {turn: 't1', actor: {type: 'system'}}),
    ev('message.agent', {text: 'Built it.'}, {turn: 't1'}),
    ev('review.requested', {reviewer}, {turn: 't2', actor: {type: 'system'}}),
    ev('turn.started', {identity: {engine: 'claude', model_requested: 'sonnet', agent: reviewer}}, {turn: 't2', actor: {type: 'system'}}),
  ]);
  m.addDelta({...delta('delta.message', 'Look', 0, seq), stream: 'a2'});
  const resumed = new ChatModel();
  resumed.addEvents([
    ev('turn.started', {mode: 'review', identity: {engine: 'claude', model_requested: 'sonnet', agent: reviewer}}, {turn: 't3', actor: {type: 'system'}}),
    ev('review.completed', {verdict: 'sign_off', summary: 'Fine.'}, {turn: 't3'}),
  ]);
  expect(resumed.items()[0], 'a resumed review, which has no request of its own').toMatchObject({type: 'review', reviewer});
  const items = m.items();
  expect(items[0]).toMatchObject({type: 'agent', agent: {engine: 'codex', model: 'gpt-6', effort: 'low'}, reviewer: undefined});
  expect(items[1]).toMatchObject({type: 'agent', agent: coder, reviewer: undefined});
  expect(items.at(-1)).toMatchObject({type: 'streaming', agent: reviewer, reviewer}); // live text is the running turn's

  const model = (a: {engine: string, model?: string}) => `${a.engine} · ${a.model}`;
  expect(agentName(coder, new Set(), '%[1]s (deleted)', model)).toBe('Go backend');
  expect(agentName(coder, new Set([4]), '%[1]s (deleted)', model)).toBe('Go backend (deleted)');
  expect(agentName({id: 0, name: 'Opus 5.5', engine: 'claude'}, new Set([0]), '%[1]s (deleted)', model), 'a one-off pick is never deleted').toBe('Opus 5.5');
  expect(agentName({engine: 'codex', model: 'gpt-6'}, new Set(), '%[1]s (deleted)', model)).toBe('codex · gpt-6');
});

test('the agent work between replies folds into runs, with answered approvals on their calls', () => {
  const m = new ChatModel();
  const at = (s: number) => ({time: `2026-11-21T10:00:${String(s).padStart(2, '0')}Z`});
  m.addEvents([
    ev('message.user', {text: 'fix it'}, {actor: {type: 'user', user_id: 2}}),
    ev('agent.thinking', {text: 'hm'}, at(1)),
    ev('approval.requested', {request_id: 'r1', call_id: 'c1', tool: 'Edit', summary: 'README.md'}, at(2)), // codex can ask before the call shows
    ev('tool.call', {call_id: 'c1', tool: 'Edit', title: '/home/x/.anorak/worktrees/1/9/README.md'}, at(2)),
    ev('approval.answered', {request_id: 'r1', decision: 'allow_once'}, {...at(5), actor: {type: 'user', user_id: 2}}),
    ev('tool.result', {call_id: 'c1', status: 'ok'}, at(6)),
    ev('checkpoint', {sha: 'abc'}, at(7)),
    ev('tool.call', {call_id: 'c2', tool: 'Bash', title: 'make test'}, at(8)),
    ev('tool.result', {call_id: 'c2', status: 'error'}, at(9)),
    ev('tool.call', {call_id: 'c3', tool: 'Bash', title: 'git push'}, at(10)),
    ev('approval.requested', {request_id: 'r3', call_id: 'c3', tool: 'Bash', summary: 'git push'}, at(10)),
  ]);
  let rows = chatRows(m.items());
  expect(rows.map((r) => r.type)).toEqual(['user', 'work', 'approval']); // the pending approval stays out, to be answered
  const [, run] = rows;
  if (run.type !== 'work') throw new Error('a run');
  expect(run.key).toBe('we1');
  expect(run.steps.map((s) => s.item.type)).toEqual(['thinking', 'tool', 'checkpoint', 'tool', 'tool']);
  expect(run.steps[1].approval).toMatchObject({decision: 'allow_once'});
  expect(run.counts).toEqual({read: 0, edit: 1, command: 2, other: 0, checkpoint: 1, sub_agent: 0, failed: 1});
  expect([run.start, run.end]).toEqual(['2026-11-21T10:00:01Z', '2026-11-21T10:00:10Z']);

  m.addEvents([ev('approval.answered', {request_id: 'r3', decision: 'deny'}, at(12)), ev('tool.result', {call_id: 'c3', status: 'denied'}, at(12)),
    ev('approval.voided', {request_id: 'r9', reason: 'stopped'})]);
  m.addEvents([ev('agent.thinking', {text: 'so'}, at(13)), ev('message.agent', {text: 'Done.'}, at(14))]);
  rows = chatRows(m.items());
  expect(rows.map((r) => r.type)).toEqual(['user', 'work', 'agent']); // answered, it joins the run it split
  expect(rows[1]).toMatchObject({key: 'we1', counts: {failed: 2}});
  expect(rows[1].type === 'work' && rows[1].steps.at(-1)!.item.type).toBe('thinking');
});

test('a run keeps its key while live thinking turns durable', () => {
  const m = new ChatModel();
  m.addEvents([ev('message.user', {text: 'go'}, {actor: {type: 'user', user_id: 2}}), ev('attempt.started')]);
  m.addDelta(delta('delta.thinking', 'mulling', 0, 2));
  expect(chatRows(m.items()).map((r) => r.key)).toEqual(['e1', 'we1']);
  m.addEvents([ev('agent.thinking', {text: 'mulling'}), ev('approval.voided', {request_id: 'none'})]);
  expect(chatRows(m.items()).map((r) => r.key)).toEqual(['e1', 'we1']);
  m.addEvents([ev('approval.requested', {request_id: 'r1', call_id: 'gone', tool: 'Bash', summary: 'rm'}), ev('approval.voided', {request_id: 'r1', reason: 'stopped'})]);
  const rows = chatRows(m.items());
  expect(rows[1].type === 'work' && rows[1].steps.map((s) => s.item.type), 'an approval without its call is a step').toEqual(['thinking', 'approval']);
  m.addEvents([ev('plan.revised', {revision_id: 'p', number: 1, text: 'Plan'}), ev('turn.failed', {reason: 'x'})]);
  expect(chatRows(m.items()).map((r) => r.type), 'plans and failures stay rows').toEqual(['user', 'work', 'plan', 'system']);
});

// a turn's events with sub-agents, as a host that tells them apart sends them
function subAgents(turn = 't1') {
  const at = (s: number) => ({turn, time: `2026-11-21T10:0${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}Z`});
  return {
    at,
    call: (id: string, tool: string, title: string, s: number, parent?: string) => ev('tool.call', {call_id: id, tool, title, ...(parent && {parent})}, at(s)),
    start: (id: string, name: string, s: number, parent?: string, prompt?: string) => ev('tool.call', {call_id: id, tool: 'Agent', title: `Agent · ${name}`, input: {prompt: prompt ?? `Do ${name}`}, sub_agent: {name, type: 'Explore'}, ...(parent && {parent})}, at(s)),
    result: (id: string, s: number, status = 'ok', more = {}) => ev('tool.result', {call_id: id, status, output: `${id} says`, ...more}, at(s)),
  };
}
// tree draws steps as nested lists of their titles
const tree = (steps: WorkStep[]): unknown[] => steps.flatMap((s) => (s.steps ? [(s.item as any).sub.name, tree(s.steps)] : [(s.item as any).title ?? s.item.type]));
const runs = (rows: ChatRow[]) => rows.filter((r) => r.type === 'work');

test("a sub-agent's steps go under its call, also a sub-agent's of its own, and count apart", () => {
  const m = new ChatModel(), {call, start, result} = subAgents();
  m.addEvents([
    ev('message.user', {text: 'map it'}, {actor: {type: 'user', user_id: 2}}),
    ev('turn.started', {identity: {engine: 'claude'}}, {turn: 't1'}),
    call('r1', 'Read', 'agents.md', 0), result('r1', 1),
    start('a', 'Map code', 2), call('a1', 'Read', 'view.go', 3, 'a'), result('a1', 4, 'error'),
    start('b', 'Check tests', 5), call('b1', 'Bash', 'pnpm test', 6, 'b'),
    start('a2', 'Find icons', 7, 'a'), call('a21', 'Grep', 'icon', 8, 'a2'), result('a21', 9), result('a2', 10, 'error'),
    call('x1', 'Bash', 'make', 11, 'gone'), result('x1', 12), // names no sub-agent of the turn: flat, as before
    result('a', 62, 'ok', {sub_agent: {steps: 9, duration_ms: 60000}}),
    call('e1', 'Edit', 'cards.go', 63), result('e1', 64),
  ]);
  const rows = chatRows(m.items());
  const [run] = runs(rows);
  expect(rows.map((r) => r.type)).toEqual(['user', 'work']);
  expect(tree(run.steps)).toEqual(['agents.md', 'Map code', ['view.go', 'Find icons', ['icon']], 'Check tests', ['pnpm test'], 'make', 'cards.go']);
  expect(run.counts, "a sub-agent's own steps and their failures count in its row").toEqual({read: 1, edit: 1, command: 1, other: 0, checkpoint: 0, sub_agent: 3, failed: 1});
  expect([run.start, run.end]).toEqual(['2026-11-21T10:00:00Z', '2026-11-21T10:01:04Z']);
  const [, map, tests] = run.steps;
  expect(map.item).toMatchObject({status: 'ok', output: 'a says', sub: {name: 'Map code', type: 'Explore', engine: 'claude', asked: 'Do Map code', askedState: 'given', steps: 9, durationMs: 60000}});
  expect([stepCount(map), stepCount(map.steps![1]), stepCount(tests)]).toEqual([3, 1, 1]);
  expect(latestStep(map)!.item).toMatchObject({title: 'icon'});
  expect(runOfStep(rows, map.steps![1].steps![0].key), 'a nested step is found in its run').toBe(1);
  expect(runningSubAgents(rows).map((s) => s.key)).toEqual([tests.key]);
  expect(runningCall(rows)!.item).toMatchObject({title: 'pnpm test'});
});

test('a journal without the fields draws flat, and a mixed one keeps every step', () => {
  const events = (tagged: boolean) => {
    seq = 0;
    const {call, start, result, at} = subAgents();
    const all = [start('a', 'Map code', 1), call('a1', 'Read', 'view.go', 2, 'a'), call('a2', 'Bash', 'ls', 3), result('a1', 4), result('a', 5),
      ev('approval.requested', {request_id: 'q', call_id: 'a2', tool: 'Bash', summary: 'ls'}, at(6)), ev('approval.answered', {request_id: 'q', decision: 'deny'}), ev('turn.completed', {}, at(7))];
    if (!tagged) {
      for (const e of all) for (const field of ['sub_agent', 'parent']) delete e.data[field];
    }
    const m = new ChatModel();
    m.addEvents(all);
    return runs(chatRows(m.items()))[0];
  };
  const flat = events(false);
  expect(flat.steps.map((s) => (s.item as any).title)).toEqual(['Agent · Map code', 'view.go', 'ls']);
  expect(flat.counts).toEqual({read: 1, edit: 0, command: 1, other: 1, checkpoint: 0, sub_agent: 0, failed: 0});
  expect(flat.steps.every((s) => !s.steps && !(s.item as any).over), 'nothing of a sub-agent, and an open call stays as it was').toBe(true);
  const mixed = events(true);
  expect(tree(mixed.steps)).toEqual(['Map code', ['view.go'], 'ls']);
  expect(mixed.steps[1].approval).toMatchObject({decision: 'deny'});
});

test('a call_id used again in another turn stays with its own turn', () => {
  const m = new ChatModel(), one = subAgents('t1'), two = subAgents('t2');
  const ask = (id: string, at: object, parent?: string) => ev('approval.requested', {request_id: id, call_id: 's', tool: 'Bash', summary: id, parent}, at);
  m.addEvents([
    one.start('a', 'First', 1), one.call('s', 'Bash', 'one', 2, 'a'), ask('q1', one.at(2), 'a'), ev('approval.answered', {request_id: 'q1', decision: 'allow_once'}), one.result('s', 3), one.result('a', 4),
    ev('turn.completed', {}, one.at(5)), ev('message.user', {text: 'again'}, {actor: {type: 'user', user_id: 2}}), ev('attempt.started', {}, two.at(6)),
    two.call('s', 'Bash', 'two', 7, 'a'), // no sub-agent of its turn is named a yet
    two.start('a', 'Second', 8), two.call('t', 'Read', 'three', 9, 'a'), ask('q2', two.at(9)), ev('approval.answered', {request_id: 'q2', decision: 'deny'}), two.result('a', 10, 'error'),
  ]);
  const [first, second] = runs(chatRows(m.items()));
  expect(tree(first.steps)).toEqual(['First', ['one']]);
  expect(tree(second.steps)).toEqual(['two', 'Second', ['three']]);
  expect(first.steps[0].item).toMatchObject({status: 'ok'});
  expect(second.steps[1].item).toMatchObject({status: 'error'});
  expect([first.steps[0].steps![0].approval, second.steps[0].approval]).toMatchObject([{requestId: 'q1'}, {requestId: 'q2'}]);
});

test('a late result answers the call of its own turn, also without sub-agents', () => {
  const m = new ChatModel(), one = subAgents('t1'), two = subAgents('t2');
  m.addEvents([one.call('x', 'Bash', 'one', 1), two.call('x', 'Bash', 'two', 2), one.result('x', 3), one.result('gone', 4)]);
  expect(runs(chatRows(m.items()))[0].steps.map((s) => s.item)).toMatchObject([{title: 'one', status: 'ok', output: 'x says'}, {title: 'two', status: '', output: ''}]);
});

test('live output shows on the call of its own attempt', () => {
  const m = new ChatModel(), one = subAgents('t1'), two = subAgents('t2');
  m.addEvents([one.start('a', 'Map', 1), one.call('x', 'Bash', 'one', 2, 'a'), ev('turn.completed', {}, one.at(3)), {...two.call('x', 'Bash', 'two', 4), attempt: 'a2'}]);
  m.addDelta({...delta('delta.tool_output', '3 passed', 0, 4, 'x'), stream: 'a2'});
  expect(m.items().filter((i) => i.type === 'tool')).toMatchObject([{title: 'Agent · Map'}, {title: 'one', output: ''}, {title: 'two', output: '3 passed'}]);
});

test('the latest step is the one the Agents card names: no memory call, none without its title', () => {
  const m = new ChatModel(), {start, call} = subAgents();
  m.addEvents([start('a', 'Map', 1), call('r', 'Read', 'view.go', 2, 'a'), call('m', 'mcp__anorak__memory', 'memory', 3, 'a'), call('o', 'Bash', '[anorak: omitted 900 bytes]', 4, 'a'), call('e', 'Bash', ' ', 5, 'a')]);
  const [map] = runs(chatRows(m.items()))[0].steps;
  expect([stepCount(map), latestStep(map)!.item]).toMatchObject([4, {title: 'view.go'}]);
});

test('a call_id used twice in a turn: results and approvals go where the server\'s list puts them', () => {
  const m = new ChatModel(), {call, start, result, at} = subAgents();
  const ask = (id: string, s: number, parent?: string) => [ev('approval.requested', {request_id: id, call_id: 'x', tool: 'Bash', summary: id, parent}, at(s)), ev('approval.answered', {request_id: id, decision: 'allow_once'})];
  m.addEvents([
    start('a', 'First', 1), start('b', 'Second', 2), call('x', 'Bash', 'under b', 3, 'b'), call('x', 'Bash', 'under a', 4, 'a'), ...ask('qb', 5, 'b'), ...ask('latest', 6),
    result('x', 7, 'error'), result('x', 8), start('n', 'Nested', 9, 'a'), result('n', 10), result('a', 11), result('b', 12),
  ]);
  const [run] = runs(chatRows(m.items()));
  const [first, second] = run.steps;
  expect(first.steps!.map((s) => s.item), 'the first result is the one of the sub-agent that started first').toMatchObject([{title: 'under a', status: 'error'}, {status: 'ok', output: 'n says'}]);
  expect(second.steps![0].item).toMatchObject({title: 'under b', status: 'ok'});
  expect([second.steps![0].approval, first.steps![0].approval]).toMatchObject([{requestId: 'qb'}, {requestId: 'latest'}]);
  expect(allSteps(run.steps)).toHaveLength(5);
});

test("a sub-agent's row keeps its place and its steps while the main agent goes on, or waits for an answer", () => {
  const m = new ChatModel(), {call, start, result, at} = subAgents();
  m.addEvents([ev('message.user', {text: 'go'}, {actor: {type: 'user', user_id: 2}}), start('a', 'Map code', 1), call('a1', 'Bash', 'rm', 2, 'a'),
    ev('approval.requested', {request_id: 'q', call_id: 'a1', parent: 'a', tool: 'Bash', summary: 'rm'}, at(2)),
    start('b', 'Check tests', 3), call('a2', 'Read', 'later.go', 4, 'a')]);
  let rows = chatRows(m.items());
  expect(rows.map((r) => r.type), 'the question stays out of the folded row').toEqual(['user', 'work', 'approval', 'work']);
  expect(runs(rows).map((r) => tree(r.steps))).toEqual([['Map code', ['rm', 'later.go']], ['Check tests', []]]);
  m.addEvents([ev('approval.answered', {request_id: 'q', decision: 'allow_once'}), ev('message.agent', {text: 'Both work on it.'}, at(5)), call('a3', 'Read', 'last.go', 6, 'a'),
    ev('approval.requested', {request_id: 'q3', call_id: 'unseen', parent: 'a', tool: 'Bash', summary: 'ls'}, at(6)), ev('approval.voided', {request_id: 'q3', reason: 'given_up'})]);
  rows = chatRows(m.items());
  expect(rows.map((r) => r.type), 'steps after a message go to their row, and make no run of their own').toEqual(['user', 'work', 'agent']);
  expect(tree(runs(rows)[0].steps)).toEqual(['Map code', ['rm', 'later.go', 'last.go', 'approval'], 'Check tests', []]);
  expect(runs(rows)[0].steps[0].steps![0].approval).toMatchObject({decision: 'allow_once'});
  expect(runningSubAgents(rows)).toHaveLength(2);
  expect(runningCall(rows)!.item, 'also of one started before the last message').toMatchObject({title: 'last.go'});
  m.addEvents([call('m', 'memory', 'memory', 7, 'b'), result('m', 8), ev('x.memory.shared', {action: 'add', added: ['x'], call: 'm'}, {actor: {type: 'system'}})]);
  expect(memorySteps(runs(chatRows(m.items()))[0].steps), 'a memory save inside one is found').toMatchObject([{memory: {note: 'repo'}}]);
});

test.each(['turn.completed', 'turn.failed', 'lease.lost', 'task.stopped', 'task.takeover', 'task.closed'])('a sub-agent without an answer when %s comes is unanswered, until a late one', (kind) => {
  const m = new ChatModel(), {call, start, result, at} = subAgents();
  m.addEvents([ev('attempt.started', {}, at(0)), start('a', 'Map code', 1), call('a1', 'Read', 'view.go', 2, 'a'), call('own', 'Bash', 'make', 3), ev(kind, {}, at(40)), start('late', 'Late', 41)]);
  const step = (id: string) => allSteps(runs(chatRows(m.items())).flatMap((r) => r.steps)).find((s) => s.item.type === 'tool' && s.item.callId === id)!.item;
  expect([step('a'), step('a1')]).toMatchObject([{over: true, status: '', end: '2026-11-21T10:00:40Z'}, {over: true}]);
  expect(step('late'), 'no turn runs any more').toMatchObject({over: true});
  expect((step('own') as any).over, "the main agent's steps draw as before").toBeUndefined();
  expect(runningSubAgents(chatRows(m.items()))).toEqual([]);
  m.addEvents([result('a', 42), ev('attempt.started', {}, at(50)), start('b', 'Again', 51)]);
  expect(step('a')).toMatchObject({over: false, status: 'ok', end: '2026-11-21T10:00:42Z'});
  expect(step('a1')).toMatchObject({over: true, end: '2026-11-21T10:00:40Z'});
  expect(runningSubAgents(chatRows(m.items()))).toHaveLength(1);
});

test('what a sub-agent was asked: left out by the size limit, or never said', () => {
  const m = new ChatModel(), {start, at} = subAgents();
  m.addEvents([start('a', '[anorak: omitted 8 bytes]', 1, undefined, '[anorak: omitted 900 bytes]'), ev('tool.call', {call_id: 'b', tool: 'spawn', sub_agent: {name: 'count'}}, at(2))]);
  expect(m.items()).toMatchObject([{sub: {name: '', asked: '', askedState: 'omitted'}}, {sub: {name: 'count', type: '', askedState: 'not_given'}}]);
});

test('each publish is a card after the work it was published in; a deleted artifact strikes its cards through', () => {
  const m = new ChatModel();
  const sys = {actor: {type: 'system'}};
  const pub = (doc: number, rev: number, n: number, more = {}) => ev('artifact.published', {doc_id: doc, revision_id: rev, number: n, path: `a${doc}.md`, title: `A${doc}`, media_type: 'text/markdown', size: 9, ...more}, sys);
  m.addEvents([
    ev('message.user', {text: 'write it up'}, {actor: {type: 'user', user_id: 2}}),
    ev('tool.call', {call_id: 'c1', tool: 'mcp__anorak__publish_artifact'}),
    pub(1, 10, 1),
    ev('tool.result', {call_id: 'c1', status: 'ok'}),
    ev('tool.call', {call_id: 'c2', tool: 'mcp__anorak__publish_artifact'}),
    pub(1, 11, 2),
    pub(2, 12, 1, {gone: true}),
    pub(3, 13, 1),
    ev('message.agent', {text: 'Both are under Artifacts.'}),
  ]);
  const rows = chatRows(m.items());
  expect(rows.map((r) => r.type)).toEqual(['user', 'work', 'artifact', 'artifact', 'artifact', 'artifact', 'agent']);
  expect(rows[1].type === 'work' && rows[1].steps.length, 'the run stays one').toBe(2);
  expect(rows.slice(2, 6)).toMatchObject([
    {docId: 1, revisionId: 10, number: 1, path: 'a1.md', title: 'A1', mediaType: 'text/markdown', size: 9, latest: false, gone: false},
    {docId: 1, revisionId: 11, number: 2, latest: true, gone: false},
    {docId: 2, latest: true, gone: true, deletedBy: 0}, // gone, and who deleted it isn't known
    {docId: 3, gone: false},
  ]);

  m.addEvents([ev('artifact.deleted', {doc_id: 1, path: 'a1.md'}, {actor: {type: 'user', user_id: 4}})]);
  const cards = m.items().filter((i) => i.type === 'artifact');
  expect(cards.map((c) => [c.docId, c.gone, c.deletedBy]), 'a live delete updates every card of it, and shows no line').toEqual([[1, true, 4], [1, true, 4], [2, true, 0], [3, false, 0]]);
  expect(m.items().at(-1)!.type).toBe('agent');
});

test('an app started is a card after its work; its end marks the card and stays a line', () => {
  const m = new ChatModel();
  const sys = {actor: {type: 'system'}};
  m.addEvents([
    ev('message.user', {text: 'can I see it?'}, {actor: {type: 'user', user_id: 2}}),
    ev('tool.call', {call_id: 'c1', tool: 'start_app'}),
    ev('x.preview.started', {run: 'r1', ports: [5173], path: '/settings', source: 'agent', driver: 2}, sys),
    ev('tool.result', {call_id: 'c1', status: 'ok'}),
    ev('message.agent', {text: 'It runs.'}),
  ]);
  const rows = chatRows(m.items());
  expect(rows.map((r) => r.type)).toEqual(['user', 'work', 'app', 'agent']);
  expect(rows[2]).toMatchObject({run: 'r1', ports: [5173], source: 'agent', ended: ''});
  m.addEvents([ev('x.preview.ports', {run: 'r1', ports: []}, sys), ev('x.preview.ports', {run: 'r1', ports: [5174]}, sys)]);
  expect(m.items().filter((i) => i.type === 'system').map((i) => i.data.ports)).toEqual([[5174]]);
  m.addEvents([ev('x.preview.crashed', {run: 'r1', status: '1'}, sys), ev('x.preview.started', {run: 'r2', ports: [3000], source: 'terminal'}, sys), ev('x.preview.stopped', {run: 'r2', reason: 'driver'}, sys)]);
  const items = m.items();
  expect(items.filter((i) => i.type === 'app').map((i) => [i.run, i.ended])).toEqual([['r1', 'crashed'], ['r2', 'stopped']]);
  expect(items.filter((i) => i.type === 'system').map((i) => i.kind)).toEqual(['x.preview.ports', 'x.preview.crashed', 'x.preview.stopped']);
});

test('adding to the project shows once it is added, not when it began', () => {
  const m = new ChatModel();
  m.addEvents([ev('x.project.adding', {op: 'o1'}, {actor: {type: 'user', user_id: 2}}), ev('x.project.added', {files: {added: 1, changed: 2, deleted: 0}}, {actor: {type: 'user', user_id: 2}})]);
  expect(m.items().map((i) => (i.type === 'system' ? [i.kind, i.userId] : i.type))).toEqual([['x.project.added', 2]]);
});

test('a pipeline draft made ready is a card after its work; a later one of the same repository takes over', () => {
  const m = new ChatModel();
  const ready = (head: string, repo = 'o/r-ci') => ev('pipeline_draft.ready', {repo, branch: 'r/agent-1', head, files: ['pipelines/triage.yaml'], note: 'Triage'}, {actor: {type: 'system'}});
  m.addEvents([
    ev('tool.call', {call_id: 'c1', tool: 'mcp__anorak__propose_pipeline_change'}),
    ready('a1'),
    ev('tool.result', {call_id: 'c1', status: 'ok'}),
    ev('message.agent', {text: 'Ready to promote.'}),
    ready('b2'),
    ready('c3', 'o/shared'),
  ]);
  const rows = chatRows(m.items());
  expect(rows.map((r) => r.type)).toEqual(['work', 'pipeline_draft', 'agent', 'pipeline_draft', 'pipeline_draft']);
  expect(rows.filter((r) => r.type === 'pipeline_draft')).toMatchObject([
    {repo: 'o/r-ci', branch: 'r/agent-1', head: 'a1', files: ['pipelines/triage.yaml'], note: 'Triage', latest: false},
    {head: 'b2', latest: true},
    {repo: 'o/shared', latest: true},
  ]);
});

test('tool kinds and short paths', () => {
  expect(['Read', 'Grep', 'WebFetch', 'Edit', 'Write', 'bash', 'mcp__anorak__memory', 'Task'].map(toolKind)).toEqual(['read', 'search', 'fetch', 'edit', 'write', 'command', 'mcp', 'other']);
  expect(shortPath('/home/deploy/.anorak/worktrees/1/9/.github/workflows/ci.yml')).toBe('.github/workflows/ci.yml');
  expect(shortPath('/s/worktrees/1/project/a.go, /s/worktrees/1/project/b.go')).toBe('a.go, b.go'); // codex's edits name every file
  expect(shortPath('cat /s/worktrees/1/plan-9/go.mod')).toBe('cat go.mod');
  expect(shortPath('C:\\u\\worktrees\\1\\9\\main.go')).toBe('main.go');
  expect(shortPath('/worktrees/1/9/a.go and C:\\worktrees\\1\\9\\b.go')).toBe('a.go and b.go');
  expect(shortPath('/etc/hosts')).toBe('/etc/hosts');
  expect(shortPath('Run the tests in worktrees/1/9/x')).toBe('Run the tests in worktrees/1/9/x');
});

// services/anorak/agents_inbox_fold_test.go checks Home's fold against the same vectors
test.each(replyVectors)('suggestedReplies: $name', ({events, want}) => {
  expect(suggestedReplies(events.map((e) => ({...e, time: '', actor: {type: 'agent'}})))).toEqual(want);
});

test('the chat starts at the last turns the page opened with, keeping what waits on the driver in view', () => {
  const user = {actor: {type: 'user', user_id: 2}};
  const m = new ChatModel();
  m.addEvents([ev('task.created', {text: 'go', allow_all: true}, user), ev('message.agent', {text: 'done'})]);
  for (let t = 2; t <= 5; t++) m.addEvents([ev('message.user', {text: `turn ${t}`}, user), ev('agent.thinking', {text: 'hm'}), ev('message.agent', {text: 'ok'})]);
  const shownText = (model: ChatModel, head: number, shown: number) => {
    const rows = chatRows(model.items());
    return (rows[firstShownRow(rows, head, shown)] as {text: string}).text;
  };
  expect(shownText(m, m.head, 10), 'fewer turns than shown').toBe('go');
  expect(shownText(m, m.head, 2)).toBe('turn 4');
  expect(firstShownRow(chatRows(m.items()), m.head, 5), 'all turns, the allow_all line with the first').toBe(0);
  const opened = m.head;
  m.addEvents([ev('message.user', {text: 'turn 6'}, user), ev('message.agent', {text: 'ok'})]);
  expect(shownText(m, opened, 2), 'turns since the page opened always show').toBe('turn 4');

  const planned = new ChatModel();
  planned.addEvents([ev('task.created', {text: 'plan'}, user), ev('plan.revised', {revision_id: 'r1', number: 1, text: 'the plan'}, {actor: {type: 'agent'}})]);
  for (let t = 2; t <= 4; t++) planned.addEvents([ev('comment', {text: 'note'}, user), ev('message.user', {text: `turn ${t}`}, user)]);
  expect(shownText(planned, planned.head, 1), 'a plan waiting to be approved').toBe('plan');
  planned.addEvents([ev('plan.approved', {revision_id: 'r1'}, user)]);
  expect(shownText(planned, planned.head, 1), 'an approved plan folds').toBe('turn 4');
  planned.addEvents([ev('approval.requested', {request_id: 'q1', call_id: 'c1', tool: 'Bash'}), ev('message.user', {text: 'turn 5'}, user), ev('message.user', {text: 'turn 6'}, user)]);
  expect(shownText(planned, planned.head, 1), 'a pending approval').toBe('turn 4');
  const kept = turnsShown(chatRows(planned.items()), planned.head, 1);
  expect(kept, 'the turns a pending approval holds in view count as shown').toBe(3);
  planned.addEvents([ev('approval.answered', {request_id: 'q1', decision: 'allow_once'}, user)]);
  expect(shownText(planned, planned.head, kept), 'and stay once it is answered').toBe('turn 4');
  expect(shownText(planned, planned.head, kept + 1), 'the next batch starts before them').toBe('turn 3');
  expect(turnsShown(chatRows(m.items()), opened, 10), 'never fewer than asked').toBe(10);
});

test('statusView shows a done task put away as Archived', () => {
  expect(statusView('done', 'build', true)).toEqual({key: 'archived', color: 'grey'});
  expect(statusView('done', 'build')).toEqual({key: 'done', color: 'grey'});
});

test('an approval names the sub-agent it was asked for: its own parent, else its call\'s, in its turn', () => {
  const m = new ChatModel(), one = subAgents('t1'), two = subAgents('t2');
  const ask = (id: string, call: string, at: object, parent?: string) => ev('approval.requested', {request_id: id, call_id: call, tool: 'Bash', summary: id, parent}, at);
  m.addEvents([
    one.start('a', 'First', 1), one.start('b', 'Second', 2), one.call('x', 'Bash', 'under a', 3, 'a'), one.call('x', 'Bash', 'under b', 4, 'b'),
    ask('named', 'x', one.at(5), 'b'), ask('before', 'y', one.at(6)), one.call('y', 'Bash', 'asked first', 7, 'a'),
    ask('main', 'z', one.at(8)), one.call('z', 'Bash', 'own', 8), ask('unplaced', 'w', one.at(9), 'gone'),
    ev('turn.completed', {}, one.at(10)), ev('attempt.started', {}, two.at(11)), ask('again', 'x', two.at(12)), two.call('x', 'Bash', 'own again', 13),
  ]);
  const items = m.items(), paired = approvalCalls(items);
  const of = (id: string) => askedBy(items.find((i) => i.type === 'approval' && i.requestId === id) as any, paired);
  const key = (title: string) => items.find((i) => i.type === 'tool' && i.title === title)!.key;
  expect(['named', 'before', 'main', 'unplaced', 'again'].map(of)).toEqual([key('Agent · Second'), key('Agent · First'), undefined, undefined, undefined]);
});

test('an answered approval keeps the sub-agent that asked, on its step or as a step of its own', () => {
  const m = new ChatModel(), {call, start, result, at} = subAgents();
  const answered = (id: string, callId: string, s: number, parent?: string) => [ev('approval.requested', {request_id: id, call_id: callId, tool: 'Bash', summary: id, parent}, at(s)), ev('approval.answered', {request_id: id, decision: 'allow_task'})];
  m.addEvents([
    start('a', 'Map', 1), ...answered('q1', 'n', 2, 'a'), start('n', 'Nested', 3, 'a'), call('s', 'Bash', 'make', 4, 'n'), ...answered('q2', 's', 5),
    ...answered('q3', 'never', 6, 'n'), ...answered('q4', 'o', 7), call('o', 'Bash', 'own', 8), result('o', 9),
  ]);
  const [run] = runs(chatRows(m.items()));
  const [map, own] = run.steps, nested = map.steps![0];
  const asker = (step: WorkStep) => step.askedBy && (step.askedBy.item as any).sub.name;
  expect([asker(nested), asker(nested.steps![0]), asker(nested.steps![1]), asker(own)]).toEqual(['Map', 'Nested', 'Nested', undefined]);
  expect(nested.steps![1].item).toMatchObject({type: 'approval', requestId: 'q3'});
});
