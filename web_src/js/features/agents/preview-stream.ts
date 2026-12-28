import {validPath} from './task-preview.ts';
import {atRootUrl, terminalRetryDelay} from './terminal-connection.ts';
import {maxPicture} from './preview-messages.ts';

// The picture's socket of routers/web/repo/agents_preview_picture.go (docs/anorak/agents.md, "The picture's stream"):
// frames as a 9-byte header and an image, JSON messages both ways, one frame in flight until the panel acks it

export const frameKind = {frame: 1, capture: 2} as const;
export type PictureFrame = {kind: number, seq: number, width: number, height: number, image: Uint8Array<ArrayBuffer>};

// decodePictureFrame reads a binary message, or null when it isn't one a picture sends
export function decodePictureFrame(data: ArrayBuffer): PictureFrame | null {
  if (data.byteLength < 9 || data.byteLength > 9 + maxPicture) return null;
  const v = new DataView(data);
  const kind = v.getUint8(0);
  const image = new Uint8Array(data, 9);
  const jpeg = image[0] === 0xFF && image[1] === 0xD8, png = image[0] === 0x89 && image[1] === 0x50 && image[2] === 0x4E && image[3] === 0x47;
  if (!(kind === frameKind.frame ? jpeg : kind === frameKind.capture && png)) return null;
  const width = v.getUint16(5), height = v.getUint16(7);
  if (!width || !height) return null;
  return {kind, seq: v.getUint32(1), width, height, image};
}

export const pictureCursors = new Set([
  'default', 'pointer', 'text', 'vertical-text', 'move', 'grab', 'grabbing', 'not-allowed', 'wait', 'progress', 'help',
  'crosshair', 'cell', 'copy', 'alias', 'context-menu', 'no-drop', 'all-scroll', 'col-resize', 'row-resize', 'zoom-in',
  'zoom-out', 'e-resize', 'n-resize', 'ne-resize', 'nw-resize', 's-resize', 'se-resize', 'sw-resize', 'w-resize',
  'ew-resize', 'ns-resize', 'nesw-resize', 'nwse-resize', 'none',
]);

// what the host says of its tab; its title, path and address are the app's, untrusted text that only shows as text
export type PictureAt = {path: string, url: string, title: string, back: boolean, forward: boolean};
// what the app made (docs/anorak/agents.md, "Files, copied text and new windows"): a file it downloaded, a file picker
// it opened, a new window it opened, each by the host's ID for it
export type PictureDownload = {id: string, name: string, size: number};
export type PictureChooser = {id: string, multiple: boolean, accept: string};
export type PictureWindow = {id: string, path: string, url: string};
export type FromPicture = {t: 'at', at: PictureAt} | {t: 'cursor', cursor: string} | {t: 'loading', on: boolean} | {t: 'copied', text: string} |
  {t: 'download', download: PictureDownload} | {t: 'chooser', chooser: PictureChooser} | {t: 'window', window: PictureWindow};

export const maxPictureClip = 1024 * 1024; // a copied or pasted text's message
export const maxPictureFile = 100 * 1024 * 1024;
const validId = (id: unknown): id is string => typeof id === 'string' && /^[0-9a-f]{32}$/.test(id);
const utf8Length = (s: string) => new TextEncoder().encode(s).length;

// validFileName is a file name the host and server take: no folders, no control characters, at most 255 bytes
export function validFileName(name: unknown): name is string {
  return typeof name === 'string' && name !== '' && name !== '.' && name !== '..' && utf8Length(name) <= 255 && !/[\x00-\x1f\x7f/\\]/.test(name);
}

// cleanFileName is a chosen file's name as the server takes it
export function cleanFileName(name: string): string {
  let clean = name.replace(/[\x00-\x1f\x7f/\\]/g, '_');
  while (utf8Length(clean) > 255) clean = Array.from(clean).slice(0, -1).join('');
  return validFileName(clean) ? clean : 'file';
}

