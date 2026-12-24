import {isMac, keySymbols} from '../utils.ts';
import {dialogUp, jumpKey} from './agents/jump-key.ts';
import {touchScreen} from './agents/enter-sends.ts';
import type {JumpDialog} from './agents/jump-box-dialog.ts';

const ownKey = '.cm-editor, .EasyMDEContainer, .xterm'; // the code editor's chords, EasyMDE's link, a shell: they keep Mod+K
const shortBar = matchMedia('(max-width: 1099.98px)'); // the button is its magnifier alone, as in navbar.css

// The jump box (templates/base/jump_box.tmpl) on every page that has it: Mod+K or the top bar's "Jump to…" opens it; the
// box itself loads on first use.
export function initJumpBox() {
  const box = document.querySelector<HTMLDialogElement>('#jump-box');
  if (!box) return;
  let dialog: Promise<JumpDialog> | undefined;
  const load = () => dialog ??= (async () => (await import('./agents/jump-box-dialog.ts')).initJumpDialog(box))();
  const keys = isMac ? `${keySymbols.Mod}K` : `${keySymbols.Mod}+K`;

  const button = document.querySelector<HTMLButtonElement>('.navbar-jump');
  if (button) {
    const hint = button.querySelector('kbd')!;
    if (!touchScreen) {
      hint.textContent = keys;
      hint.hidden = false;
    }
    const tooltip = () => { // named by its tooltip once it is the magnifier alone
      if (shortBar.matches) button.setAttribute('data-tooltip-content', button.getAttribute('data-tooltip-label')!.replace('%s', () => keys));
      else button.removeAttribute('data-tooltip-content');
    };
    tooltip();
    shortBar.addEventListener('change', tooltip);
    button.addEventListener('click', async () => (await load()).open());
  }

  document.addEventListener('keydown', async (e) => { // the box's own keys stop at the box, so this is the page's
    if (!jumpKey(e) || box.open) return;
    if ((e.target as Element).closest?.(ownKey) || dialogUp()) return;
    e.preventDefault(); // Firefox's own Ctrl+K too
    if (!e.repeat) (await load()).open();
  });
}
