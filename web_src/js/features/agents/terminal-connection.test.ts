import {TerminalConnection, atRootUrl, terminalCloseOutcome, type TerminalConnectionOptions, type TerminalSocket, type TerminalState} from './terminal-connection.ts';

class FakeSocket {
  binaryType = '';
  bufferedAmount = 0;
  sent: Uint8Array[] = [];
  closedWith: number | null = null;
  listeners: Record<string, Array<(e: any) => void>> = {};
  url: string;
  constructor(url: string) {
    this.url = url;
  }
  send(data: Uint8Array) {
    this.sent.push(data);
  }
  close(code: number) {
    this.closedWith = code;
  }
  addEventListener(type: string, fn: (e: any) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  frame(bytes: number[]) {
    for (const fn of this.listeners.message ?? []) fn({data: new Uint8Array(bytes).buffer});
  }
  serverClose(code: number, reason = '') {
    for (const fn of this.listeners.close ?? []) fn({code, reason});
  }
}

const ready = [3, 0, 0, 0, 0];
const data = [1, 0, 0, 0, 1, 104];
const closed = (reason: number) => [4, 0, 0, 0, 5, reason, 0, 0, 0, 0];

function setup(extra: Partial<TerminalConnectionOptions> = {}) {
  const sockets: FakeSocket[] = [];
  const states: TerminalState[] = [];
  const written: Array<() => void> = [];
  const events: string[] = [];
  const env = {online: true};
  const conn = new TerminalConnection({
    url: (rows, cols, again) => `ws://localhost/t?rows=${rows}&cols=${cols}${again ? '&again=1' : ''}`,
    onState: (s) => { states.push(s) },
    onAttach: () => { events.push('attach') },
    onClear: () => { events.push('clear') },
    onData: (_, done) => { written.push(done) },
    newSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s as unknown as TerminalSocket;
    },
    online: () => env.online,
    random: () => 0.5,
    ...extra,
  });
  return {conn, sockets, states, written, events, env};
}

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

test('terminalCloseOutcome', () => {
  const cases: Array<[number, string, number, string]> = [
    [1000, '', 0, 'ended never'],
    [1000, '', 4, 'reset never'], // the closed frame's reason outlives the close that follows it
    [1000, '', 2, 'overflow backoff'],
    [1000, '', 3, 'failed backoff'],
    [3000, 'logged out', 4, 'signed_out never'],
    [4404, 'not found', 1, 'denied never'],
    [4409, 'host_changed', 0, 'reconnecting now'],
    [4409, 'overflow', 0, 'overflow backoff'],
    [4412, 'unmapped', 0, 'unmapped never'],
    [4412, 'no_host', 0, 'no_host never'],
    [4412, 'installing', 0, 'installing never'],
    [4412, 'something new', 0, 'broken never'],
    [4503, 'offline', 0, 'offline backoff'],
    [4503, 'error', 0, 'failed backoff'],
    [4503, 'something new', 0, 'broken never'],
    [4400, 'bad request', 0, 'broken never'],
    [1006, '', 0, 'interrupted backoff'],
    [1013, 'try again', 0, 'interrupted backoff'],
    [4999, '', 0, 'broken never'],
  ];
  for (const [code, reason, frame, want] of cases) {
    const got = terminalCloseOutcome(code, reason, frame);
    expect(`${got.state} ${got.retry}`, `${code} ${reason} ${frame}`).toEqual(want);
  }
  expect(terminalCloseOutcome(4404, '', 0).clear).toBe(true);
});

test('input only while attached, never replayed', () => {
  const {conn, sockets, events} = setup();
  conn.connect();
  const s = sockets[0];
  conn.send(new Uint8Array([97]));
  expect(s.sent).toEqual([]);
  s.frame(ready);
  expect(events).toEqual(['attach']);
  conn.send(new Uint8Array([98]));
  expect(s.sent).toEqual([new Uint8Array([1, 0, 0, 0, 1, 98])]);
  s.frame(closed(1));
  conn.send(new Uint8Array([99]));
  expect(s.sent.length).toBe(1);
  s.serverClose(1000);
  expect(conn.state).toBe('ended');
  vi.runAllTimers();
  expect(sockets.length).toBe(1);
});

test('the latest size reaches an attachment once ready', () => {
  const {conn, sockets} = setup();
  conn.resize(30, 100);
  conn.connect();
  expect(sockets[0].url).toContain('rows=30&cols=100');
  conn.resize(40, 120); // while the folder is made
  expect(sockets[0].sent).toEqual([]);
  sockets[0].frame(ready);
  expect(sockets[0].sent).toEqual([new Uint8Array([2, 0, 0, 0, 4, 0, 40, 0, 120])]);
  conn.resize(40, 120);
  expect(sockets[0].sent.length).toBe(1);
});

