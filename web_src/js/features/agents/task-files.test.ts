import {ChangedReader, FileReader, FilesReader, asOfLine, changeEdits, codeViewBase, editsMode, fileEdit, fileLink, fileMarks, filterRows, foundMode, leafFolders, mergeFolder, marksLines, missingFolders, modeIn, treeRows, withLine, type FileNode, type FolderCache} from './task-files.ts';
import type {DiffFile, GitBranch, TaskDiff} from './task-git.ts';

const dir = (path: string, children?: FileNode[], more?: number): FileNode => ({entryName: path.slice(path.lastIndexOf('/') + 1), entryMode: 'tree', entryIcon: '', fullPath: path, children, more});
const file = (path: string): FileNode => ({entryName: path.slice(path.lastIndexOf('/') + 1), entryMode: 'blob', entryIcon: '', fullPath: path});
const change = (path: string, status = 'modified', extra: Partial<DiffFile> = {}): DiffFile => ({path, status, additions: 1, deletions: 0, ...extra});
const diffOf = (files: DiffFile[], more = 0, head = 'h1'): TaskDiff => ({base_sha: 'b', head_sha: head, compare_url: '', files, more, additions: 0, deletions: 0});
const show = (rows: ReturnType<typeof treeRows>) => rows.map((r) => `${'  '.repeat(r.depth)}${r.kind}:${r.name || r.path}${r.mark ? `[${r.mark.status}]` : ''}${r.changed ? '•' : ''}${r.gone ? '~' : ''}`);

test('marks come from a diff of the shown commit only, deleted files apart, every folder of a change', () => {
  const diff = diffOf([change('src/a.ts'), change('src/new.ts', 'renamed', {old_path: 'old/new.ts'}), change('src/legacy/old.ts', 'deleted')], 3);
  const m = fileMarks(diff, 'h1');
  expect(m.byPath.keys().toArray()).toEqual(['src/a.ts', 'src/new.ts']); // renamed at its new path
  expect(m.deleted.map((f) => f.path)).toEqual(['src/legacy/old.ts']);
  expect(m.changedFolders.values().toArray()).toEqual(['src', 'src/legacy']);
  expect(m.cut).toBe(true);
  expect(fileMarks(diff, 'h2').byPath.size).toBe(0); // a diff of another head marks nothing
  const saved = fileMarks(diff, 'h2', true); // a same-files chat shows the project's files beside its latest save
  expect(saved.byPath.keys().toArray()).toEqual(['src/a.ts', 'src/new.ts']);
  expect(saved.deleted).toEqual([]); // the project's own head decides what is gone
  expect(saved.changedFolders.values().toArray()).toEqual(['src']);
});

test('rows: folders first in natural order, marks, changed folders dotted, deleted files and folders put back', () => {
  let cache: FolderCache = mergeFolder(new Map(), '', 0, [
    dir('src', [dir('src/lib'), file('src/a10.ts'), file('src/a2.ts'), file('src/z.ts')]), file('README.md'),
  ], 0);
  cache = mergeFolder(cache, 'src/lib', 0, [], 0);
  const marks = fileMarks(diffOf([change('src/a2.ts'), change('src/b.ts', 'deleted'), change('src/gone/deep/x.ts', 'deleted'), change('src/z.ts', 'deleted')]), 'h1');
  const open = new Set(['src', 'src/gone', 'src/gone/deep']);
  expect(show(treeRows(cache, open, marks))).toEqual([
    'dir:src•',
    '  dir:gone•~', // a folder only its deleted files kept
    '    dir:deep•~',
    '      file:x.ts[deleted]~',
    '  dir:lib',
    '  file:a2.ts[modified]',
    '  file:a10.ts', // 2 before 10
    '  file:b.ts[deleted]~', // at its old place
    '  file:z.ts', // a deleted path that is a real entry again shows once, as the real one
    'file:README.md',
  ]);
  expect(show(treeRows(cache, new Set(), marks))).toEqual(['dir:src•', 'file:README.md']); // folded
});

