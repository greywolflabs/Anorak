import {userEvent} from 'vitest/browser';
import {GET} from '../modules/fetch.ts';
import {captureNavigations} from '../utils/testhelper.ts';
import {initAgentsHome} from './agents-home.ts';
import {initDrawer} from './side-resize.ts';
import {initJumpBox} from './jump-box.ts';
import {initKeyList} from './key-list.ts';
import {jumpKey} from './agents/jump-key.ts';
import {askComposer, takeComposer} from './agents/compose.ts';
import {setListSearch, type ListSearch} from './agents/list-search.ts';
import {setTaskPage, taskPageChanged, type TaskAction, type TaskActionID} from './agents/task-actions.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('./agents-home-composer.ts', () => ({initHomeComposer: () => null}));
vi.mock('./agents/live-fragment.ts', () => ({liveFragment: () => vi.fn()}));

const boxHtml = `<button type="button" class="navbar-jump" data-tooltip-label="Jump to… (%s)"><span>Jump to…</span><kbd hidden></kbd></button>
<dialog id="jump-box" data-url="/user/agents/jump" data-home="/"><div class="jump-input"><input type="text"></div><div class="jump-not-kept tw-hidden">Copy them</div>
<div class="jump-list"><a class="jump-row jump-new" tabindex="-1" href="/?repo=a/b" data-new-task><span class="jump-title"><b>New task</b></span><kbd class="jump-enter">⏎</kbd></a><div class="jump-group jump-task tw-hidden"><div class="jump-head">This task <span class="jump-of"></span></div><div class="jump-task-rows"></div></div><div class="jump-row jump-keys tw-hidden" id="jump-box-keys" data-words="keys"><span class="jump-title">Keyboard shortcuts</span></div><div class="jump-groups"></div><div class="jump-failed tw-hidden"></div><div class="jump-sep tw-hidden"></div>
<div class="jump-row jump-search tw-hidden" id="jump-box-search"><span class="jump-title">Search conversations for “<span class="jump-words"></span>”</span></div><div class="jump-row jump-start tw-hidden" id="jump-box-start"><span class="jump-title">New task: “<span class="jump-words"></span>”</span></div></div><button type="button" class="jump-keys-link">Keyboard shortcuts</button></dialog>
<dialog id="key-list"><div class="key-list-cols" tabindex="-1"></div></dialog>`;
const noneHtml = '<div class="jump-group"><div class="jump-none">No task, repository or action has that name.</div></div>';
const rowsHtml = '<div class="jump-group"><a class="jump-row" href="/a/b/agents/1">One</a><a class="jump-row" href="/a/b/agents/2">Two &lt;b&gt;</a></div>';

const press = (target: Element, key: string, more: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent('keydown', {key, code: key.length === 1 ? `Key${key.toUpperCase()}` : key, bubbles: true, cancelable: true, ...more});
  target.dispatchEvent(e);
  return e;
};
const box = () => document.querySelector<HTMLDialogElement>('#jump-box')!;
const input = () => box().querySelector('input')!;
const picked = () => box().querySelector('.jump-row.selected')!.textContent.replace('⏎', '');
const answer = (html: string) => vi.mocked(GET).mockResolvedValueOnce(new Response(html));

const setUp = (page = '') => { // the box and its key are bound once, as on a page; the page around them changes
  if (!document.querySelector('#jump-box')) {
    document.body.innerHTML = `<div id="page"></div>${boxHtml}`;
    initJumpBox();
    initKeyList();
  }
  if (box().open) press(input(), 'Escape');
  box().querySelector('.jump-groups')!.replaceChildren();
  document.querySelector('#page')!.innerHTML = page;
};

beforeEach(() => {
  vi.mocked(GET).mockReset(); // in braces: a function returned here would run as the test's cleanup
});

test('plain Ctrl+K only', () => {
  const key = (more: KeyboardEventInit) => jumpKey(new KeyboardEvent('keydown', {code: 'KeyK', ctrlKey: true, ...more}));
  expect(key({})).toBe(true);
  expect([key({shiftKey: true}), key({altKey: true}), key({metaKey: true}), key({ctrlKey: false})]).toEqual([false, false, false, false]);
});

