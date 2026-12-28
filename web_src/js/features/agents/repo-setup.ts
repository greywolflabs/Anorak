import {Idiomorph} from 'idiomorph';
import {GET, POST} from '../../modules/fetch.ts';
import {showErrorToast} from '../../modules/toast.ts';
import {svg, type SvgName} from '../../svg.ts';

const focusables = 'input:not([type=radio]), input[type=radio]:checked, button, [href]'; // Tab reaches a radio group at its pick
const openers = ['.agent-sidebar-setup', '.agent-sidebar-repo-tile']; // a repo's "+" and its tile

export type RepoMark = {repo: string, color: string, icon: string}; // icon: the picked octicon, '' for the place's own
export const repoMarkEvent = 'agent-repo-mark'; // on window, after a repo's colour or icon changed: RepoMark

// markTile shows a mark on a tile drawn by templates/shared/anorak/repo_tile.tmpl, keeping its own icon when none is picked
export function markTile(tile: Element, mark: RepoMark) {
  tile.classList.remove(...Array.from(tile.classList).filter((c) => c.startsWith('repo-c-')));
  tile.classList.add(`repo-c-${mark.color}`);
  tile.setAttribute('data-color', mark.color);
  tile.setAttribute('data-pick', mark.icon);
  const big = tile.classList.contains('big');
  tile.innerHTML = svg((mark.icon || tile.getAttribute('data-fallback')!) as SvgName, big ? 14 : 11);
}

