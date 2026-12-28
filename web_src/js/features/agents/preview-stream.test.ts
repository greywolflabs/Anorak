import {
  EscTwice, PictureConnection, TouchPoints, cleanFileName, decodePictureFrame, fileSize, heldButton, keyAction, maxPictureClip, pasteText, pictureClose, pictureMods,
  pictureView, readPictureMessage, ticketRefused, validFileName, wheelPixels, type PictureConnectionOptions, type PictureSocket, type PictureState, type TicketAnswer,
} from './preview-stream.ts';

class FakeSocket {
  binaryType = '';
  readyState = 1;
  sent: string[] = [];
  closedWith: number | null = null;
  listeners: Record<string, Array<(e: any) => void>> = {};
  url: string;
  constructor(url: string) {
    this.url = url;
  }
  send(data: string) {
    this.sent.push(data);
  }
  close(code: number) {
    this.closedWith = code;
    this.readyState = 3;
  }
  addEventListener(type: string, fn: (e: any) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  message(data: unknown) {
    for (const fn of this.listeners.message ?? []) fn({data});
  }
  serverClose(code: number, reason = '') {
    this.readyState = 3;
    for (const fn of this.listeners.close ?? []) fn({code, reason});
  }
}

function image(kind: number, seq: number, bytes = [0xff, 0xd8, 0xff]): ArrayBuffer {
  const b = new Uint8Array(9 + bytes.length);
  const v = new DataView(b.buffer);
  v.setUint8(0, kind);
  v.setUint32(1, seq);
  v.setUint16(5, 800);
  v.setUint16(7, 600);
  b.set(bytes, 9);
  return b.buffer;
}

function setup(answers: TicketAnswer[] = [], extra: Partial<PictureConnectionOptions> = {}) {
  const sockets: FakeSocket[] = [];
  const states: PictureState[] = [];
  const asked: string[] = [];
  const frames: Array<() => void> = [];
  const conn = new PictureConnection({
    ticket: (pic) => {
      asked.push(pic);
      return Promise.resolve(answers.shift() ?? {ticket: `t${asked.length}`, pic: 'p1'});
    },
    socketUrl: (t) => `ws://localhost/picture?ticket=${t}`,
    onState: (s) => { states.push(s) },
    onFrame: (_, drawn) => { frames.push(drawn) },
    onMessage: () => {},
    newSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s as unknown as PictureSocket;
    },
    random: () => 0.5,
    ...extra,
  });
  return {conn, sockets, states, asked, frames};
}

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

test('decodePictureFrame', () => {
  expect(decodePictureFrame(image(1, 7))).toMatchObject({kind: 1, seq: 7, width: 800, height: 600});
  expect(decodePictureFrame(image(3, 1))).toBeNull();
  expect(decodePictureFrame(image(1, 1, [0x89, 0x50, 0x4E, 0x47]))).toBeNull(); // frames are JPEGs
  const noSize = image(1, 1);
  new DataView(noSize).setUint16(5, 0);
  expect(decodePictureFrame(noSize)).toBeNull();
  expect(decodePictureFrame(new ArrayBuffer(8))).toBeNull();
});

test('readPictureMessage', () => {
  expect(readPictureMessage('{"t":"at","path":"/settings","title":"Settings","back":true}')).toEqual({t: 'at', at: {path: '/settings', url: '', title: 'Settings', back: true, forward: false}});
  expect(readPictureMessage('{"t":"at","url":"https://example.com/"}')).toMatchObject({at: {path: '', url: 'https://example.com/'}});
  expect(readPictureMessage('{"t":"at","path":"//evil"}')).toBeNull();
  expect(readPictureMessage('{"t":"cursor","cursor":"pointer"}')).toEqual({t: 'cursor', cursor: 'pointer'});
  expect(readPictureMessage('{"t":"cursor","cursor":"url(x)"}')).toBeNull();
  expect(readPictureMessage('{"t":"loading","on":true}')).toEqual({t: 'loading', on: true});
  expect(readPictureMessage('nope')).toBeNull();

  const id = 'a'.repeat(32);
  expect(readPictureMessage('{"t":"copied","text":"hi"}')).toEqual({t: 'copied', text: 'hi'});
  expect(readPictureMessage('{"t":"copied"}')).toBeNull();
  expect(readPictureMessage(JSON.stringify({t: 'copied', text: 'x'.repeat(maxPictureClip + 1)}))).toBeNull();
  expect(readPictureMessage(`{"t":"download","id":"${id}","name":"users.csv","size":12000}`)).toEqual({t: 'download', download: {id, name: 'users.csv', size: 12000}});
  for (const bad of [`{"t":"download","id":"${id}","name":"../x"}`, `{"t":"download","id":"A${id.slice(1)}","name":"x"}`, `{"t":"download","id":"${id}","name":"x","size":-1}`]) {
    expect(readPictureMessage(bad)).toBeNull();
  }
  expect(readPictureMessage(`{"t":"chooser","id":"${id}","multiple":true,"accept":".txt"}`)).toEqual({t: 'chooser', chooser: {id, multiple: true, accept: '.txt'}});
  expect(readPictureMessage(`{"t":"window","id":"${id}","path":"/help"}`)).toEqual({t: 'window', window: {id, path: '/help', url: ''}});
  expect(readPictureMessage(`{"t":"window","id":"${id}","path":"/help","url":"https://x/"}`)).toBeNull();
});