test('Ctrl+K opens it from a text box and closes it again, the cursor back where it was', async () => {
  setUp('<textarea id="prompt"></textarea>');
  answer(rowsHtml);
  const prompt = document.querySelector<HTMLTextAreaElement>('#prompt')!;
  prompt.focus();
  expect(press(prompt, 'k', {ctrlKey: true}).defaultPrevented).toBe(true); // Firefox's own Ctrl+K too
  await vi.waitFor(() => expect(box().open).toBe(true));
  expect(document.activeElement).toBe(input());
  expect(picked()).toBe('New task');
  expect(GET).toHaveBeenCalledWith('/user/agents/jump');
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
  expect(box().querySelector('.jump-groups')!.textContent).toContain('Two <b>');
  press(input(), 'k', {ctrlKey: true});
  expect(box().open).toBe(false);
  expect(document.activeElement).toBe(prompt);
});

test('editors with their own Ctrl+K keep it, and so does an open dialog', () => {
  setUp('<div class="cm-editor"><div contenteditable="true" id="code"></div></div><div class="xterm"><textarea id="term"></textarea></div><div class="EasyMDEContainer"><div id="md" contenteditable="true"></div></div><dialog id="other"></dialog>');
  for (const id of ['code', 'term', 'md']) {
    expect(press(document.querySelector(`#${id}`)!, 'k', {ctrlKey: true}).defaultPrevented).toBe(false);
  }
  document.querySelector<HTMLDialogElement>('#other')!.showModal();
  expect(press(document.body, 'k', {ctrlKey: true}).defaultPrevented).toBe(false);
  document.querySelector<HTMLDialogElement>('#other')!.close();
  expect(box().open).toBe(false);
});

test('keys pressed in the box never reach the page', async () => {
  setUp(`<div id="agents-home-content" data-url="/user/agents/home"><div id="agents-home-composer"><textarea id="agents-home-text"></textarea></div></div>
    <aside id="drawer" class="open"></aside><button id="toggle"></button>`);
  initAgentsHome();
  const drawer = initDrawer(document.querySelector('#drawer')!, document.querySelector('#toggle')!, () => null);
  answer(rowsHtml);
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
  const seen = vi.fn();
  document.addEventListener('keydown', seen);
  const row = box().querySelector<HTMLElement>('.jump-groups .jump-row')!;
  for (const target of [input(), row]) {
    for (const key of ['j', 'k', 'e', '/', 'ArrowDown', 'ArrowUp', '1', 'F2']) press(target, key);
    press(target, '`', {ctrlKey: true, code: 'Backquote'});
  }
  expect(seen).not.toHaveBeenCalled();
  expect(document.activeElement).not.toBe(document.querySelector('#agents-home-text'));
  press(input(), 'Escape');
  expect(box().open).toBe(false);
  expect(drawer.isOpen()).toBe(true); // the page's Esc never saw it
  press(document.body, '/'); // the page's own keys work again
  expect(document.activeElement).toBe(document.querySelector('#agents-home-text'));
  document.removeEventListener('keydown', seen);
});

test('arrows wrap, Enter opens the picked row, an overtaken answer is dropped', async () => {
  setUp();
  const navigations = captureNavigations();
  let late!: (r: Response) => void;
  vi.mocked(GET).mockResolvedValueOnce(new Response(rowsHtml));
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
  press(input(), 'ArrowUp');
  expect(picked()).toBe('Two <b>');
  press(input(), 'ArrowDown');
  expect(picked()).toBe('New task');

  vi.mocked(GET).mockReturnValueOnce(new Promise((resolve) => late = resolve)); // "o", overtaken
  answer('<div class="jump-group"><a class="jump-row" href="/a/b/agents/9">Newer</a></div>');
  input().value = 'o';
  input().dispatchEvent(new Event('input'));
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  input().value = 'ne';
  input().dispatchEvent(new Event('input'));
  await vi.waitFor(() => expect(box().querySelector('.jump-groups')!.textContent).toBe('Newer'));
  expect(picked()).toBe('New task'); // its own name holds "ne", so it stays first
  late(new Response(rowsHtml));
  await new Promise((resolve) => setTimeout(resolve, 0)); // the overtaken answer lands, and is dropped
  expect(box().querySelector('.jump-groups')!.textContent).toBe('Newer');
  press(input(), 'ArrowDown');
  press(input(), 'Enter');
  expect(box().open).toBe(false);
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/a/b/agents/9`);
});

test('a failed answer says so and New task still works, also after typing; on another page it opens Home', async () => {
  setUp();
  const navigations = captureNavigations();
  vi.mocked(GET).mockRejectedValue(new Error('offline'));
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelector('.jump-failed')!.classList.contains('tw-hidden')).toBe(false));
  input().value = 'zz';
  input().dispatchEvent(new Event('input'));
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(picked()).toBe('New task');
  press(input(), 'Enter');
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/?repo=a/b`);
  expect(JSON.parse(sessionStorage.getItem('anorak-hand-over')!)).toEqual({to: 'prompt', words: '', at: expect.any(Number)});
  sessionStorage.removeItem('anorak-hand-over');
});

