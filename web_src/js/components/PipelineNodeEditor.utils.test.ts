import {
  applied, budgetOptions, budgetPresets, changeCount, changesetKey, durationLabel, durationValue, fieldLabel, format, lineDiff, listItems, loadChangeset, mcpToolLabel,
  newFileEntries, nodeSummary, outputRows, outputsText, paletteNodes, saveChangeset, settled, stepSelectionAfter, timeoutMinutes, toolSwitchOps, usedValues, withEntries, withFile,
  type FileDraft,
} from './PipelineNodeEditor.utils.ts';

test('a draft counts edits until it reads as the file again', () => {
  const start = {original: 'a', content: 'a', count: 0, blob: 'b1'};
  const one = applied(start, 'ab', 1);
  expect(one.count).toBe(1);
  const two = applied(one, 'abc', 2);
  expect(two.count).toBe(3);
  expect(applied(two, 'a', 1).count).toBe(0);
});

test('a branch keeps one changeset: new files count as a change, unchanged files leave', () => {
  const key = changesetKey('o/ci', 'main');
  const a: FileDraft = {op: 'update', original: 'a', content: 'b', count: 2, blob: 'old'};
  const n: FileDraft = {op: 'create', original: '', content: 'jobs:\n', count: 0, blob: ''};
  let files = withFile(withFile({}, 'a.yaml', a), 'new.yaml', n);
  expect(changeCount(files)).toBe(3);
  expect(saveChangeset(key, files)).toBe(true);
  expect(loadChangeset(key)).toEqual(files); // a stale blob is kept for the page to flag
  files = withFile(files, 'a.yaml', {...a, content: 'a'});
  expect(Object.keys(files)).toEqual(['new.yaml']);
  expect(withFile(files, 'new.yaml', {...n, content: ''})).toHaveProperty(['new.yaml']); // a new file stays until removed
  saveChangeset(key, {});
  expect(loadChangeset(key)).toEqual({});
});

test('new files go in the list among the files, a missing folder once', () => {
  const n: FileDraft = {op: 'create', original: '', content: '', count: 0, blob: ''};
  const files = {'b/y.yaml': n, 'z.yaml': n, 'b/x.yaml': n, 'a/q.yaml': n, 'u.yaml': {...n, op: 'update' as const}, 'nodes/lint.yaml': n, 'mcp/slack.yaml': n};
  expect(newFileEntries(files, (f) => f === 'a').map((e) => [e.path, e.header])).toEqual([
    ['z.yaml', false], ['a/q.yaml', false], ['b/x.yaml', true], ['b/y.yaml', false],
  ]);
});

test('+ Add node lists the node files as the changes have them, in kind order', () => {
  const node = (base: string, name: string) => ({kind: 'custom', base, name, uses: `./nodes/${name}.yaml`, description: name});
  const draft = (op: FileDraft['op'], kind: string, valid = true, from?: string): FileDraft => ({op, from, original: '', content: 'x', count: 0, blob: '', node: {kind, title: '', valid}});
  const committed = [node('agent', 'security-review'), node('prompt', 'release-notes'), node('tool', 'comment-findings'), node('tool', 'old')];
  const files: Record<string, FileDraft> = {
    'nodes/old.yaml': draft('delete', 'tool'),
    'nodes/a-tool.yaml': draft('create', 'tool'),
    'nodes/notes.yaml': draft('rename', 'prompt', true, 'nodes/release-notes.yaml'),
    'nodes/security-review.yaml': draft('update', 'prompt'),
    'nodes/broken.yaml': draft('create', 'agent', false),
    'nodes/unread.yaml': {op: 'create', original: '', content: 'runs:\n  using: anorak/agent@v1\n', count: 0, blob: ''},
    'build.yaml': draft('create', 'agent'),
  };
  expect(paletteNodes(committed, files, (p, base) => `${p} · ${base}`).map((e) => [e.name, e.base, e.description])).toEqual([
    ['notes', 'prompt', 'nodes/notes.yaml · prompt'],
    ['security-review', 'prompt', 'nodes/security-review.yaml · prompt'],
    ['a-tool', 'tool', 'nodes/a-tool.yaml · tool'],
    ['comment-findings', 'tool', 'comment-findings'],
  ]);

  const t = {
    node_counts: '%s, shown in "+ Add node"', node_broken: '%d broken', node_first: 'first %d of %d', node_count_agent_1: '%d agent',
    node_count_agent_n: '%d agents', node_count_prompt_1: '%d prompt', node_count_prompt_n: '%d prompts', node_count_tool_1: '%d tool', node_count_tool_n: '%d tools',
  };
  const rows = [{path: 'nodes/security-review.yaml', kind: 'agent'}, {path: 'nodes/release-notes.yaml', kind: 'prompt'}, {path: 'nodes/old.yaml', kind: 'tool'}];
  expect(nodeSummary(rows, 3, {}, t)).toBe('1 agent · 1 prompt · 1 tool, shown in "+ Add node"');
  expect(nodeSummary(rows, 5, files, t)).toBe('2 prompts · 1 tool, shown in "+ Add node" · 2 broken · first 5 of 7'); // two node files past the cap
  expect(nodeSummary(rows, 9, {'nodes/old.yaml': draft('delete', 'tool')}, t)).toBe('1 agent · 1 prompt, shown in "+ Add node" · first 2 of 8');
});

