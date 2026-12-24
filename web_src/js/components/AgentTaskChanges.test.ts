import AgentTaskChanges from './AgentTaskChanges.vue';
import {createApp, h, nextTick, reactive, shallowRef} from 'vue';
import {clearDrafts} from '../features/agents/drafts.ts';
import {useLineNotes} from '../features/agents/line-notes.ts';
import type {DiffRow} from '../features/agents/diff-view.ts';

const server: {head: string, files: Record<string, string[]>, down: boolean} = vi.hoisted(() => ({head: '', files: {}, down: false}));
vi.mock('../modules/fetch.ts', () => ({
  GET: vi.fn((url: string) => {
    const {pathname, searchParams} = new URL(url, 'http://localhost');
    const path = searchParams.get('path') ?? '';
    const lines = server.files[path];
    if (server.down && pathname.endsWith('/git/files/rows')) return new Response(null, {status: 500});
    if (searchParams.get('sha') !== server.head) return Response.json({error: 'stale'}, {status: 409});
    if (pathname.endsWith('/git/diff')) {
      const files = Object.keys(server.files).map((p) => ({path: p, status: 'added', additions: 1, deletions: 0}));
      return Response.json({base_sha: 'b', head_sha: server.head, compare_url: '/c', files, more: 0, additions: 1, deletions: 0});
    }
    if (!lines) return Response.json({error: 'not_found'}, {status: 404});
    const rows: DiffRow[] = lines.map((html, i) => ({kind: 'add', new: i + 1, html}));
    return Response.json(pathname.endsWith('/git/files/rows') ? {kind: 'text', rows: lines, sha: server.head, path} : {path, head_sha: server.head, rows});
  }),
}));
class Observer {
  cb: IntersectionObserverCallback;
  constructor(cb: IntersectionObserverCallback) { this.cb = cb }
  observe(target: Element) { this.cb([{target, isIntersecting: true, contentRect: {width: 300}} as any], this as any) }
  unobserve() {}
  disconnect() {}
}

test('a note stays with its lines over a push, also while it is being written', async () => {
  vi.stubGlobal('IntersectionObserver', Observer);
  vi.stubGlobal('ResizeObserver', Observer);
  window.config.signedUserId = 1;
  clearDrafts();
  const texts = new Proxy<Record<string, string>>({}, {get: (_, key) => ({line_note_line: 'line %[1]d'} as any)[key] ?? String(key)});
  const draft = shallowRef('');
  const notes = useLineNotes(1, 1, draft, shallowRef(false), texts);
  const props = reactive({git: null as any, taskUrl: '/o/r/agents/1', texts, ask: true, working: false, notes});
  const git = (sha: string) => ({branch: {head_sha: sha}, commits: []}) as any;
  const push = (sha: string, files: Record<string, string[]>) => {
    server.head = sha;
    server.files = files;
    props.git = git(sha);
  };
  push('s1', {'a.go': ['one', 'two', 'three']});
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp({render: () => h(AgentTaskChanges, {...props})});
  app.mount(root);
  const click = async (line: number) => {
    await vi.waitFor(() => expect(root.querySelectorAll('.agent-patch-num').length).toBeGreaterThan(0));
    root.querySelector(`.agent-patch-num[data-row="${CSS.escape(String(line - 1))}"]`)!.dispatchEvent(new MouseEvent('mousedown', {bubbles: true}));
    window.dispatchEvent(new MouseEvent('mouseup'));
    await nextTick();
  };
  const write = async (text: string) => {
    const input = root.querySelector('textarea')!;
    input.value = text;
    input.dispatchEvent(new Event('input'));
    await nextTick();
  };
  await click(2);
  await write('Rename two.');
  await click(3); // more lines, the words stay
  expect(notes.list).toHaveLength(0);
  await click(2); // back to one
  root.querySelector<HTMLButtonElement>('.agent-note .primary')!.click();
  await nextTick();
  expect(notes.list).toMatchObject([{path: 'a.go', start: 2, end: 2, text: 'Rename two.'}]);

  await click(3);
  await write('Half a');
  push('s2', {'a.go': ['zero', 'one', 'two', 'three']});
  await vi.waitFor(() => expect(notes.list).toMatchObject([{start: 3, sha: 's2'}]));
  await vi.waitFor(() => expect(root.querySelector('textarea')!.value).toBe('Half a'));
  expect(root.querySelector('.agent-changes-patch textarea')!.closest('.agent-note')!.textContent).toContain('line 4');

  server.down = true; // a file that can't be read now: what was being written shows in the bar
  push('s2b', {'a.go': ['zero', 'one', 'two', 'three']});
  await vi.waitFor(() => expect(root.querySelector<HTMLTextAreaElement>('.agent-notes textarea')!.value).toBe('Half a'));
  expect(notes.list).toMatchObject([{start: 3, sha: 's2'}]);
  server.down = false;

  push('s3', {'a.go': ['zero', 'one', 'TWO', 'three']});
  await vi.waitFor(() => expect(notes.list).toMatchObject([{stale: true, sha: 's3', quote: ['two']}]));
  root.querySelector<HTMLButtonElement>('.agent-notes-bar [aria-expanded]')!.click();
  await nextTick();
  expect(root.querySelector('.agent-notes-quote')!.textContent).toBe('two');

  push('s4', {'b.go': ['x']}); // the file is gone: what was being written moves to the bar
  await vi.waitFor(() => expect(notes.list).toMatchObject([{stale: true, sha: 's4'}]));
  expect(root.querySelector<HTMLTextAreaElement>('.agent-notes textarea')!.value).toBe('Half a');
  root.querySelector<HTMLButtonElement>('.agent-notes [aria-label="line_note_edit"]')!.click();
  await nextTick();
  notes.remove(notes.list.find((n) => n.text === 'Rename two.')!.id); // in another tab, say: the words being edited stay
  await nextTick();
  expect(root.querySelector<HTMLTextAreaElement>('.agent-notes textarea')!.value).toBe('Rename two.');
  expect(notes.list).toMatchObject([{text: 'Half a', stale: true}]);
  app.unmount();
  expect(useLineNotes(1, 1, draft, shallowRef(false), texts).box()).toMatchObject({id: '', text: 'Rename two.'}); // a reload
  vi.unstubAllGlobals();
});