test('retries as the close says, and Reconnect cancels the wait', () => {
  const {conn, sockets, states} = setup();
  conn.connect();
  sockets[0].serverClose(4503, 'offline');
  expect(conn.state).toBe('offline');
  vi.advanceTimersByTime(499);
  expect(sockets.length).toBe(1);
  vi.advanceTimersByTime(1);
  expect(sockets.length).toBe(2);
  expect(states.at(-1)).toBe('reconnecting');

  sockets[1].serverClose(4503, 'busy');
  conn.connect();
  expect(sockets.length).toBe(3);
  vi.runAllTimers();
  expect(sockets.length).toBe(3); // the wait was cancelled

  sockets[2].serverClose(4412, 'unmapped');
  vi.runAllTimers();
  expect(sockets.length).toBe(3);
  expect(conn.state).toBe('unmapped');
});

test('reconnects at once when the server asks, ignoring the old socket', () => {
  const {conn, sockets} = setup();
  conn.connect();
  sockets[0].frame(ready);
  vi.advanceTimersByTime(10000); // a stable attachment starts the backoff over
  sockets[0].serverClose(4409, 'host_changed');
  vi.advanceTimersByTime(1);
  expect(sockets.length).toBe(2);
  sockets[0].frame(ready);
  sockets[0].serverClose(1000);
  expect(conn.state).toBe('reconnecting');
  expect(sockets[0].closedWith).toBe(null);
});

test('falling behind closes rather than drops output', () => {
  const {conn, sockets, written} = setup();
  conn.connect();
  sockets[0].frame(ready);
  for (let i = 0; i < 64; i++) sockets[0].frame(data);
  for (const done of written.splice(0, 32)) done();
  for (let i = 0; i < 32; i++) sockets[0].frame(data);
  expect(conn.state).toBe('connected');
  sockets[0].frame(data);
  expect(conn.state).toBe('overflow');
  expect(sockets[0].closedWith).toBe(1000);
  vi.runAllTimers();
  expect(sockets.length).toBe(2);
});

test('a message out of place breaks the connection', () => {
  const {conn, sockets} = setup();
  conn.connect();
  sockets[0].frame(data); // data before ready
  expect(conn.state).toBe('broken');
  expect(sockets[0].closedWith).toBe(1000);
  vi.runAllTimers();
  expect(sockets.length).toBe(1);
});

test('says it attaches again only when it does so by itself', () => {
  const {conn, sockets} = setup();
  conn.connect();
  sockets[0].serverClose(4503, 'offline'); // never attached: still what was asked for
  vi.runAllTimers();
  sockets[1].frame(ready);
  sockets[1].serverClose(1006);
  vi.runAllTimers();
  sockets[2].frame(ready);
  conn.pause();
  conn.attach(); // the browser's Back brought the page back
  conn.connect();
  conn.connect(true); // a reload brought the drawer back
  expect(sockets.map((s) => s.url.includes('again=1'))).toEqual([false, false, true, true, false, true]);
});

test('waits to be online, and stops for good once disposed', () => {
  const {conn, sockets, env, events} = setup();
  conn.connect();
  env.online = false;
  sockets[0].serverClose(1006);
  vi.runAllTimers();
  expect(sockets.length).toBe(1);
  env.online = true;
  conn.online();
  expect(sockets.length).toBe(2);
  sockets[1].serverClose(4503, 'offline');
  env.online = false; // during the wait
  vi.runAllTimers();
  expect(sockets.length).toBe(2);
  env.online = true;
  conn.online();
  expect(sockets.length).toBe(3);
  sockets[2].serverClose(4404, 'not found');
  expect(events).toEqual(['clear']);
  conn.connect();
  conn.dispose();
  expect(sockets[3].closedWith).toBe(1000);
  conn.connect();
  expect(sockets.length).toBe(4);
});

test('once retries until it attached, then never attaches again', () => {
  const {conn, sockets} = setup({once: true});
  conn.connect();
  sockets[0].serverClose(4503, 'offline');
  vi.advanceTimersByTime(60000);
  expect(sockets).toHaveLength(2); // what it runs hasn't run yet
  sockets[1].frame(ready);
  sockets[1].serverClose(1006);
  vi.advanceTimersByTime(60000);
  conn.connect();
  expect(sockets).toHaveLength(2);
});

test('never opens a socket away from ROOT_URL', () => {
  expect(atRootUrl('http://localhost:3000', 'http://LOCALHOST:3000/sub/')).toBe(true);
  expect(atRootUrl('https://localhost:3000', 'http://localhost:3000/')).toBe(false);
  expect(atRootUrl('https://example.com', 'https://example.com:443/')).toBe(true); // as the server's originHost
  const {conn, sockets, states} = setup({pageOrigin: 'https://proxy.example'});
  conn.connect();
  vi.runAllTimers();
  expect(sockets).toHaveLength(0);
  expect(states).toEqual(['wrong_address']);
});
