import {ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {byBranch, changesetOfRows, copyPath, migrateStored, resolveMoved, rowFiles, useLiveSync, type LiveData, type LiveRow} from './pipelineLive.ts';
import type {Changeset} from './PipelineNodeEditor.utils.ts';

vi.mock('../modules/fetch.ts', () => ({POST: vi.fn()}));
const post = vi.mocked(POST);
const head = 'a'.repeat(40);
const answer = (status: number, json: object) => Response.json(json, {status});

function liveOf(rows: LiveRow[]): LiveData {
  return {
    repo: 'o/ci', branch: 'main', unsaved_link: '/o/ci/pipelines/unsaved', undo_link: '', history_link: '', settings_link: '', head,
    can_save: true, can_ask: true, linked: 1, draft_branch: 'drafts/1', files_link: '/o/ci/pipelines/files', rows, more: [], old_drafts: [], asks: [],
  };
}
const file = (path: string, content: string, extra = {}) => ({path, op: 'update' as const, content, original: 'old\n', blob: 'b1', ...extra});
function setup(rows: LiveRow[]) {
  const live = liveOf(rows);
  const opened = changesetOfRows(rows);
  const files = ref<Changeset>(opened.files);
  const sync = useLiveSync(live, () => files.value, opened);
  return {files, sync};
}
const sent = (i: number) => (post.mock.calls[i][1] as {data: any}).data;

beforeEach(() => post.mockReset());

test('opening writes nothing; each edit writes its row over the version last read, newest content last', async () => {
  const {files, sync} = setup([{path: 'a.yaml', version: 3, base: head, files: [file('a.yaml', 'one\n', {count: 2})]}]);
  sync.schedule();
  expect(await sync.drain()).toBe(true);
  expect(post).not.toHaveBeenCalled();

  let release!: (r: Response) => void;
  post.mockImplementationOnce(() => new Promise((r) => release = r));
  post.mockResolvedValueOnce(answer(200, {version: 5, base: head}));
  files.value = {...files.value, 'a.yaml': {...files.value['a.yaml'], content: 'two\n', count: 3}};
  sync.schedule();
  files.value = {...files.value, 'a.yaml': {...files.value['a.yaml'], content: 'three\n', count: 4}};
  sync.schedule(); // the row is busy: it goes once the first answers
  expect(sync.settledNow()).toBe(false);
  release(answer(200, {version: 4, base: head}));
  expect(await sync.drain()).toBe(true);
  expect(post).toHaveBeenCalledTimes(2);
  expect(sent(0)).toMatchObject({path: 'a.yaml', version: 3, files: [{content: 'two\n'}]});
  expect(sent(1)).toMatchObject({path: 'a.yaml', version: 4, files: [{content: 'three\n', count: 4}]});
});

test('a new file gets its own row on the page head, and dropping it all discards the row', async () => {
  const {files, sync} = setup([]);
  post.mockResolvedValueOnce(answer(200, {version: 1, base: head}));
  files.value = {'b.yaml': {op: 'create', content: 'jobs:\n', original: '', blob: '', count: 0}};
  sync.schedule();
  expect(await sync.drain()).toBe(true);
  expect(sent(0)).toMatchObject({path: 'b.yaml', version: 0, base: head, files: [{path: 'b.yaml', op: 'create', count: 0}]});
  expect(sent(0).files[0].blob).toBeUndefined();
  const reopened = changesetOfRows([{path: 'b.yaml', version: 1, base: head, files: [file('b.yaml', 'jobs:\n', {op: 'create', original: '', blob: ''})]}]);
  expect(reopened.files['b.yaml'].count).toBe(0); // making it is its one change, after a reload too
  post.mockResolvedValueOnce(answer(200, {ok: true}));
  files.value = {};
  sync.schedule();
  expect(await sync.drain()).toBe(true);
  expect(post.mock.calls[1][0]).toBe('/o/ci/pipelines/unsaved/discard');
  expect(sent(1)).toEqual({path: 'b.yaml', version: 1});
});

test('a failed write keeps the edit and blocks until Retry writes it', async () => {
  const {files, sync} = setup([]);
  post.mockResolvedValueOnce(answer(500, {errorMessage: 'down'}));
  files.value = {'b.yaml': {op: 'create', content: 'x\n', original: '', blob: '', count: 1}};
  sync.schedule();
  expect(await sync.drain()).toBe(false);
  expect(sync.failed.value).toEqual({'b.yaml': 'down'});
  expect(files.value['b.yaml'].content).toBe('x\n');
  post.mockResolvedValueOnce(answer(200, {version: 1, base: head}));
  sync.retry('b.yaml');
  expect(await sync.drain()).toBe(true);
  expect(sync.failed.value).toEqual({});
});

test('a row changed somewhere else waits for Keep mine, which writes over the version it has now', async () => {
  const {files, sync} = setup([{path: 'a.yaml', version: 2, base: head, files: [file('a.yaml', 'one\n')]}]);
  post.mockResolvedValueOnce(answer(409, {changed: true, path: 'a.yaml', current: {version: 7, files: [file('a.yaml', 'theirs\n')]}}));
  files.value = {'a.yaml': {...files.value['a.yaml'], content: 'mine\n'}};
  sync.schedule();
  expect(await sync.drain()).toBe(false);
  expect(sync.conflicts.value).toMatchObject([{row: 'a.yaml', files: ['a.yaml'], current: {version: 7}}]);
  sync.schedule(); // held: nothing goes until the person picks
  expect(post).toHaveBeenCalledTimes(1);
  post.mockResolvedValueOnce(answer(200, {version: 8, base: head}));
  sync.keepMine('a.yaml');
  expect(await sync.drain()).toBe(true);
  expect(sent(1)).toMatchObject({version: 7, files: [{content: 'mine\n'}]});
});

test('a row saved or discarded elsewhere is put back at version 0 by Keep mine, or left as is by Take theirs', async () => {
  const {files, sync} = setup([{path: 'a.yaml', version: 2, base: head, files: [file('a.yaml', 'one\n')]}]);
  post.mockResolvedValueOnce(answer(409, {changed: true, path: 'a.yaml', current: null}));
  files.value = {'a.yaml': {...files.value['a.yaml'], content: 'mine\n'}};
  sync.schedule();
  await sync.drain();
  sync.adopt('a.yaml'); // Take theirs: the page then reloads with what the server has
  expect(sync.conflicts.value).toEqual([]);
  expect(await sync.drain()).toBe(true);
  post.mockResolvedValueOnce(answer(409, {changed: true, path: 'a.yaml', current: null}));
  files.value = {'a.yaml': {...files.value['a.yaml'], content: 'mine again\n'}};
  sync.schedule();
  await sync.drain();
  post.mockResolvedValueOnce(answer(200, {version: 1, base: head}));
  sync.keepMine('a.yaml');
  expect(await sync.drain()).toBe(true);
  expect(post.mock.calls.at(-1)![1]).toMatchObject({data: {version: 0}});
});

test('a file two rows change is shown from the first, and picking one rewrites the other without it', async () => {
  const rows: LiveRow[] = [
    {path: 'a.yaml', version: 1, base: head, files: [file('a.yaml', 'mine\n')]},
    {path: 'agent', version: 4, base: head, files: [file('a.yaml', 'agent\n'), file('c.yaml', 'c\n')]},
  ];
  const opened = changesetOfRows(rows);
  expect(opened.overlaps).toEqual([{file: 'a.yaml', rows: ['a.yaml', 'agent']}]);
  expect(opened.files['a.yaml'].content).toBe('mine\n');
  expect(rowFiles(opened.files, opened.owner)).toEqual({'a.yaml': ['a.yaml'], agent: ['c.yaml']});

  const files = ref<Changeset>(opened.files);
  const sync = useLiveSync(liveOf(rows), () => files.value, opened);
  expect(await sync.drain()).toBe(false); // held until picked
  post.mockImplementation(() => Promise.resolve(answer(200, {version: 9, base: head, ok: true})));
  files.value = sync.pick('a.yaml', 'agent', files.value);
  expect(files.value['a.yaml'].content).toBe('agent\n');
  sync.schedule();
  expect(await sync.drain()).toBe(true);
  const calls = post.mock.calls.map(([url, opts]) => [url, (opts as {data: any}).data]);
  expect(calls).toContainEqual(['/o/ci/pipelines/unsaved/discard', {path: 'a.yaml', version: 1}]); // its only file went to the agent's
  expect(calls).toHaveLength(1); // the agent's row already holds its own version
});

test('a write whose answer was lost is taken as written when the row holds it already', async () => {
  const {files, sync} = setup([]);
  post.mockRejectedValueOnce(new TypeError('network'));
  files.value = {'b.yaml': {op: 'create', content: 'jobs:\n', original: '', blob: '', count: 1}};
  sync.schedule();
  expect(await sync.drain()).toBe(false);
  post.mockResolvedValueOnce(answer(409, {changed: true, current: {version: 1, base: head, files: [{path: 'b.yaml', op: 'create', content: 'jobs:\n', count: 1}]}}));
  sync.retry();
  expect(await sync.drain()).toBe(true);
  expect(sync.conflicts.value).toEqual([]);
  post.mockResolvedValueOnce(answer(200, {version: 2, base: head}));
  files.value = {'b.yaml': {...files.value['b.yaml'], content: 'jobs: {}\n'}};
  sync.schedule();
  expect(await sync.drain()).toBe(true);
  expect(sent(2).version).toBe(1);
});
test('edits the browser kept from before move in, each leaving the browser once written', () => {
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {'a.yaml': {op: 'update', content: 'x', original: 'o', blob: 'b', count: 1}}}));
  sessionStorage.setItem('pb-drafts:o/ci:drafts/1', JSON.stringify({files: {
    'a.yaml': {op: 'update', content: 'x', original: 'o', blob: 'b', count: 1},
    'n.yaml': {op: 'create', content: 'y', original: '', blob: '', count: 1},
  }}));
  const {files, forget, older} = migrateStored('o/ci', ['main', 'drafts/1'], {});
  expect(Object.keys(files).sort()).toEqual(['a.yaml', 'n.yaml']);
  expect(older).toEqual([]);
  expect(JSON.parse(sessionStorage.getItem('pb-drafts:o/ci:drafts/1')!).files).not.toHaveProperty('a.yaml'); // the same copy twice: one goes
  forget('n.yaml');
  forget('a.yaml');
  expect(sessionStorage.getItem('pb-drafts:o/ci:main')).toBeNull();
  expect(sessionStorage.getItem('pb-drafts:o/ci:drafts/1')).toBeNull();
  expect(Object.keys(migrateStored('o/ci', ['main', 'drafts/1'], {}).files)).toEqual([]); // as after a save and a reload
});