// pasteText is as much of a paste's text as its message takes
export function pasteText(text: string): string {
  const fits = (t: string) => utf8Length(JSON.stringify({t: 'paste', text: t})) <= maxPictureClip;
  if (fits(text)) return text;
  let [lo, hi] = [0, text.length];
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (fits(text.slice(0, mid))) lo = mid;
    else hi = mid - 1;
  }
  return text.slice(0, lo).replace(/[\uD800-\uDBFF]$/, ''); // not half a character
}

// fileSize is a size as the download line says it: 12 KB
export function fileSize(bytes: number): string {
  if (bytes < 1000) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB'];
  let n = bytes / 1000, i = 0;
  while (n >= 1000 && i < units.length - 1) [n, i] = [n / 1000, i + 1];
  return `${n < 10 ? Math.round(n * 10) / 10 : Math.round(n)} ${units[i]}`;
}

export function readPictureMessage(text: string): FromPicture | null {
  let m: any;
  try {
    m = JSON.parse(text);
  } catch {
    return null;
  }
  if (!m || typeof m !== 'object') return null;
  if (m.t === 'at') {
    const path = typeof m.path === 'string' && validPath(m.path) ? m.path : '';
    const url = typeof m.url === 'string' ? m.url.slice(0, 2048) : '';
    if (Boolean(path) === Boolean(url)) return null;
    return {t: 'at', at: {path, url, title: typeof m.title === 'string' ? m.title.slice(0, 1024) : '', back: m.back === true, forward: m.forward === true}};
  }
  if (m.t === 'cursor') return pictureCursors.has(m.cursor) ? {t: 'cursor', cursor: m.cursor} : null;
  if (m.t === 'loading') return {t: 'loading', on: m.on === true};
  if (m.t === 'copied') return typeof m.text === 'string' && m.text && utf8Length(m.text) <= maxPictureClip ? {t: 'copied', text: m.text} : null;
  if (m.t === 'download') {
    if (!validId(m.id) || !validFileName(m.name) || !Number.isSafeInteger(m.size ?? 0) || (m.size ?? 0) < 0 || (m.size ?? 0) > maxPictureFile) return null;
    return {t: 'download', download: {id: m.id, name: m.name, size: m.size ?? 0}};
  }
  if (m.t === 'chooser') {
    const accept = typeof m.accept === 'string' && /^[\x20-\x7e]{0,1024}$/.test(m.accept) ? m.accept : '';
    return validId(m.id) ? {t: 'chooser', chooser: {id: m.id, multiple: m.multiple === true, accept}} : null;
  }
  if (m.t === 'window') {
    const path = typeof m.path === 'string' && validPath(m.path) ? m.path : '';
    const url = typeof m.url === 'string' ? m.url.slice(0, 2048) : '';
    if (!validId(m.id) || Boolean(path) === Boolean(url)) return null;
    return {t: 'window', window: {id: m.id, path, url}};
  }
  return null;
}

// PictureView is the panel's view in CSS pixels, its screen's pixel ratio, and phone width (which gives the page touch)
export type PictureView = {width: number, height: number, ratio: number, phone: boolean};
const maxWidth = 2560, maxHeight = 1600;

export function pictureView(width: number, height: number, ratio: number, phone: boolean): PictureView {
  return {
    width: Math.min(maxWidth, Math.max(1, Math.round(width))), height: Math.min(maxHeight, Math.max(1, Math.round(height))),
    ratio: Number.isFinite(ratio) && ratio > 0 ? Math.min(ratio, 8) : 1, phone,
  };
}

// frameScale is the device pixels a frame has per CSS pixel: the screen's ratio within what the host draws (its Fit)
export const frameScale = (ratio: number) => Math.min(Math.max(ratio, 1), 2);

// pictureMods are a key or pointer event's modifiers as DevTools' bits
export function pictureMods(e: {altKey: boolean, ctrlKey: boolean, metaKey: boolean, shiftKey: boolean}): number {
  return (e.altKey ? 1 : 0) | (e.ctrlKey ? 2 : 0) | (e.metaKey ? 4 : 0) | (e.shiftKey ? 8 : 0);
}

