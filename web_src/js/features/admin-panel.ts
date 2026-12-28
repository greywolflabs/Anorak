import {GET} from '../modules/fetch.ts';

type Release = {version: string, running: string, notes: string, how: string};
type Counts = {release?: Release | null, [count: string]: number | Release | null | undefined}; // routers/web/admin/panel.go PanelCounts, -1 is unknown

// The navbar's admin panel (templates/base/admin_panel.tmpl): the cog in either copy of the navbar opens it, and each
// opening asks for its numbers again; an answer for an earlier opening is dropped.
export function initAdminPanel() {
  const panel = document.querySelector<HTMLDialogElement>('#admin-panel');
  if (!panel) return;
  const failed = panel.querySelector<HTMLElement>('.admin-panel-failed')!;
  const release = panel.querySelector<HTMLElement>('.admin-panel-release')!;
  let asked = 0;

  const showRelease = (rel: Release | null) => {
    for (const cog of document.querySelectorAll<HTMLElement>('.navbar-admin')) { // the panel's answer marked it seen
      cog.querySelector('.navbar-admin-dot')?.remove();
      cog.setAttribute('aria-label', cog.getAttribute('data-tooltip-content')!);
    }
    release.classList.toggle('tw-hidden', !rel);
    if (!rel) return;
    for (const el of release.querySelectorAll<HTMLElement>('[data-format]')) {
      el.textContent = el.getAttribute('data-format')!.replace('%s', () => rel[el.getAttribute('data-release') as keyof Release]);
    }
    for (const el of release.querySelectorAll<HTMLElement>('[data-how]')) { // rule 4: the button, or a command to copy
      el.classList.toggle('tw-hidden', !el.getAttribute('data-how')!.split(' ').includes(rel.how));
    }
    release.querySelector('[data-how="button"]')!.setAttribute('data-upgrade-version', rel.version);
    const notes = release.querySelector<HTMLAnchorElement>('[data-release="notes"]')!;
    if (rel.notes.startsWith('https://docs.anorak.sh/')) notes.href = rel.notes;
    else notes.removeAttribute('href');
  };

  const fill = (counts: Counts | null | undefined) => { // undefined: still loading, null: didn't load
    failed.classList.toggle('tw-hidden', counts !== null);
    for (const el of panel.querySelectorAll<HTMLElement>('[data-admin-count]')) {
      const health = el.hasAttribute('data-ok'); // the self check: 0 is healthy, -1 is couldn't check
      const n = counts?.[el.getAttribute('data-admin-count')!];
      let [text, state] = [typeof n === 'number' ? String(n) : '', 'problem'];
      if (counts === undefined) [text, state] = ['…', 'unknown'];
      else if (typeof n !== 'number' || n < 0) [text, state] = [health && counts ? '?' : '–', 'unknown'];
      else if (health && n === 0) [text, state] = [el.getAttribute('data-ok')!, 'ok'];
      el.textContent = text;
      if (health) el.setAttribute('data-state', state);
    }
    if (counts) showRelease(counts.release ?? null); // while loading or after a failed load, the box stays as it was
  };

  const open = async () => {
    if (panel.open) return;
    const mine = ++asked;
    fill(undefined);
    panel.showModal();
    let counts: Counts | null = null;
    try {
      const resp = await GET(panel.getAttribute('data-url')!);
      if (resp.ok) counts = await resp.json();
    } catch {
      counts = null; // the links still work, the numbers say they didn't load
    }
    if (mine === asked && panel.open) fill(counts);
  };

  document.addEventListener('click', (e) => {
    if ((e.target as Element).closest?.('.navbar-admin')) open();
  });
  for (const type of ['keydown', 'keyup', 'keypress']) panel.addEventListener(type, (e) => e.stopPropagation()); // the page's keys rest
  panel.addEventListener('click', (e) => { // the dialog itself is only hit outside its box, on the backdrop
    if (e.target === panel || (e.target as Element).closest('.admin-panel-close')) panel.close();
  });
}