test('an edit the browser kept that differs from what the page shows of the file waits for keep both or drop', () => {
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {
    'a.yaml': {op: 'update', content: 'old edit', original: 'o', blob: 'b', count: 1},
    's.yaml': {op: 'update', content: 'same', original: 'o', blob: 'b', count: 1},
    'd.yaml': {op: 'delete', content: '', original: 'o', blob: 'b', count: 1},
    'n.yaml': {op: 'update', content: 'mine', original: 'o', blob: 'b', count: 1},
  }}));
  sessionStorage.setItem('pb-drafts:o/ci:drafts/1', JSON.stringify({files: {'n.yaml': {op: 'update', content: 'draft', original: 'o', blob: 'b', count: 1}}}));
  const server = {
    'a.yaml': {op: 'update' as const, content: 'newer', original: 'o', blob: 'b', count: 1},
    's.yaml': {op: 'update' as const, content: 'same', original: 'o', blob: 'b', count: 1},
    'd.yaml': {op: 'update' as const, content: 'kept', original: 'o', blob: 'b', count: 1},
  };
  const {files, older, forget, dropOlder} = migrateStored('o/ci', ['main', 'drafts/1'], server);
  expect(files['a.yaml'].content).toBe('newer'); // the server's is shown
  expect(files['n.yaml'].content).toBe('mine'); // production's page's edits come first
  expect(older.map((o) => `${o.branch}:${o.path}`)).toEqual(['main:a.yaml', 'drafts/1:n.yaml']); // a same copy and a delete have nothing to keep
  expect(Object.keys(JSON.parse(sessionStorage.getItem('pb-drafts:o/ci:main')!).files).sort()).toEqual(['a.yaml', 'n.yaml']);
  forget('a.yaml'); // the server writing its row doesn't drop the browser's before the person picks
  forget('n.yaml');
  expect(JSON.parse(sessionStorage.getItem('pb-drafts:o/ci:main')!).files).toEqual({'a.yaml': expect.anything()});
  expect(JSON.parse(sessionStorage.getItem('pb-drafts:o/ci:drafts/1')!).files).toHaveProperty('n.yaml');
  const again = migrateStored('o/ci', ['main', 'drafts/1'], {...server, 'n.yaml': {...files['n.yaml']}}); // the moved-in copy is the server's now
  expect(again.older.map((o) => o.file.content)).toEqual(['old edit', 'draft']); // offered again after a reload
  for (const o of older) dropOlder(o);
  expect(sessionStorage.getItem('pb-drafts:o/ci:main')).toBeNull();
  expect(sessionStorage.getItem('pb-drafts:o/ci:drafts/1')).toBeNull();
});

