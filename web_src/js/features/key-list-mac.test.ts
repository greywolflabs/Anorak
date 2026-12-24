import type * as utils from '../utils.ts';
import {initKeyList} from './key-list.ts';
import template from '../../../templates/base/key_list.tmpl?raw';

vi.mock('../utils.ts', async (original) => ({...await original<typeof utils>(), isMac: true}));

test('on a Mac the list reads ⌘ and ⌥ where the key is, and Ctrl only for the terminal', () => {
  document.body.innerHTML = template.replace(/\{\{.*?\}\}/gs, '');
  initKeyList();
  const keys = Array.from(document.querySelectorAll('#key-list kbd'), (kbd) => kbd.textContent);
  expect(keys).toEqual(expect.arrayContaining(['⌘K', '⌘⏎', '⌥', 'Shift+⌥']));
  expect(keys.filter((k) => /Ctrl|Alt/.test(k))).toEqual(['Ctrl+`']);
});
