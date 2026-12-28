import {Resampler, toPCM16} from './voice-resample.ts';
import {startVoiceTyping, type VoiceFinished, type VoiceOptions} from './voice-typing.ts';

class FakeSocket {
  binaryType = '';
  readyState = 0;
  sent: Array<string | ArrayBuffer> = [];
  closedWith: number | null = null;
  listeners: Record<string, Array<(e: any) => void>> = {};
  url: string;
  constructor(url: string) {
    this.url = url;
  }
  send(data: string | ArrayBuffer) {
    this.sent.push(data);
  }
  close(code: number) {
    this.closedWith = code;
    this.readyState = 3;
  }
  addEventListener(type: string, fn: (e: any) => void) {
    (this.listeners[type] ??= []).push(fn);
  }
  emit(type: string, e: any = {}) {
    for (const fn of this.listeners[type] ?? []) fn(e);
  }
  opened() {
    this.readyState = 1;
    this.emit('open');
  }
  says(msg: object) {
    this.emit('message', {data: JSON.stringify(msg)});
  }
}

function sine(rate: number, hz: number, seconds: number) {
  return Float32Array.from({length: Math.round(rate * seconds)}, (_, i) => Math.sin(2 * Math.PI * hz * i / rate));
}

// the frequency of a signal, from how often it crosses zero going up
function frequency(samples: Float32Array, rate: number) {
  let ups = 0;
  for (let i = 1; i < samples.length; i++) if (samples[i - 1] < 0 && samples[i] >= 0) ups++;
  return ups * rate / samples.length;
}

function resample(rate: number, input: Float32Array) {
  const r = new Resampler(rate / 16000);
  const parts: Float32Array[] = [];
  for (let i = 0; i < input.length; i += 128) parts.push(r.push(input.subarray(i, i + 128))); // the audio thread's blocks
  return Float32Array.from(parts.flatMap((p) => [...p]));
}

const rms = (s: Float32Array) => Math.sqrt(s.reduce((sum, v) => sum + v * v, 0) / s.length);

test('Resampler', () => {
  for (const rate of [48000, 44100]) {
    const out = resample(rate, sine(rate, 440, 2));
    expect(Math.abs(out.length - 32000)).toBeLessThan(30); // the filter holds back its last taps
    expect(Math.abs(frequency(out, 16000) - 440)).toBeLessThan(2);
    expect(rms(out.subarray(100))).toBeCloseTo(Math.SQRT1_2, 2);
    expect(rms(resample(rate, sine(rate, 12000, 1)).subarray(100))).toBeLessThan(0.005); // would fold back to 4 kHz
  }
  const pcm = new Int16Array(3);
  toPCM16(Float32Array.from([-1, 0, 2]), pcm, 0);
  expect([...pcm]).toEqual([-32768, 0, 32767]);
});

const tick = () => new Promise((r) => setTimeout(r, 0));

// setup starts a recording whose microphone answers at once, or is refused with deny, or never answers with wait
async function setup(extra: Partial<VoiceOptions> = {}, mic: {deny?: string, wait?: boolean} = {}) {
  const sockets: FakeSocket[] = [];
  const events: string[] = [];
  let finished: VoiceFinished | null = null;
  const rec = startVoiceTyping({
    use: 'prompt',
    texts: {blocked: 'blocked', noMic: 'no mic', lost: 'lost'},
    onUpdate: (settled, live, problem) => { events.push(`${settled}|${live}|${problem}`) },
    onFinished: (r) => { finished = r },
    onError: (m, kept) => { events.push(`error: ${m}${kept ? ` | ${kept.text}` : ''}`) },
    newSocket: (url) => {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s as unknown as WebSocket;
    },
    getMedia: () => {
      if (mic.wait) return new Promise<MediaStream>(() => {});
      if (mic.deny) return Promise.reject(new DOMException('no', mic.deny));
      return Promise.resolve({getTracks: () => []} as unknown as MediaStream);
    },
    ...extra,
  });
  await tick();
  return {rec, socket: sockets[0], sockets, events, finished: () => finished};
}

test('startVoiceTyping', async () => {
  vi.spyOn(navigator, 'language', 'get').mockReturnValue('pt-BR');
  const {rec, socket, events, finished} = await setup();
  expect(socket.url).toMatch(/^ws:\/\/[^/]+\/-\/agents\/voice$/);
  socket.opened();
  expect(JSON.parse(socket.sent[0] as string)).toEqual({type: 'start', use: 'prompt', language: 'pt-BR'});
  socket.says({type: 'ready'});
  socket.says({type: 'update', settled: 'hello', live: 'wor'});
  rec.stop();
  expect(JSON.parse(socket.sent.at(-1) as string)).toEqual({type: 'stop'});
  socket.says({type: 'finished', text: 'hello world', whole: true});
  expect(events).toEqual(['hello|wor|']);
  expect(finished()).toEqual({text: 'hello world', whole: true, message: undefined, works: undefined});
  expect(socket.closedWith).toBe(1000);
  socket.emit('close');
  expect(events).toHaveLength(1); // finished once, no lost after it
  vi.restoreAllMocks();
});

test('startVoiceTyping waits for the microphone, then for ready', async () => {
  const waiting = await setup({}, {wait: true});
  expect(waiting.sockets).toHaveLength(0); // the permission prompt may take a while: Anorak's limits don't run yet
  waiting.rec.stop(); // stopped before it was answered: done at once, nothing to send
  expect(waiting.finished()).toEqual({text: '', whole: false});
  expect(waiting.sockets).toHaveLength(0);

  let listening = 0;
  const t = await setup({onListening: () => { listening++ }});
  expect(listening).toBe(1);
  t.socket.opened();
  t.rec.stop();
  expect(t.socket.sent).toHaveLength(1); // only start: stop waits for ready, as the sound does
  t.socket.says({type: 'ready'});
  expect(t.socket.sent.slice(1)).toEqual([JSON.stringify({type: 'stop'})]);
});

test('startVoiceTyping errors', async () => {
  let t = await setup();
  t.socket.opened();
  t.socket.says({type: 'error', reason: 'busy', message: 'Voice typing is busy, try again in a moment.'});
  expect(t.events).toEqual(['error: Voice typing is busy, try again in a moment.']);

  t = await setup();
  t.socket.opened();
  t.socket.says({type: 'error', reason: 'too_long', message: 'Stopped after 5 minutes.', text: 'kept words', whole: true});
  expect(t.events).toEqual(['error: Stopped after 5 minutes. | kept words']);

  t = await setup();
  t.socket.emit('close');
  expect(t.events).toEqual(['error: lost']);

  t = await setup(); // the words already shown stay when the connection drops
  t.socket.opened();
  t.socket.says({type: 'ready'});
  t.socket.says({type: 'update', settled: 'hello', live: 'wor'});
  t.socket.emit('close');
  expect(t.events).toEqual(['hello|wor|', 'error: lost | hello wor']);

  t = await setup({}, {deny: 'NotAllowedError'});
  expect(t.events).toEqual(['error: blocked']);
  expect(t.sockets).toHaveLength(0);

  t = await setup({}, {deny: 'NotFoundError'});
  expect(t.events).toEqual(['error: no mic']);
});
