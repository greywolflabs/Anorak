import {nextTick, shallowRef} from 'vue';
import {clearDrafts, taskDraft, saveTaskDraft} from './drafts.ts';
import {dropFromReply, htmlText, inReply, noteRows, pickLines, placeNote, putNotes, sortNotes, useLineNotes, type LineNote, type NoteSpot, type SideLines} from './line-notes.ts';
import type {DiffRow} from './diff-view.ts';

const texts = {
  line_note_line: 'line %[1]d', line_note_lines: 'lines %[1]d-%[2]d', line_note_before: '%[1]s before the change',
  line_note_intro: 'Notes on the changes:', line_note_changed: '(changed since this note)',
};
const rows: DiffRow[] = [
  {kind: 'hunk', html: '@@ -8,5 +8,6 @@'},
  {kind: 'ctx', old: 8, new: 8, html: '<span class="k">func</span> Login() {'},
  {kind: 'del', old: 9, html: '\told()'},
  {kind: 'add', new: 9, html: '\tif n &gt; 5 {'},
  {kind: 'add', new: 10, html: '\t}'},
  {kind: 'ctx', old: 10, new: 11, html: '\treturn nil'},
  {kind: 'hunk', html: '@@ -40,1 +41,1 @@'},
  {kind: 'ctx', old: 40, new: 41, html: 'end'},
];
const spot = (from: number, to = from, more: Partial<NoteSpot> = {}): NoteSpot => ({...pickLines(rows, from, to)!, path: 'a/login.go', sha: 's1', ...more});
const note = (id: string, text: string, from: number, to = from, more: Partial<LineNote> = {}): LineNote => ({...spot(from, to), id, text, ...more});
const fileLines = (...text: string[]): SideLines => new Map(text.map((t, i) => [i + 1, {text: t}]));

test('picking lines: the text as written, on the side they are on, up to hidden lines', () => {
  expect(htmlText('\t<span class="p">a &lt; b\r\n</span>')).toBe('\ta < b');
  expect(pickLines(rows, 3, 3)).toEqual({
    side: 'new', start: 9, end: 9, rows: [3], lines: ['\tif n > 5 {'], quote: ['\tif n > 5 {'], mixed: false,
    before: ['func Login() {'], after: ['\t}', '\treturn nil'],
  });
  expect(pickLines(rows, 5, 7)).toMatchObject({start: 11, end: 11}); // hidden lines between
  expect(pickLines(rows, 2, 2)).toMatchObject({side: 'old', start: 9, end: 9, lines: ['\told()'], quote: ['\told()']});
  expect(pickLines(rows, 4, 2)).toMatchObject({side: 'new', start: 9, end: 10, lines: ['\tif n > 5 {', '\t}'], quote: ['- \told()', '+ \tif n > 5 {', '+ \t}']});
  expect(pickLines(rows, 0, 0)).toBeNull();
  // side by side
  expect(pickLines(rows, 1, 2, 'left')).toMatchObject({side: 'old', start: 8, end: 9, lines: [null, '\told()'], quote: ['  func Login() {', '- \told()']});
  expect(pickLines(rows, 1, 1, 'left')).toMatchObject({side: 'new', start: 8, end: 8});
  expect(pickLines(rows, 1, 3, 'right')).toMatchObject({side: 'new', start: 8, end: 9, mixed: false});
  expect([...noteRows(rows, spot(2, 4))].sort((a, b) => a - b)).toEqual([2, 3, 4]);
  expect([...noteRows(rows, spot(3, 4))]).toEqual([3, 4]);
});

test('a later head: a note follows its lines and is out of date when they changed', () => {
  const n = spot(3);
  const body = ['func Login() {', '\tif n > 5 {', '\t}', '\treturn nil'];
  expect(placeNote(n, fileLines('package a', ...body), true)).toEqual({start: 3});
  expect(placeNote(n, fileLines('func Login() {', '\tif n > limit {', '\t}'), true)).toBe('stale');
  // the line changed, and the same text elsewhere isn't it
  expect(placeNote(n, fileLines('func Login() {', '\tif n > limit {', '\t}', 'func Other() {', '\tif n > 5 {'), true)).toBe('stale');
  // equal lines: the one with more of the same around it, none when they can't be told apart
  expect(placeNote(n, fileLines('\tif n > 5 {', 'x', ...body), true)).toEqual({start: 4});
  expect(placeNote(n, fileLines(...body, ...body), true)).toBe('stale');
  // the same line number alone says nothing, once everything around it changed
  expect(placeNote(n, fileLines('a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', '\tif n > 5 {', 'i'), true)).toBe('stale');
  // nothing around it could tell: only on its own line
  const bare = {...n, before: ['{'], after: ['}']};
  expect(placeNote(bare, new Map([[9, {text: '\tif n > 5 {'}]]), true)).toEqual({start: 9});
  expect(placeNote(bare, new Map([[7, {text: '\tif n > 5 {'}]]), true)).toBe('stale');
  // a file read in part proves no change, and a place only with everything around it the same
  expect(placeNote(n, fileLines('package a'), false)).toBeNull();
  expect(placeNote(n, fileLines('package a', ...body), false)).toEqual({start: 3});
  expect(placeNote(n, fileLines('func Login() {', '\tif n > 5 {', '\tx()'), false)).toBeNull();
  // removed lines: still removed, or back in the file
  const old = spot(2);
  expect(placeNote(old, new Map([[8, {text: 'func Login() {'}], [9, {text: '\told()', del: true}]]), true)).toEqual({start: 9});
  expect(placeNote(old, new Map([[9, {text: '\told()'}]]), true)).toBe('stale');
});