const buttonNames = ['left', 'middle', 'right', 'back', 'forward'];
export const pictureButton = (button: number) => buttonNames[button] ?? 'none';
const heldNames: Record<number, string> = {1: 'left', 2: 'right', 4: 'middle', 8: 'back', 16: 'forward'};
// heldButton is the button a move drags with, from the event's buttons, '' for none
export const heldButton = (buttons: number) => heldNames[buttons & -buttons] ?? '';

// TouchPoints are the fingers down on the picture, at most five, each with an id of its own from 0: Safari's
// pointerIds are huge, even negative, and the host takes 0 to 1000
export class TouchPoints {
  private fingers = new Map<number, {x: number, y: number, id: number}>();

  has(pointerId: number): boolean {
    return this.fingers.has(pointerId);
  }

  // set places a finger, false for a sixth, which the picture ignores until it lifts
  set(pointerId: number, x: number, y: number): boolean {
    const finger = this.fingers.get(pointerId);
    if (finger) {
      finger.x = x;
      finger.y = y;
      return true;
    }
    if (this.fingers.size >= 5) return false;
    let id = 0;
    while (Array.from(this.fingers.values()).some((f) => f.id === id)) id++;
    this.fingers.set(pointerId, {x, y, id});
    return true;
  }

  delete(pointerId: number): boolean {
    return this.fingers.delete(pointerId);
  }

  points(): Array<{x: number, y: number, id: number}> {
    return Array.from(this.fingers.values(), ({x, y, id}) => ({x, y, id}));
  }
}

// wheelPixels is a wheel event's deltas in CSS pixels, whatever unit it came in
export function wheelPixels(e: {deltaX: number, deltaY: number, deltaMode: number}, pageHeight: number): [number, number] {
  const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? pageHeight : 1;
  const clamp = (n: number) => Math.max(-100000, Math.min(100000, n * unit));
  return [clamp(e.deltaX), clamp(e.deltaY)];
}

// KeyAction is what the picture does with a key it holds: send it with the text it types, send it alone, or leave it
// to the field (composition and keys that say nothing yet, whose text comes as text)
export type KeyAction = 'text' | 'key' | 'field';

export function keyAction(e: {key: string, keyCode: number, isComposing: boolean, ctrlKey: boolean, metaKey: boolean, altGraph: boolean}): KeyAction {
  if (e.isComposing || e.keyCode === 229 || ['Dead', 'Process', 'Unidentified', ''].includes(e.key)) return 'field';
  if (Array.from(e.key).length === 1 && (e.altGraph || !e.ctrlKey && !e.metaKey)) return 'text';
  return 'key';
}

// EscTwice says when a second Escape comes within half a second of the first, which gives the keyboard back
export class EscTwice {
  private last = -Infinity;
  press(now: number): boolean {
    const twice = now - this.last <= 500;
    this.last = twice ? -Infinity : now;
    return twice;
  }
  reset() {
    this.last = -Infinity;
  }
}

// PictureState is what the panel shows of its picture: opening until the first frame, live, reconnecting (the last frame
// stays), or why there is none
export type PictureState = 'opening' | 'live' | 'reconnecting' | 'unreachable' | 'no_browser' | 'busy' | 'error' | 'ended' | 'wrong_address' | 'signed_out';

// PictureRetry: now, at once the first time and then backing off; backoff, after a wait; never, only on Try again.
// fresh asks for a new picture instead of coming back to the one there was
export type PictureOutcome = {state: PictureState, code: string, retry: 'now' | 'backoff' | 'never', fresh?: boolean};

export const pictureCloseCode = 4410;

