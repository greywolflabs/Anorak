import {userEvent} from 'vitest/browser';
import {loadPromptEditor, type PromptEditor, type PromptEditorOptions} from './prompt-editor.ts';

let create: (opts: PromptEditorOptions) => PromptEditor;
beforeAll(async () => {
  create = await loadPromptEditor();
});
let editor: PromptEditor | null = null;
afterEach(() => {
  editor?.destroy();
  editor = null;
  document.body.replaceChildren();
});

const texts = {plain_text: 'Plain text', hint_new_line: 'new line', hint_leaves: 'leaves the box', remove: 'Make it plain text', language: 'Language: %s',
  languages: 'Languages', search: 'Search languages', in_repo: 'In %s', common: 'Common', rest: 'Search finds every other language', none: 'No language matches',
  pasted: 'Pasted %d lines', offer_box: 'Make it a code box', offer_dismiss: 'Keep it as text'};

// an editor over a prompt's field, focused with the caret at `at`
function mount(text = '', at = text.length, source?: PromptEditorOptions['languageSource']) {
  document.body.innerHTML = '<form><label id="l" for="t">Prompt</label><textarea id="t" name="text"></textarea></form><button id="next">Next</button>';
  const field = document.querySelector('textarea')!;
  field.value = text;
  field.setSelectionRange(at, at);
  const sent = vi.fn();
  const boxState = vi.fn();
  const inputs = vi.fn();
  field.addEventListener('input', inputs);
  editor = create({field, texts, labelId: 'l', required: true, touch: false, onSend: sent, onBoxState: boxState, languageSource: source});
  editor.view.focus();
  return {ed: editor, field, sent, boxState, inputs, value: () => field.value};
}

test('``` and a word, then Enter, opens a box in that language; the field keeps plain Markdown, one input per edit', async () => {
  const {value, inputs, sent} = mount('Fix:\n');
  await userEvent.keyboard('```go{Enter}');
  expect(value()).toBe('Fix:\n```go\n\n```\n');
  expect(document.querySelector('.agent-code-lang')!.textContent).toBe('Go');
  inputs.mockClear();
  await userEvent.keyboard('x := 1');
  expect(value()).toBe('Fix:\n```go\nx := 1\n```\n');
  expect(inputs).toHaveBeenCalledTimes(6);
  expect(sent).not.toHaveBeenCalled();
  expect(document.querySelector('.cm-content')!.getAttribute('aria-labelledby')).toBe('l');
  expect(document.querySelector('.cm-content')!.getAttribute('aria-describedby')).toBe('t-code-hint'); // the hint, while in the box
});

test('in a box Enter keeps the indent and Tab indents; outside Enter sends, Shift+Enter is a new line, Ctrl+Enter sends from inside', async () => {
  const {value, sent} = mount('```\n\n```\n', 4);
  await userEvent.keyboard('{Tab}if x {{{Enter}y');
  expect(value()).toBe('```\n    if x {\n    y\n```\n');
  await userEvent.keyboard('{Shift>}{Tab}{/Shift}');
  expect(value()).toBe('```\n    if x {\ny\n```\n');
  await userEvent.keyboard('{Control>}{Enter}{/Control}');
  expect(sent).toHaveBeenCalledTimes(1);
  expect(sent.mock.calls[0][0].ctrlKey).toBe(true); // the reply box's "send now" while the agent works
  await userEvent.keyboard('{ArrowDown}a{Shift>}{Enter}{/Shift}b{Enter}');
  expect(value()).toBe('```\n    if x {\ny\n```\na\nb');
  expect(sent).toHaveBeenCalledTimes(2);
  expect(sent.mock.calls[1][0].ctrlKey).toBe(false);
});

test('↓ on the last line and ↑ on the first leave the box; ``` on an empty last line closes it', async () => {
  const {value, ed} = mount('above\n```\nx\n```\nbelow', 'above\n```\nx'.length);
  await userEvent.keyboard('{ArrowDown}');
  expect(ed.view.state.selection.main.head).toBe('above\n```\nx\n```\n'.length);
  ed.select('above\n```\n'.length, 'above\n```\n'.length);
  await userEvent.keyboard('{ArrowUp}');
  expect(ed.view.state.selection.main.head).toBe('above'.length);
  ed.select('above\n```\nx'.length, 'above\n```\nx'.length);
  await userEvent.keyboard('{Enter}```z');
  expect(value()).toBe('above\n```\nx\n```\nzbelow');
  const replace = (text: string, from: number, to = from) => ed.view.dispatch({changes: {from: 0, to: ed.view.state.doc.length, insert: text}, selection: {anchor: from, head: to}});
  replace('```\n\n```\n', 4);
  await userEvent.keyboard('```'); // a box's only line
  expect([value(), ed.view.state.selection.main.head]).toEqual(['```\n\n```\n', '```\n\n```\n'.length]);
  replace('```go', 3, 5);
  await userEvent.keyboard('{Enter}'); // a selection on the opening line is replaced
  expect(value()).toBe('```\n');
});