test('the answer to a file operation merges into the changeset', () => {
  const a: FileDraft = {op: 'update', original: 'a', content: 'b', count: 2, blob: 'x'};
  let files = withEntries({'a.yaml': a}, {'a.yaml': null, 'b.yaml': {op: 'rename', from: 'a.yaml', content: 'b', original: 'a', blob: 'x'}});
  expect(files).toEqual({'b.yaml': {op: 'rename', from: 'a.yaml', content: 'b', original: 'a', blob: 'x', count: 2}}); // its edits move with it
  expect(changeCount(files)).toBe(3);
  files = withEntries(files, {'c.yaml': {op: 'update', content: 'uses: ./b.yaml', original: 'uses: ./a.yaml', blob: 'y'}});
  expect(files['c.yaml'].count).toBe(1); // a caller's rewritten uses:
  expect(withEntries(files, {'b.yaml': null, 'a.yaml': {op: 'update', content: 'a', original: 'a', blob: 'x'}})).not.toHaveProperty(['a.yaml']); // renamed back, unchanged
});

test('a proposal clears only the files it sent as they still are', () => {
  const sent: FileDraft = {op: 'update', original: 'a', content: 'b', count: 1, blob: 'x'};
  const snap = {'a.yaml': sent, 'b.yaml': {...sent, content: 'c'}};
  const now = {'a.yaml': sent, 'b.yaml': {...sent, content: 'd', count: 2}, 'c.yaml': {...sent, op: 'create' as const}};
  expect(Object.keys(settled(now, snap))).toEqual(['b.yaml', 'c.yaml']);
});

test('timeout reads minutes', () => {
  expect(timeoutMinutes('30 min')).toBe('30');
  expect(timeoutMinutes(' 45 ')).toBe('45');
  expect(timeoutMinutes('')).toBe('');
  expect(timeoutMinutes('half an hour')).toBeNull();
});

test('outputs read as rows and write back', () => {
  const {rows, ok} = outputRows('verdict: text\n\n  notes : text\n');
  expect(ok).toBe(true);
  expect(rows).toEqual([['verdict', 'text'], ['notes', 'text']]);
  expect(outputsText([...rows, ['', 'text']])).toBe('verdict: text\nnotes: text');
  expect(outputRows('verdict text').ok).toBe(false);
});

test('lists, durations, budgets and labels', () => {
  expect(listItems(' alice, org/team ,,')).toEqual(['alice', 'org/team']);
  expect(durationLabel('24h')).toBe('24 h');
  expect(durationLabel('20m')).toBe('20 min');
  expect(durationLabel('1h30m')).toBe('1h30m');
  expect(durationValue(' 24 h ')).toBe('24h');
  expect(durationValue('20 min')).toBe('20m');
  expect(budgetOptions('30', '20m')).toBe(budgetPresets);
  expect(budgetOptions('5', '2m').at(-1)).toEqual(['5', '2m']);
  expect(usedValues(`a \${{ github.sha }} b \${{needs.t.outputs.c}} \${{ github.sha }}`)).toEqual(['github.sha', 'needs.t.outputs.c']);
  expect(fieldLabel('run_id')).toBe('Run id');
  expect(mcpToolLabel('slack.post_message')).toBe('post message');
  expect(mcpToolLabel('slack.post_message', 'Post a message')).toBe('Post a message');
});

