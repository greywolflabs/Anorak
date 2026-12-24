import {computed, onScopeDispose, reactive, shallowRef, watch, type Ref} from 'vue';
import {changeTaskNotes, onDraftsElsewhere, saveTaskNoteBox, taskNoteBox, taskNotes} from './drafts.ts';
import type {DiffRow} from './diff-view.ts';

// Notes on lines of a task's Changes, for the agent: written there, kept in this browser, and sent as one message by way
// of the reply box.

export type NoteSpot = {
  path: string, side: 'new' | 'old', // the task's file, or the base's for lines the task removed
  start: number, end: number,
  lines: Array<string | null>, // the text on that side, which a later head is checked against; null is an unchanged line between removed ones
  quote: string[], // the lines as the message shows them
  mixed?: boolean, // removed lines among them, so quoted with their signs
  before: string[], after: string[], // up to 3 lines around, which tell equal lines apart
  sha: string, // the head it was last placed at
  stale?: boolean, // its lines changed since
};
export type LineNote = NoteSpot & {
  id: string, text: string,
  ref?: string, // its heading in the reply box, once put there
};
export type NoteBox = NoteSpot & {id: string, text: string}; // a note being written; no id: a new one
export type Picked = Omit<NoteSpot, 'path' | 'sha'> & {rows: number[]};

const around = 3;
const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

export function htmlText(html: string): string { // a row's html is the server's, escaped
  const el = document.createElement('template');
  el.innerHTML = html;
  return el.content.textContent.replace(/[\r\n]+$/, ''); // highlighted, a line keeps its break
}

// pickLines is what a note on the rows from one to another is on, up to the first hidden lines between them. half is the
// side by side view's: old lines only on the left, new ones on the right.
export function pickLines(rows: DiffRow[], from: number, to: number, half?: 'left' | 'right'): Picked | null {
  const run: number[] = [];
  for (let i = from; rows[i] && rows[i].kind !== 'hunk'; i += from <= to ? 1 : -1) {
    run.push(i);
    if (i === to) break;
  }
  run.sort((a, b) => a - b);
  let picked = run.filter((i) => rows[i].kind !== (half === 'left' ? 'add' : half === 'right' ? 'del' : ''));
  if (!picked.length) return null;
  const removed = picked.some((i) => rows[i].kind === 'del');
  const side = removed && (half === 'left' || picked.every((i) => rows[i].kind === 'del')) ? 'old' : 'new';
  if (half === 'left' && side === 'new') picked = run; // unchanged lines are the new file's too, with what was added between
  const num = (i: number) => rows[i][side]!;
  const on = picked.filter((i) => rows[i].kind !== (side === 'new' ? 'del' : 'add'));
  const text = (i: number) => htmlText(rows[i].html);
  const mixed = removed && picked.some((i) => rows[i].kind !== 'del');
  const sign = {add: '+ ', del: '- ', ctx: '  ', hunk: ''};
  const near = (i: number, step: number) => {
    const out: string[] = [];
    for (let at = i + step; out.length < around && rows[at] && rows[at].kind !== 'hunk'; at += step) {
      if (rows[at].kind !== (side === 'new' ? 'del' : 'add')) out.push(text(at));
    }
    return out;
  };
  return {
    side, start: num(on[0]), end: num(on.at(-1)!), rows: picked,
    lines: on.map((i) => (side === 'old' && rows[i].kind !== 'del' ? null : text(i))),
    quote: picked.map((i) => (mixed ? sign[rows[i].kind] : '') + text(i)), mixed,
    before: near(on[0], -1).reverse(), after: near(on.at(-1)!, 1),
  };
}

// noteRows are the rows a note is on, with the removed lines next to it when it quotes some
export function noteRows(rows: DiffRow[], note: NoteSpot): Set<number> {
  const at = rows.flatMap((r, i) => (r.kind !== 'hunk' && r[note.side] && r[note.side]! >= note.start && r[note.side]! <= note.end ? [i] : []));
  if (at.length && note.side === 'new' && note.mixed) {
    for (let i = at[0] - 1; rows[i]?.kind === 'del'; i--) at.push(i);
    for (let i = at[0]; i < at.at(-1)!; i++) if (rows[i].kind === 'del') at.push(i);
  }
  return new Set(at);
}