test('Backspace removes an empty box, × and the pressed </> make code plain, and undo brings the fences back', async () => {
  const {value, ed, boxState} = mount('');
  ed.toggleBox();
  expect(value()).toBe('```\n\n```\n');
  expect(boxState).toHaveBeenLastCalledWith({inBox: true, canBox: false});
  await userEvent.keyboard('{Backspace}');
  expect(value()).toBe('');
  ed.toggleBox();
  await userEvent.keyboard('code');
  ed.view.contentDOM.blur(); // × needs no focus
  document.querySelector<HTMLButtonElement>('.agent-code-x')!.click();
  expect(value()).toBe('code\n');
  await userEvent.keyboard('{Control>}z{/Control}');
  expect(value()).toBe('```\ncode\n```\n');
  ed.toggleBox(); // pressed while in the box
  expect(value()).toBe('code\n');
});

test('</> boxes the selected lines whole; a selection reaching into a box can\'t be boxed', () => {
  const {value, ed, boxState} = mount('a\nb\n```\nd\n```\n');
  ed.select(2, 3);
  ed.toggleBox();
  expect(value()).toBe('a\n```\nb\n```\n```\nd\n```\n');
  ed.select(6, 0);
  expect(boxState).toHaveBeenLastCalledWith({inBox: false, canBox: false});
  ed.toggleBox();
  expect(value()).toBe('a\n```\nb\n```\n```\nd\n```\n');
});

test('a fence without its end is a box to the end; ``` typed inside a box lengthens its fences; Backspace at its edge moves into it', async () => {
  const {value, ed} = mount('```py\nprint(1)\nmore');
  expect(document.querySelectorAll('.cm-content .agent-code-line')).toHaveLength(2);
  ed.view.dispatch({changes: {from: value().length, insert: '\n```\nafter'}});
  ed.select('```py\nprint(1)'.length, '```py\nprint(1)'.length);
  await userEvent.keyboard('{Enter}```');
  expect(value()).toBe('````py\nprint(1)\n```\nmore\n````\nafter');
  ed.select(value().length - 'after'.length, value().length - 'after'.length);
  await userEvent.keyboard('{Backspace}');
  expect(value()).toBe('````py\nprint(1)\n```\nmore\n````\nafter');
  expect(ed.view.state.selection.main.head).toBe('````py\nprint(1)\n```\nmore'.length);
  const at = value().length - 'after'.length;
  ed.select(at, at);
  ed.view.dispatch({changes: {from: at - '\n````\n'.length, to: at}, userEvent: 'input.type'}); // as CodeMirror reads Android's Backspace over the fence from the page
  expect(value()).toBe('````py\nprint(1)\n```\nmore\n````\nafter');
  expect(ed.view.state.selection.main.head).toBe('````py\nprint(1)\n```\nmore'.length);
  ed.select(at, at);
  ed.view.dispatch({changes: {from: at - '\n````\n'.length, to: at}, userEvent: 'delete.backward'}); // a keyboard command, such as Ctrl+Backspace, does as it says
  expect(value()).toBe('````py\nprint(1)\n```\nmoreafter');
  ed.select(7, 7);
  ed.view.dispatch({selection: {anchor: 0}, userEvent: 'select'}); // Chrome on Android, Gboard's Backspace: the caret into the top row
  await userEvent.keyboard('X');
  expect(value()).toBe('````pyX\nprint(1)\n```\nmoreafter');
});

