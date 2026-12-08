import {createTippy} from '../../modules/tippy.ts';
import {svg, type SvgName} from '../../svg.ts';
import type {Instance} from 'tippy.js';

export type TaskMenuItem = {label: string, icon?: SvgName, run: () => void};

const pressMs = 500;
const slopPx = 10;
const swallowMs = 400;

// initTaskMenu gives the rows of container that carry an action's data-*-url a menu of items: on a right-click, the
// ContextMenu key or Shift+F10, and a long press on a touch screen. The other rows keep the browser's menu.
export function initTaskMenu(container: HTMLElement, rowSelector: string, items: (row: HTMLElement) => TaskMenuItem[]) {
  const selector = `${rowSelector}:is([data-pin-url], [data-unpin-url], [data-rename-url], [data-close-url], [data-archive-url], [data-delete-url])`;
  let menu: {tippy: Instance, row: HTMLElement, abort: AbortController} | null = null;
  let press: {row: HTMLElement, x: number, y: number, timer: ReturnType<typeof setTimeout>} | null = null;
  let swallow: {row: HTMLElement, until: number} | null = null; // the click that ends a long press, lest the link opens

  const close = (refocus: boolean) => {
    if (!menu) return;
    const {tippy, row, abort} = menu;
    menu = null;
    abort.abort();
    tippy.destroy();
    row.removeAttribute('aria-controls');
    row.removeAttribute('data-live-hold');
    if (refocus && row.isConnected) row.focus({preventScroll: true}); // the row may have been scrolled away meanwhile
    row.dispatchEvent(new CustomEvent('live-release', {bubbles: true}));
  };

  const open = (row: HTMLElement, at?: {x: number, y: number}) => {
    close(false);
    const el = document.createElement('div');
    el.setAttribute('role', 'menu');
    for (const item of items(row)) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'item';
      button.tabIndex = -1;
      button.setAttribute('role', 'menuitem');
      if (item.icon) button.insertAdjacentHTML('beforeend', svg(item.icon));
      button.append(item.label);
      button.addEventListener('click', () => {
        close(true);
        item.run();
      });
      el.append(button);
    }
    const buttons = [...el.querySelectorAll<HTMLElement>('.item')];
    const abort = new AbortController();
    const tippy = createTippy(row, {
      content: el,
      theme: 'menu',
      role: 'none', // the content is the menu
      trigger: 'manual',
      placement: 'bottom-start',
      interactive: true,
      arrow: false,
      offset: [0, 0],
      ...(at && {getReferenceClientRect: () => new DOMRect(at.x, at.y, 0, 0)}),
    });
    menu = {tippy, row, abort};
    row.setAttribute('data-live-hold', ''); // a live refresh would replace the row under its menu
    tippy.show();
    buttons[0]?.focus({preventScroll: true}); // until placed it sits at the top of the page, where focus would scroll

    el.addEventListener('keydown', (e) => {
      if (e.isComposing) return;
      const current = buttons.indexOf(document.activeElement as HTMLElement);
      const moveTo = ({ArrowDown: current + 1, ArrowUp: current - 1, Home: 0, End: buttons.length - 1} as Record<string, number>)[e.key];
      if (moveTo !== undefined) {
        buttons[(moveTo + buttons.length) % buttons.length].focus({preventScroll: true});
      } else if (e.key === 'Enter' || e.key === ' ') {
        if (current >= 0) buttons[current].click();
      } else if (e.key === 'Tab') {
        close(true); // and Tab moves on from the row
        return;
      } else if (e.key === 'Escape') {
        close(true);
      } else {
        return;
      }
      e.preventDefault();
      e.stopPropagation(); // the drawer's Esc and tippy's own menu keys stay out of it
    });
    document.addEventListener('pointerdown', (e) => {
      if (!el.contains(e.target as Node)) close(true);
    }, {signal: abort.signal, capture: true});
    window.addEventListener('blur', () => close(false), {signal: abort.signal});
    window.addEventListener('resize', () => close(false), {signal: abort.signal});
  };

  const cancelPress = () => {
    if (!press) return;
    clearTimeout(press.timer);
    press = null;
  };
  const firePress = () => {
    const {row, x, y} = press!;
    cancelPress();
    if (!row.isConnected) return; // refreshed away meanwhile
    swallow = {row, until: Infinity}; // counted from when the finger lifts
    open(row, {x, y});
  };

  container.addEventListener('contextmenu', (e) => {
    const row = (e.target as Element).closest<HTMLElement>(selector);
    if (!row) return;
    e.preventDefault();
    if (press) {
      firePress(); // Android's own long press came first
      return;
    }
    if (menu) return; // Android's own long press, after ours
    const rect = row.getBoundingClientRect();
    const fromKeys = (e.clientX === 0 && e.clientY === 0) || e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom;
    open(row, fromKeys ? undefined : {x: e.clientX, y: e.clientY});
  });

  container.addEventListener('pointerdown', (e) => {
    cancelPress();
    const row = (e.target as Element).closest<HTMLElement>(selector);
    if (!row || e.pointerType !== 'touch') return;
    press = {row, x: e.clientX, y: e.clientY, timer: setTimeout(firePress, pressMs)};
  });
  container.addEventListener('pointermove', (e) => {
    if (press && Math.hypot(e.clientX - press.x, e.clientY - press.y) > slopPx) cancelPress();
  });
  const lift = () => {
    cancelPress();
    if (swallow?.until === Infinity) swallow.until = Date.now() + swallowMs;
  };
  container.addEventListener('pointerup', lift);
  container.addEventListener('pointercancel', lift);
  document.addEventListener('scroll', cancelPress, {capture: true, passive: true});
  container.addEventListener('click', (e) => {
    if (!swallow) return;
    const {row, until} = swallow;
    swallow = null;
    if (Date.now() <= until && row.contains(e.target as Node)) {
      e.preventDefault();
      e.stopPropagation();
    }
  }, {capture: true});
}