test('an open folder not read yet shows loading and is missing; a folder past its page shows more', () => {
  const cache = mergeFolder(new Map(), '', 0, [dir('a'), dir('b'), file('c')], 1500);
  const open = new Set(['a', 'b/x']);
  expect(show(treeRows(cache, open, fileMarks(null, '')))).toEqual(['dir:a', '  loading:a', 'dir:b', 'file:c', 'more:']);
  expect(missingFolders(cache, open)).toEqual(['a']); // b/x waits for b
});

test('a next page joins its folder without the open folders the first answer brought from past it', () => {
  let cache = mergeFolder(new Map(), '', 0, [dir('d0'), file('f1'), dir('z-far', [file('z-far/in')])], 2); // z-far was on the way to an open path
  expect(cache.get('')!.next).toBe(1000);
  expect(cache.get('z-far')!.nodes.map((n) => n.fullPath)).toEqual(['z-far/in']);
  cache = mergeFolder(cache, '', 1000, [file('f2'), dir('z-far')], 0);
  expect(cache.get('')!.nodes.map((n) => n.fullPath)).toEqual(['d0', 'z-far', 'f1', 'f2']); // once, folders first
  expect(cache.get('')!.more).toBe(0);
  expect(cache.get('z-far')).toBeDefined(); // its children stay
});

test('leafFolders asks for the deepest open folders only, at most the cap', () => {
  expect(leafFolders(new Set(['a', 'a/b', 'a/b/c', 'd', 'a/e']))).toEqual(['a/b/c', 'a/e', 'd']);
  expect(leafFolders(['x', 'y', 'z'], 2)).toEqual(['x', 'y']);
});

test('the filter matches like Go to file, in a folded folder too, deleted files included, cut at the folder', () => {
  const marks = fileMarks(diffOf([change('src/theme.ts', 'added'), change('old/theme-colors.ts', 'deleted')]), 'h1');
  const rows = filterRows(['README.md', 'src/components/ThemeToggle.tsx', 'src/theme.ts'], marks, 'theme');
  expect(rows.map((r) => r.path)).toContain('src/components/ThemeToggle.tsx');
  const theme = rows.find((r) => r.path === 'src/theme.ts')!;
  expect(theme.mark?.status).toBe('added');
  expect(theme.parts).toEqual([{text: 'src/', match: false, dir: true}, {text: 'theme', match: true, dir: false}, {text: '.ts', match: false, dir: false}]);
  expect(rows.find((r) => r.path === 'old/theme-colors.ts')?.gone).toBe(true);
  expect(rows.map((r) => r.path)).not.toContain('README.md');
});

test('the line says what the tree is', () => {
  const branch = {state: 'ok'} as GitBranch;
  expect(asOfLine({of: 'base', name: 'main', sha: 's'}, null, false)).toEqual({kind: 'start', name: 'main'});
  expect(asOfLine({of: 'branch', name: 't', sha: 's'}, {state: 'merged'} as GitBranch, true)).toEqual({kind: 'state', state: 'merged'});
  expect(asOfLine({of: 'branch', name: 't', sha: 's', pushed_at: 'T'}, branch, true)).toEqual({kind: 'working', at: 'T'});
  expect(asOfLine({of: 'branch', name: 't', sha: 's'}, branch, false)).toEqual({kind: 'pushed', at: undefined});
});

// a reader over routes whose answers the test releases one by one, in any order
function reader() {
  const pending: Array<{url: string, resolve: (r: Response) => void}> = [];
  const views: string[] = [];
  let stale = 0;
  const r = new FilesReader({
    url: '/o/r/agents/1', onView: (v) => { views.push(v.failed ? 'failed' : `${v.sha}:${v.cache.keys().toArray().join(',')}`) }, onStale: () => stale++,
    get: (url) => new Promise<Response>((resolve) => { pending.push({url, resolve}) }),
  });
  const answer = (i: number, status: number, body: unknown) => {
    pending[i].resolve({ok: status === 200, status, json: () => Promise.resolve(body)} as Response);
    return new Promise((res) => setTimeout(res, 0));
  };
  return {r, pending, views, answer, stale: () => stale};
}
const folderAnswer = (sha: string, nodes: FileNode[]) => ({sha, path: '', fileTreeNodes: nodes, more: 0});

