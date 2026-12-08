import {TaskFeed, type FeedConnection} from './task-feed.ts';
import type {AgentEvent} from './chat-model.ts';

class FakeSocket {
  listeners: Record<string, Array<(e: any) => void>> = {};
  closedWith: number | null = null;
  addEventListener(type: string, fn: (e: any) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  close(code: number) {
    this.closedWith = code;
  }
  send(msg: any) {
    for (const fn of this.listeners.message ?? []) fn({data: JSON.stringify(msg)});
  }
  serverClose(code: number) {
    for (const fn of this.listeners.close ?? []) fn({code});
  }
}

const event = (seq: number, kind = 'message.agent'): AgentEvent => ({seq, id: `id${seq}`, kind, time: '', attempt: 'a1', actor: {type: 'agent'}, data: {text: `t${seq}`}});

// setup is a feed over a server whose task has the events given, which a test can add to
function setup(opts: {live?: boolean, may?: Record<string, boolean>} = {}) {
  const server: AgentEvent[] = [];
  let head = 0;
  const sockets: FakeSocket[] = [], deltas: string[] = [], connections: FeedConnection[] = [], contexts: any[] = [];
  const get = vi.fn((url: string) => {
    const u = new URL(url, 'http://localhost');
    const body = u.pathname.endsWith('/events') ?
      {events: server.filter((e) => e.seq! > Number(u.searchParams.get('after'))), next: 0, html: {}, users: {}} :
      {task: {status: 'running'}, may: opts.may ?? {}, users: {}};
    return Promise.resolve({ok: true, status: 200, json: () => Promise.resolve(body)} as Response);
  });
  const feed = new TaskFeed({
    stateUrl: '/o/r/agents/1/state', eventsUrl: '/o/r/agents/1/events', liveUrl: opts.live === false ? '' : '/o/r/agents/1/live',
    head: () => head,
    status: 'running',
    onEvents: (page) => { head = Math.max(head, ...page.events.map((e) => e.seq!)) },
    onDelta: (e) => { deltas.push(`${e.data.text}@${head}`) },
    onState: () => {},
    onConnection: (c) => { connections.push(c) },
    onContext: (m) => { contexts.push(m) },
    newSocket: () => {
      const s = new FakeSocket();
      sockets.push(s);
      return s as unknown as WebSocket;
    },
    random: () => 0.5,
    get, // not a mock of the fetch module, which other test files mock in the same browser at once
  });
  return {feed, server, sockets, deltas, connections, contexts, get, head: () => head};
}

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

test('a delta sent after an event the feed has yet to fetch waits for it', async () => {
  const {feed, server, sockets, deltas} = setup();
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.runOnlyPendingTimersAsync();
  server.push(event(1));
  sockets[0].send({kind: 'delta.message', stream: 'a1', offset: 0, after: 1, data: {text: 'next'}});
  expect(deltas).toEqual([]); // the text before it isn't here yet
  await feed.refresh();
  expect(deltas).toEqual(['next@1']);
  feed.stop();
});

test('a context report reaches the page without reading the task again', async () => {
  const {feed, sockets, contexts, get} = setup();
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.runOnlyPendingTimersAsync();
  const reads = get.mock.calls.length;
  sockets[0].send({type: 'context', turn: 't1', used_tokens: 5, window_tokens: 10});
  expect(contexts).toEqual([{type: 'context', turn: 't1', used_tokens: 5, window_tokens: 10}]);
  expect(get).toHaveBeenCalledTimes(reads);
  feed.stop();
});

test('a state hint, or a command of the page\'s own, reads the state with no new event', async () => {
  const {feed, sockets, get} = setup();
  const stateReads = () => get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.runOnlyPendingTimersAsync();
  expect(stateReads()).toBe(0);
  sockets[0].send({type: 'state'});
  await vi.runOnlyPendingTimersAsync();
  expect(stateReads()).toBe(1);
  await feed.refresh();
  expect(stateReads()).toBe(1);
  await feed.refresh({state: true});
  expect(stateReads()).toBe(2);
  feed.stop();
});

test('a published or deleted artifact, or a reconnect, reads the state again, for the side panel', async () => {
  const {feed, server, sockets, get} = setup();
  const stateReads = () => get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.runOnlyPendingTimersAsync();
  for (const [i, kind] of ['artifact.published', 'artifact.deleted'].entries()) {
    server.push(event(i + 1, kind));
    sockets[0].send(server.at(-1));
    await vi.runOnlyPendingTimersAsync();
    expect(stateReads()).toBe(i + 1);
  }
  sockets[0].serverClose(1006); // the state may change while the page is away, with no event, as a delete
  await vi.runOnlyPendingTimersAsync();
  sockets.at(-1)!.send({type: 'ready', head: 2});
  await vi.runOnlyPendingTimersAsync();
  expect(stateReads(), 'a reconnect reads the state, with no new event').toBe(3);
  feed.stop();
});

test('a state hint during a state read reads it again after', async () => {
  const {feed, sockets, get} = setup();
  const stateReads = () => get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.runOnlyPendingTimersAsync();
  let answer: (() => void) | null = null;
  const fallback = get.getMockImplementation()!;
  get.mockImplementation((url: string) => url.endsWith('/state') && !answer ? new Promise((resolve) => {
    answer = () => resolve(fallback(url));
  }) : fallback(url)); // holds the first state read
  const first = feed.refresh({state: true});
  await vi.waitFor(() => expect(stateReads()).toBe(1));
  sockets[0].send({type: 'state'}); // the receipt finished after the server read the state
  answer!();
  await first;
  expect(stateReads()).toBe(2);
  feed.stop();
});

test('a task deletable soon reads the state once more after the host lets go', async () => {
  const {feed, get} = setup({live: false, may: {delete_soon: true}});
  const stateReads = () => get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  feed.start();
  feed.watchState({task: {}, may: {delete_soon: true}, users: {}});
  feed.watchState({task: {}, may: {delete_soon: true}, users: {}}); // one timer, not two
  await vi.advanceTimersByTimeAsync(30000);
  expect(stateReads()).toBe(0);
  await vi.advanceTimersByTimeAsync(1000);
  expect(stateReads()).toBe(1); // and that read, still soon, sets the next
  await vi.advanceTimersByTimeAsync(31000);
  expect(stateReads()).toBe(2);
  feed.stop();
});

test('a task with pipeline runs reads the state again: often while one runs, rarely once all are done', async () => {
  const {feed, get} = setup({live: true});
  const stateReads = () => get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  const runs = (status: string) => ({task: {}, may: {}, users: {}, pipeline_runs: {runs: [{id: 1, pipeline: 'build', status, status_label: status, ref_label: 'main', created: '', url: ''}]}}) as any;
  feed.start();
  feed.watchRuns({task: {}, may: {}, users: {}});
  await vi.advanceTimersByTimeAsync(60000);
  expect(stateReads()).toBe(0); // no runs, no reads
  feed.watchRuns(runs('running'));
  feed.watchRuns(runs('running')); // one timer, not two
  await vi.advanceTimersByTimeAsync(15000);
  expect(stateReads()).toBe(1);
  feed.stop();

  const done = setup({live: true});
  const doneReads = () => done.get.mock.calls.filter(([url]) => url.endsWith('/state')).length;
  done.feed.start();
  done.feed.watchRuns(runs('success'));
  await vi.advanceTimersByTimeAsync(15000);
  expect(doneReads()).toBe(0);
  await vi.advanceTimersByTimeAsync(45000);
  expect(doneReads()).toBe(1);
  done.feed.stop();
});

test('closes: gone stops for good, signed out keeps asking, others reconnect with backoff', async () => {
  let {feed, sockets, connections} = setup();
  feed.start();
  sockets[0].serverClose(4404);
  await vi.advanceTimersByTimeAsync(60000);
  expect(sockets).toHaveLength(1);
  expect(connections.at(-1)).toBe('gone');

  ({feed, sockets} = setup());
  feed.start();
  sockets[0].serverClose(4409);
  await vi.advanceTimersByTimeAsync(0);
  expect(sockets).toHaveLength(2); // the first replay is at once
  sockets[1].serverClose(4409); // again before it was live a while: a second, as random() is 0.5
  await vi.advanceTimersByTimeAsync(900);
  expect(sockets).toHaveLength(2);
  await vi.advanceTimersByTimeAsync(200);
  expect(sockets).toHaveLength(3);
  feed.stop();
});

test('a socket that never opens leaves the feed asking every 15 seconds', async () => {
  const {feed, sockets, get} = setup();
  feed.start();
  await vi.advanceTimersByTimeAsync(0);
  const asked = get.mock.calls.length;
  sockets[0].serverClose(1006);
  await vi.advanceTimersByTimeAsync(15000);
  expect(get.mock.calls.length).toBeGreaterThan(asked);
  feed.stop();
  const stoppedAt = get.mock.calls.length;
  await vi.advanceTimersByTimeAsync(120000);
  expect(get.mock.calls.length).toBe(stoppedAt); // nothing after stop
});

test('a socket silent for 75 seconds is dropped and replaced', async () => {
  const {feed, sockets} = setup();
  feed.start();
  sockets[0].send({type: 'ready', head: 0});
  await vi.advanceTimersByTimeAsync(74000);
  expect(sockets[0].closedWith).toBeNull();
  await vi.advanceTimersByTimeAsync(27000); // the check after it went silent for longer
  expect(sockets[0].closedWith).toBe(4000);
  await vi.advanceTimersByTimeAsync(2000);
  expect(sockets.length).toBeGreaterThan(1);
  feed.stop();
});

test('coming back online while a reconnect waits opens one socket, not two', async () => {
  const {feed, sockets} = setup();
  feed.start();
  sockets[0].serverClose(1006);
  window.dispatchEvent(new Event('online'));
  expect(sockets).toHaveLength(2);
  await vi.advanceTimersByTimeAsync(60000);
  expect(sockets).toHaveLength(2); // the waiting reconnect was cancelled
  feed.stop();
});