test('an answer that lands while more is typed is dropped', async () => {
  setUp();
  let late!: (r: Response) => void;
  answer(rowsHtml);
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
  vi.mocked(GET).mockReturnValueOnce(new Promise((resolve) => late = resolve));
  input().value = 'o';
  input().dispatchEvent(new Event('input'));
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  input().value = 'on'; // still waiting to ask for these
  input().dispatchEvent(new Event('input'));
  late(new Response('<div class="jump-group"><a class="jump-row" href="/a/b/agents/7">Stale</a></div>'));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(box().querySelector('.jump-groups')!.textContent).not.toContain('Stale');
  press(input(), 'Escape');
});

test('a repository opened up sits above the tasks: arrows go through its rows, Enter follows one, New task in hands over to Home', async () => {
  setUp();
  const navigations = captureNavigations();
  const reposHtml = `<div class="jump-group" data-group="repos"><div class="jump-repo-head">alex/webapp</div>
    <a class="jump-row" href="/?repo=alex/webapp" data-new-task><span class="jump-title">New task in webapp</span></a>
    <a class="jump-row" href="/alex/webapp/issues"><span class="jump-title">Issues</span></a>
    <a class="jump-row jump-repo" href="/alex/api"><span class="jump-title">alex/api</span></a></div>
    <div class="jump-group" data-group="tasks"><a class="jump-row" href="/a/b/agents/1">Webapp task</a></div>`;
  const typeWeba = async () => {
    answer(rowsHtml);
    press(document.body, 'k', {ctrlKey: true});
    await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
    answer(reposHtml);
    input().value = 'weba';
    input().dispatchEvent(new Event('input'));
    await vi.waitFor(() => expect(picked()).toBe('New task in webapp')); // New task's own name doesn't hold "weba"
  };
  await typeWeba();
  press(input(), 'ArrowDown');
  expect(picked()).toBe('Issues');
  press(input(), 'ArrowDown');
  press(input(), 'ArrowDown');
  expect(picked()).toBe('Webapp task');
  press(input(), 'ArrowDown');
  expect(picked()).toBe('Search conversations for “weba”');
  press(input(), 'ArrowDown');
  expect(picked()).toBe('New task in webapp'); // round again, the header skipped
  press(input(), 'ArrowDown');
  press(input(), 'Enter');
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/alex/webapp/issues`);
  expect(sessionStorage.getItem('anorak-hand-over')).toBeNull();

  await typeWeba();
  press(input(), 'Enter');
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/?repo=alex/webapp`);
  expect(JSON.parse(sessionStorage.getItem('anorak-hand-over')!)).toEqual({to: 'prompt', words: '', at: expect.any(Number)});
  sessionStorage.removeItem('anorak-hand-over');
});

