import AgentTaskDiffPatch, {type PatchNote} from './AgentTaskDiffPatch.vue';
import {createApp, h, nextTick} from 'vue';
import {pickLines, type Picked} from '../features/agents/line-notes.ts';
import type {DiffRow} from '../features/agents/diff-view.ts';

const rows: DiffRow[] = [
  {kind: 'hunk', html: '@@ -16,3 +17,9 @@ import {colors} from &#39;./legacy/colors&#39;; &lt;b&gt;'},
  {kind: 'ctx', old: 16, new: 17, html: 'x'},
];

test.each([false, true])('a hunk header shows its escaped html as text (split %s)', (split) => {
  const root = document.createElement('div');
  createApp(AgentTaskDiffPatch, {rows, split, wrap: false, texts: {}}).mount(root);
  const header = root.querySelector('.agent-patch-hunk')!;
  expect(header.textContent.trim()).toBe("@@ -16,3 +17,9 @@ import {colors} from './legacy/colors'; <b>");
  expect(header.querySelector('b')).toBeNull();
});

const changed: DiffRow[] = [
  {kind: 'hunk', html: '@@ -1,2 +1,2 @@'},
  {kind: 'del', old: 1, html: 'was'},
  {kind: 'add', new: 1, html: 'is'},
  {kind: 'ctx', old: 2, new: 2, html: 'end'},
];
const texts = {line_note_write: 'Write a note for the agent on %[1]s', line_note_line: 'line %[1]d', line_note_lines: 'lines %[1]d-%[2]d', line_note_before: '%[1]s before the change'};
function mountPatch(props: Record<string, any>) {
  const picks: Array<[Picked, boolean]> = [];
  const root = document.createElement('div');
  document.body.append(root);
  createApp({render: () => h(AgentTaskDiffPatch, {rows: changed, split: false, wrap: false, texts, onPick: (p: Picked, more: boolean) => { picks.push([p, more]) }, ...props} as any, {
    default: ({note}: {note: PatchNote}) => h('p', {class: 'shown'}, note.key),
  })}).mount(root);
  const num = (row: number) => root.querySelector(`.agent-patch-num[data-row="${CSS.escape(String(row))}"]`)!;
  const drag = (from: number, to: number) => {
    num(from).dispatchEvent(new MouseEvent('mousedown', {bubbles: true, cancelable: true}));
    num(to).dispatchEvent(new MouseEvent('mouseover', {bubbles: true}));
    window.dispatchEvent(new MouseEvent('mouseup'));
  };
  return {root, picks, drag};
}

test('lines are picked for a note by mouse and by keyboard, only where notes can be written', async () => {
  const off = mountPatch({});
  expect(off.root.querySelector('.agent-note-add')).toBeNull();
  off.drag(2, 3);
  expect(off.picks).toEqual([]);

  const {root, picks, drag} = mountPatch({noting: true});
  drag(2, 3);
  expect(picks.pop()).toMatchObject([{side: 'new', start: 1, end: 2, lines: ['is', 'end']}, false]);
  await nextTick();
  const plus = () => root.querySelector<HTMLButtonElement>('.agent-note-add')!;
  plus().dispatchEvent(new MouseEvent('mouseover', {bubbles: true}));
  root.querySelector('.agent-patch-num[data-row="3"]')!.dispatchEvent(new MouseEvent('mouseover', {bubbles: true}));
  await nextTick();
  expect(plus().getAttribute('aria-label')).toBe('Write a note for the agent on line 2');
  plus().dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowUp', bubbles: true}));
  await nextTick();
  plus().click();
  expect(picks.pop()).toMatchObject([{start: 1, end: 1}, false]);
});

test.each([false, true])('a note shows under its last line (split %s)', (split) => {
  const at = (from: number) => ({...pickLines(changed, from, from)!, path: 'a', sha: 's'});
  const {root} = mountPatch({noting: true, split, notes: [{key: 'old', spot: at(1)}, {key: 'new', spot: at(3)}]});
  expect([...root.querySelectorAll('.shown')].map((e) => e.textContent)).toEqual(['old', 'new']);
  const before = root.querySelector('.agent-note-row')!.previousElementSibling!;
  expect(before.textContent).toBe(split ? 'is' : 'was');
});