// pictureClose is what a socket's close means. ended: the app or the driver's hold on it ended, which the task's journal
// says next
export function pictureClose(code: number, reason: string): PictureOutcome {
  if (code === 3000) return {state: 'signed_out', code: '', retry: 'never'};
  if (code === pictureCloseCode) {
    switch (reason) {
      case 'host_unreachable': return {state: 'unreachable', code: reason, retry: 'backoff'};
      case 'slow': return {state: 'reconnecting', code: reason, retry: 'now'};
      case 'unwatched': return {state: 'reconnecting', code: reason, retry: 'now', fresh: true};
      case 'browser_crashed': return {state: 'reconnecting', code: reason, retry: 'backoff', fresh: true};
      case 'busy': return {state: 'busy', code: reason, retry: 'never'};
      case 'no_browser': return {state: 'opening', code: reason, retry: 'now', fresh: true}; // the ticket's answer says why
      case 'ended': case 'no_app': case 'not_allowed': return {state: 'ended', code: reason, retry: 'never'};
    }
    return {state: 'error', code: reason || 'error', retry: 'never'};
  }
  if (code === 1000) return {state: 'error', code: 'replaced', retry: 'never'}; // another panel took the picture
  return {state: 'reconnecting', code: '', retry: 'backoff'};
}

// ticketRefused is what a refused ticket means
export function ticketRefused(code: string): PictureOutcome {
  switch (code) {
    case 'host_unreachable': return {state: 'unreachable', code, retry: 'backoff'};
    case 'no_browser': case 'busy': return {state: code, code, retry: 'never'};
    case 'no_app': case 'not_allowed': return {state: 'ended', code, retry: 'never'};
  }
  return {state: 'error', code, retry: 'never'};
}

// TicketAnswer is the ticket endpoint's answer: a ticket and its picture, or the code refusing it, with the host's
// preview browser report and who fixes it for no_browser
export type BrowserReport = {state: string, version?: string, detail?: string, account?: string};
export type TicketAnswer = {ticket: string, pic: string} | {code: string, browser?: BrowserReport | null, upgrade?: boolean};

export type PictureSocket = Pick<WebSocket, 'binaryType' | 'readyState' | 'send' | 'close' | 'addEventListener'>;

export type PictureConnectionOptions = {
  ticket: (pic: string) => Promise<TicketAnswer>, // asked for the view and path the panel has now
  socketUrl: (ticket: string) => string,
  onState: (state: PictureState, code: string, answer?: TicketAnswer) => void,
  onFrame: (frame: PictureFrame, drawn: () => void) => void, // drawn acks it, which lets the next one come
  onMessage: (m: FromPicture) => void,
  newSocket?: (url: string) => PictureSocket,
  random?: () => number,
  pageOrigin?: string,
};

const captureTimeout = 20_000;

// PictureConnection opens a picture and keeps it: a new ticket for every socket, naming the picture to come back to the
// same tab, retrying as the terminal does
export class PictureConnection {
  state: PictureState = 'opening';
  pic = '';
  private opts: PictureConnectionOptions;
  private socket: PictureSocket | null = null;
  private generation = 0;
  private attempts = 0;
  private framed = false; // this socket has sent a frame
  private retry: ReturnType<typeof setTimeout> | null = null;
  private captures = new Map<number, (png: Blob | null) => void>();
  private disposed = false;

  constructor(opts: PictureConnectionOptions) {
    this.opts = opts;
  }

  get live(): boolean {
    return this.framed && this.socket?.readyState === 1;
  }