test('a browser copy kept both already goes once the server has its new file', () => {
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {'a.yaml': {op: 'update', content: 'old edit', original: 'o', blob: 'b', count: 1, kept: 'a-browser-copy.yaml'}}}));
  const shown = {op: 'update' as const, content: 'newer', original: 'o', blob: 'b', count: 1};
  expect(migrateStored('o/ci', ['main'], {'a.yaml': shown}).older).toHaveLength(1); // its write never happened: offered again
  const other = {op: 'create' as const, content: 'another tab\'s', original: '', blob: '', count: 0};
  expect(migrateStored('o/ci', ['main'], {'a.yaml': shown, 'a-browser-copy.yaml': other}).older).toHaveLength(1); // another file took the name
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {'a.yaml': {op: 'update', content: '', original: 'o', blob: 'b', count: 1, kept: 'a-browser-copy.yaml'}}}));
  const gone = {op: 'delete' as const, content: '', original: '', blob: '', count: 0};
  expect(migrateStored('o/ci', ['main'], {'a.yaml': shown, 'a-browser-copy.yaml': gone}).older).toHaveLength(1); // a delete there holds no copy
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {'a.yaml': {op: 'update', content: 'old edit', original: 'o', blob: 'b', count: 1, kept: 'a-browser-copy.yaml'}}}));
  const copy = {op: 'create' as const, content: 'old edit', original: '', blob: '', count: 0};
  expect(migrateStored('o/ci', ['main'], {'a.yaml': shown, 'a-browser-copy.yaml': copy}).older).toEqual([]);
  expect(sessionStorage.getItem('pb-drafts:o/ci:main')).toBeNull();
});

