import {TaskGitFeed, checkSeconds, formatSeconds, type TaskGit} from './task-git.ts';

const answer = (settling: boolean): TaskGit => ({branch: null, commits: [], more: 0, settling});

// setup is a git feed over a route that answers what the test sets, counting its reads
function setup(opts: {active?: boolean} = {}) {
  let next: TaskGit | number = answer(false);
  const shown: TaskGit[] = [], failed: boolean[] = [];
  const get = vi.fn(() => {
    const body = next;
    return Promise.resolve(typeof body === 'number' ?
      {ok: false, status: body, json: () => Promise.reject(new Error('no body'))} as Response :
      {ok: true, status: 200, json: () => Promise.resolve(body)} as Response);
  });
  const feed = new TaskGitFeed({
    url: '/o/r/agents/1/git', active: () => opts.active ?? false,
    onGit: (g) => { shown.push(g) }, onFailed: (f) => { failed.push(f) }, get,
  });
  return {feed, get, shown, failed, answer: (a: TaskGit | number) => { next = a }};
}

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

test('pokes in a burst read once', async () => {
  const {feed, get} = setup();
  feed.start();
  await vi.advanceTimersByTimeAsync(0);
  expect(get).toHaveBeenCalledTimes(1);
  for (let i = 0; i < 20; i++) feed.poke();
  await vi.advanceTimersByTimeAsync(1500);
  expect(get).toHaveBeenCalledTimes(2);
  feed.stop();
});

test('polls fast while settling, a turn runs or a read failed, slowly otherwise', async () => {
  const s = setup();
  s.answer(answer(true));
  s.feed.start();
  await vi.advanceTimersByTimeAsync(15000);
  expect(s.get).toHaveBeenCalledTimes(2);
  s.answer(answer(false));
  await vi.advanceTimersByTimeAsync(15000); // the settling answer's poll, which reads a settled one
  expect(s.get).toHaveBeenCalledTimes(3);
  await vi.advanceTimersByTimeAsync(60000);
  expect(s.get, 'idle: every two minutes').toHaveBeenCalledTimes(3);
  s.answer(404); // the task not caught up yet, say
  await vi.advanceTimersByTimeAsync(60000);
  expect(s.failed).toEqual([true]);
  expect(s.shown, 'the last answer stays').toHaveLength(3);
  await vi.advanceTimersByTimeAsync(15000);
  expect(s.get, 'a failed read is tried again soon').toHaveBeenCalledTimes(5);
  s.feed.stop();

  const active = setup({active: true});
  active.feed.start();
  await vi.advanceTimersByTimeAsync(15000);
  expect(active.get).toHaveBeenCalledTimes(2);
  active.feed.stop();
  await vi.advanceTimersByTimeAsync(120000);
  expect(active.get, 'nothing after stop').toHaveBeenCalledTimes(2);
});

test('a poke during a read reads once more after it; a read that ends after stop shows nothing', async () => {
  const ok = {ok: true, status: 200, json: () => Promise.resolve(answer(false))} as Response;
  const s = setup();
  let release = () => {};
  s.get.mockImplementationOnce(() => new Promise((resolve) => { release = () => resolve(ok) }));
  s.feed.start();
  s.feed.poke();
  await vi.advanceTimersByTimeAsync(1500); // at most one read every 1.5 s
  expect(s.get).toHaveBeenCalledTimes(1);
  s.answer(answer(true));
  const fresh = s.feed.refresh();
  release();
  await vi.advanceTimersByTimeAsync(0);
  expect(s.get).toHaveBeenCalledTimes(2);
  await fresh;
  expect(s.shown.at(-1)!.settling, 'a refresh waits for a read begun after it was asked').toBe(true);
  s.feed.stop();

  const t = setup();
  let finish = () => {};
  t.get.mockImplementationOnce(() => new Promise((resolve) => { finish = () => resolve(ok) }));
  t.feed.start();
  t.feed.stop();
  finish();
  await vi.advanceTimersByTimeAsync(200000);
  expect(t.shown).toEqual([]);
  expect(t.get).toHaveBeenCalledTimes(1);
});

test('a task that keeps failing is asked as seldom as an idle one', async () => {
  const s = setup({active: true});
  s.answer(403);
  s.feed.start();
  await vi.advanceTimersByTimeAsync(45000);
  expect(s.get).toHaveBeenCalledTimes(4);
  await vi.advanceTimersByTimeAsync(60000);
  expect(s.get).toHaveBeenCalledTimes(4);
  await vi.advanceTimersByTimeAsync(60000);
  expect(s.get).toHaveBeenCalledTimes(5);
  s.answer(answer(false));
  await vi.advanceTimersByTimeAsync(120000);
  expect(s.failed).toEqual([true, false]);
  s.feed.stop();
});

test('a check took as long as its latest run', () => {
  const check = {context: 'anorak/test', state: 'success', description: '', url: ''};
  expect(checkSeconds({...check, started_at: '2026-11-24T10:00:00Z', finished_at: '2026-11-24T10:01:12Z'})).toBe(72);
  expect(checkSeconds({...check, started_at: '2026-11-24T10:00:00Z'})).toBeNull(); // still running
  expect(checkSeconds(check)).toBeNull();
  expect(checkSeconds({...check, started_at: 'soon', finished_at: 'later'})).toBeNull();
  expect(checkSeconds({...check, started_at: '2026-11-24T10:01:00Z', finished_at: '2026-11-24T10:00:00Z'})).toBe(0);
  expect([0, 48, 59, 60, 72, 120, 3600, 3900, 7200].map(formatSeconds)).toEqual(['0s', '48s', '59s', '1m', '1m 12s', '2m', '1h', '1h 5m', '2h']);
});
