import {LoadQueue, gapLines, splitRows, treeRows, type DiffRow} from './diff-view.ts';
import type {DiffFile} from './task-git.ts';

const row = (kind: DiffRow['kind'], n: number): DiffRow => ({kind, html: `${kind}${n}`});

test('splitRows', () => {
  const pairs = (rows: DiffRow[]) => splitRows(rows).map((r) => (r.hunk ? r.hunk.html : `${r.left?.html ?? '-'}|${r.right?.html ?? '-'}`));
  expect(pairs([row('hunk', 1), row('ctx', 1), row('del', 1), row('del', 2), row('add', 1), row('ctx', 2)])).toEqual([
    'hunk1', 'ctx1|ctx1', 'del1|add1', 'del2|-', 'ctx2|ctx2', // more deleted than added
  ]);
  expect(pairs([row('del', 1), row('add', 1), row('add', 2), row('add', 3)])).toEqual(['del1|add1', '-|add2', '-|add3']);
  expect(pairs([row('add', 1), row('del', 1)])).toEqual(['-|add1', 'del1|-']); // added then deleted lines are no pair
  expect(pairs([row('del', 1), row('ctx', 1), row('add', 1)])).toEqual(['del1|-', 'ctx1|ctx1', '-|add1']); // a context line ends a run
  expect(pairs([row('del', 1), row('hunk', 2), row('add', 1)])).toEqual(['del1|-', 'hunk2', '-|add1']);
});

test('gapLines', () => {
  expect(gapLines({last_left: 3, last_right: 3, left: 40, right: 40, left_size: 2, right_size: 3, expand: 'updown'})).toEqual(36);
  expect(gapLines({last_left: 0, last_right: 0, left: 11, right: 11, left_size: 2, right_size: 2, expand: 'up'})).toEqual(10);
  expect(gapLines({last_left: 42, last_right: 43, left: 60, right: 61, left_size: 0, right_size: 0, expand: 'down'})).toEqual(18); // up to the last line
});

test('treeRows', () => {
  const files = ['services/anorak/b.go', 'services/anorak/a.go', 'README.md', 'docs/site/x.md', 'docs/y.md'].map((path) => ({path} as DiffFile));
  const shown = (folded: string[]) => treeRows(files, new Set(folded)).map((r) => `${'  '.repeat(r.depth)}${r.name}${r.kind === 'dir' ? `/ ${r.files}` : ''}`);
  expect(shown([])).toEqual([
    'docs/ 2',
    '  site/ 1',
    '    x.md',
    '  y.md',
    'services/anorak/ 2', // a folder holding one folder joins it
    '  a.go',
    '  b.go',
    'README.md',
  ]);
  expect(shown(['docs', 'services/anorak'])).toEqual(['docs/ 2', 'services/anorak/ 2', 'README.md']);
});

test('LoadQueue', async () => {
  const started: string[] = [];
  const done = new Map<string, () => void>();
  const queue = new LoadQueue(2, (key) => new Promise((resolve) => {
    started.push(key);
    done.set(key, resolve);
  }));
  for (const key of ['a', 'b', 'c', 'a', 'd']) queue.add(key);
  expect(started).toEqual(['a', 'b']); // two at once, each key once
  done.get('a')!();
  await vi.waitFor(() => expect(started).toEqual(['a', 'b', 'c']));
  queue.clear();
  done.get('b')!();
  done.get('c')!();
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(started).toEqual(['a', 'b', 'c']); // d was dropped
  queue.add('a');
  expect(started).toEqual(['a', 'b', 'c', 'a']); // a settled key loads again
});
