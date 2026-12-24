import {
  closedEnded, closedFailed, closedOverflow, closedReset, clampTerminalSize, decodeTerminalFrame, encodeTerminalData,
  encodeTerminalResize,
} from './terminal-frame.ts';

// The terminal socket of routers/web/repo/agents_terminal.go: what each way it closes means, and a connection that
// attaches, takes input only while attached, never replays it, and tries again when the close says to.

export type TerminalState =
  'connecting' | 'preparing' | 'connected' | 'reconnecting' | 'interrupted' | 'ended' | 'reset' | 'overflow' | 'failed' |
  'signed_out' | 'denied' | 'no_host' | 'no_own_host' | 'unsupported' | 'unmapped' | 'no_workspace' | 'offline' | 'busy' | 'timeout' | 'broken' |
  'wrong_address' | 'installing';

// now: at once the first time, then backing off; backoff: after a wait; never: only on Reconnect
export type TerminalRetry = 'now' | 'backoff' | 'never';

export type TerminalCloseOutcome = {state: TerminalState, retry: TerminalRetry, clear?: boolean};

const needsChange: Record<string, TerminalState> = {
  no_host: 'no_host', no_own_host: 'no_own_host', unsupported: 'unsupported', unmapped: 'unmapped', no_workspace: 'no_workspace',
  installing: 'installing', // a sign-in that started the engine's install on the host instead
};
const unavailable: Record<string, TerminalState> = {offline: 'offline', busy: 'busy', timeout: 'timeout', error: 'failed'};

// terminalCloseOutcome is what a socket's close means, given the reason of the closed frame before it, 0 for none:
// signing out and losing access come first, then the closed frame, then the code.
export function terminalCloseOutcome(code: number, reason: string, closed: number): TerminalCloseOutcome {
  if (code === 3000) return {state: 'signed_out', retry: 'never'};
  if (code === 4404) return {state: 'denied', retry: 'never', clear: true};
  if (closed === closedReset) return {state: 'reset', retry: 'never'};
  if (closed === closedOverflow) return {state: 'overflow', retry: 'backoff'};
  if (closed === closedFailed) return {state: 'failed', retry: 'backoff'};
  if (closed === closedEnded) return {state: 'ended', retry: 'never'};
  switch (code) {
    case 1000:
      return {state: 'ended', retry: 'never'};
    case 4409:
      return reason === 'overflow' ? {state: 'overflow', retry: 'backoff'} : {state: 'reconnecting', retry: 'now'};
    case 4412:
      return needsChange[reason] ? {state: needsChange[reason], retry: 'never'} : {state: 'broken', retry: 'never'};
    case 4503:
      return unavailable[reason] ? {state: unavailable[reason], retry: 'backoff'} : {state: 'broken', retry: 'never'};
    case 1001: case 1006: case 1011: case 1012: case 1013:
      return {state: 'interrupted', retry: 'backoff'};
  }
  return {state: 'broken', retry: 'never'};
}

// terminalRetryDelay is the wait before the attempt-th retry in a row: half a second doubling to 30, with jitter
export function terminalRetryDelay(attempt: number, random: () => number = Math.random): number {
  return Math.min(30000, 500 * 2 ** Math.min(attempt, 6) * (0.75 + random() / 2));
}

// atRootUrl is the page being at ROOT_URL's scheme and host, the only origin the terminal socket takes
export function atRootUrl(pageOrigin: string, rootUrl: string): boolean {
  return new URL(rootUrl).origin === pageOrigin;
}

// as many bytes and frames as each hop of the relay queues
const maxQueuedBytes = 256 * 1024;
const maxQueuedFrames = 64;
const preparingAfter = 3000;
const stableAfter = 10000;

export type TerminalSocket = Pick<WebSocket, 'binaryType' | 'bufferedAmount' | 'send' | 'close' | 'addEventListener'>;

export type TerminalConnectionOptions = {
  url: (rows: number, cols: number, again: boolean) => string, // again: attaching again by itself, not asked to
  onState: (state: TerminalState) => void,
  onAttach: () => void, // a new attachment's redraw follows: reset the display
  onClear: () => void, // access ended: show nothing of the terminal
  onData: (data: Uint8Array, written: () => void) => void,
  newSocket?: (url: string) => TerminalSocket,
  online?: () => boolean,
  random?: () => number,
  pageOrigin?: string,
  once?: boolean, // after a first attachment, never attach again: what it runs ran
};

type TimerName = 'retry' | 'preparing' | 'stable';

export class TerminalConnection {
  state: TerminalState = 'connecting';
  private opts: TerminalConnectionOptions;
  private socket: TerminalSocket | null = null;
  private generation = 0; // a socket's events count only while it is the current one
  private attached = false;
  private closed = 0;
  private queuedBytes = 0;
  private queuedFrames = 0;
  private attempts = 0;
  private rows = 24;
  private cols = 80;
  private sentRows = 0;
  private sentCols = 0;
  private timers: Record<TimerName, ReturnType<typeof setTimeout> | null> = {retry: null, preparing: null, stable: null};
  private waitingOnline = false;
  private disposed = false;
  private ran = false;
  private opened = false; // what connect last asked for has attached, so the next is attaching again

  constructor(opts: TerminalConnectionOptions) {
    this.opts = opts;
  }

  get isAttached(): boolean {
    return this.attached;
  }

  // connect opens the terminal: it closes the socket there is, cancels a wait and attaches at once; again is a page
  // bringing back what it showed, which nobody asked for
  connect(again = false) {
    this.opened = again;
    this.attach();
  }

