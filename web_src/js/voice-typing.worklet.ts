// The recorder's audio step for voice typing, run by the browser's audio thread: the microphone's sound at 16 kHz,
// mono, 16-bit, in pieces of 100 ms, each with its loudness for the level meter.
import {Resampler, toPCM16} from './modules/voice-resample.ts';

declare const sampleRate: number;
declare class AudioWorkletProcessor {
  readonly port: MessagePort;
}
declare function registerProcessor(name: string, processor: new () => AudioWorkletProcessor): void;

const pieceSamples = 1600;

class VoiceTypingProcessor extends AudioWorkletProcessor {
  private resampler = new Resampler(sampleRate / 16000);
  private piece = new Int16Array(pieceSamples);
  private filled = 0;

  constructor() {
    super();
    this.port.addEventListener('message', () => this.send(true)); // stop: what is left, then no more
    this.port.start();
  }

  private send(last: boolean) {
    let sum = 0;
    for (let i = 0; i < this.filled; i++) sum += this.piece[i] * this.piece[i];
    const level = this.filled ? Math.sqrt(sum / this.filled) / 0x8000 : 0;
    const pcm = this.piece.slice(0, this.filled).buffer;
    this.port.postMessage({pcm, level, last}, [pcm]);
    this.filled = 0;
  }

  process(inputs: Float32Array[][]): boolean {
    const channel = inputs[0]?.[0];
    if (!channel) return true;
    const out = this.resampler.push(channel);
    let at = 0;
    while (at < out.length) {
      const n = Math.min(out.length - at, pieceSamples - this.filled);
      toPCM16(out.subarray(at, at + n), this.piece, this.filled);
      this.filled += n;
      at += n;
      if (this.filled === pieceSamples) this.send(false);
    }
    return true;
  }
}

registerProcessor('voice-typing', VoiceTypingProcessor);
