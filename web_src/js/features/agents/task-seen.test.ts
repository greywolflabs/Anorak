import {taskSeen} from './task-seen.ts';
import {POST} from '../../modules/fetch.ts';

vi.mock('../../modules/fetch.ts', () => ({POST: vi.fn(() => Promise.resolve(new Response(null, {status: 204})))}));

const hidden = (on: boolean) => Object.defineProperty(document, 'hidden', {configurable: true, get: () => on});
const seqs = () => vi.mocked(POST).mock.calls.map(([, opts]) => (opts!.data as URLSearchParams).get('seq'));

test('taskSeen', async () => {
  vi.useFakeTimers();
  vi.mocked(POST).mockClear();
  hidden(false);
  let head = 5;
  let driving = true;
  const poke = taskSeen('/o/r/agents/1/seen', () => head, 5, () => driving);

  poke();
  await vi.runAllTimersAsync();
  expect(seqs()).toEqual([]); // the page's load saw 5 already

  head = 7;
  poke();
  poke();
  await vi.runAllTimersAsync();
  expect(seqs()).toEqual(['7']); // once for a burst

  hidden(true);
  head = 9;
  poke();
  await vi.runAllTimersAsync();
  expect(seqs()).toEqual(['7']); // not while the page is out of view

  hidden(false);
  document.dispatchEvent(new Event('visibilitychange'));
  await vi.runAllTimersAsync();
  expect(seqs()).toEqual(['7', '9']);

  vi.mocked(POST).mockRejectedValueOnce(new Error('offline'));
  head = 10;
  poke();
  await vi.advanceTimersByTimeAsync(1000);
  expect(seqs()).toEqual(['7', '9', '10']);
  await vi.advanceTimersByTimeAsync(5000);
  expect(seqs()).toEqual(['7', '9', '10', '10']); // tried again

  driving = false; // someone took the task over
  head = 11;
  poke();
  await vi.runAllTimersAsync();
  expect(seqs()).toEqual(['7', '9', '10', '10']);
  vi.useRealTimers();
});