const type = (words: string) => {
  input().value = words;
  input().dispatchEvent(new Event('input'));
};
const shown = () => [...box().querySelectorAll('.jump-row:not(.tw-hidden) .jump-title, .jump-groups .jump-row')].map((el) => el.textContent);
const ran = vi.fn();
let title = '', actions: TaskAction[] = [];
const openOnTask = async (...ids: Array<[TaskActionID, string]>) => {
  setUp('<textarea id="reply"></textarea>');
  ran.mockReset();
  title = 'Fix <b>login</b>';
  actions = ids.map(([id, label]) => ({id, label, icon: 'octicon-check', run: () => ran(id, box().open, document.activeElement!.id)}));
  setTaskPage({repoId: 3, index: 7, title: () => title, actions: () => actions});
  answer(rowsHtml);
  const reply = document.querySelector<HTMLTextAreaElement>('#reply')!;
  reply.focus();
  press(reply, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-groups .jump-row')).toHaveLength(2));
};
const running: Array<[TaskActionID, string]> = [['stop', 'Stop'], ['close', 'Complete'], ['archive', 'Archive'], ['mode', 'Switch to Plan']];

test('on a task page its actions follow New task, which stays picked; words narrow them and Enter runs one with the box gone', async () => {
  await openOnTask(...running);
  expect(shown()).toEqual(['New task', 'Stop', 'Complete', 'Archive', 'Switch to Plan', 'One', 'Two <b>']);
  expect(picked()).toBe('New task');
  expect(box().querySelector('.jump-of')!.textContent).toBe('Fix <b>login</b>');
  expect(GET).toHaveBeenCalledWith('/user/agents/jump?task=3%2F7'); // its row is left out below
  answer(noneHtml);
  type('ARCH');
  expect(picked()).toBe('Archive'); // before the server answers
  await vi.waitFor(() => expect(box().querySelector('.jump-none')).not.toBeNull());
  expect(GET).toHaveBeenLastCalledWith('/user/agents/jump?q=ARCH');
  expect(shown()).toEqual(['Archive', 'Search conversations for “ARCH”']);
  expect(box().querySelector('.jump-none')!.classList.contains('tw-hidden')).toBe(true);
  type('plan switch');
  expect(picked()).toBe('Switch to Plan');
  press(input(), 'Enter');
  expect(ran.mock.calls).toEqual([['mode', false, 'reply']]); // closed first, the cursor back where it was

  await openOnTask(...running);
  box().querySelector<HTMLElement>('[data-action="close"]')!.click();
  expect(ran.mock.calls).toEqual([['close', false, 'reply']]);
  setTaskPage(null);
});

test('Enter never runs an action the words left behind, nor one picked only because New task was away', async () => {
  captureNavigations(); // Enter on a link row
  await openOnTask(...running);
  type('st');
  expect(picked()).toBe('Stop');
  type('store'); // the start of a repository's name
  press(input(), 'Enter');
  expect(ran).not.toHaveBeenCalled();

  await openOnTask(...running);
  type('st');
  type('');
  expect(picked()).toBe('New task');
  press(input(), 'Escape');
  setTaskPage(null);
});

test('the rows follow the page: none while an action runs, the picked one kept, and New task picked once it is gone', async () => {
  await openOnTask(...running);
  const all = actions;
  press(input(), 'ArrowDown');
  press(input(), 'ArrowDown');
  expect(picked()).toBe('Complete');
  actions = all.slice(1); // the agent stopped
  taskPageChanged();
  expect(picked()).toBe('Complete');
  expect(shown()).not.toContain('Stop');
  actions = []; // one is on its way
  taskPageChanged();
  expect(box().querySelector('.jump-task')!.classList.contains('tw-hidden')).toBe(true);
  expect(picked()).toBe('New task');
  actions = all;
  taskPageChanged();
  expect(shown().slice(0, 2)).toEqual(['New task', 'Stop']);
  press(input(), 'ArrowDown');
  actions = all.slice(1); // gone before the page said so
  press(input(), 'Enter');
  expect(ran).not.toHaveBeenCalled();
  setTaskPage(null);
});

test('off a task\'s page there is no This task; there, its actions work while the server doesn\'t answer', async () => {
  setUp();
  answer(rowsHtml);
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(shown()).toEqual(['New task', 'One', 'Two <b>']));
  expect(box().querySelector('.jump-task')!.classList.contains('tw-hidden')).toBe(true);
  press(input(), 'Escape');

  await openOnTask(...running);
  vi.mocked(GET).mockRejectedValueOnce(new Error('offline'));
  type('compl');
  await vi.waitFor(() => expect(box().querySelector('.jump-failed')!.classList.contains('tw-hidden')).toBe(false));
  expect(picked()).toBe('Complete');
  press(input(), 'Enter');
  expect(ran).toHaveBeenCalledTimes(1);
  setTaskPage(null);
});

