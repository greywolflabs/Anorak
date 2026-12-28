// Code boxes in a prompt are Markdown fenced blocks, read as the chat draws a person's own message
// (routers/web/repo/agents_person_text.go): only fences at the top level, as quotes and lists aren't read.

export type Fence = {char: '`' | '~', len: number};

// a code box in a text: its line numbers, from 0; close is null for a fence without its end, which runs to the end
export type Box = {open: number, close: number | null, fence: Fence, info: string};

// one text edit, in the text's offsets before any of them
export type Change = {from: number, to?: number, insert?: string};
export type Edit = {changes: Change[], select: number};

const openRe = /^ {0,3}(`{3,}|~{3,})(.*)$/;

export function openingFence(line: string): {fence: Fence, info: string} | null {
  const m = openRe.exec(line);
  if (!m) return null;
  const char = m[1][0] as Fence['char'];
  if (char === '`' && m[2].includes('`')) return null; // CommonMark: no backtick in a backtick fence's info
  return {fence: {char, len: m[1].length}, info: m[2].trim()};
}

export function closesFence(line: string, fence: Fence): boolean {
  const m = /^ {0,3}(`+|~+) *$/.exec(line);
  return m?.[1][0] === fence.char && m[1].length >= fence.len;
}

export function findBoxes(lines: readonly string[]): Box[] {
  const boxes: Box[] = [];
  for (let i = 0; i < lines.length; i++) {
    const opened = openingFence(lines[i]);
    if (!opened) continue;
    let close: number | null = null;
    for (let j = i + 1; j < lines.length; j++) {
      if (closesFence(lines[j], opened.fence)) {
        close = j;
        break;
      }
    }
    boxes.push({open: i, close, ...opened});
    if (close === null) break;
    i = close;
  }
  return boxes;
}

// the language word of a fence's info, '' for none
export const languageWord = (info: string) => info.split(/\s+/)[0] ?? '';