test('Enter while composing neither sends nor opens a box, and Esc then Tab leaves the editor from a box', async () => {
  const {value, sent, ed} = mount('```', 3);
  ed.view.contentDOM.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true}));
  ed.view.contentDOM.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', keyCode: 229, bubbles: true, cancelable: true})); // Safari's, after compositionend
  expect([value(), sent.mock.calls.length]).toEqual(['```', 0]);
  await userEvent.keyboard('{Enter}');
  await userEvent.keyboard('{Tab}');
  expect(document.activeElement).toBe(ed.view.contentDOM); // Tab indents in a box
  await userEvent.keyboard('{Escape}{Tab}');
  expect(document.activeElement).toBe(document.querySelector('.agent-code-lang')); // the box's language first, in every browser
  await userEvent.keyboard('{Tab}');
  if (document.activeElement === document.querySelector('.agent-code-x')) await userEvent.keyboard('{Tab}'); // Chromium stops on the box's × too, Firefox doesn't
  expect(document.activeElement).toBe(document.querySelector('#next'));
  await userEvent.keyboard('{Shift>}{Tab}{/Shift}');
  if (document.activeElement !== ed.view.contentDOM) await userEvent.keyboard('{Shift>}{Tab}{/Shift}');
  if (document.activeElement !== ed.view.contentDOM) await userEvent.keyboard('{Shift>}{Tab}{/Shift}');
  expect(document.activeElement).toBe(ed.view.contentDOM); // and back
});

test('the language opens the menu; a pick rewrites the fence word in one undo step, Plain text leaves a bare fence', async () => {
  const answer = {name: 'repo1', languages: ['Rust'], icons: {'x.go': 0}, svgs: ['<svg id="svg-mfi-go" class="svg"></svg>']};
  const {value, ed, sent} = mount('Fix:\n```go\nx := 1\n```\n', 15, () => Promise.resolve(answer));
  const lang = () => document.querySelector<HTMLButtonElement>('.agent-code-lang')!;
  expect(lang().getAttribute('aria-label')).toBe('Language: Go');
  lang().click();
  expect(lang().getAttribute('aria-expanded')).toBe('true');
  await expect.poll(() => document.querySelector('.agent-code-menu-head')?.textContent).toBe('In repo1');
  expect(lang().querySelector('svg')).not.toBeNull(); // the box's own icon, once known
  expect(document.querySelector('.agent-code-menu-item')!.textContent).toBe('Rust'); // the repository's, first
  await userEvent.keyboard('rust{Enter}');
  expect(sent).not.toHaveBeenCalled();
  expect(value()).toBe('Fix:\n```rust\nx := 1\n```\n');
  expect(document.activeElement).toBe(ed.view.contentDOM);
  expect(ed.view.state.selection.main.head).toBe(17); // where it was, in the code
  await expect.poll(() => document.querySelector('.agent-code-line .tok-keyword, .agent-code-line .tok-variableName')).not.toBeNull(); // Rust's colours, loaded on demand
  await userEvent.keyboard('{Control>}z{/Control}');
  expect(value()).toBe('Fix:\n```go\nx := 1\n```\n');
  lang().click();
  await userEvent.keyboard('plain{Enter}');
  expect(value()).toBe('Fix:\n```\nx := 1\n```\n');
  expect(lang().textContent).toBe('Plain text');
  lang().click();
  await userEvent.keyboard('{Escape}');
  expect(document.querySelector('.agent-code-menu')).toBeNull();
  expect(document.activeElement).toBe(ed.view.contentDOM);
});

test('an unknown word shows as typed, and the menu opens from the keyboard with nothing ticked', async () => {
  mount('```foo\nx\n```\n', 8);
  expect(document.querySelector('.agent-code-lang')!.textContent).toBe('foo');
  await userEvent.keyboard('{Escape}{Tab}{Enter}');
  expect(document.querySelector('.agent-code-menu')).not.toBeNull();
  expect(document.querySelector('.agent-code-menu [aria-selected=true]')).toBeNull();
  await userEvent.keyboard('{Tab}');
  expect(document.querySelector('.agent-code-menu')).toBeNull();
  expect(document.activeElement).not.toBe(document.body); // the browser's Tab went on from the language button
});

test('voice\'s words grey while live, and a read-only box takes no keys', async () => {
  const {value, ed} = mount('say ');
  ed.setValue('say hello there', 'end');
  ed.live({from: 4, to: 15});
  expect(document.querySelector('.agent-voice-live')!.textContent).toBe('hello there');
  ed.readOnly(true);
  await userEvent.keyboard('x{Backspace}');
  expect(value()).toBe('say hello there');
  ed.readOnly(false);
  ed.live(null);
  expect(document.querySelector('.agent-voice-live')).toBeNull();
});

