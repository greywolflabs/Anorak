import {closeSync, openSync, readFileSync, writeFileSync, writeSync} from 'node:fs';
import {join} from 'node:path';
import {argv} from 'node:process';

// Turns the take capture.ts wrote into hero.mjpeg, 30 frames a second, by copying each frame's bytes for as long
// as it shows, so no frame is decoded off the GPU, and writes the chapters' start times into the homepage's step
// buttons. Usage: node tools/homepage/assemble.ts OUT website/index.html
type Take = {start: number, end: number, frames: {t: number, file: string}[], cuts: [number, number][], chapters: {name: string, t: number}[]};

const fps = 30;
const [dir, pagePath] = argv.slice(2);
const take: Take = JSON.parse(readFileSync(join(dir, 'take.json'), 'utf8'));

const cuts: [number, number][] = [];
for (const [a, b] of take.cuts.toSorted((x, y) => x[0] - y[0])) {
  const last = cuts.at(-1);
  if (last && a <= last[1]) last[1] = Math.max(last[1], b);
  else cuts.push([a, b]);
}
const cutAt = (t: number) => cuts.find(([a, b]) => t > a && t < b);
// at is a moment of the take in the finished recording, with the cuts before it taken out
const at = (t: number) => t - take.start - cuts.reduce((sum, [a, b]) => sum + Math.max(0, Math.min(t, b) - a), 0);

// a cut keeps the last frame it hid, from where it ends: what the screen showed when the take resumed
const kept: {at: number, file: string}[] = [];
for (const [i, f] of take.frames.entries()) {
  const cut = cutAt(f.t);
  if (!cut) kept.push({at: at(f.t), file: f.file});
  else if (cutAt(take.frames[i + 1]?.t ?? Infinity) !== cut) kept.push({at: at(cut[1]), file: f.file});
}

const length = at(take.end);
const stream = openSync(join(dir, 'hero.mjpeg'), 'w');
let j = 0, file = '', bytes = Buffer.alloc(0);
for (let k = 0; k < Math.round(length * fps); k++) {
  while (j + 1 < kept.length && kept[j + 1].at <= k / fps) j++;
  if (kept[j].file !== file) {
    file = kept[j].file;
    bytes = readFileSync(join(dir, 'frames', file));
  }
  writeSync(stream, bytes);
}
closeSync(stream);

const chapters = take.chapters.map((c) => Math.max(0, at(c.t)).toFixed(1));
const page = readFileSync(pagePath, 'utf8');
let n = 0;
const updated = page.replace(/data-at="[^"]*"/g, () => `data-at="${chapters[n++]}"`);
if (n !== chapters.length) throw new Error(`${pagePath} has ${n} chapter buttons, the take has ${chapters.length} chapters`);
writeFileSync(pagePath, updated);
console.info(`${length.toFixed(1)} s, ${kept.length} frames kept of ${take.frames.length}, chapters at ${chapters.join(', ')} s`);
