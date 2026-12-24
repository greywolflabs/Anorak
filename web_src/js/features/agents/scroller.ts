// scrollerOf gives what scrolls el: the nearest box that scrolls by itself (the AI pages' parts beside the task list),
// else the window, as on a phone, where the page scrolls
export function scrollerOf(el: Element): HTMLElement | Window {
  for (let at = el.parentElement; at && at !== document.body; at = at.parentElement) {
    if (['auto', 'scroll'].includes(getComputedStyle(at).overflowY)) return at;
  }
  return window;
}

// viewBottom is where what scrolls ends on screen
export const viewBottom = (scroller: HTMLElement | Window) => (scroller instanceof HTMLElement ? scroller.getBoundingClientRect().bottom : window.innerHeight);
