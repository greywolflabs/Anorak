import {decodeTerminalFrame, encodeTerminalData, encodeTerminalResize, maxTerminalData} from './terminal-frame.ts';

function message(bytes: number[]): ArrayBuffer {
  return new Uint8Array(bytes).buffer;
}

test('decodeTerminalFrame', () => {
  expect(decodeTerminalFrame(message([1, 0, 0, 0, 2, 104, 105]))).toEqual({type: 'data', data: new Uint8Array([104, 105])});
  expect(decodeTerminalFrame(message([3, 0, 0, 0, 0]))).toEqual({type: 'ready'});
  expect(decodeTerminalFrame(message([4, 0, 0, 0, 5, 4, 0xff, 0xff, 0xff, 0xff]))).toEqual({type: 'closed', reason: 4, status: -1});

  const big = new Uint8Array(5 + maxTerminalData);
  big.set([1, 0, 0, 0x80, 0]);
  expect(decodeTerminalFrame(big.buffer)).toMatchObject({type: 'data'});

  for (const bad of [
    [3, 0, 0, 0], // short
    [3, 0, 0, 0, 0, 0], // a trailing byte
    [1, 0, 0, 0, 0], // no data
    [3, 0, 0, 0, 1, 0], // ready with a payload
    [4, 0, 0, 0, 5, 0, 0, 0, 0, 0], // closed for no reason
    [4, 0, 0, 0, 5, 5, 0, 0, 0, 0], // closed for an unknown reason
    [2, 0, 0, 0, 4, 0, 24, 0, 80], // a resize, which only goes to the terminal
    [9, 0, 0, 0, 0], // an unknown type
  ]) {
    expect(() => decodeTerminalFrame(message(bad))).toThrow();
  }
  const tooBig = new Uint8Array(6 + maxTerminalData);
  tooBig.set([1, 0, 0, 0x80, 1]);
  expect(() => decodeTerminalFrame(tooBig.buffer)).toThrow();
});

test('encodeTerminalData', () => {
  expect(encodeTerminalData(new Uint8Array())).toEqual([]);
  expect(encodeTerminalData(new Uint8Array([104, 105]))).toEqual([new Uint8Array([1, 0, 0, 0, 2, 104, 105])]);
  const frames = encodeTerminalData(new Uint8Array(2 * maxTerminalData + 10));
  expect(frames.map((f) => f.length)).toEqual([5 + maxTerminalData, 5 + maxTerminalData, 15]);
  expect(frames.map((f) => decodeTerminalFrame(f.slice().buffer).type)).toEqual(['data', 'data', 'data']);
});

test('encodeTerminalResize', () => {
  expect(encodeTerminalResize(24, 80)).toEqual(new Uint8Array([2, 0, 0, 0, 4, 0, 24, 0, 80]));
  expect(encodeTerminalResize(0, 2000)).toEqual(new Uint8Array([2, 0, 0, 0, 4, 0, 1, 0x03, 0xe8]));
});