// the menu's pick for a box: word replaces the info's first word and keeps the rest; null (Plain text) leaves a bare
// fence, as anything else there would be read as its language. The caret, after the fence line, moves with the text.
export function setLanguage(doc: Doc, box: Box, word: string | null, caret: number): Edit {
  const line = doc.lines[box.open];
  const fenceEnd = /^ {0,3}(`+|~+)/.exec(line)![0].length;
  const rest = box.info.slice(languageWord(box.info).length); // what follows the word, its space first
  const insert = word === null ? '' : word + rest;
  const from = doc.starts[box.open] + fenceEnd;
  const to = doc.starts[box.open] + line.length;
  return {changes: [{from, to, insert}], select: caret > to ? caret + insert.length - (to - from) : Math.min(caret, from + insert.length)};
}

// the fence for code: one more of char than the longest line that would close a fence of it, at least three
export function fenceFor(code: readonly string[], char: Fence['char'] = '`'): string {
  let len = 3;
  for (const line of code) {
    const m = /^ {0,3}(`+|~+) *$/.exec(line);
    if (m?.[1][0] === char && m[1].length >= len) len = m[1].length + 1;
  }
  return char.repeat(len);
}

// Lines of a text with the offset each starts at, for the edits below; the edits work on plain strings so they can be
// tested without an editor.
export function lineStarts(text: string): number[] {
  const starts = [0];
  for (let i = text.indexOf('\n'); i >= 0; i = text.indexOf('\n', i + 1)) starts.push(i + 1);
  return starts;
}
const lineAt = (starts: number[], pos: number) => {
  let lo = 0;
  let hi = starts.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (starts[mid] <= pos) lo = mid;
    else hi = mid - 1;
  }
  return lo;
};

export type Doc = {text: string, lines: string[], starts: number[], boxes: Box[]};
export function readDoc(text: string): Doc {
  const lines = text.split('\n');
  return {text, lines, starts: lineStarts(text), boxes: findBoxes(lines)};
}
export const lineOf = (doc: Doc, pos: number) => lineAt(doc.starts, pos);
const lineEnd = (doc: Doc, n: number) => doc.starts[n] + doc.lines[n].length;
export const lastCodeLine = (doc: Doc, box: Box) => (box.close ?? doc.lines.length) - 1;

// the box whose code holds line n, or null; the fence lines aren't its code
export function boxOfLine(doc: Doc, n: number): Box | null {
  return doc.boxes.find((b) => n > b.open && n <= lastCodeLine(doc, b)) ?? null;
}
// the box a line belongs to, its fence lines included
export function boxAround(doc: Doc, n: number): Box | null {
  return doc.boxes.find((b) => n >= b.open && n <= (b.close ?? doc.lines.length - 1)) ?? null;
}

// opens an empty box at pos, on its own line: a line with text is split there
export function openBox(doc: Doc, pos: number): Edit {
  const n = lineOf(doc, pos);
  const before = doc.text.slice(doc.starts[n], pos);
  const after = doc.text.slice(pos, lineEnd(doc, n));
  const head = before ? `${before}\n` : ''; // what was typed stays as typed, spaces too
  const insert = `${head}\`\`\`\n\n\`\`\`${after ? `\n${after}` : ''}`;
  return {changes: [{from: doc.starts[n], to: lineEnd(doc, n), insert}], select: doc.starts[n] + head.length + 4};
}

// the whole lines a selection covers; one ending at a line's start leaves that line out
export function selectedLines(doc: Doc, from: number, to: number): [number, number] {
  const first = lineOf(doc, from);
  let last = lineOf(doc, to);
  if (to > from && last > first && to === doc.starts[last]) last--;
  return [first, last];
}

// false when the lines reach into a box, which can't be boxed again
export function canBox(doc: Doc, first: number, last: number): boolean {
  return doc.boxes.every((b) => b.open > last || (b.close ?? doc.lines.length - 1) < first);
}

// puts the lines first..last in a box, with a fence they can't close
export function boxLines(doc: Doc, first: number, last: number): Edit {
  const fence = fenceFor(doc.lines.slice(first, last + 1));
  const end = lineEnd(doc, last);
  return {
    changes: [{from: doc.starts[first], insert: `${fence}\n`}, {from: end, insert: `\n${fence}`}],
    select: end + fence.length + 1,
  };
}

// The pasted text from..to (offsets after the paste) as the paste offer boxes it (rule 14): its blank lines at either
// end left out; null when that is under two lines, or when any of its lines is in a box or makes one.
export function pastedRange(doc: Doc, from: number, to: number): {from: number, to: number, count: number} | null {
  const text = doc.text.slice(from, to);
  const head = /^(?:[ \t]*\n)*/.exec(text)![0].length;
  const tail = /(?:\n[ \t]*)*$/.exec(text.slice(head))![0].length;
  const [start, end] = [from + head, to - tail];
  const count = doc.text.slice(start, end).split('\n').length;
  if (end <= start || count < 2 || !canBox(doc, lineOf(doc, start), lineOf(doc, end))) return null;
  return {from: start, to: end, count};
}

// boxes exactly from..to: what was typed before it on its first line keeps a line above the box, what follows it on
// its last line goes to a line under; the caret goes to the start of the line under the box
export function boxPasted(doc: Doc, from: number, to: number): Edit {
  const last = lineOf(doc, to);
  const fence = fenceFor(doc.text.slice(from, to).split('\n'));
  const before = `${from > doc.starts[lineOf(doc, from)] ? '\n' : ''}${fence}\n`;
  const after = `\n${fence}${to < lineEnd(doc, last) || last === doc.lines.length - 1 ? '\n' : ''}`; // the line under a box at the end too (rule 8)
  return {changes: [{from, insert: before}, {from: to, insert: after}], select: to + before.length + fence.length + 2};
}

// takes a box's two fence lines away, keeping its code; the caret goes where it was in the code
export function unbox(doc: Doc, box: Box, caret: number): Edit {
  const openFrom = doc.starts[box.open];
  const codeFrom = box.open + 1 < doc.lines.length ? doc.starts[box.open + 1] : lineEnd(doc, box.open);
  const changes: Change[] = [{from: openFrom, to: codeFrom}];
  if (box.close !== null) changes.push({from: doc.starts[box.close] - 1, to: lineEnd(doc, box.close)});
  const kept = Math.min(Math.max(caret, codeFrom), box.close === null ? doc.text.length : doc.starts[box.close] - 1);
  return {changes, select: kept - (codeFrom - openFrom)};
}

// a box with no code, or one empty line of it, and its fences
export function isEmptyBox(doc: Doc, box: Box): boolean {
  const last = lastCodeLine(doc, box);
  return last <= box.open || (last === box.open + 1 && doc.lines[last] === '');
}

// removes a box with its fences, the caret where it was
export function removeBox(doc: Doc, box: Box): Edit {
  const close = box.close ?? doc.lines.length - 1;
  let from = doc.starts[box.open];
  let to = lineEnd(doc, close);
  if (to < doc.text.length) to++; // the line break after it
  else if (from > 0) from--; // or the one before, at the end
  return {changes: [{from, to}], select: from};
}

// the line breaks the editor adds so a line of text follows every box (rule 8)
export function lineUnderLastBox(doc: Doc): Change | null {
  const last = doc.boxes.at(-1);
  return last?.close === doc.lines.length - 1 ? {from: doc.text.length, insert: '\n'} : null;
}

// Lines inside a box that would end it early, typed or pasted in, lengthen both its fences (rule 2); the box's own
// fence typed on its empty last line closes it instead, which the editor's keys do.
export function lengthenFences(doc: Doc, box: Box): Change[] {
  const last = lastCodeLine(doc, box);
  const code = doc.lines.slice(box.open + 1, last + 1);
  if (code.every((l) => !closesFence(l, box.fence))) return [];
  const fence = fenceFor(code, box.fence.char);
  const fenceAt = (n: number) => doc.starts[n] + doc.lines[n].indexOf(box.fence.char);
  const changes: Change[] = [{from: fenceAt(box.open), to: fenceAt(box.open) + box.fence.len, insert: fence}];
  if (box.close !== null) {
    const run = /^ {0,3}([`~]+)/.exec(doc.lines[box.close])![1].length;
    changes.push({from: fenceAt(box.close), to: fenceAt(box.close) + run, insert: fence});
  }
  return changes;
}
