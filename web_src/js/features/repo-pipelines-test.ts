import {GET} from '../modules/fetch.ts';
import {sleep} from '../utils.ts';

// swapTestPanel puts a refreshed test panel's content into the page's, keeping its status line, a live region, in place
// so screen readers hear its new text, and the tab the person picked.
export function swapTestPanel(panel: HTMLElement, next: HTMLElement) {
  const tab = panel.querySelector('[data-pb-side].on')?.getAttribute('data-pb-side');
  const status = panel.querySelector<HTMLElement>('[data-pb-test-status]');
  const nextStatus = next.querySelector<HTMLElement>('[data-pb-test-status]');
  if (status && nextStatus) {
    if (status.innerHTML !== nextStatus.innerHTML) status.innerHTML = nextStatus.innerHTML;
    nextStatus.replaceWith(status);
  }
  panel.replaceChildren(...next.childNodes);
  const refresh = next.getAttribute('data-pb-test-refresh');
  if (refresh) panel.setAttribute('data-pb-test-refresh', refresh);
  else panel.removeAttribute('data-pb-test-refresh');
  if (tab) selectSideTab(panel, tab);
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

// refreshTestPanel reloads a running test's panel every 2 seconds until the test is done or the panel is gone.
export async function refreshTestPanel(panel: HTMLElement) {
  for (let link = panel.getAttribute('data-pb-test-refresh'); link && panel.isConnected; link = panel.getAttribute('data-pb-test-refresh')) {
    await sleep(2000);
    try {
      const resp = await GET(link);
      if (resp.status === 404) return; // the test, or the right to see it, is gone: the panel stays as it was
      if (!resp.ok) continue;
      const next = new DOMParser().parseFromString(await resp.text(), 'text/html').querySelector<HTMLElement>('[data-pb-test-panel]');
      if (!next) return;
      swapTestPanel(panel, next);
    } catch {
      // a dropped request is tried again on the next tick
    }
  }
}