export type SideLines = Map<number, {text: string, del?: boolean}>;

// placeNote finds a note's lines again in a later head's file: where the same text stands with something around it still
// the same, the line it was on settling a tie. No such place, or two as good, is stale. A file read in part proves only a
// place with everything around it the same (null).
export function placeNote(note: NoteSpot, at: SideLines, whole: boolean): {start: number} | 'stale' | null {
  const telling = (s: string) => /[\p{L}\p{N}]/u.test(s);
  const first = note.lines.findIndex((l) => l !== null);
  const fits = (start: number) => note.lines.every((line, i) => {
    const have = at.get(start + i);
    return line === null ? !have?.del : have?.text === line && (note.side === 'new' || Boolean(have.del));
  });
  const same = (line: string, n: number) => telling(line) && at.get(n)?.text === line;
  const evidence = (start: number) => {
    const n = note.before.filter((l, i) => same(l, start - note.before.length + i)).length + note.after.filter((l, i) => same(l, start + note.lines.length + i)).length;
    return n + (start === note.start ? 0.5 : 0);
  };
  const places = at.keys().map((n) => n - first).filter(fits).map((start) => ({start, score: evidence(start)})).toArray().sort((a, b) => b.score - a.score);
  const [best, next] = places;
  const alone = ![...note.before, ...note.after].some(telling); // nothing around it could tell: it stays on its line or nowhere
  const enough = whole ? 1 : Math.max(1, [...note.before, ...note.after].filter(telling).length);
  if (best && best.score !== next?.score && (best.score >= enough || (alone && whole && best.start === note.start))) return {start: best.start};
  return whole ? 'stale' : null;
}

type Texts = Record<string, string>;
const headingRe = /^(\d+)\. `.+`, /;
const numberOf = (heading: string) => Number(headingRe.exec(heading)?.[1] ?? 0);

export function noteWhere(note: NoteSpot, texts: Texts): string {
  const at = note.start === note.end ? format(texts.line_note_line, note.start) : format(texts.line_note_lines, note.start, note.end);
  return note.side === 'old' ? format(texts.line_note_before, at) : at;
}
const headingOf = (note: LineNote, n: number, texts: Texts) => `${n}. \`${note.path}\`, ${noteWhere(note, texts)}${note.stale ? ` ${texts.line_note_changed}` : ''}`;
const blockOf = (note: LineNote) => [note.ref!, ...note.quote.map((q) => `> ${q}`), note.text].join('\n');

// inReply says whether the reply box still holds a note put there: its heading, and words under it before the next one,
// which the person may have edited
export function inReply(draft: string, note: LineNote): boolean {
  const lines = draft.split('\n').map((l) => l.trimEnd());
  const at = note.ref ? lines.indexOf(note.ref) : -1;
  if (at < 0) return false;
  let i = at + 1;
  for (const last = i + note.quote.length; i < last && lines[i]?.startsWith('>');) i++;
  for (; i < lines.length && !headingRe.test(lines[i]); i++) if (lines[i]) return true;
  return false;
}

// putNotes writes notes under what the reply box holds, numbered on from the notes already in it
export function putNotes(draft: string, notes: LineNote[], texts: Texts): {draft: string, notes: LineNote[]} {
  const last = Math.max(0, ...draft.split('\n').map(numberOf));
  const put = notes.map((note, i) => ({...note, ref: headingOf(note, last + i + 1, texts)}));
  const parts = [draft.trimEnd(), last ? '' : texts.line_note_intro, ...put.map(blockOf)];
  return {draft: parts.filter(Boolean).join('\n\n'), notes: put};
}

