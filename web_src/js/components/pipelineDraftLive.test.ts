import {POST} from '../modules/fetch.ts';

vi.mock('../modules/fetch.ts', () => ({POST: vi.fn()}));
const post = vi.mocked(POST);
const answer = (status: number, json: object) => Response.json(json, {status});
const sent = (i: number) => (post.mock.calls[i][1] as {data: any}).data;
const head = 'a'.repeat(40);

test('keep both adds the browser copy beside the shown file at a name the server finds free, and the browser keeps it until written', async () => {
  const el = document.createElement('div');
  el.id = 'pb-live-data';
  el.setAttribute('data-live', JSON.stringify({
    repo: 'o/ci', branch: 'main', unsaved_link: '/o/ci/pipelines/unsaved', files_link: '/o/ci/pipelines/files', head, can_save: true, can_ask: true,
    linked: 1, draft_branch: 'drafts/1', rows: [{path: 'a.yaml', version: 3, base: head, files: [{path: 'a.yaml', op: 'update', content: 'newer', original: 'o', blob: 'b'}]}],
  }));
  document.body.append(el);
  sessionStorage.setItem('pb-drafts:o/ci:main', JSON.stringify({files: {'a.yaml': {op: 'update', content: 'old edit', original: 'o', blob: 'b', count: 1}}}));
  const {useChangeset} = await import('./pipelineDraft.ts'); // reads the page's live data on first use
  const cs = useChangeset('o/ci', 'main');
  expect(cs.files.value['a.yaml'].content).toBe('newer');
  expect(cs.older.value.map((o) => o.path)).toEqual(['a.yaml']);

  post.mockResolvedValueOnce(answer(400, {errorMessage: 'a-browser-copy.yaml exists: pick another name'}));
  post.mockResolvedValueOnce(answer(200, {entries: {'a-browser-copy-2.yaml': {op: 'create', content: 'old edit'}}}));
  let release!: (r: Response) => void;
  post.mockImplementationOnce(() => new Promise((r) => release = r)); // the new file's row
  expect(await cs.keepBoth(cs.older.value[0])).toBe('');
  expect(sent(0).path).toBe('a-browser-copy.yaml');
  expect(sent(1)).toMatchObject({op: 'keep', path: 'a-browser-copy-2.yaml', content: 'old edit'});
  expect(sent(1).drafts['a.yaml'].content).toBe('newer'); // the shown changes stay as they are
  expect(cs.files.value['a-browser-copy-2.yaml'].content).toBe('old edit');
  expect(cs.files.value['a.yaml'].content).toBe('newer');
  expect(cs.older.value).toEqual([]);
  await vi.waitFor(() => expect(release).toBeDefined());
  expect(JSON.parse(sessionStorage.getItem('pb-drafts:o/ci:main')!).files['a.yaml'].kept).toBe('a-browser-copy-2.yaml'); // not written yet
  release(answer(200, {version: 1, base: head}));
  expect(await cs.drain()).toBe(true);
  expect(sessionStorage.getItem('pb-drafts:o/ci:main')).toBeNull();
});
