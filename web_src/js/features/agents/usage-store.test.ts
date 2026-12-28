import {GET} from '../../modules/fetch.ts';
import {usageStore, type UsageState} from './usage-store.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn()}));
vi.mock('../../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

const answer = (range: string) => ({range, time_zone: 'UTC', days: [], models: [], tasks: [], total: {tokens: range.length}});

test('the store asks for the ranges shown now, marks one shown again as refreshing, and keeps an answer a read fails', async () => {
  let fail = false;
  const read = (url: string) => {
    if (url.endsWith('/limits')) return Response.json({engines: [], checked: null});
    if (fail) return new Response('', {status: 500});
    return Response.json(answer(new URL(url, 'http://x').searchParams.get('range')!));
  };
  vi.mocked(GET).mockImplementation((url: string) => Promise.resolve(read(url)));
  const store = usageStore();
  const seen: UsageState[] = [];
  store.want('cards', '7d'); // before the first read: that read brings it
  store.subscribe((s) => {
    seen.push(s);
  });
  await vi.waitFor(() => expect(store.state.tokens['7d']).toBeTruthy());
  const asked = () => vi.mocked(GET).mock.calls.map(([url]) => new URL(url, 'http://x').searchParams.get('range')).filter(Boolean);
  expect(asked()).toEqual(['7d']);

  store.want('cards', null);
  store.want('tab', '30d');
  await vi.waitFor(() => expect(store.state.tokens['30d']).toBeTruthy());
  expect(asked()).toEqual(['7d', '30d']); // 7d no longer shown: not asked

  store.want('tab', '7d'); // shown again: its old answer is refreshing until the read
  expect(store.state.refreshing['7d']).toBe(true);
  await vi.waitFor(() => expect(store.state.refreshing['7d']).toBe(false));
  expect(asked().slice(-1)).toEqual(['7d']);

  fail = true;
  await store.refresh();
  expect(store.state.failed['7d']).toBe(true);
  expect(store.state.tokens['7d']).toEqual(answer('7d')); // still shown, with its age
  expect(seen.at(-1)!.off).toBe(false);
});

test('a read of an answer older than the refresh pace shows it as refreshing until it comes, a minute-old one not', async () => {
  const store = usageStore();
  const {promise: held, resolve: release} = Promise.withResolvers<void>();
  let hold = false;
  vi.mocked(GET).mockImplementation(async (url: string) => {
    if (hold && !url.endsWith('/limits')) await held;
    return url.endsWith('/limits') ? Response.json({engines: [], checked: null}) : Response.json(answer('7d'));
  });
  await store.refresh(); // 7d is shown (the first test's tab): a fresh answer
  expect(store.state.failed['7d']).toBe(false);
  const read = Date.now();
  const clock = vi.spyOn(Date, 'now');

  clock.mockReturnValue(read + 60 * 1000); // the list's minute refresh
  await store.refresh();
  expect(store.state.refreshing['7d']).toBe(false);

  clock.mockReturnValue(read + 61 * 60 * 1000); // the page shown again an hour later
  hold = true;
  const refreshed = store.refresh();
  expect(store.state.refreshing['7d']).toBe(true);
  release();
  await refreshed;
  expect(store.state.refreshing['7d']).toBe(false);
  clock.mockRestore();
});