  // open opens the socket, coming back to the picture there is; fresh forgets it first
  async open(fresh = false) {
    this.drop();
    if (fresh) this.pic = '';
    if (this.disposed) return;
    if (!atRootUrl(this.opts.pageOrigin ?? window.location.origin, window.config.rootUrl)) {
      this.setState('wrong_address', '');
      return;
    }
    const gen = ++this.generation;
    if (this.state !== 'reconnecting') this.setState('opening', '');
    let answer: TicketAnswer;
    try {
      answer = await this.opts.ticket(this.pic);
    } catch {
      if (gen === this.generation) this.finish({state: 'reconnecting', code: '', retry: 'backoff'});
      return;
    }
    if (gen !== this.generation) return;
    if ('code' in answer) {
      this.finish(ticketRefused(answer.code), answer);
      return;
    }
    this.pic = answer.pic;
    this.framed = false;
    let socket: PictureSocket;
    try {
      socket = (this.opts.newSocket ?? ((url) => new WebSocket(url)))(this.opts.socketUrl(answer.ticket));
    } catch {
      this.finish({state: 'reconnecting', code: '', retry: 'backoff'});
      return;
    }
    socket.binaryType = 'arraybuffer';
    this.socket = socket;
    socket.addEventListener('message', (e: MessageEvent) => {
      if (gen === this.generation) this.message(gen, e.data);
    });
    socket.addEventListener('close', (e: CloseEvent) => {
      if (gen !== this.generation) return;
      this.socket = null;
      this.endCaptures();
      this.finish(pictureClose(e.code, e.reason));
    });
  }

  // send sends a message to the tab while the picture is live; input meanwhile is dropped, never queued
  send(m: Record<string, unknown>) {
    if (this.live) this.socket!.send(JSON.stringify(m));
  }

  // capture asks the tab for a full-size picture of what it shows, null when none came
  capture(): Promise<Blob | null> {
    if (!this.live) return Promise.resolve(null);
    let nonce = 0;
    while (!nonce || this.captures.has(nonce)) nonce = Math.floor((this.opts.random ?? Math.random)() * 0xffffffff) >>> 0;
    return new Promise((resolve) => {
      const timer = setTimeout(() => this.answer(nonce, null), captureTimeout);
      this.captures.set(nonce, (png) => {
        clearTimeout(timer);
        resolve(png);
      });
      this.send({t: 'capture', nonce});
    });
  }

  // leave closes the socket as the panel going away, which keeps the tab for its minute; open comes back to it
  leave() {
    this.drop();
  }

  dispose() {
    this.drop();
    this.disposed = true;
  }

  private message(gen: number, data: unknown) {
    if (typeof data === 'string') {
      const m = readPictureMessage(data);
      if (m) this.opts.onMessage(m);
      return;
    }
    const frame = data instanceof ArrayBuffer ? decodePictureFrame(data) : null;
    if (!frame) return;
    if (frame.kind === frameKind.capture) {
      this.answer(frame.seq, new Blob([frame.image], {type: 'image/png'}));
      return;
    }
    if (!this.framed) {
      this.framed = true;
      this.attempts = 0;
      this.setState('live', '');
    }
    this.opts.onFrame(frame, () => {
      if (gen === this.generation && this.socket?.readyState === 1) this.socket.send(JSON.stringify({t: 'ack', seq: frame.seq}));
    });
  }

  private answer(nonce: number, png: Blob | null) {
    const done = this.captures.get(nonce);
    this.captures.delete(nonce);
    done?.(png);
  }

  private endCaptures() {
    for (const nonce of this.captures.keys()) this.answer(nonce, null);
  }

  private finish(outcome: PictureOutcome, answer?: TicketAnswer) {
    this.framed = false;
    this.setState(outcome.state, outcome.code, answer);
    if (outcome.retry === 'never' || this.disposed) return;
    const delay = outcome.retry === 'now' && this.attempts === 0 ? 0 : terminalRetryDelay(this.attempts, this.opts.random);
    this.attempts++;
    this.retry = setTimeout(() => {
      this.retry = null;
      this.open(outcome.fresh);
    }, delay);
  }

  private drop() {
    this.generation++;
    if (this.retry) clearTimeout(this.retry);
    this.retry = null;
    this.endCaptures();
    this.framed = false;
    const s = this.socket;
    this.socket = null;
    if (s && s.readyState <= 1) s.close(1000);
  }

  private setState(state: PictureState, code: string, answer?: TicketAnswer) {
    this.state = state;
    this.opts.onState(state, code, answer);
  }
}
