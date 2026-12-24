import {isMac} from '../../utils.ts';

// jumpKey is plain Ctrl+K, ⌘K on a Mac: no Shift or Alt, not both Ctrl and ⌘, not while composing
export function jumpKey(e: KeyboardEvent): boolean {
  return e.code === 'KeyK' && !e.isComposing && !e.shiftKey && !e.altKey && (isMac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey);
}

// dialogUp is whether a dialog or a question is over the page: what a page's key would open waits until it's gone
export function dialogUp(): boolean {
  return Boolean(document.querySelector('dialog[open], .ui.modal.visible, .ui.dimmer.active'));
}
