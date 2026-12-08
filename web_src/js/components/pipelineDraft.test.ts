import {useChangeset} from './pipelineDraft.ts';

test('the changeset queue runs requests in order and a discard drops the queued ones', async () => {
  const cs = useChangeset('o/ci-queue', 'main');
  expect(useChangeset('o/ci-queue', 'main')).toBe(cs); // every app on the page shares it
  const ran: string[] = [];
  let release: (() => void) | undefined;
  const first = cs.queue(async (live) => {
    await new Promise<void>((r) => release = r);
    ran.push(live() ? 'first live' : 'first dropped');
  });
  cs.queue(() => {
    ran.push('second');
    return Promise.resolve();
  });
  cs.put('a.yaml', {op: 'create', original: '', content: 'jobs:\n', count: 0, blob: ''});
  expect(cs.total.value).toBe(1);
  await vi.waitFor(() => expect(release).toBeDefined()); // the first request is running
  cs.discard();
  release!();
  await first;
  await cs.drain();
  expect(ran).toEqual(['first dropped']);
  expect(cs.files.value).toEqual({});
  expect(cs.busy.value).toBe(0);
  expect(sessionStorage.getItem('pb-drafts:o/ci-queue:main')).toBeNull();
});

test('leaving with unsaved changes asks, except for another builder page', () => {
  window.history.replaceState(null, '', '/o/code/pipelines?file=a.yaml');
  const cs = useChangeset('o/ci-leave', 'main');
  const leave = () => !window.dispatchEvent(new Event('beforeunload', {cancelable: true})); // true when it asks
  expect(leave()).toBe(false);
  cs.put('a.yaml', {op: 'create', original: '', content: 'jobs:\n', count: 1, blob: ''});
  expect(leave()).toBe(true);
  const link = (href: string) => {
    const a = document.createElement('a');
    document.body.append(a);
    a.href = href;
    a.addEventListener('click', (e) => e.preventDefault());
    a.click();
  };
  link('/o/code/pipelines/a.yaml/build?ref=main');
  expect(leave()).toBe(false);
  link('/o/code/issues');
  expect(leave()).toBe(true);
  cs.discard();
});
