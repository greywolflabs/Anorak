export const touchScreen = window.matchMedia('(pointer: coarse)').matches;

// Enter sends, as in every chat, and Shift+Enter starts a new line; on a touch screen Enter is a new line, and the
// button sends
export function sendsOnEnter(e: KeyboardEvent): boolean {
  return e.key === 'Enter' && !e.isComposing && !e.shiftKey && (!touchScreen || e.ctrlKey || e.metaKey);
}