test('a click outside closes it; Ctrl+Enter opens the row in a new tab', async () => {
  setUp();
  answer(rowsHtml);
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-row:not(.tw-hidden)')).toHaveLength(3));
  const tab = vi.spyOn(window, 'open').mockImplementation(() => null);
  press(input(), 'ArrowDown');
  press(input(), 'Enter', {ctrlKey: true});
  expect(tab).toHaveBeenCalledWith(`${window.location.origin}/a/b/agents/1`, '_blank', 'noopener');
  expect(box().open).toBe(true);
  box().dispatchEvent(new MouseEvent('click', {bubbles: true})); // the backdrop's clicks land on the dialog itself
  expect(box().open).toBe(false);
  tab.mockRestore();
});

test('Home takes the cursor to its prompt box only right after New task asked for it', () => {
  setUp('<textarea id="agents-home-text"></textarea>');
  sessionStorage.setItem('anorak-hand-over', JSON.stringify({to: 'prompt', words: 'Old', at: Date.now() - 60_000})); // a navigation that never happened
  takeComposer();
  expect(document.activeElement).not.toBe(document.querySelector('#agents-home-text'));
  expect(document.querySelector<HTMLTextAreaElement>('#agents-home-text')!.value).toBe('');
  askComposer();
  takeComposer();
  expect(document.activeElement).toBe(document.querySelector('#agents-home-text'));
  expect(sessionStorage.getItem('anorak-hand-over')).toBeNull();
});

const typeFor = async (words: string, html: string) => {
  answer(html);
  const before = box().querySelector('.jump-groups')!.firstElementChild;
  type(words);
  await vi.waitFor(() => expect(box().querySelector('.jump-groups')!.firstElementChild).not.toBe(before));
};
const openTyped = async (words: string, html: string) => {
  answer(rowsHtml);
  press(document.body, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().querySelectorAll('.jump-groups .jump-row')).toHaveLength(2));
  await typeFor(words, html);
};
const visible = (sel: string) => !box().querySelector(sel)!.classList.contains('tw-hidden');
const oneHtml = '<div class="jump-group"><a class="jump-row" href="/a/b/agents/1"><span class="jump-title">One</span></a></div>';