test('it follows the field\'s placeholder and switched-off state; aria-required as asked', async () => {
  document.body.innerHTML = '<div><label id="l" for="r">Reply</label><textarea id="r" placeholder="Reply to Anorak"></textarea></div>';
  const field = document.querySelector('textarea')!;
  editor = create({field, texts, labelId: 'l', required: false, touch: false, onSend: vi.fn(), onBoxState: vi.fn()});
  const content = document.querySelector<HTMLElement>('.cm-content')!;
  expect(content.getAttribute('aria-required')).toBe('false');
  field.placeholder = 'Add a comment';
  await expect.poll(() => document.querySelector('.cm-placeholder')?.textContent).toBe('Add a comment');
  editor.view.focus();
  field.disabled = true;
  await expect.poll(() => content.getAttribute('contenteditable')).toBe('false');
  expect([content.getAttribute('aria-disabled'), editor.view.state.readOnly, editor.view.hasFocus]).toEqual(['true', true, false]);
  editor.readOnly(false); // voice typing's own read-only ends; switched off still holds
  expect(editor.view.state.readOnly).toBe(true);
  field.disabled = false;
  await expect.poll(() => content.getAttribute('contenteditable')).toBe('true');
  expect(editor.view.state.readOnly).toBe(false);
});

// a paste, as CodeMirror makes one of the clipboard's text (a made-up paste event carries none in Firefox; the e2e test
// pastes for real)
const paste = (text: string) => editor!.view.dispatch(editor!.view.state.replaceSelection(text), {userEvent: 'input.paste', scrollIntoView: true});
const offered = () => !document.querySelector<HTMLElement>('.agent-code-offer')!.hidden;

test('a paste of two lines offers to box them, which changes nothing until a click boxes exactly them; undo takes the box back', async () => {
  const {value, ed} = mount('Use this: \nthanks', 'Use this: '.length);
  paste('a\nb');
  expect([offered(), value()]).toEqual([true, 'Use this: a\nb\nthanks']);
  expect(document.querySelector('.agent-code-offer')!.textContent).toBe('Pasted 2 linesMake it a code box');
  expect(document.querySelector('[role="status"]')!.textContent).toBe('Pasted 2 lines: Make it a code box');
  await userEvent.click(document.querySelector('.agent-code-offer-box')!);
  expect([offered(), value()]).toEqual([false, 'Use this: \n```\na\nb\n```\nthanks']);
  expect([ed.view.hasFocus, ed.view.state.selection.main.head]).toEqual([true, 'Use this: \n```\na\nb\n```\n'.length]);
  expect(document.querySelector('[role="status"]')!.textContent).toBe('');
  await userEvent.keyboard('{Control>}z{/Control}');
  expect([offered(), value()]).toEqual([false, 'Use this: a\nb\nthanks']);
});

test('no offer for one line, a paste in a box or a write; a key press, an edit, Esc or × takes it away, Tab goes to it', async () => {
  const {value, ed} = mount('```\n\n```\n', 4);
  paste('a\nb');
  expect(offered()).toBe(false);
  ed.setValue('', 'end');
  paste('one line\n');
  ed.insert('\nc\nd');
  ed.view.dispatch(ed.view.state.replaceSelection('\nc\nd'), {userEvent: 'input.type.compose'});
  expect(offered()).toBe(false);
  ed.view.dispatch(ed.view.state.replaceSelection('\nc\nd'), {userEvent: 'input.type'}); // a keyboard's clipboard strip
  expect(offered()).toBe(true);
  paste('\ne\nf');
  await userEvent.keyboard('{Shift}');
  expect(offered()).toBe(true);
  await userEvent.keyboard('{Tab}');
  expect([offered(), document.activeElement?.className]).toEqual([true, 'agent-code-offer-box']);
  await userEvent.keyboard('{Escape}');
  expect([offered(), ed.view.hasFocus]).toEqual([false, true]);
  paste('\ng\nh');
  await userEvent.keyboard('x');
  expect(offered()).toBe(false);
  paste('\ni\nj');
  ed.setValue('', 'end'); // sent
  expect(offered()).toBe(false);
  paste('i\nj');
  ed.readOnly(true); // voice typing listens
  expect(offered()).toBe(false);
  ed.readOnly(false);
  ed.setValue('', 'end');
  paste('k\nl');
  await userEvent.click(document.querySelector('.agent-code-offer-x')!);
  expect([offered(), value(), ed.view.hasFocus]).toEqual([false, 'k\nl', true]);
  paste('\nm\nn');
  await userEvent.keyboard('{Tab}{Enter}'); // from the keyboard
  expect([offered(), value(), ed.view.hasFocus]).toEqual([false, 'k\nl\n```\nm\nn\n```\n', true]);
});
