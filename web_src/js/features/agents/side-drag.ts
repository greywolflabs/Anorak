type Scroller = HTMLElement | Window | null;

export type SideDrag = {
  start: () => void, // the press became a drag
  place: (y: number, x: number) => void, // the pointer moved, or what's under it scrolled
  end: (put: boolean, dragged: boolean) => void, // put: let go, else put back; dragged: false for a press that stayed a click
  scroller: () => Scroller, // what scrolls while the pointer is near its top or bottom
};

const stopEvent = (e: Event) => { e.preventDefault(); e.stopPropagation() };

function swallowClick() { // the click that follows the drag's release isn't one on what was dragged
  window.addEventListener('click', stopEvent, {capture: true, once: true});
  setTimeout(() => window.removeEventListener('click', stopEvent, true), 0);
}

function swallowNextRelease() { // put back with the button or finger still down
  const armed = new AbortController();
  const opts = {capture: true, signal: armed.signal};
  window.addEventListener('pointerup', () => { armed.abort(); swallowClick() }, opts);
  for (const over of ['pointercancel', 'pointerdown']) window.addEventListener(over, () => armed.abort(), opts); // that press has no click to come
}

// startSideDrag follows a press in one of the AI pages' side panels: one that moves less than a few pixels stays a
// click, Esc, a second finger or the browser taking the touch away puts the thing back. It gives the call that ends it.
export function startSideDrag(press: PointerEvent, drag: SideDrag): () => void {
  const listening = new AbortController();
  let y = press.clientY;
  let x = press.clientX;
  let dragged = false;
  let frame = 0;

  const end = (put: boolean, released: boolean) => {
    if (listening.signal.aborted) return;
    listening.abort();
    if (dragged) {
      cancelAnimationFrame(frame);
      document.body.classList.remove('agent-side-dragging');
      if (released) swallowClick();
      else swallowNextRelease();
    }
    drag.end(put, dragged);
  };
  const scrollNearEdge = () => {
    const el = drag.scroller();
    const {top, bottom} = el instanceof HTMLElement ? el.getBoundingClientRect() : {top: 0, bottom: window.innerHeight};
    const by = y < top + 40 ? -12 : y > bottom - 40 ? 12 : 0;
    if (el && by) {
      el.scrollBy(0, by);
      drag.place(y, x);
    }
    frame = requestAnimationFrame(scrollNearEdge);
  };

  const opts = {signal: listening.signal};
  window.addEventListener('pointerdown', (e) => { if (e.pointerId !== press.pointerId) end(false, false); }, opts); // a second finger, anywhere on the page
  window.addEventListener('pointermove', (e) => {
    if (e.pointerId !== press.pointerId) return;
    if (!dragged) {
      if (Math.hypot(e.clientX - press.clientX, e.clientY - press.clientY) < 4) return;
      dragged = true;
      drag.start();
      document.body.classList.add('agent-side-dragging');
      window.getSelection()?.removeAllRanges();
      frame = requestAnimationFrame(scrollNearEdge);
    }
    y = e.clientY;
    x = e.clientX;
    drag.place(y, x);
  }, opts);
  window.addEventListener('pointerup', (e) => { if (e.pointerId === press.pointerId) end(true, true); }, opts);
  window.addEventListener('pointercancel', (e) => { if (e.pointerId === press.pointerId) end(false, true); }, opts);
  window.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || !dragged) return;
    stopEvent(e);
    end(false, false);
  }, {...opts, capture: true});
  return () => end(false, false);
}