test('the file names are read page by page with their links, once per commit', async () => {
  const t = reader();
  t.r.show('a', new Set());
  await t.answer(0, 200, folderAnswer('a', []));
  const read = t.r.fileNames();
  expect(t.r.fileNames()).toBe(read);
  await t.answer(1, 200, {sha: 'a', files: ['l1', 'x'], links: ['l1'], more: 2});
  expect(t.pending[2].url).toContain('skip=2');
  await t.answer(2, 200, {sha: 'a', files: ['y', 'z'], more: 0});
  expect(await read).toEqual({files: ['l1', 'x', 'y', 'z'], links: new Set(['l1'])});
  expect(await t.r.fileNames()).toBe(await read);
  expect(t.pending).toHaveLength(3);
});

test('an answer for an older commit that lands late is dropped', async () => {
  const t = reader();
  t.r.show('old', new Set());
  t.r.show('new', new Set()); // another commit: a new read
  await t.answer(1, 200, folderAnswer('new', [file('n')]));
  await t.answer(0, 200, folderAnswer('old', [file('o')]));
  expect(t.views).toEqual(['new:']);
  expect(t.r.shown.cache.get('')!.nodes[0].fullPath).toBe('n');
});

test('a stale refusal keeps the tree, asks for the new commit and reads again on the next answer', async () => {
  const t = reader();
  t.r.show('a', new Set());
  await t.answer(0, 409, {error: 'stale'});
  expect(t.views).toEqual([]);
  expect(t.stale()).toBe(1);
  expect(t.r.dirty).toBe(true);
  t.r.show('a', new Set());
  expect(t.r.dirty).toBe(false);
  await t.answer(1, 200, folderAnswer('a', []));
  expect(t.views).toEqual(['a:']);
});

test('a refresh reads the open folders and as many pages as before before it shows the new commit', async () => {
  const t = reader();
  t.r.show('a', new Set(['d']));
  expect(t.pending[0].url).toContain('open=d');
  await t.answer(0, 200, {sha: 'a', path: '', fileTreeNodes: [dir('d', [file('d/x')], 0)], more: 1200});
  t.r.open('', true);
  expect(t.pending[1].url).toContain('skip=1000');
  await t.answer(1, 200, {sha: 'a', path: '', fileTreeNodes: [file('late')], more: 0});
  t.r.show('b', new Set(['d']));
  await t.answer(2, 200, {sha: 'b', path: '', fileTreeNodes: [dir('d')], more: 1200, incomplete: true}); // d left unopened
  expect(t.pending[3].url).toContain('path=d');
  await t.answer(3, 200, {sha: 'b', path: 'd', fileTreeNodes: [file('d/y')], more: 0});
  expect(t.pending[4].url).toContain('skip=1000');
  expect(t.views.at(-1)).toBe('a:,d'); // still the old tree until the new one is whole
  await t.answer(4, 200, {sha: 'b', path: '', fileTreeNodes: [file('late')], more: 0});
  expect(t.views.at(-1)).toBe('b:,d');
});

test('a submodule sorts with the folders but is a row of its own, and a deleted path that is real again is the real file in the filter too', () => {
  const sub: FileNode = {entryName: 'vendor-lib', entryMode: 'commit', entryIcon: '', fullPath: 'vendor-lib', submoduleUrl: 'https://example.com/lib'};
  const cache = mergeFolder(new Map(), '', 0, [file('a.txt'), sub, dir('src')], 0);
  expect(show(treeRows(cache, new Set(), fileMarks(null, '')))).toEqual(['dir:src', 'file:vendor-lib', 'file:a.txt']);
  const marks = fileMarks(diffOf([change('a.txt', 'deleted')]), 'h1');
  expect(filterRows(['a.txt'], marks, 'a.txt')[0]).toMatchObject({gone: false, mark: undefined});
});

