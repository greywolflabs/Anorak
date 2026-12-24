import {clampSideWidth, dragCollapses, dragSideWidth, maxSideWidth, sideMin, sideWidthKey, type Side, type SideSettings} from './side-width.ts';
import {localUserSettings} from '../modules/user-settings.ts';

export type SideResize = {setCollapsed: (collapsed: boolean) => void, apply: () => void, width: () => number};

type SideResizeOptions = SideSettings & {
  workspace: HTMLElement;
  handle: HTMLElement;
  side: Side;
  cssVar: string; // the shown width
  collapsedClass: string;
  resizingClass: string;
  room: () => number; // the most this side may take now
  toggle: HTMLElement; // its Show button, which takes focus when the side hides
  changed?: () => void; // after the shown width or the hidden flag moved
};

// initSideResize lets a side be dragged or keyed wider and narrower on its handle, and hidden, kept per browser
export function initSideResize(o: SideResizeOptions): SideResize {
  let width = clampSideWidth(Number(localUserSettings.getString(o.widthKey, String(o.def))), Infinity, o.def); // as chosen
  const shown = () => clampSideWidth(width, o.room(), o.def); // a narrower window squeezes it without forgetting
  const apply = () => {
    o.workspace.style.setProperty(o.cssVar, `${shown()}px`);
    o.handle.setAttribute('aria-valuenow', String(shown()));
    o.handle.setAttribute('aria-valuemin', String(sideMin));
    o.handle.setAttribute('aria-valuemax', String(maxSideWidth(o.room())));
  };
  const save = () => localUserSettings.setString(o.widthKey, String(width));
  const setCollapsed = (collapsed: boolean) => {
    o.workspace.classList.toggle(o.collapsedClass, collapsed);
    localUserSettings.setBoolean(o.collapsedKey, collapsed);
    o.changed?.();
    if (collapsed) o.toggle.focus(); // the handle and the hide button just went away
  };
  const resized = () => {
    apply();
    o.changed?.();
  };
  apply();

  let drag: {x: number, width: number, pointer: number} | null = null;
  o.handle.addEventListener('pointerdown', (e) => {
    if (e.button !== 0 || drag) return; // a second finger doesn't take the drag over
    drag = {x: e.clientX, width: shown(), pointer: e.pointerId};
    o.handle.setPointerCapture(e.pointerId);
    o.workspace.classList.add(o.resizingClass);
  });
  o.handle.addEventListener('pointermove', (e) => {
    if (drag?.pointer !== e.pointerId) return;
    width = dragSideWidth(drag, e.clientX, o.room(), o.side, o.def);
    resized();
  });
  const endDrag = (e: PointerEvent) => {
    if (drag?.pointer !== e.pointerId) return;
    const collapses = e.type === 'pointerup' && dragCollapses(drag, e.clientX, o.side);
    if (collapses) width = drag.width; // shown again, it comes back as wide as before the drag
    drag = null;
    o.workspace.classList.remove(o.resizingClass);
    resized();
    save();
    if (collapses) setCollapsed(true);
  };
  for (const type of ['pointerup', 'pointercancel', 'lostpointercapture'] as const) o.handle.addEventListener(type, endDrag);
  o.handle.addEventListener('keydown', (e) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return; // Alt+Left is the browser's back
    if (e.key === 'Enter') {
      e.preventDefault();
      setCollapsed(true);
      return;
    }
    const px = sideWidthKey(e, shown(), o.room(), o.side, o.def);
    if (px === null) return;
    e.preventDefault();
    width = px;
    resized();
    save();
  });
  o.handle.addEventListener('dblclick', () => {
    width = o.def;
    resized();
    save();
  });
  return {setCollapsed, apply, width: shown};
}

export type Drawer = {setOpen: (open: boolean) => void, isOpen: () => boolean, close: () => void};

// initDrawer opens a side over the page from its Show button while active() says it's a drawer: focus goes into it,
// and Escape, a click outside or the hide button close it, giving focus back to the button.
export function initDrawer(el: HTMLElement, toggle: HTMLElement, focusIn: () => HTMLElement | null, changed?: () => void): Drawer {
  const isOpen = () => el.classList.contains('open');
  const setOpen = (open: boolean) => {
    if (open === isOpen()) return;
    el.classList.toggle('open', open);
    toggle.setAttribute('aria-expanded', String(open));
    changed?.();
    if (open) focusIn()?.focus();
  };
  const close = () => {
    setOpen(false);
    toggle.focus();
  };
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && isOpen()) close();
  });
  document.addEventListener('click', (e) => {
    const target = e.target as Element;
    if (isOpen() && !el.contains(target) && !toggle.contains(target) && !target.closest('.ui.dimmer')) setOpen(false); // a question it asked is over it
  });
  return {setOpen, isOpen, close};
}