test('file names, sizes and pastes', () => {
  expect(validFileName('users.csv')).toBe(true);
  for (const bad of ['', '.', '..', 'a/b', 'a\\b', 'a\nb', 'x'.repeat(256)]) expect(validFileName(bad)).toBe(false);
  expect(cleanFileName('a/b\nc.txt')).toBe('a_b_c.txt');
  expect(cleanFileName('..')).toBe('file');
  expect(new TextEncoder().encode(cleanFileName('é'.repeat(200))).length).toBeLessThanOrEqual(255);
  expect([fileSize(500), fileSize(12_000), fileSize(1_500_000)]).toEqual(['500 B', '12 KB', '1.5 MB']);
  expect(pasteText('short')).toBe('short');
  const cut = pasteText('"'.repeat(maxPictureClip));
  expect(JSON.stringify({t: 'paste', text: cut}).length).toBeLessThanOrEqual(maxPictureClip);
  expect(cut.length).toBeGreaterThan(maxPictureClip / 3);
});

test('pictureView, modifiers, buttons and wheel', () => {
  expect(pictureView(0, 5000.4, NaN, true)).toEqual({width: 1, height: 1600, ratio: 1, phone: true});
  expect(pictureMods({altKey: true, ctrlKey: true, metaKey: false, shiftKey: true})).toBe(11);
  expect(heldButton(0)).toBe('');
  expect(heldButton(2)).toBe('right');
  expect(heldButton(5)).toBe('left');
  expect(wheelPixels({deltaX: 0, deltaY: 3, deltaMode: 1}, 600)).toEqual([0, 48]);
  expect(wheelPixels({deltaX: 0, deltaY: 1, deltaMode: 2}, 600)).toEqual([0, 600]);
});

test('TouchPoints gives fingers small ids of their own, whatever their pointerIds', () => {
  const t = new TouchPoints();
  t.set(-1680123456, 10, 20); // Safari on iPhone
  t.set(2147483000, 30, 40);
  t.set(-1680123456, 11, 21);
  expect(t.points()).toEqual([{x: 11, y: 21, id: 0}, {x: 30, y: 40, id: 1}]);
  expect(t.delete(-1680123456)).toBe(true);
  expect(t.has(-1680123456)).toBe(false);
  t.set(-5, 50, 60); // takes the lifted finger's id
  expect(t.points()).toEqual([{x: 30, y: 40, id: 1}, {x: 50, y: 60, id: 0}]);
  for (const finger of [1, 2, 3]) expect(t.set(finger, 0, 0)).toBe(true);
  expect(t.set(4, 0, 0)).toBe(false); // a sixth
  expect(t.has(4)).toBe(false);
  expect(t.points()).toHaveLength(5);
});

test('keyAction and EscTwice', () => {
  const key = (k: string, extra = {}) => keyAction({key: k, keyCode: 0, isComposing: false, ctrlKey: false, metaKey: false, altGraph: false, ...extra});
  expect(key('a')).toBe('text');
  expect(key('é')).toBe('text');
  expect(key('a', {ctrlKey: true})).toBe('key');
  expect(key('@', {ctrlKey: true, altGraph: true})).toBe('text');
  expect(key('Tab')).toBe('key');
  expect(key('Dead')).toBe('field');
  expect(key('a', {isComposing: true})).toBe('field');
  expect(key('a', {keyCode: 229})).toBe('field');
  const esc = new EscTwice();
  expect(esc.press(0)).toBe(false);
  expect(esc.press(400)).toBe(true);
  expect(esc.press(500)).toBe(false); // a third starts again
  expect(esc.press(1200)).toBe(false);
});

