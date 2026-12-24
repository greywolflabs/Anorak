import {userEvent} from 'vitest/browser';
import {initAgentsHome, composeKey} from './agents-home.ts';
import {initKeyList} from './key-list.ts';
import template from '../../../templates/base/key_list.tmpl?raw';

vi.mock('./agents-home-composer.ts', () => ({initHomeComposer: () => null}));
vi.mock('./agents/live-fragment.ts', () => ({liveFragment: () => vi.fn()}));

const list = () => document.querySelector<HTMLDialogElement>('#key-list')!;
const press = (target: Element, key: string, more: KeyboardEventInit = {}) => {
  const e = new KeyboardEvent('keydown', {key, bubbles: true, cancelable: true, ...more});
  target.dispatchEvent(e);
  return e;
};
const setUp = (page: string) => { // the list and its key are bound once, as on a page; the page around them changes
  if (!list()) {
    document.body.innerHTML = `<div id="page"></div>${template.replace(/\{\{ctx\.Locale\.Tr "(.+?)"\}\}/g, '$1').replace(/\{\{.*?\}\}/gs, '')}`; // each text is its name
    initKeyList();
  }
  if (list().open) list().close();
  document.querySelector('#page')!.innerHTML = page;
};

test('? opens it; Esc, its hint and a click outside close it, the cursor back where it was', async () => {
  setUp('<button type="button" id="button"></button>');
  const button = document.querySelector<HTMLElement>('#button')!;
  for (const way of ['Esc', 'hint', 'outside']) {
    button.focus();
    expect(press(button, '?', {shiftKey: true}).defaultPrevented).toBe(true);
    expect(list().open).toBe(true);
    expect(document.activeElement).toBe(list().querySelector('.key-list-cols'));
    list().querySelector<HTMLElement>('dt')!.click();
    expect(list().open).toBe(true);
    if (way === 'Esc') await userEvent.keyboard('{Escape}');
    else if (way === 'hint') list().querySelector<HTMLElement>('.key-list-close kbd')!.click();
    else list().dispatchEvent(new MouseEvent('click', {bubbles: true})); // the backdrop's clicks land on the dialog itself
    expect(list().open).toBe(false);
    expect(document.activeElement).toBe(button);
  }
});

test('? is a question mark where text is typed, and nothing with a modifier, while composing or over another dialog', () => {
  setUp(`<input><input type="checkbox"><textarea></textarea><select></select><p contenteditable="true"></p>
    <div class="cm-editor"><i></i></div><div class="xterm"><i></i></div><button type="button"></button><dialog></dialog>`);
  for (const el of document.querySelectorAll('#page :is(input, textarea, select, p, i)')) press(el, '?', {shiftKey: true});
  const button = document.querySelector('#page button')!;
  for (const more of [{ctrlKey: true}, {altKey: true}, {metaKey: true}, {isComposing: true}]) press(button, '?', more);
  press(button, '/', {shiftKey: true}); // the key ? shares on many keyboards
  document.querySelector<HTMLDialogElement>('#page dialog')!.showModal();
  expect(press(button, '?').defaultPrevented).toBe(false);
  document.querySelector<HTMLDialogElement>('#page dialog')!.close();
  expect(list().open).toBe(false);
});

test('on Home / goes to the prompt box and ? to the list, whose keys never reach the page', () => {
  setUp(`<div id="agents-home-content" data-url="/user/agents/home"><div id="agents-home-composer"><textarea id="agents-home-text"></textarea></div></div>`);
  initAgentsHome();
  const seen = vi.fn();
  document.addEventListener('keydown', seen);
  press(document.body, '?', {shiftKey: true});
  expect(seen).toHaveBeenCalledTimes(1);
  for (const key of ['j', 'k', 'e', '/', '?', '1', 'F2', 'ArrowDown']) press(document.activeElement!, key);
  expect(seen).toHaveBeenCalledTimes(1);
  document.removeEventListener('keydown', seen);
  expect(document.activeElement).not.toBe(document.querySelector('#agents-home-text'));
  list().close();
  press(document.body, '/');
  expect(document.activeElement).toBe(document.querySelector('#agents-home-text'));
  expect(list().open).toBe(false);
});

test('Home\'s row is the one key it takes', () => {
  setUp('');
  const does = (key: string) => composeKey({key, target: document.body, ctrlKey: false, altKey: false, metaKey: false, isComposing: false, defaultPrevented: false});
  const row = list().querySelector('.key-list-home')!;
  expect([row.querySelector('dt')!.textContent, row.querySelector('kbd')!.textContent]).toEqual(['agents.keys.home_prompt', '/']);
  const every = [...Array.from({length: 95}, (_, i) => String.fromCodePoint(32 + i)), 'Enter', 'Escape', 'Delete', 'Backspace', 'Home', 'End', 'ArrowUp', 'ArrowDown', 'F2'];
  expect(every.filter(does)).toEqual(['/']);
});
