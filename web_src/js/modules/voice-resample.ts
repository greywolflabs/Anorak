const half = 64; // taps on each side of an output sample: a 2 kHz wide edge at 48 kHz
const phases = 128;
const cutoffHz = 7000; // below 16 kHz's 8 kHz limit, so the edge ends before sound could fold back

// Resampler turns the microphone's own rate (often 44.1 or 48 kHz) into the 16 kHz voice typing sends, block by block
// as the audio thread hands them over: a windowed-sinc low-pass filter evaluated at each output sample's position, so
// nothing above 8 kHz folds back into the speech.
export class Resampler {
  private readonly table: Float32Array; // the filter's taps for each of `phases` positions between two samples
  private buf: Float32Array; // samples not yet used, starting `half` before the next output's position
  private pos = half - 1; // the next output's position in buf
  private readonly ratio: number; // input rate / 16000

  constructor(ratio: number) {
    this.ratio = ratio;
    const cutoff = Math.min(cutoffHz / (16000 * ratio), 0.5); // in cycles per input sample
    this.table = new Float32Array(phases * 2 * half);
    for (let p = 0; p < phases; p++) {
      let sum = 0;
      for (let j = 0; j < 2 * half; j++) {
        const x = p / phases + half - 1 - j; // distance from the output's position
        const sinc = x === 0 ? 2 * cutoff : Math.sin(2 * Math.PI * cutoff * x) / (Math.PI * x);
        const w = Math.abs(x) >= half ? 0 : 0.42 + 0.5 * Math.cos(Math.PI * x / half) + 0.08 * Math.cos(2 * Math.PI * x / half);
        this.table[p * 2 * half + j] = sinc * w;
        sum += sinc * w;
      }
      for (let j = 0; j < 2 * half; j++) this.table[p * 2 * half + j] /= sum; // a steady level passes unchanged
    }
    this.buf = new Float32Array(half - 1); // silence before the first sample
  }

  push(input: Float32Array): Float32Array {
    const buf = new Float32Array(this.buf.length + input.length);
    buf.set(this.buf);
    buf.set(input, this.buf.length);
    const out: number[] = [];
    let t = this.pos;
    while (Math.floor(t) + half < buf.length) {
      const at = Math.floor(t);
      const p = Math.min(phases - 1, Math.round((t - at) * phases));
      const taps = p * 2 * half;
      const first = at - half + 1;
      let sum = 0;
      for (let j = 0; j < 2 * half; j++) sum += buf[first + j] * this.table[taps + j];
      out.push(sum);
      t += this.ratio;
    }
    const keep = Math.floor(t) - half + 1;
    this.buf = buf.slice(keep);
    this.pos = t - keep;
    return Float32Array.from(out);
  }
}

// toPCM16 turns samples of -1..1 into 16-bit ones.
export function toPCM16(samples: Float32Array, into: Int16Array, at: number) {
  for (let i = 0; i < samples.length; i++) {
    const v = Math.max(-1, Math.min(1, samples[i]));
    into[at + i] = v < 0 ? v * 0x8000 : v * 0x7fff;
  }
}