test('pictureClose and ticketRefused', () => {
  expect(pictureClose(3000, '')).toMatchObject({state: 'signed_out', retry: 'never'});
  expect(pictureClose(4410, 'host_unreachable')).toMatchObject({state: 'unreachable', retry: 'backoff'});
  expect(pictureClose(4410, 'unwatched')).toMatchObject({retry: 'now', fresh: true});
  expect(pictureClose(4410, 'slow')).toMatchObject({retry: 'now'});
  expect(pictureClose(4410, 'slow').fresh).toBeUndefined();
  expect(pictureClose(4410, 'no_app')).toMatchObject({state: 'ended', retry: 'never'});
  expect(pictureClose(1000, '')).toMatchObject({state: 'error', code: 'replaced'});
  expect(pictureClose(1006, '')).toMatchObject({state: 'reconnecting', retry: 'backoff'});
  expect(ticketRefused('no_browser')).toMatchObject({state: 'no_browser', retry: 'never'});
  expect(ticketRefused('busy')).toMatchObject({state: 'busy'});
  expect(ticketRefused('bad_view')).toMatchObject({state: 'error', code: 'bad_view'});
});

test('a picture acks each frame once drawn, and comes back to the same picture after a drop', async () => {
  const {conn, sockets, states, asked, frames} = setup();
  await conn.open();
  expect(asked).toEqual(['']);
  expect(sockets[0].url).toBe('ws://localhost/picture?ticket=t1');
  expect(states).toEqual(['opening']);
  sockets[0].message(image(1, 1));
  expect(states.at(-1)).toBe('live');
  expect(sockets[0].sent).toEqual([]);
  frames[0]();
  expect(sockets[0].sent).toEqual(['{"t":"ack","seq":1}']);
  conn.send({t: 'reload'});
  expect(sockets[0].sent.at(-1)).toBe('{"t":"reload"}');

  sockets[0].serverClose(1006);
  expect(states.at(-1)).toBe('reconnecting');
  conn.send({t: 'reload'}); // dropped, never queued
  await vi.advanceTimersByTimeAsync(600);
  expect(asked).toEqual(['', 'p1']);
  expect(sockets).toHaveLength(2);
  frames[0](); // an earlier socket's frame acks nothing now
  expect(sockets[1].sent).toEqual([]);
});

test('a picture that comes back unwatched opens a new one; a refused ticket stops', async () => {
  const {conn, sockets, states, asked} = setup([{ticket: 't1', pic: 'p1'}, {code: 'no_browser', browser: {state: 'missing'}, upgrade: true}]);
  await conn.open();
  sockets[0].serverClose(4410, 'unwatched');
  await vi.advanceTimersByTimeAsync(0);
  expect(asked).toEqual(['', '']);
  expect(states.at(-1)).toBe('no_browser');
  await vi.advanceTimersByTimeAsync(60_000);
  expect(asked).toHaveLength(2);
});

test('capture answers the PNG with its nonce, or nothing on a close', async () => {
  const {conn, sockets} = setup();
  await conn.open();
  sockets[0].message(image(1, 1));
  const got = conn.capture();
  const {nonce} = JSON.parse(sockets[0].sent.at(-1)!);
  expect(nonce).toBeGreaterThan(0);
  const png = [0x89, 0x50, 0x4E, 0x47];
  sockets[0].message(image(2, nonce + 1, png));
  sockets[0].message(image(2, nonce, [0xFF, 0xD8])); // a JPEG is no capture
  sockets[0].message(image(2, nonce, png));
  expect((await got)!.size).toBe(4);
  const lost = conn.capture();
  sockets[0].serverClose(1006);
  expect(await lost).toBeNull();
});

test('leave closes normally and open comes back; a page away from ROOT_URL never asks', async () => {
  const {conn, sockets, asked} = setup();
  await conn.open();
  conn.leave();
  expect(sockets[0].closedWith).toBe(1000);
  await conn.open();
  expect(asked).toEqual(['', 'p1']);
  const away = setup([], {pageOrigin: 'https://proxy.example'});
  await away.conn.open();
  expect(away.states).toEqual(['wrong_address']);
  expect(away.asked).toEqual([]);
});