// initRepoSetup runs the "+" at the end of an opened repo's links in the sidebar and the tile of every repo
//: a
// click opens the repo's popup, a tick or pick saves at once and refreshes the rows, whose links, colour and icon
// follow, and a changed colour or icon tells the rest of the page. The popup sits outside the refreshed rows, so a
// refresh leaves it, its ticks and its focus be; it gives the call to make after each refresh, which keeps it under
// what opened it or closes it, and openUnder, which opens a repo's popup from outside the rows (the focus list's gear)
// under another button.
export function initRepoSetup(sidebar: HTMLElement, rows: HTMLElement, refresh: (invalidate?: boolean) => Promise<void>): {morphed: () => void, openUnder: (button: HTMLElement, under: HTMLElement) => void} {
  const popup = sidebar.querySelector<HTMLElement>('#agent-setup')!;
  let repo = ''; // the repo whose popup is open
  let url = '';
  let opener = openers[0]; // what opened it, which it sits under
  let under: HTMLElement | null = null; // opened from outside the rows: what it sits under instead
  let saving: Promise<void> = Promise.resolve();
  let opening = 0; // the latest open asked for, whose answer alone shows

  const plus = () => {
    if (under) return under.isConnected ? under : undefined;
    return Array.from(rows.querySelectorAll<HTMLButtonElement>(opener)).find((b) => repo && b.getAttribute('data-repo') === repo);
  };
  const markOf = (from: ParentNode = popup): RepoMark | null => { // the popup's, or an answer's
    const tile = from.querySelector<HTMLElement>('.agent-setup-head .repo-tile');
    return tile ? {repo, color: tile.getAttribute('data-color')!, icon: tile.getAttribute('data-pick')!} : null;
  };
  const place = () => {
    const button = plus();
    if (!button) return false;
    if (!under) { // a button outside the rows says what it opens itself
      button.setAttribute('aria-expanded', 'true');
      button.classList.add('active');
    }
    const box = sidebar.getBoundingClientRect();
    const at = button.getBoundingClientRect();
    const left = Math.min(at.left - box.left, sidebar.clientWidth - popup.offsetWidth - 4);
    popup.style.left = `${Math.max(left, 4)}px`;
    popup.style.top = `${at.bottom - box.top + sidebar.scrollTop + 4}px`;
    return true;
  };
  const close = (focus = true) => {
    opening++;
    if (!repo) return;
    const button = plus();
    if (!under) {
      button?.setAttribute('aria-expanded', 'false');
      button?.classList.remove('active');
    }
    repo = '';
    under = null;
    popup.hidden = true;
    popup.replaceChildren();
    if (focus) button?.focus();
  };
  const open = async (button: HTMLElement, below: HTMLElement | null = null) => {
    close(false);
    const asked = ++opening;
    const resp = await GET(button.getAttribute('data-setup-url')!);
    const html = resp.ok ? await resp.text() : '';
    if (!resp.ok || asked !== opening) return; // failed, or another "+" was clicked or the popup closed meanwhile
    repo = button.getAttribute('data-repo')!;
    url = button.getAttribute('data-setup-url')!;
    opener = openers.find((sel) => button.matches(sel)) ?? openers[0];
    under = below;
    popup.innerHTML = html;
    popup.hidden = false;
    if (!place()) {
      close(false);
      return;
    }
    popup.scrollIntoView({block: 'nearest'}); // opened near the list's bottom, the list scrolls to show it
    popup.querySelector<HTMLElement>(focusables)?.focus();
  };
  const save = async (data: Record<string, string>, undo?: () => void) => { // one after another, so quick ticks land in order
    const at = url;
    const of = repo;
    const before = saving;
    const {promise, resolve: done} = Promise.withResolvers<void>();
    saving = promise;
    await before;
    try {
      const resp = await POST(at, {data: new URLSearchParams(data)});
      if (!resp.ok) throw new Error(String(resp.status));
      const html = await resp.text();
      if (url === at && !popup.hidden) Idiomorph.morph(popup, html, {morphStyle: 'innerHTML'});
      const answer = document.createElement('template');
      answer.innerHTML = html;
      const mark = markOf(answer.content); // also when the popup closed meanwhile
      if (mark && (data.color || data.icon || data.do === 'reset')) {
        window.dispatchEvent(new CustomEvent<RepoMark>(repoMarkEvent, {detail: {...mark, repo: of}}));
      }
    } catch {
      undo?.();
      showErrorToast(sidebar.getAttribute('data-setup-failed')!);
    } finally {
      done();
    }
    await refresh(true);
  };

  rows.addEventListener('click', (e) => {
    const button = (e.target as Element).closest<HTMLButtonElement>(openers.join(', '));
    if (!button) return;
    if (repo === button.getAttribute('data-repo') && button.matches(opener) && !under) {
      close();
      return;
    }
    open(button);
  });
  popup.addEventListener('change', (e) => {
    const box = e.target as HTMLInputElement;
    if (box.type === 'radio') {
      save({[box.name]: box.value}, () => { // back to the pick the head's tile still shows
        const mark = markOf()!;
        const was = box.name === 'color' ? mark.color : (mark.icon || 'octicon-repo').replace('octicon-', '');
        const radio = Array.from(popup.querySelectorAll<HTMLInputElement>(`input[type=radio]`)).find((r) => r.name === box.name && r.value === was);
        if (radio) radio.checked = true;
      });
      return;
    }
    if (box.type !== 'checkbox') return;
    box.closest('.agent-setup-row')!.classList.toggle('off', !box.checked);
    save({link: box.value, on: String(box.checked)}, () => {
      box.checked = !box.checked;
      box.closest('.agent-setup-row')!.classList.toggle('off', !box.checked);
    });
  });
  popup.addEventListener('click', (e) => {
    const button = (e.target as Element).closest<HTMLButtonElement>('button[data-do]');
    if (button) save({do: button.getAttribute('data-do')!});
  });
  popup.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.stopPropagation(); // the drawer around it stays open
      close();
      return;
    }
    if (e.key !== 'Tab') return;
    const items = Array.from(popup.querySelectorAll<HTMLElement>(focusables));
    const [first, last] = [items[0], items.at(-1)];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last?.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first?.focus();
    }
  });
  document.addEventListener('pointerdown', (e) => {
    const target = e.target as Element;
    if (repo && !popup.contains(target) && !plus()?.contains(target)) close(false);
  });

  return {
    morphed: () => { // after a refresh: under its "+" again, or closed with it gone
      if (repo && !place()) close(false);
    },
    openUnder: (button, below) => { open(button, below) },
  };
}
