import {GET} from '../modules/fetch.ts';
import {pollTrace} from './repo-pipelines-trace.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));

// a real Response's body settles on the browser's own clock, which fake timers don't move
const answer = (body: unknown, status = 200) => ({ok: status < 300, status, json: () => Promise.resolve(body)}) as Response;

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(GET).mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

test('polls until the run is done', async () => {
  vi.mocked(GET)
    .mockResolvedValueOnce(answer({done: false, statuses: {build: {st: 'run', secs: 3}}}))
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce(answer(null, 502))
    .mockResolvedValueOnce(answer({done: true, statuses: {build: {st: 'ok', secs: 9}}}));
  const updates: unknown[] = [];
  const stop = pollTrace('/o/ci/pipelines/trace?file=a.yaml&run=1', 1000, (u) => {
    updates.push(u);
  });
  await vi.advanceTimersByTimeAsync(1000);
  expect(updates).toEqual([{done: false, statuses: {build: {st: 'run', secs: 3}}}]);
  await vi.advanceTimersByTimeAsync(3000); // a failed request or a server error tries again on the next tick
  expect(updates).toEqual([{done: false, statuses: {build: {st: 'run', secs: 3}}}, {done: true, statuses: {build: {st: 'ok', secs: 9}}}]);
  await vi.advanceTimersByTimeAsync(5000);
  expect(GET).toHaveBeenCalledTimes(4);
  stop();
});

test('a refused answer ends it, and stop ends it early', async () => {
  vi.mocked(GET).mockResolvedValue(answer(null, 404));
  const updates: unknown[] = [];
  pollTrace('/t', 1000, (u) => {
    updates.push(u);
  });
  await vi.advanceTimersByTimeAsync(3000);
  expect(updates).toEqual([null]);
  expect(GET).toHaveBeenCalledTimes(1);

  vi.mocked(GET).mockReset().mockResolvedValue(answer({done: false, statuses: {}}));
  const stop = pollTrace('/t', 1000, () => {});
  await vi.advanceTimersByTimeAsync(1000);
  stop();
  await vi.advanceTimersByTimeAsync(3000);
  expect(GET).toHaveBeenCalledTimes(1);
});