test('Enter right after typing waits for the answer and opens its first row; a newer wish or no answer takes the wait back', async () => {
  setUp();
  const navigations = captureNavigations();
  const newTab = vi.spyOn(window, 'open').mockImplementation(() => null);
  const went = () => navigations.map((n) => new URL(n.url).pathname);
  const nineHtml = '<div class="jump-group"><a class="jump-row" href="/a/b/agents/9">Nine</a><a class="jump-row" href="/a/b/agents/8">Eight</a></div>';
  const enterEarly = async (more: KeyboardEventInit = {}) => { // the answer is held until land()
    await openTyped('o', rowsHtml);
    let land!: (html: string | null) => void;
    vi.mocked(GET).mockReturnValueOnce(new Promise((resolve, reject) => land = (html) => html === null ? reject(new Error('offline')) : resolve(new Response(html))));
    const asked = vi.mocked(GET).mock.calls.length;
    type('ni');
    press(input(), 'Enter', more);
    await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(asked + 1));
    expect([box().open, went(), newTab.mock.calls.length]).toEqual([true, [], 0]);
    return async (html: string | null) => {
      land(html);
      await new Promise((resolve) => setTimeout(resolve, 0));
    };
  };

  let land = await enterEarly();
  box().querySelectorAll('.jump-groups .jump-row')[1].dispatchEvent(new MouseEvent('pointermove', {bubbles: true})); // a nudged mouse picks nothing for it
  await land(nineHtml);
  expect([box().open, went()]).toEqual([false, ['/a/b/agents/9']]);
  navigations.length = 0;

  land = await enterEarly({ctrlKey: true});
  await land(nineHtml);
  expect(newTab.mock.calls.map(([url]) => url)).toEqual([`${window.location.origin}/a/b/agents/9`]);
  newTab.mockClear();
  press(input(), 'Escape');

  for (const takeBack of [
    () => press(input(), 'ArrowDown'),
    () => box().querySelector<HTMLElement>('.jump-input')!.click(),
  ]) {
    land = await enterEarly();
    takeBack();
    await land(nineHtml);
    expect([box().open, box().querySelector('.jump-groups')!.textContent]).toEqual([true, 'NineEight']);
    press(input(), 'Escape');
  }
  land = await enterEarly();
  press(input(), 'Escape');
  await land(nineHtml);
  land = await enterEarly();
  await typeFor('nin', nineHtml); // typed on
  await land(rowsHtml);
  expect(box().open).toBe(true);
  press(input(), 'Escape');
  land = await enterEarly();
  await land(null);
  expect([box().open, visible('.jump-failed')]).toEqual([true, true]);
  press(input(), 'Escape');
  expect([went(), newTab.mock.calls.length]).toEqual([[], 0]);

  land = await enterEarly();
  const old = box().querySelectorAll('.jump-groups .jump-row')[1];
  old.dispatchEvent(new MouseEvent('pointermove', {bubbles: true}));
  press(input(), 'Enter', {ctrlKey: true}); // on the row picked by hand: this one counts, not the one before too
  await land(nineHtml);
  expect([box().open, went(), newTab.mock.calls.length]).toEqual([true, [], 1]);
  press(input(), 'Escape');

  for (const words of ['', 'new']) { // New task is first whatever the answer, also when the words before hid it: at once
    await openTyped('zz', noneHtml);
    type(words);
    expect(picked()).toBe('New task');
    press(input(), 'Enter');
    expect([box().open, went()]).toEqual([false, ['/']]);
    navigations.length = 0;
  }
  sessionStorage.removeItem('anorak-hand-over');
  newTab.mockRestore();
});

test('from two characters to 256 bytes the last row searches conversations; with no match it is picked and New task with the words follows', async () => {
  setUp();
  await openTyped('o', oneHtml);
  expect(visible('.jump-search')).toBe(false);
  await typeFor('on', oneHtml);
  expect(shown().at(-1)).toBe('Search conversations for “on”');
  expect([visible('.jump-sep'), visible('.jump-start')]).toEqual([true, false]);
  expect(picked()).toBe('One');
  press(input(), 'ArrowUp');
  expect(picked()).toBe('Search conversations for “on”');

  await typeFor(' a <b> b ', noneHtml);
  expect(shown()).toEqual(['Search conversations for “a <b> b”', 'New task: “a <b> b”']);
  expect(picked()).toBe('Search conversations for “a <b> b”');
  expect([visible('.jump-none'), visible('.jump-sep')]).toEqual([true, false]);
  await typeFor('one', oneHtml);
  expect(picked()).toBe('One'); // the row searched with gives way to a name found
  await typeFor('é'.repeat(128), noneHtml);
  expect(visible('.jump-search')).toBe(true);
  await typeFor('é'.repeat(129), noneHtml);
  expect([visible('.jump-search'), visible('.jump-start'), visible('.jump-none')]).toEqual([false, true, true]);
  expect(picked()).toContain('New task: ');
  press(input(), 'ArrowDown');
  expect(picked()).toContain('New task: '); // round to itself
  await typeFor('zz', noneHtml);
  press(input(), 'ArrowDown');
  expect(picked()).toBe('New task: “zz”');
  answer(oneHtml);
  type('zzz'); // no name holds these either
  expect(shown()).toEqual(['Search conversations for “zzz”', 'New task: “zzz”']);
  type('on'); // these may be a name: no New task with them before the answer
  expect([shown(), visible('.jump-none')]).toEqual([['Search conversations for “on”'], false]);
  await vi.waitFor(() => expect(picked()).toBe('One'));
  await typeFor('new', noneHtml); // New task is an action with that name
  expect(shown()).toEqual(['New task', 'Search conversations for “new”']);
  expect([picked(), visible('.jump-none')]).toEqual(['New task', false]);
  press(input(), 'Escape');
});

