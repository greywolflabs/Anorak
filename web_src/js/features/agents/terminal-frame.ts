// The terminal socket's frames, as modules/anorak/agent/terminal.go has them: a type byte, the payload's length as a
// big-endian uint32, then the payload, exactly one frame per binary message.

export const maxTerminalData = 32 * 1024;
export const maxTerminalSize = 1000;

const typeData = 1;
const typeResize = 2;
const typeReady = 3;
const typeClosed = 4;

export const closedEnded = 1;
export const closedOverflow = 2;
export const closedFailed = 3;
export const closedReset = 4;

export type TerminalFrame = {type: 'data', data: Uint8Array} | {type: 'ready'} | {type: 'closed', reason: number, status: number};

export class TerminalFrameError extends Error {}

// decodeTerminalFrame reads one message from the server, which sends only data, ready and closed frames
export function decodeTerminalFrame(message: ArrayBuffer): TerminalFrame {
  const bytes = new Uint8Array(message);
  if (bytes.length < 5) throw new TerminalFrameError(`a message of ${bytes.length} bytes`);
  const view = new DataView(message);
  const type = bytes[0];
  const length = view.getUint32(1);
  if (length !== bytes.length - 5) throw new TerminalFrameError(`a length of ${length} in a message of ${bytes.length} bytes`);
  if (type === typeData && length >= 1 && length <= maxTerminalData) return {type: 'data', data: bytes.subarray(5)};
  if (type === typeReady && length === 0) return {type: 'ready'};
  if (type === typeClosed && length === 5 && bytes[5] >= closedEnded && bytes[5] <= closedReset) {
    return {type: 'closed', reason: bytes[5], status: view.getInt32(6)};
  }
  throw new TerminalFrameError(`type ${type} with ${length} bytes`);
}

function frame(type: number, payload: Uint8Array): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(5 + payload.length);
  out[0] = type;
  new DataView(out.buffer).setUint32(1, payload.length);
  out.set(payload, 5);
  return out;
}

// encodeTerminalData is data as frames of at most maxTerminalData bytes each, none for no data
export function encodeTerminalData(data: Uint8Array): Array<Uint8Array<ArrayBuffer>> {
  const frames: Array<Uint8Array<ArrayBuffer>> = [];
  for (let i = 0; i < data.length; i += maxTerminalData) {
    frames.push(frame(typeData, data.subarray(i, i + maxTerminalData)));
  }
  return frames;
}

export function clampTerminalSize(n: number): number {
  return Math.min(maxTerminalSize, Math.max(1, Math.floor(n) || 1));
}

export function encodeTerminalResize(rows: number, cols: number): Uint8Array<ArrayBuffer> {
  const payload = new Uint8Array(4);
  const view = new DataView(payload.buffer);
  view.setUint16(0, clampTerminalSize(rows));
  view.setUint16(2, clampTerminalSize(cols));
  return frame(typeResize, payload);
}
