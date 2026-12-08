export type SuggestionKeyEvent = Pick<KeyboardEvent, 'key' | 'target' | 'ctrlKey' | 'altKey' | 'metaKey' | 'repeat' | 'isComposing' | 'defaultPrevented'>;

const buttonInputs = new Set(['checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'color', 'file', 'image']);

function takesText(el: Element): boolean {
  if (el instanceof HTMLInputElement) return !buttonInputs.has(el.type);
  return el instanceof HTMLTextAreaElement || el instanceof HTMLSelectElement || (el instanceof HTMLElement && el.isContentEditable);
}

// suggestionKey is the index of the suggested reply a key press picks by its number, or -1 when the key does what it does
export function suggestionKey(e: SuggestionKeyEvent, composer: Element | null, count: number): number {
  if (e.ctrlKey || e.altKey || e.metaKey || e.repeat || e.isComposing || e.defaultPrevented) return -1;
  if (!/^[1-9]$/.test(e.key) || Number(e.key) > count) return -1;
  const inComposer = e.target === composer; // empty while replies show, so a digit there picks one too
  if (!inComposer && e.target instanceof Element && takesText(e.target)) return -1;
  return Number(e.key) - 1;
}