test('a second copy is named beside the file', () => {
  expect(copyPath('p/build.yaml', 1)).toBe('p/build-browser-copy.yaml');
  expect(copyPath('nodes/check.yml', 2)).toBe('nodes/check-browser-copy-2.yml');
});

test('a rename whose new name production took replaces that file, and its old name still goes', () => {
  const files: Changeset = {'b.yaml': {op: 'rename', from: 'a.yaml', content: 'mine\n', original: 'a\n', blob: 'ba', count: 1}};
  const moved = {head, files: [{path: 'b.yaml', content: 'theirs\n', blob: 'bb'}]};
  const r = resolveMoved(files, moved, {'b.yaml': 'mine'});
  expect(r.dropped).toBe(false);
  expect(r.files).toEqual({
    'b.yaml': {op: 'update', from: undefined, content: 'mine\n', original: 'theirs\n', blob: 'bb', count: 1},
    'a.yaml': {op: 'delete', content: '', original: 'a\n', blob: 'ba', count: 1},
  });
  expect(r.touched.sort()).toEqual(['a.yaml', 'b.yaml']);
  const gone = resolveMoved(files, {head, files: [...moved.files, {path: 'a.yaml', content: '', gone: true}]}, {'b.yaml': 'mine'});
  expect(Object.keys(gone.files)).toEqual(['b.yaml']); // production deleted the old name already
  const live = resolveMoved(files, moved, {'b.yaml': 'live'});
  expect(live).toMatchObject({files: {}, dropped: true});
});

test("picking a row that renamed the file away drops the other row's change to it, and keeps that row's other files", () => {
  const rows: LiveRow[] = [
    {path: 'a.yaml', version: 1, base: head, files: [file('a.yaml', 'mine\n')]},
    {path: 'agent', version: 4, base: head, files: [file('b.yaml', 'moved\n', {op: 'rename', from: 'a.yaml'}), file('c.yaml', 'c\n')]},
  ];
  const opened = changesetOfRows(rows);
  expect(opened.overlaps).toEqual([{file: 'a.yaml', rows: ['a.yaml', 'agent']}]);
  const sync = useLiveSync(liveOf(rows), () => opened.files, opened);
  const next = sync.pick('a.yaml', 'agent', opened.files);
  expect(Object.keys(next).sort()).toEqual(['b.yaml', 'c.yaml']);
  expect(next['b.yaml']).toMatchObject({op: 'rename', from: 'a.yaml'});
  const back = useLiveSync(liveOf(rows), () => opened.files, changesetOfRows(rows)).pick('a.yaml', 'a.yaml', opened.files);
  expect(Object.keys(back).sort()).toEqual(['a.yaml', 'c.yaml']); // the agent's rename of it goes, its c.yaml stays
});

test('picking the row the page showed keeps edits made while the pick waited', () => {
  const rows: LiveRow[] = [
    {path: 'a.yaml', version: 1, base: head, files: [file('a.yaml', 'mine\n')]},
    {path: 'agent', version: 4, base: head, files: [file('a.yaml', 'agent\n')]},
  ];
  const opened = changesetOfRows(rows);
  const edited: Changeset = {'a.yaml': {...opened.files['a.yaml'], content: 'mine, edited\n'}};
  const sync = useLiveSync(liveOf(rows), () => edited, opened);
  expect(sync.pick('a.yaml', 'a.yaml', edited)['a.yaml'].content).toBe('mine, edited\n');
});

test('the toast names each branch once, with the repositories its next push runs the pipeline in', () => {
  expect(byBranch([{repo: 'o/a', branch: 'main'}, {repo: 'o/b', branch: 'dev'}, {repo: 'o/c', branch: 'main'}]))
    .toEqual([{branch: 'main', repos: ['o/a', 'o/c']}, {branch: 'dev', repos: ['o/b']}]);
});
