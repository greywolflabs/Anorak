import {handOver, takeHandOver} from './hand-over.ts';

const wideScreen = matchMedia('(min-width: 768px)'); // narrower, the task list is a drawer, as in agents.css

// focusComposer puts the cursor in Home's prompt box when the page has it, the task list's drawer closed first where it
// would cover it, and words after what the box holds. It never sends.
export function focusComposer(words = ''): boolean {
  const composer = document.querySelector<HTMLTextAreaElement>('#agents-home-text');
  if (!composer) return false;
  if (!wideScreen.matches) document.querySelector<HTMLButtonElement>('#agent-sidebar .agent-sidebar-collapse')?.click();
  if (words) {
    const before = composer.value.trim() ? composer.value.replace(/\n?$/, '\n') : '';
    composer.value = `${before}${words}`;
    composer.dispatchEvent(new Event('input', {bubbles: true})); // as typed: kept as a draft, the box grows
  }
  composer.focus();
  if (words) composer.setSelectionRange(composer.value.length, composer.value.length);
  return true;
}

// askComposer has the Home this tab opens next, within a few seconds, take the cursor to its prompt box, with words in
// it; false when the browser keeps nothing for the site: Home then opens as it always does.
export const askComposer = (words = '') => handOver('prompt', words);

// takeComposer focuses Home's prompt box once when the jump box just asked for it.
export function takeComposer() {
  const words = takeHandOver('prompt');
  if (words !== null) focusComposer(words);
}