  // attach is connect for what was asked for already
  attach() {
    if (this.disposed || this.opts.once && this.ran) return;
    this.drop();
    this.waitingOnline = false;
    if (!atRootUrl(this.opts.pageOrigin ?? window.location.origin, window.config.rootUrl)) {
      this.setState('wrong_address'); // the server refuses the handshake, which a browser shows only as a dropped socket
      return;
    }
    const gen = ++this.generation;
    this.attached = false;
    this.closed = 0;
    this.queuedBytes = 0;
    this.queuedFrames = 0;
    this.sentRows = this.rows;
    this.sentCols = this.cols;
    const socket = (this.opts.newSocket ?? ((url) => new WebSocket(url)))(this.opts.url(this.rows, this.cols, this.opened));
    socket.binaryType = 'arraybuffer';
    this.socket = socket;
    this.setState(this.attempts ? 'reconnecting' : 'connecting');
    this.timers.preparing = setTimeout(() => this.setState('preparing'), preparingAfter);
    socket.addEventListener('message', (e: MessageEvent) => {
      if (gen === this.generation) this.message(gen, e.data);
    });
    socket.addEventListener('close', (e: CloseEvent) => {
      if (gen === this.generation) this.socketClosed(e.code, e.reason);
    });
  }

  // send sends input while attached; input while not attached is dropped, never queued for a later attachment
  send(data: Uint8Array) {
    if (!this.attached || !data.length) return;
    if (this.socket!.bufferedAmount + data.length > maxQueuedBytes) {
      this.giveUp({state: 'overflow', retry: 'backoff'});
      return;
    }
    for (const f of encodeTerminalData(data)) this.socket!.send(f);
  }

  // resize records the terminal's size, and sends it while attached; an attachment gets the latest size once ready
  resize(rows: number, cols: number) {
    this.rows = clampTerminalSize(rows);
    this.cols = clampTerminalSize(cols);
    this.sendSize();
  }

  // online is the browser being back online, which retries at once if it was waiting for that
  online() {
    if (this.waitingOnline) this.attach();
  }

  // pause closes the socket without a retry, as when the page goes away; attach resumes
  pause() {
    this.drop();
  }

  dispose() {
    this.drop();
    this.disposed = true;
  }

  private sendSize() {
    if (!this.attached || this.rows === this.sentRows && this.cols === this.sentCols) return;
    this.sentRows = this.rows;
    this.sentCols = this.cols;
    this.socket!.send(encodeTerminalResize(this.rows, this.cols));
  }

  private message(gen: number, data: unknown) {
    let frame;
    try {
      if (!(data instanceof ArrayBuffer)) throw new Error('a text message');
      frame = decodeTerminalFrame(data);
    } catch {
      this.giveUp({state: 'broken', retry: 'never'});
      return;
    }
    switch (frame.type) {
      case 'ready':
        if (this.attached || this.closed) break;
        this.attached = true;
        this.ran = true;
        this.opened = true;
        this.clearTimer('preparing');
        this.opts.onAttach();
        this.setState('connected');
        this.sendSize();
        this.timers.stable = setTimeout(() => {
          this.attempts = 0;
        }, stableAfter);
        return;
      case 'data': {
        if (!this.attached) break;
        const n = frame.data.length;
        this.queuedBytes += n;
        this.queuedFrames++;
        if (this.queuedBytes > maxQueuedBytes || this.queuedFrames > maxQueuedFrames) {
          this.giveUp({state: 'overflow', retry: 'backoff'});
          return;
        }
        this.opts.onData(frame.data, () => {
          if (gen !== this.generation) return;
          this.queuedBytes -= n;
          this.queuedFrames--;
        });
        return;
      }
      case 'closed':
        if (this.closed) break;
        this.closed = frame.reason;
        this.attached = false; // no input once it says it closed; the socket's close follows
        return;
    }
    this.giveUp({state: 'broken', retry: 'never'}); // a frame out of place
  }

  private socketClosed(code: number, reason: string) {
    this.socket = null;
    this.finish(terminalCloseOutcome(code, reason, this.closed));
  }

  // giveUp closes the socket itself, as for falling behind or a message the protocol has no place for
  private giveUp(outcome: TerminalCloseOutcome) {
    this.drop();
    this.finish(outcome);
  }

  private finish(outcome: TerminalCloseOutcome) {
    this.attached = false;
    this.clearTimers();
    if (outcome.clear) this.opts.onClear();
    this.setState(outcome.state);
    if (outcome.retry === 'never' || this.disposed || this.opts.once && this.ran) return;
    if (!this.isOnline()) {
      this.waitingOnline = true;
      return;
    }
    const delay = outcome.retry === 'now' && this.attempts === 0 ? 0 : terminalRetryDelay(this.attempts, this.opts.random);
    this.attempts++;
    this.timers.retry = setTimeout(() => {
      this.timers.retry = null;
      if (this.isOnline()) this.attach();
      else this.waitingOnline = true; // it went offline during the wait
    }, delay);
  }

  private isOnline(): boolean {
    return (this.opts.online ?? (() => navigator.onLine))();
  }

  // drop forgets the socket there is, closing it, and every wait
  private drop() {
    this.generation++;
    this.attached = false;
    this.clearTimers();
    const socket = this.socket;
    this.socket = null;
    socket?.close(1000);
  }

  private clearTimer(name: TimerName) {
    if (this.timers[name] !== null) clearTimeout(this.timers[name]);
    this.timers[name] = null;
  }

  private clearTimers() {
    this.clearTimer('retry');
    this.clearTimer('preparing');
    this.clearTimer('stable');
  }

  private setState(state: TerminalState) {
    if (this.state === state) return;
    this.state = state;
    this.opts.onState(state);
  }
}
