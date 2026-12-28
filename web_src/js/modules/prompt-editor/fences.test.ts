import {boxLines, boxPasted, canBox, fenceFor, findBoxes, lengthenFences, lineUnderLastBox, openBox, pastedRange, readDoc, removeBox, selectedLines, setLanguage, unbox, type Edit} from './fences.ts';

const apply = (text: string, edit: Edit) => {
  let out = text;
  for (const c of [...edit.changes].sort((a, b) => b.from - a.from)) out = out.slice(0, c.from) + (c.insert ?? '') + out.slice(c.to ?? c.from);
  return out;
};

test('boxes are fences as the chat reads them: top level, backticks or tildes, closed by as long a fence, open to the end', () => {
  expect(findBoxes(['a', '```go', 'x', '```', 'b']).map((b) => [b.open, b.close, b.info])).toEqual([[1, 3, 'go']]);
  expect(findBoxes(['````', '```', '````'])[0].close).toBe(2); // ``` inside a ```` box is code
  expect(findBoxes(['~~~', 'x', '~~~'])[0].close).toBe(2);
  expect(findBoxes(['```', 'x'])[0].close).toBeNull(); // no end: it runs to the end
  expect(findBoxes(['> ```', 'x', '> ```', '    ```', '- ```'])).toEqual([]); // quotes, lists and 4 spaces aren't read
  expect(findBoxes(['```a`b'])).toEqual([]); // no backtick in a backtick fence's info
  expect(findBoxes(['```', 'x', '``` no'])[0].close).toBeNull(); // a closing fence has nothing after it
});

test('code that holds a line of backticks gets a longer fence', () => {
  expect(fenceFor(['a', 'b'])).toBe('```');
  expect(fenceFor(['```', '````js'])).toBe('````');
  expect(fenceFor(['  ````  '])).toBe('`````');
  expect(fenceFor(['```'], '~')).toBe('~~~');
});

test('</> with no selection opens an empty box on its own line, splitting the line at the caret', () => {
  expect(apply('', openBox(readDoc(''), 0))).toBe('```\n\n```');
  const doc = readDoc('Fix this now');
  const edit = openBox(doc, 8);
  expect(apply(doc.text, edit)).toBe('Fix this\n```\n\n```\n now');
  expect(edit.select).toBe('Fix this\n```\n'.length);
  expect(apply('  hi ', openBox(readDoc('  hi '), 2))).toBe('  \n```\n\n```\nhi '); // spaces stay as typed
});

test('</> with a selection boxes its whole lines, and a selection reaching into a box can\'t be boxed', () => {
  const doc = readDoc('a\nbc\nd');
  expect(selectedLines(doc, 3, 5)).toEqual([1, 1]); // ending at the start of a line leaves it out
  expect(apply(doc.text, boxLines(doc, 1, 1))).toBe('a\n```\nbc\n```\nd');
  const withFence = readDoc('x\n```\ny');
  expect(apply(withFence.text, boxLines(withFence, 0, 2))).toBe('````\nx\n```\ny\n````');
  const boxed = readDoc('a\n```\nb\n```\nc');
  expect(canBox(boxed, 0, 0)).toBe(true);
  expect(canBox(boxed, 0, 2)).toBe(false);
});

test('× takes the fences away and keeps the code; an empty box goes whole', () => {
  const doc = readDoc('a\n```go\nx\ny\n```\nb');
  const edit = unbox(doc, doc.boxes[0], doc.text.indexOf('y'));
  expect(apply(doc.text, edit)).toBe('a\nx\ny\nb');
  expect(edit.select).toBe('a\nx\n'.length);
  const open = readDoc('```\nx');
  expect(apply(open.text, unbox(open, open.boxes[0], 4))).toBe('x');
  const empty = readDoc('a\n```\n\n```\nb');
  expect(apply(empty.text, removeBox(empty, empty.boxes[0]))).toBe('a\nb');
  const last = readDoc('a\n```\n\n```');
  expect(apply(last.text, removeBox(last, last.boxes[0]))).toBe('a');
});

test('a box at the end gets a line under it; a line that would end a box early lengthens its fences', () => {
  expect(lineUnderLastBox(readDoc('```\nx\n```'))).toEqual({from: 9, insert: '\n'});
  expect(lineUnderLastBox(readDoc('```\nx\n```\n'))).toBeNull();
  expect(lineUnderLastBox(readDoc('```\nx'))).toBeNull();
  const doc = readDoc('```\na\n```\nb\n```');
  const box = {open: 0, close: 4, fence: {char: '`' as const, len: 3}, info: ''}; // as the box was before ``` was typed in it
  expect(apply(doc.text, {changes: lengthenFences(doc, box), select: 0})).toBe('````\na\n```\nb\n````');
});

test('the menu rewrites only the language word; Plain text leaves a bare fence; the caret stays in the code', () => {
  const pick = (text: string, word: string | null, caret: number) => {
    const doc = readDoc(text);
    const edit = setLanguage(doc, doc.boxes[0], word, caret);
    return [apply(text, edit), edit.select];
  };
  expect(pick('a\n```\nx\n```', 'go', 7)).toEqual(['a\n```go\nx\n```', 9]);
  expect(pick('```go title\nx\n```', 'rust', 12)).toEqual(['```rust title\nx\n```', 14]);
  expect(pick('```go title\nx\n```', null, 12)).toEqual(['```\nx\n```', 4]);
  expect(pick('  ~~~~ js  \nx', 'python', 13)).toEqual(['  ~~~~python\nx', 14]); // indented tilde fence, no end
  expect(pick('```   \nx', 'go', 7)).toEqual(['```go\nx', 6]); // trailing spaces go with the old info
});

test('a paste is offered as a box from two lines outside a box, its blank edge lines left out', () => {
  const at = (text: string, pasted: string) => pastedRange(readDoc(text), text.indexOf(pasted), text.indexOf(pasted) + pasted.length);
  expect(at('Use:\n\n  a\nb\n \nmore', '\n  a\nb\n \n')).toEqual({from: 6, to: 11, count: 2}); // its indent stays
  expect(at('x\na\nb\ny', 'a\nb\n')).toEqual({from: 2, to: 5, count: 2}); // ending at the start of a line typed before
  expect(at('x a y', ' a ')).toBeNull();
  expect(at('x\na\n\ny', 'a\n\n')).toBeNull(); // one line once the blank ones are off
  expect(at('```\na\nb\n```\n', 'a\nb')).toBeNull(); // in a box
  expect(at('x\n```go\na\n```\n', '```go\na\n```\n')).toBeNull(); // it holds a box
  expect(at('x\n```\na\nb', '```\na\nb')).toBeNull(); // or opens one
});

test('the paste offer boxes exactly the pasted text, the caret on the line under the box', () => {
  const box = (text: string, pasted: string) => {
    const doc = readDoc(text);
    const from = text.indexOf(pasted);
    const edit = boxPasted(doc, from, from + pasted.length);
    const out = apply(text, edit);
    return [out.slice(0, edit.select), out.slice(edit.select)];
  };
  expect(box('Use this:\na\nb\nthanks', 'a\nb')).toEqual(['Use this:\n```\na\nb\n```\n', 'thanks']);
  expect(box('Use this: a\nb and so on', 'a\nb')).toEqual(['Use this: \n```\na\nb\n```\n', ' and so on']); // the typed words keep their own lines
  expect(box('Use this:\na\nb', 'a\nb')).toEqual(['Use this:\n```\na\nb\n```\n', '']); // the line under a box at the end
});
