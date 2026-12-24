import {isMac} from '../utils.ts';
import {dialogUp} from './agents/jump-key.ts';

const typing = 'input, textarea, select, [contenteditable]:not([contenteditable="false"]), .cm-editor, .xterm'; // ? is a question mark there

// openKeyList shows the Keyboard shortcuts list (templates/base/key_list.tmpl) where the page has it: the jump box is on the same pages.
export function openKeyList() {
  const list = document.querySelector<HTMLDialogElement>('#key-list')!;
  list.showModal(); // closed, it gives the focus back to what has it now
  list.querySelector<HTMLElement>('.key-list-cols')!.focus(); // the arrow keys scroll it
}

// initKeyList opens the list with ? anywhere on the page but where text is typed, by the character, wherever the
// keyboard has it.
export function initKeyList() {
  const list = document.querySelector<HTMLDialogElement>('#key-list');
  if (!list) return;
  if (isMac) for (const kbd of list.querySelectorAll('[data-mac]')) kbd.textContent = kbd.getAttribute('data-mac');
  for (const type of ['keydown', 'keyup', 'keypress']) list.addEventListener(type, (e) => e.stopPropagation()); // the page's keys rest
  list.addEventListener('click', (e) => {
    if (e.target === list || (e.target as Element).closest('.key-list-close')) list.close(); // the backdrop: the list has no padding of its own
  });
  document.addEventListener('keydown', (e) => {
    if (e.key !== '?' || e.ctrlKey || e.altKey || e.metaKey || e.isComposing || e.defaultPrevented) return;
    if ((e.target as Element).closest?.(typing) || dialogUp()) return;
    e.preventDefault(); // Firefox's search as you type
    openKeyList();
  });
}