test('the message names each file and line with its lines quoted, under what was typed', () => {
  const notes = sortNotes([note('3', 'Why?', 2, 2, {path: 'b.go'}), note('2', 'Drop it.', 3, 4), note('1', 'Shorter.', 1, 1, {stale: true})], ['a/login.go', 'b.go']);
  const put = putNotes('Good start.\n', notes, texts);
  expect(put.draft).toBe(`Good start.

Notes on the changes:

1. \`a/login.go\`, line 8 (changed since this note)
> func Login() {
Shorter.

2. \`a/login.go\`, lines 9-10
> \tif n > 5 {
> \t}
Drop it.

3. \`b.go\`, line 9 before the change
> \told()
Why?`);
  expect(put.notes.every((n) => inReply(put.draft, n))).toBe(true);
  expect(putNotes(put.draft, [note('4', 'More.', 5)], texts).draft).toBe(`${put.draft}\n\n4. \`a/login.go\`, line 11\n> \treturn nil\nMore.`);

  const [first, second] = put.notes;
  expect(inReply(put.draft.replace('Shorter.', 'Much shorter.'), first)).toBe(true);
  expect(inReply(put.draft.replace('Shorter.', ''), first)).toBe(false); // the words are gone
  expect(inReply(put.draft.replace(first.ref!, ''), first)).toBe(false);
  expect(dropFromReply(put.draft, second, texts)).not.toContain('Drop it.');
  expect(dropFromReply(put.draft.replace('Drop it.', 'Keep it.'), second, texts)).toContain('Keep it.');
  const alone = putNotes('Hi', [note('1', 'Shorter.', 1)], texts);
  expect(dropFromReply(alone.draft, alone.notes[0], texts)).toBe('Hi');
});

test("a task's notes: kept until sent, and the reply box follows them", async () => {
  window.config.signedUserId = 1;
  clearDrafts();
  const draft = shallowRef('Hello');
  const sending = shallowRef(false);
  const store = useLineNotes(1, 2, draft, sending, texts);
  store.add(note('a', 'First.', 3));
  store.add(note('b', 'Second.', 5));
  saveTaskDraft(1, 2, 'Hello');
  expect(useLineNotes(1, 2, draft, sending, texts).list.map((n) => n.id)).toEqual(['a', 'b']); // a reload
  expect(taskDraft(1, 2)).toBe('Hello');

  store.put(['a/login.go']);
  expect([...store.inBox]).toEqual(['a', 'b']);
  store.put(['a/login.go']); // nothing left to put
  expect(draft.value.match(/First\./g)).toHaveLength(1);

  store.edit('b', 'Second, better.');
  expect(draft.value).toContain('> \treturn nil\nSecond, better.');
  store.placed(new Map([['a', {start: 12, end: 12, sha: 's2'}]]));
  expect(draft.value).toContain('1. `a/login.go`, line 12\n');
  expect(store.inBox.has('a')).toBe(true);

  sending.value = true; // the box is as sent until the answer
  await nextTick();
  store.placed(new Map([['a', {stale: true, sha: 's3'}]]));
  expect(draft.value).not.toContain('changed since');
  sending.value = false; // it failed
  await nextTick();
  expect(draft.value).toContain('1. `a/login.go`, line 12 (changed since this note)\n');

  draft.value = draft.value.replace('Second, better.', ''); // taken out: it's still a note
  store.sent(new Map([['a', 'Older words.']])); // edited while it was sent: those words are still to send
  expect(store.list).toHaveLength(2);
  store.sent(new Map([['a', 'First.']]));
  expect(store.list.map((n) => n.id)).toEqual(['b']);
  store.remove('b');
  expect(store.list).toEqual([]);
});

test("another tab's notes show, and a change here keeps them", () => {
  window.config.signedUserId = 1;
  clearDrafts();
  const here = useLineNotes(1, 2, shallowRef(''), shallowRef(false), texts);
  const there = useLineNotes(1, 2, shallowRef(''), shallowRef(false), texts);
  there.add(note('t', 'Theirs.', 3));
  here.add(note('h', 'Mine.', 5));
  expect(here.list.map((n) => n.id)).toEqual(['t', 'h']);
  window.dispatchEvent(new StorageEvent('storage', {key: `gitea:setting:agents-drafts${window.config.appSubUrl}`}));
  expect(there.list.map((n) => n.id)).toEqual(['t', 'h']);
});