const replaceBlock = (draft: string, block: string, by: string): string | null => { // as it was written, whole lines
  const at = `\n${draft}\n`.indexOf(`\n${block}\n`);
  return at < 0 ? null : draft.slice(0, at) + by + draft.slice(at + block.length);
};

export function dropFromReply(draft: string, note: LineNote, texts: Texts): string {
  const out = note.ref ? replaceBlock(draft, blockOf(note), '') : null;
  if (out === null) return draft; // edited there: the person's own text now
  const left = out.replace(/\n{3,}/g, '\n\n').trim();
  if (left.split('\n').some((l) => headingRe.test(l))) return left;
  return left.split('\n').filter((l) => l !== texts.line_note_intro).join('\n').trim();
}

export function sortNotes<T extends NoteSpot>(notes: T[], paths: string[]): T[] {
  const order = (n: T) => (paths.includes(n.path) ? paths.indexOf(n.path) : paths.length);
  return [...notes].sort((a, b) => order(a) - order(b) || a.path.localeCompare(b.path) || a.start - b.start);
}

// useLineNotes are a task's notes beside its reply box. While a send is on its way the box is left as sent.
export function useLineNotes(repoId: number, index: number, draft: Ref<string>, sending: Ref<boolean>, texts: Texts) {
  const list = shallowRef(taskNotes(repoId, index));
  const change = (by: (notes: LineNote[]) => LineNote[]) => { list.value = changeTaskNotes(repoId, index, by) };
  const replace = (id: string, by: (note: LineNote) => LineNote) => change((notes) => notes.map((n) => (n.id === id ? by(n) : n)));
  onScopeDispose(onDraftsElsewhere(() => { list.value = taskNotes(repoId, index) }));
  const inBox = computed(() => new Set(list.value.filter((n) => inReply(draft.value, n)).map((n) => n.id)));

  // a note that moved, or whose lines changed, says so in the box too: its heading only, the words stay as edited
  function renameInReply() {
    if (sending.value) return;
    for (const note of list.value.filter((n) => inBox.value.has(n.id))) {
      const ref = headingOf(note, numberOf(note.ref!), texts);
      if (ref === note.ref) continue;
      draft.value = draft.value.split('\n').map((l) => (l.trimEnd() === note.ref ? ref : l)).join('\n');
      replace(note.id, (n) => ({...n, ref}));
    }
  }
  watch(sending, renameInReply);

  return reactive({
    list, inBox,
    add: (note: LineNote) => change((notes) => [...notes, note]),
    edit(id: string, text: string) {
      const note = list.value.find((n) => n.id === id);
      if (!note) return;
      const out = inBox.value.has(id) ? replaceBlock(draft.value, blockOf(note), blockOf({...note, text})) : null;
      if (out !== null) draft.value = out;
      replace(id, (n) => ({...n, text, ref: out === null ? undefined : n.ref})); // edited in the box meanwhile, it can go there again
    },
    remove(id: string) {
      const note = list.value.find((n) => n.id === id);
      if (note) draft.value = dropFromReply(draft.value, note, texts);
      change((notes) => notes.filter((n) => n.id !== id));
    },
    placed(at: Map<string, Partial<NoteSpot>>) {
      change((notes) => notes.map((n) => ({...n, ...at.get(n.id)})));
      renameInReply();
    },
    put(paths: string[]) {
      const out = putNotes(draft.value, sortNotes(list.value.filter((n) => !inBox.value.has(n.id)), paths), texts);
      const refs = new Map(out.notes.map((n) => [n.id, n.ref]));
      change((notes) => notes.map((n) => (refs.has(n.id) ? {...n, ref: refs.get(n.id)} : n)));
      draft.value = out.draft;
    },
    sent: (went: ReadonlyMap<string, string>) => change((notes) => notes.filter((n) => went.get(n.id) !== n.text)), // one edited meanwhile stays
    box: () => taskNoteBox(repoId, index),
    keepBox: (box: NoteBox | null) => saveTaskNoteBox(repoId, index, box),
  });
}
export type LineNotes = ReturnType<typeof useLineNotes>;