test('folders opened at once both stay, each answer merged into the tree as it lands', async () => {
  const t = reader();
  t.r.show('a', new Set());
  await t.answer(0, 200, folderAnswer('a', [dir('x'), dir('y')]));
  t.r.open('x');
  t.r.open('y');
  await t.answer(1, 200, {sha: 'a', path: 'x', fileTreeNodes: [file('x/1')], more: 0});
  await t.answer(2, 200, {sha: 'a', path: 'y', fileTreeNodes: [file('y/1')], more: 0});
  expect(t.views.at(-1)).toBe('a:,x,y');
});

test('git answers naming the commit a read is on its way for join that read', async () => {
  const t = reader();
  t.r.show('a', new Set());
  t.r.show('a', new Set());
  expect(t.pending).toHaveLength(1);
  await t.answer(0, 200, folderAnswer('a', []));
  expect(t.views).toEqual(['a:']);
});

test('the open file: a later read supersedes one on its way, refusals say which', async () => {
  const answers: Array<(r: Response) => void> = [];
  const urls: string[] = [];
  const r = new FileReader('/o/r/agents/1', (url) => {
    urls.push(url);
    return new Promise((resolve) => {
      answers.push(resolve);
    });
  });
  const json = (status: number, body: unknown) => Response.json(body, {status});
  const first = r.read('a', 'src/x.ts');
  const second = r.read('b', 'src/x.ts'); // the commit moved meanwhile
  expect(urls[1]).toBe('/o/r/agents/1/git/files/rows?sha=b&path=src%2Fx.ts');
  answers[1](json(200, {sha: 'b', path: 'src/x.ts', kind: 'text', size: 1, raw_url: ''}));
  answers[0](json(200, {sha: 'a', path: 'src/x.ts', kind: 'text', size: 1, raw_url: ''}));
  expect(await first).toBeNull();
  expect(await second).toMatchObject({file: {sha: 'b'}});
  for (const [status, body, refused] of [[409, {error: 'stale'}, 'stale'], [404, {error: 'not_found'}, 'not_found'], [500, {}, 'failed']] as const) {
    const read = r.read('b', 'src/x.ts');
    answers.at(-1)!(json(status, body));
    expect(await read).toEqual({refused});
  }
  const dropped = r.read('b', 'src/x.ts');
  r.drop(); // the file closed
  answers.at(-1)!(json(200, {}));
  expect(await dropped).toBeNull();
});

test('changed lines: asked only for a changed text file with added lines, ranges read as line numbers', async () => {
  expect(marksLines(change('a.ts'))).toBe(true);
  for (const m of [null, change('a.ts', 'added'), change('a.ts', 'deleted'), change('a.ts', 'modified', {binary: true}), change('a.ts', 'modified', {submodule: true}), change('a.ts', 'modified', {additions: 0})]) {
    expect(marksLines(m)).toBe(false);
  }
  const answers: Array<(r: Response) => void> = [];
  const urls: string[] = [];
  const r = new ChangedReader('/o/r/agents/1', (url) => {
    urls.push(url);
    return new Promise((resolve) => {
      answers.push(resolve);
    });
  });
  const json = (status: number, body: unknown) => Response.json(body, {status});
  const first = r.read('a', 'src/x.ts', false);
  const second = r.read('b', 'src/x.ts', true);
  expect(urls).toEqual(['/o/r/agents/1/git/diff/changed?sha=a&path=src%2Fx.ts', '/o/r/agents/1/git/diff/changed?sha=b&path=src%2Fx.ts&whitespace=ignore']);
  answers[1](json(200, {path: 'src/x.ts', head_sha: 'b', lines: [[2, 4], [9, 9]]}));
  answers[0](json(200, {path: 'src/x.ts', head_sha: 'a', lines: []}));
  expect(await first).toBeNull();
  expect(await second).toEqual({sha: 'b', path: 'src/x.ts', ignoreSpace: true, lines: new Set([2, 3, 4, 9])});
  for (const [status, body, answer] of [[409, {error: 'stale'}, 'stale'], [409, {error: 'unknown'}, 'failed'], [500, {}, 'failed']] as const) {
    const read = r.read('b', 'src/x.ts', false);
    answers.at(-1)!(json(status, body));
    expect(await read).toBe(answer);
  }
});