test('"keys", "keyboard" and "shortcuts" lead to the Keyboard shortcuts list, above any name found; so does the bottom line', async () => {
  setUp('<textarea id="reply"></textarea>');
  const reply = document.querySelector<HTMLTextAreaElement>('#reply')!;
  const list = document.querySelector<HTMLDialogElement>('#key-list')!;
  const opensList = () => { // the box gone, and the cursor back where it was once the list is gone too
    expect([box().open, list.open]).toEqual([false, true]);
    list.close();
    expect(document.activeElement).toBe(reply);
  };
  for (const words of ['keys', 'Keyboard', 'shortcuts', 'keyboard sh']) {
    reply.focus();
    await openTyped('key', oneHtml);
    expect(visible('.jump-keys')).toBe(false); // on the way to keycloak
    const answered = typeFor(words, words === 'keys' ? oneHtml : noneHtml);
    expect(picked()).toBe('Keyboard shortcuts'); // before the server answers
    await answered;
    expect(picked()).toBe('Keyboard shortcuts');
    expect(shown().filter((name) => name !== 'One')).toEqual(['Keyboard shortcuts', `Search conversations for “${words}”`]);
    expect(box().querySelector('.jump-none:not(.jump-failed, .tw-hidden)')).toBeNull();
    press(input(), '?', {shiftKey: true}); // a question mark in the box
    expect(list.open).toBe(false);
    press(input(), 'Enter');
    opensList();
  }
  answer(rowsHtml);
  press(reply, 'k', {ctrlKey: true});
  await vi.waitFor(() => expect(box().open).toBe(true));
  const link = box().querySelector<HTMLElement>('.jump-keys-link')!;
  link.focus();
  await userEvent.keyboard('{Enter}');
  opensList();
  expect(press(document.body, '?', {shiftKey: true}).defaultPrevented).toBe(true);
  expect(press(document.body, 'k', {ctrlKey: true}).defaultPrevented).toBe(false); // the box waits until the list is gone
  list.close();
});

test('Search conversations hands the words to the list on the page, a click too, and to Home from a page without one', async () => {
  setUp('<textarea id="reply"></textarea>');
  const navigations = captureNavigations();
  const search = vi.fn(() => expect(box().open).toBe(false));
  setListSearch(() => search);
  onTestFinished(() => setListSearch(null));
  await openTyped('kubernetes ingress', noneHtml);
  press(input(), 'Enter');
  expect(search).toHaveBeenCalledExactlyOnceWith('kubernetes ingress');

  await openTyped('sa', noneHtml);
  const outside = vi.fn(); // the drawer closes on a click outside it
  document.addEventListener('click', outside);
  box().querySelector<HTMLElement>('.jump-search')!.click();
  document.removeEventListener('click', outside);
  expect(search).toHaveBeenLastCalledWith('sa');
  expect(outside).not.toHaveBeenCalled();
  expect(navigations).toEqual([]);

  setListSearch(null);
  await openTyped('kubernetes ingress', noneHtml);
  press(input(), 'Enter', {ctrlKey: true}); // a new tab would open without the words
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/`);
  expect(JSON.parse(sessionStorage.getItem('anorak-hand-over')!)).toEqual({to: 'search', words: 'kubernetes ingress', at: expect.any(Number)});
  sessionStorage.removeItem('anorak-hand-over');

  setListSearch(() => Promise.resolve(null)); // a list the page came without and couldn't read
  await openTyped('ingress', noneHtml);
  press(input(), 'Enter');
  await vi.waitFor(() => expect(JSON.parse(sessionStorage.getItem('anorak-hand-over')!).words).toBe('ingress'));
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/`);
  sessionStorage.removeItem('anorak-hand-over');
});

