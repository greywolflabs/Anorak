import {GET} from '../modules/fetch.ts';
import {sleep} from '../utils.ts';

// swapSidePanel puts a refreshed side panel's content into the page's, keeping its status line, a live region, in place
// so screen readers hear its new text, the tab the person picked or is on, and where the panel is scrolled to: scrolled
// to its end, as when following a log, it stays at its end. The page's side scrolls, with the panel in it.
export function swapSidePanel(panel: HTMLElement, next: HTMLElement) {
  const tab = panel.querySelector('[data-pb-side].on')?.getAttribute('data-pb-side');
  const focused = panel.contains(document.activeElement) ? document.activeElement!.getAttribute('data-pb-side') : null;
  const scroller = panel.closest<HTMLElement>('#pb-side') ?? panel;
  const top = scroller.scrollTop;
  const atEnd = scroller.scrollHeight > scroller.clientHeight && top + scroller.clientHeight >= scroller.scrollHeight - 2;
  const status = panel.querySelector<HTMLElement>('[data-pb-side-status]');
  const nextStatus = next.querySelector<HTMLElement>('[data-pb-side-status]');
  if (status && nextStatus) {
    if (status.innerHTML !== nextStatus.innerHTML) status.innerHTML = nextStatus.innerHTML;
    nextStatus.replaceWith(status);
  }
  panel.replaceChildren(...next.childNodes);
  const refresh = next.getAttribute('data-pb-side-refresh');
  if (refresh) panel.setAttribute('data-pb-side-refresh', refresh);
  else panel.removeAttribute('data-pb-side-refresh');
  if (tab) selectSideTab(panel, tab);
  scroller.scrollTop = atEnd ? scroller.scrollHeight : top;
  if (focused) Array.from(panel.querySelectorAll<HTMLElement>('[data-pb-side]')).find((t) => t.getAttribute('data-pb-side') === focused)?.focus({preventScroll: true});
}

// selectSideTab shows one of the panel's Input, Output, Transcript and Log tabs, if it has it.
export function selectSideTab(root: HTMLElement, name: string) {
  const tabs = Array.from(root.querySelectorAll<HTMLButtonElement>('[data-pb-side]'));
  if (tabs.every((t) => t.getAttribute('data-pb-side') !== name)) return;
  for (const t of tabs) {
    const on = t.getAttribute('data-pb-side') === name;
    t.classList.toggle('on', on);
    t.setAttribute('aria-selected', String(on));
    t.tabIndex = on ? 0 : -1;
  }
  for (const pane of root.querySelectorAll<HTMLElement>('[data-pb-side-pane]')) pane.classList.toggle('tw-hidden', pane.getAttribute('data-pb-side-pane') !== name);
}

// approvalBusy reports whether someone is filling in the panel's approval card, which a refresh would wipe.
function approvalBusy(panel: HTMLElement): boolean {
  const card = panel.querySelector('.pb-approval');
  if (!card) return false;
  return card.contains(document.activeElement) || Array.from(card.querySelectorAll<HTMLTextAreaElement | HTMLInputElement>('textarea, input')).some((f) => f.value !== f.defaultValue);
}

// refreshSidePanel reloads a node page's side panel every 2 seconds while it has a refresh link: a running test's, or
// the Last run of a node still running. It stops when the panel is gone, done or refused, never puts in an answer to a
// link the panel has since left, and waits while its approval card is being filled in.
export async function refreshSidePanel(panel: HTMLElement) {
  for (let link = panel.getAttribute('data-pb-side-refresh'); link && panel.isConnected; link = panel.getAttribute('data-pb-side-refresh')) {
    await sleep(2000);
    try {
      const resp = await GET(link);
      if (resp.status === 404) return; // the run, or the right to see it, is gone: the panel stays as it was
      if (!resp.ok) continue;
      const next = new DOMParser().parseFromString(await resp.text(), 'text/html').querySelector<HTMLElement>('#pb-side-run');
      if (!next) return;
      if (!panel.isConnected || panel.getAttribute('data-pb-side-refresh') !== link || approvalBusy(panel)) continue;
      swapSidePanel(panel, next);
    } catch {
      // a dropped request is tried again on the next tick
    }
  }
}