test('the code view opens the branch while its head is the shown commit', () => {
  const branch = {state: 'ok', head_sha: 'h', url: '/o/r/src/branch/task/1'} as GitBranch;
  expect(codeViewBase('/o/r', {of: 'branch', name: 'task/1', sha: 'h'}, branch)).toBe('/o/r/src/branch/task/1');
  expect(codeViewBase('/o/r', {of: 'branch', name: 'task/1', sha: 'old'}, branch)).toBe('/o/r/src/commit/old');
  expect(codeViewBase('/o/r', {of: 'base', name: 'main', sha: 's'}, null)).toBe('/o/r/src/branch/main');
  expect(codeViewBase('/o/r', {of: 'base', name: 'main', sha: 's', upstream: true}, null)).toBe('/o/r/src/commit/s');
  expect(codeViewBase('/o/p', {of: 'branch', name: 'task/1', sha: 'h', url: '/o/p/files?chat=1'}, branch)).toBe('/o/p/files?chat=1');
});

test('a file under a page whose address ends in a query keeps the query last', () => {
  expect(fileLink('/o/p/files?chat=1&at=abc', 'a b/c.md')).toBe('/o/p/files/a%20b/c.md?chat=1&at=abc');
  expect(fileLink('/o/r/src/branch/main/', 'c.md')).toBe('/o/r/src/branch/main/c.md');
});

test('Edit: only where /git offers the editor, off while the agent works, none for a file the editor cannot take', () => {
  const edit = '/o/r/_edit/task/1-x/'; // /git's files.edit_url
  expect(fileEdit(edit, 'src/a b#.ts', false)).toEqual({url: '/o/r/_edit/task/1-x/src/a%20b%23.ts', off: false});
  expect(fileEdit(edit, 'a.ts', true)).toEqual({url: '/o/r/_edit/task/1-x/a.ts', off: true}); // queued or running
  expect(fileEdit(edit, 'a.ts', false, false)).toBeNull(); // deleted, a submodule, a link, not text
  expect(fileEdit(undefined, 'a.ts', false)).toBeNull(); // no write, no branch yet, merged, closed or gone
  expect(fileEdit('', 'a.ts', false)).toBeNull();
  const cache: FolderCache = new Map([['src', {nodes: [file('src/a.ts'), {...file('src/link'), entryMode: 'symlink'}, {...file('src/run.sh'), entryMode: 'exec'}], next: 3, more: 0}]]);
  expect([modeIn(cache, 'src/a.ts'), modeIn(cache, 'src/link'), modeIn(cache, 'lib/b.ts')]).toEqual(['blob', 'symlink', undefined]);
  expect(['blob', 'exec', 'symlink', 'commit'].map((m) => editsMode(m))).toEqual([true, true, false, false]);
  expect([editsMode(undefined), editsMode(undefined, true)]).toEqual([false, true]); // a filter match whose folder isn't read
  const links = new Set(['lib/link', 'src/link']);
  expect(['src/a.ts', 'lib/link', 'lib/b.ts'].map((p) => editsMode(foundMode(cache, links, p), true))).toEqual([true, false, true]); // a link in a folder the tree hasn't read
  const changed = {path: 'a', status: 'modified', additions: 1, deletions: 0};
  expect([changed, {...changed, link: true}, {...changed, status: 'typechanged', link: true}, {...changed, status: 'deleted'}, {...changed, binary: true}, {...changed, submodule: true}].map(changeEdits))
    .toEqual([true, false, false, false, false, false]);
});

test('Ask about this file fills the reply box under what was typed, never dropping it', () => {
  const ask = 'About `src/a b.ts`: ';
  expect(withLine('', ask)).toBe(ask);
  expect(withLine('  \n', ask)).toBe(ask);
  expect(withLine('Look at this\n\n', ask)).toBe(`Look at this\n${ask}`);
  expect(withLine(ask, ask)).toBe(`About \`src/a b.ts\`:\n${ask}`); // asked twice: both stay
});