test('an Enter that waits for the page to read its list gives way to words typed on and to a box closed and opened again', async () => {
  setUp('<textarea id="reply"></textarea>');
  const search = vi.fn();
  const reads: Array<(found: ListSearch | null) => void> = [];
  setListSearch(() => new Promise((resolve) => { reads.push(resolve) }));
  onTestFinished(() => setListSearch(null));
  const settled = () => new Promise((resolve) => { setTimeout(resolve, 0) });

  await openTyped('ingress', noneHtml);
  press(input(), 'Enter');
  await typeFor('ingress nginx', noneHtml);
  reads[0](search);
  await settled();
  expect([box().open, input().value, search.mock.calls]).toEqual([true, 'ingress nginx', []]);
  press(input(), 'Enter');
  reads[1](search);
  await vi.waitFor(() => expect(search).toHaveBeenCalledExactlyOnceWith('ingress nginx'));
  expect(box().open).toBe(false);

  await openTyped('ingress', noneHtml);
  const asks = vi.mocked(GET).mock.calls.length;
  answer(noneHtml);
  type('ingress tls');
  box().querySelector<HTMLElement>('.jump-search')!.click(); // before the words are asked about: their answer takes nothing back
  await vi.waitFor(() => expect(vi.mocked(GET).mock.calls.length).toBeGreaterThan(asks));
  await settled();
  reads[2](search);
  await vi.waitFor(() => expect(search).toHaveBeenLastCalledWith('ingress tls'));

  await openTyped('old', noneHtml);
  press(input(), 'Enter');
  press(input(), 'Escape');
  await openTyped('new', noneHtml);
  reads[3](search);
  await settled();
  expect([box().open, input().value, search.mock.calls.length]).toEqual([true, 'new', 2]);
  press(input(), 'Escape');
});

test('New task with the words puts them in the prompt box after what it holds, on Home or the Home it opens, and sends nothing', async () => {
  setUp('<form><textarea id="agents-home-text">Look at this:</textarea></form>');
  const navigations = captureNavigations();
  const submitted = vi.fn((e: Event) => e.preventDefault());
  const typedIn = vi.fn();
  const prompt = document.querySelector<HTMLTextAreaElement>('#agents-home-text')!;
  prompt.form!.addEventListener('submit', submitted);
  prompt.addEventListener('input', typedIn);
  await openTyped('kubernetes ingress', noneHtml);
  press(input(), 'ArrowDown');
  press(input(), 'Enter');
  expect(prompt.value).toBe('Look at this:\nkubernetes ingress');
  expect([document.activeElement, prompt.selectionStart]).toEqual([prompt, prompt.value.length]);
  expect(typedIn).toHaveBeenCalledTimes(1); // the draft is kept from it
  expect(navigations).toEqual([]);

  setUp();
  await openTyped('kubernetes ingress', noneHtml);
  press(input(), 'ArrowDown');
  press(input(), 'Enter');
  expect(navigations.at(-1)!.url).toBe(`${window.location.origin}/?repo=a/b`);
  takeComposer(); // a page without the prompt box leaves them
  setUp('<textarea id="agents-home-text"></textarea>');
  takeComposer();
  expect(document.querySelector<HTMLTextAreaElement>('#agents-home-text')!.value).toBe('kubernetes ingress');
  takeComposer(); // read once
  expect(document.querySelector<HTMLTextAreaElement>('#agents-home-text')!.value).toBe('kubernetes ingress');
  expect(submitted).not.toHaveBeenCalled();
});

test('when the browser keeps nothing the box stays open with the words and says so', async () => {
  setUp();
  const navigations = captureNavigations();
  const refused = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('refused') });
  onTestFinished(() => refused.mockRestore());
  await openTyped('kubernetes', noneHtml);
  press(input(), 'Enter');
  expect([box().open, input().value, visible('.jump-not-kept')]).toEqual([true, 'kubernetes', true]);
  await typeFor('kubernetes ingress', noneHtml);
  expect(visible('.jump-not-kept')).toBe(false);
  press(input(), 'ArrowDown');
  press(input(), 'Enter');
  expect([box().open, input().value, visible('.jump-not-kept')]).toEqual([true, 'kubernetes ingress', true]);

  setListSearch(() => Promise.resolve(null)); // nor through a list the page couldn't read
  onTestFinished(() => setListSearch(null));
  await typeFor('kubernetes', noneHtml);
  press(input(), 'Enter');
  await vi.waitFor(() => expect([box().open, input().value, visible('.jump-not-kept')]).toEqual([true, 'kubernetes', true]));
  expect(navigations).toEqual([]);
  press(input(), 'Escape');
});
