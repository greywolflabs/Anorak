// The voice typing recorder: the microphone at 16 kHz through
// an AudioWorklet, sent to Anorak's server over a WebSocket, which answers with the words as they come.

export type VoiceUse = 'prompt' | 'reply' | 'test';

export type VoiceFinished = {text: string, whole: boolean, message?: string, works?: boolean};

export type VoiceTexts = {blocked: string, noMic: string, lost: string};

export type VoiceOptions = {
  use: VoiceUse,
  language?: string,
  form?: Record<string, string | boolean>, // Test with my voice: the admin section as typed
  texts: VoiceTexts,
  onUpdate: (settled: string, live: string, problem: string) => void,
  onLevel?: (level: number) => void,
  onListening?: () => void, // the microphone's sound started flowing
  onFinished: (result: VoiceFinished) => void,
  onError: (message: string, kept?: VoiceFinished) => void, // kept: a limit ended it, with this text
  newSocket?: (url: string) => WebSocket,
  getMedia?: () => Promise<MediaStream>,
};

export type VoiceRecorder = {stop: () => void, cancel: () => void};

const {appSubUrl, voiceWorkletUri} = window.config;
const connecting = 0;
const maxWaiting = 100; // pieces of 100 ms kept while Anorak gets ready
const open = 1;

export function voiceTypingPossible(): boolean {
  return window.isSecureContext && Boolean(navigator.mediaDevices?.getUserMedia) && typeof AudioWorkletNode !== 'undefined';
}

function socketUrl(): string {
  const url = new URL(`${appSubUrl}/-/agents/voice`, window.location.href);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  return url.href;
}

async function quietly(p: Promise<unknown>) {
  try {
    await p;
  } catch {} // a failure shows as no sound, nothing more to do
}

// startVoiceTyping must run inside a click or key press handler: Safari and iOS start audio only from one, so the
// microphone and the audio context are asked for before anything else waits.
export function startVoiceTyping(opts: VoiceOptions): VoiceRecorder {
  const media = opts.getMedia ? opts.getMedia() : navigator.mediaDevices.getUserMedia({
    audio: {channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true},
  });
  const audio = opts.getMedia ? null : new AudioContext();
  if (audio) quietly(audio.resume()); // the click allowed it
  let socket: WebSocket | null = null; // opened once the microphone is granted: the server's clock starts then

  let ready = false;
  let ended = false;
  let stopping = false;
  let stopWanted = false;
  let stopSent = false;
  let heard = ''; // the words shown so far, kept if the connection is lost
  let stream: MediaStream | null = null;
  let node: AudioWorkletNode | null = null;
  const waiting: ArrayBuffer[] = [];

  const stopAudio = () => {
    for (const track of stream?.getTracks() ?? []) track.stop(); // the browser's mic light goes off at once
    stream = null;
    node?.port.close();
    node = null;
    if (audio) quietly(audio.close());
  };
  const end = (then: () => void) => {
    if (ended) return;
    ended = true;
    stopAudio();
    if (socket && (socket.readyState === connecting || socket.readyState === open)) socket.close(1000);
    then();
  };
  const sendStop = () => { // after every piece, so it waits for ready like they do
    if (!ready) {
      stopWanted = true;
      return;
    }
    if (stopSent || socket!.readyState !== open) return;
    stopSent = true;
    socket!.send(JSON.stringify({type: 'stop'}));
  };
  const sendPiece = (pcm: ArrayBuffer) => {
    if (!pcm.byteLength) return;
    if (ready && socket!.readyState === open) socket!.send(pcm);
    else if (waiting.length < maxWaiting) waiting.push(pcm);
  };

  const connect = () => {
    const ws = (opts.newSocket ?? ((u) => new WebSocket(u)))(socketUrl());
    socket = ws;
    ws.binaryType = 'arraybuffer';
    ws.addEventListener('open', () => {
      ws.send(JSON.stringify({type: 'start', use: opts.use, language: opts.language ?? navigator.language, form: opts.form}));
    });
    ws.addEventListener('message', (e: MessageEvent) => {
      if (typeof e.data !== 'string') return;
      let msg: any;
      try {
        msg = JSON.parse(e.data);
      } catch {
        return;
      }
      switch (msg.type) {
        case 'ready':
          ready = true;
          for (const pcm of waiting.splice(0)) ws.send(pcm);
          if (stopWanted) sendStop();
          break;
        case 'update':
          heard = [msg.settled, msg.live].filter(Boolean).join(' ');
          opts.onUpdate(msg.settled ?? '', msg.live ?? '', msg.problem ?? '');
          break;
        case 'finished':
          end(() => opts.onFinished({text: msg.text ?? '', whole: Boolean(msg.whole), message: msg.message, works: msg.works}));
          break;
        case 'error':
          end(() => opts.onError(msg.message ?? opts.texts.lost, typeof msg.text === 'string' ? {text: msg.text, whole: Boolean(msg.whole)} : undefined));
          break;
      }
    });
    ws.addEventListener('close', () => end(() => opts.onError(opts.texts.lost, heard ? {text: heard, whole: false} : undefined)));
  };

  (async () => {
    try {
      stream = await media;
    } catch (err) {
      const name = (err as DOMException)?.name;
      end(() => opts.onError(name === 'NotFoundError' || name === 'OverconstrainedError' ? opts.texts.noMic : opts.texts.blocked));
      return;
    }
    if (!ended) connect();
    if (ended || stopping) {
      stopAudio();
      if (stopping) sendStop();
      return;
    }
    if (audio?.state === 'suspended') quietly(audio.resume()); // Firefox lets audio start once the microphone is granted
    if (!audio) { // a test's own media: the test sends the sound
      opts.onListening?.();
      return;
    }
    try {
      await audio.audioWorklet.addModule(voiceWorkletUri);
      if (ended || !stream) return;
      node = new AudioWorkletNode(audio, 'voice-typing', {numberOfInputs: 1, numberOfOutputs: 1, channelCount: 1});
      node.port.addEventListener('message', (e: MessageEvent<{pcm: ArrayBuffer, level: number, last: boolean}>) => {
        sendPiece(e.data.pcm);
        opts.onLevel?.(e.data.level);
        if (e.data.last) {
          stopAudio();
          sendStop();
        }
      });
      node.port.start();
      const silent = audio.createGain(); // pulls the graph along without playing anything back
      silent.gain.value = 0;
      audio.createMediaStreamSource(stream).connect(node).connect(silent).connect(audio.destination);
      opts.onListening?.();
    } catch {
      end(() => opts.onError(opts.texts.blocked));
    }
  })();

  return {
    stop() {
      if (ended || stopping) return;
      stopping = true;
      if (node) node.port.postMessage('flush'); // the worklet answers with what is left, marked last
      else if (stream || socket) {
        stopAudio();
        sendStop();
      } else end(() => opts.onFinished({text: '', whole: false})); // the permission prompt is still open: nothing was heard
    },
    cancel() {
      end(() => {});
    },
  };
}