test('format fills plain and numbered verbs', () => {
  expect(format('Opened pull request #%d', 12)).toBe('Opened pull request #12');
  expect(format('%[1]s follows branch %[2]s, so it reaches %[2]s.', 'a › b', 'dev')).toBe('a › b follows branch dev, so it reaches dev.');
});

test('lineDiff shows each change with three lines of context', () => {
  const lines = Array.from({length: 20}, (_, i) => `l${i}`);
  const a = `${lines.join('\n')}\n`;
  const b = a.replace('l10\n', 'L10\n');
  expect(lineDiff(a, b)).toEqual([
    {kind: 'c', text: 'l7'}, {kind: 'c', text: 'l8'}, {kind: 'c', text: 'l9'},
    {kind: 'r', text: 'l10'}, {kind: 'a', text: 'L10'},
    {kind: 'c', text: 'l11'}, {kind: 'c', text: 'l12'}, {kind: 'c', text: 'l13'},
  ]);
  const two = b.replace('l1\n', 'x\nl1\n').replace('l19\n', '');
  expect(lineDiff(a, two)!.map((r) => r.kind)).toEqual(['c', 'a', 'c', 'c', 'c', 'gap', 'c', 'c', 'c', 'r', 'a', 'c', 'c', 'c', 'gap', 'c', 'c', 'c', 'r']);
});

test('lineDiff marks a changed last newline and stops past its cap', () => {
  expect(lineDiff('a\nb\n', 'a\nb')).toEqual([{kind: 'c', text: 'a'}, {kind: 'r', text: 'b'}, {kind: 'a', text: 'b'}, {kind: 'nonl', text: ''}]);
  expect(lineDiff('a\n', 'a\n')).toEqual([]);
  const big = Array.from({length: 50000}, (_, i) => `line ${i}`).join('\n');
  expect(lineDiff(big, big.replace('line 25000\n', 'line X\n'))!.filter((r) => r.kind !== 'c')).toHaveLength(2);
  expect(lineDiff('a\nb\nc\n', 'x\ny\nz\n', 3, 2)).toBeNull();
});

test('switching tools drops the old tool\'s fields, and every with: key of an MCP tool', () => {
  const input = (name: string, extra: Record<string, boolean>) => ({name, type: 'string', value: 'v', set: true, ...extra});
  const inputs = [input('tool', {}), input('runs-as', {}), input('number', {tool_field: true}), input('note', {extra: true})];
  const set = {op: 'set_field', field: 'with.tool', value: 'open_issue'};
  expect(toolSwitchOps(inputs, 'read_issue', 'open_issue')).toEqual([{op: 'remove_field', field: 'with.number'}, set]);
  expect(toolSwitchOps(inputs, 'slack.post_message', 'open_issue')).toEqual([{op: 'remove_field', field: 'with.number'}, {op: 'remove_field', field: 'with.note'}, set]);
});

test('the picked step follows changes to the steps', () => {
  expect(stepSelectionAfter('duplicate', 0, 4, 1)).toBe(2); // the copy
  expect(stepSelectionAfter('remove', 2, 2, 2)).toBe(1); // the last one went
  expect(stepSelectionAfter('remove', 2, 3, 0)).toBe(1);
  expect(stepSelectionAfter('remove', 0, 3, 2)).toBe(0);
  expect(stepSelectionAfter('move', 1, 3, 1, 2)).toBe(2);
  expect(stepSelectionAfter('move', 1, 3, 0, 2)).toBe(0); // one from above went below it
  expect(stepSelectionAfter('move', 1, 3, 2, 0)).toBe(2);
  expect(stepSelectionAfter('move', 0, 3, 1, 2)).toBe(0);
});
