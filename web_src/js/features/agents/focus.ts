import {GET, POST} from '../../modules/fetch.ts';
import {showErrorToast} from '../../modules/toast.ts';

export const focusEvent = 'agent-focus'; // on window, after this page set or ended the focus: its lists refresh at once

const {appSubUrl} = window.config;
let writing: Promise<unknown> = Promise.resolve(); // one write after another, so the last one asked is the last one made

export type FocusChange = {repo: string} | {add: string} | {remove: string} | {all: 'true'};

// setFocus focuses the doer's task list and Home in this browser on a project or repo, adds one, takes one out or shows
// them all; false when refused. The lists refresh either way, so they show what the server kept.
export function setFocus(change: FocusChange, failed: string): Promise<boolean> {
  const before = writing;
  const write = (async () => {
    await before;
    try {
      const resp = await POST(`${appSubUrl}/user/agents/focus`, {data: new URLSearchParams(change)});
      if (!resp.ok || resp.redirected) throw new Error(String(resp.status));
      return true;
    } catch {
      showErrorToast(failed);
      return false;
    } finally {
      window.dispatchEvent(new CustomEvent(focusEvent));
    }
  })();
  writing = write;
  return write;
}

// focusWritten settles once the writes asked so far are made, so a read after it shows them
export function focusWritten(): Promise<unknown> {
  return writing;
}

// filterFocusRows shows the list's rows whose name holds the words, and the headings of those left; it gives how many show
export function filterFocusRows(list: HTMLElement, query: string): number {
  const words = query.trim().toLowerCase();
  let shown = 0;
  for (const row of list.querySelectorAll<HTMLElement>('[role=option]')) {
    const match = !words || row.getAttribute('data-name')!.toLowerCase().includes(words);
    row.classList.toggle('tw-hidden', !match);
    if (match) shown++;
  }
  for (const group of list.querySelectorAll<HTMLElement>('[role=group]')) {
    group.classList.toggle('tw-hidden', !group.querySelector('[role=option]:not(.tw-hidden)'));
  }
  return shown;
}

// nextFocusRow is the row an arrow key moves to from the active one, past hidden ones, round from the end
export function nextFocusRow(list: HTMLElement, active: HTMLElement | null, step: 1 | -1): HTMLElement | null {
  const rows = Array.from(list.querySelectorAll<HTMLElement>('[role=option]:not(.tw-hidden)'));
  if (!rows.length) return null;
  const at = active ? rows.indexOf(active) : -1;
  if (at < 0) return step > 0 ? rows[0] : rows.at(-1)!;
  return rows[(at + step + rows.length) % rows.length];
}

// initFocusButton runs the focus button beside Search tasks: it
// wears the first focused one's tile and "+N" for the others, following the rows' data-focus after every refresh since
// it sits outside them; its list, read when it opens and again when the focus changes meanwhile, picks one or all, adds
// or takes out one with Shift (or a tap on its icon, issue 1556), and its
// gear, or the Set up button the keyboard reaches after the search box, opens the Set up popup. It gives the call to
// make after a refresh.
export function initFocusButton(sidebar: HTMLElement, rows: HTMLElement, openSetup: (gear: HTMLElement, under: HTMLElement) => void): () => void {
  const button = sidebar.querySelector<HTMLButtonElement>('.agent-sidebar-focus')!;
  const mark = button.querySelector<HTMLElement>('.agent-sidebar-focus-mark')!;
  const none = button.querySelector<HTMLElement>('.agent-sidebar-focus-none')!;
  const more = button.querySelector<HTMLElement>('.agent-sidebar-focus-more')!;
  const pop = sidebar.querySelector<HTMLElement>('#agent-focus')!;
  const input = pop.querySelector<HTMLInputElement>('input')!;
  const setup = pop.querySelector<HTMLButtonElement>('.agent-focus-setup')!;
  const body = pop.querySelector<HTMLElement>('.agent-focus-body')!;
  const said = sidebar.querySelector<HTMLElement>('.agent-sidebar-said')!;
  const text = (key: string) => button.getAttribute(`data-${key}`)!;
  const say = (line: string) => { said.textContent = said.textContent === line ? `${line} ` : line };
  let opening = 0; // the latest read asked for, whose answer alone shows
  let opened = false;
  let pending = false; // asked to open, its read on the way
  let active: HTMLElement | null = null;
  let touched = false; // the last press on the list was no mouse's: a tap on a row's icon adds it, there being no Shift
  let tapped = false; // the button was tapped: the list opens without the phone's keyboard over its rows
  let byTap = false; // the open asked for came from a tap
  const wide = window.matchMedia('(min-width: 768px)'); // narrower, the task list is a drawer, as in agents.css

  const root = () => rows.querySelector('.agent-sidebar-sections');
  const focusOf = () => root()?.getAttribute('data-focus') ?? '';
  let shown = focusOf();

  const activate = (row: HTMLElement | null, scroll = true) => {
    active?.classList.remove('active');
    active = row;
    const gear = row?.querySelector('.agent-focus-gear');
    setup.classList.toggle('tw-hidden', !gear);
    if (gear) setup.textContent = gear.getAttribute('aria-label');
    if (!row) {
      input.removeAttribute('aria-activedescendant');
      return;
    }
    row.classList.add('active');
    input.setAttribute('aria-activedescendant', row.id);
    if (scroll) row.scrollIntoView({block: 'nearest'});
  };
  const place = () => {
    const at = button.getBoundingClientRect();
    const seen = window.visualViewport; // what the phone's keyboard leaves
    const [first, bottom] = seen ? [seen.offsetTop, seen.offsetTop + seen.height] : [0, window.innerHeight];
    const top = Math.max(first + 8, Math.min(at.bottom + 6.5, bottom - 8 - 160)); // at least 160px of it, over the button if need be
    if (!wide.matches) { // the drawer's width, 8px in from each side
      const side = sidebar.getBoundingClientRect();
      pop.style.width = `${side.width - 16}px`;
      pop.style.left = `${side.left + 8}px`;
    } else {
      pop.style.width = '';
      pop.style.left = `${Math.max(8, Math.min(at.left - 90, window.innerWidth - pop.offsetWidth - 8))}px`; // as the mockup
    }
    pop.style.top = `${top}px`;
    pop.style.maxHeight = `${Math.min(440, bottom - top - 8)}px`;
  };
  const close = (back = true) => {
    opening++;
    pending = false;
    button.setAttribute('aria-expanded', 'false');
    button.classList.remove('open');
    if (opened) pop.hidePopover();
    opened = false;
    if (back) button.focus();
  };
  const filter = () => {
    const none = filterFocusRows(body, input.value) === 0;
    body.querySelector('.agent-focus-none')?.classList.toggle('tw-hidden', !none);
    if (!active || active.classList.contains('tw-hidden')) activate(nextFocusRow(body, null, 1));
  };
  const load = async () => { // false when it failed or another read or a close came meanwhile
    const asked = ++opening;
    let html: string;
    try {
      await focusWritten(); // its ticks are those of the writes asked before it
      const resp = await GET(button.getAttribute('data-url')!);
      if (!resp.ok || resp.redirected) throw new Error(String(resp.status));
      html = await resp.text();
    } catch {
      if (asked === opening) showErrorToast(text('failed'));
      return false;
    }
    if (asked !== opening) return false;
    const was = active?.getAttribute('data-repo');
    body.innerHTML = html;
    active = null;
    activate(body.querySelector<HTMLElement>(`[role=option][data-repo="${CSS.escape(was ?? '')}"]`) ?? body.querySelector<HTMLElement>('[role=option][aria-selected=true]'));
    filter();
    return true;
  };
  const open = async () => {
    input.value = '';
    body.classList.remove('keyed');
    active = null;
    pending = true;
    const mine = opening + 1; // the read load() is about to ask
    const loaded = await load();
    if (!loaded && mine === opening) pending = false; // failed: the next click tries again
    if (!loaded || !pending) return;
    pending = false;
    button.setAttribute('aria-expanded', 'true');
    button.classList.add('open');
    pop.showPopover();
    opened = true;
    place();
    if (!byTap) input.focus();
  };
  const pick = (row: HTMLElement) => {
    close();
    const repo = row.getAttribute('data-repo')!;
    setFocus(repo === 'all' ? {all: 'true'} : {repo}, text('failed'));
  };
  const toggle = async (row: HTMLElement) => { // in or out of the focus, the list staying open for another
    const repo = row.getAttribute('data-repo')!;
    if (repo === 'all') {
      pick(row);
      return;
    }
    const was = row.getAttribute('aria-selected') === 'true';
    opening++; // a read on its way has no tick for this: the refresh after the write reads again
    row.setAttribute('aria-selected', String(!was));
    body.querySelector('#agent-focus-all')?.setAttribute('aria-selected', String(!body.querySelector('[role=option][aria-selected=true]:not(#agent-focus-all)')));
    activate(row, false);
    if (!await setFocus(was ? {remove: repo} : {add: repo}, text('failed')) && opened) load(); // back to what the server kept
  };

  const sync = () => { // after a refresh: the server's focus, which this page or another tab may have changed
    const focus = focusOf();
    const name = root()?.getAttribute('data-focus-name') ?? '';
    const others = focus ? focus.split(',').length - 1 : 0;
    const group = focus ? rows.querySelector<HTMLElement>(`.agent-sidebar-repo-group[data-repo="${CSS.escape(focus.split(',')[0])}"]`) : null;
    const tile = group?.querySelector('.agent-sidebar-repo-tile .repo-tile');
    if (tile) mark.replaceChildren(tile.cloneNode(true));
    mark.classList.toggle('tw-hidden', !tile); // a focus outside the rows shows the funnel, as the server does
    none.classList.toggle('tw-hidden', Boolean(tile));
    more.textContent = others ? `+${others}` : '';
    more.classList.toggle('tw-hidden', !tile || !others);
    button.classList.toggle('on', Boolean(focus));
    const label = focus ? text('label-on').replace('%s', () => name) : text('label');
    button.setAttribute('aria-label', label);
    button.setAttribute('data-tooltip-content', label);
    if (focus === shown) return;
    shown = focus;
    say(focus ? text('said-on').replace('%s', () => name) : text('said-off'));
    if (opened) load(); // its ticks follow
    else if (pending) open(); // the read on its way had the old ones
  };

  button.addEventListener('pointerdown', (e) => { tapped = e.pointerType !== 'mouse' });
  button.addEventListener('pointercancel', () => { tapped = false }); // the finger scrolled away instead
  button.addEventListener('pointerup', (e) => { // a touch keeps reporting here: lifted off the button, no click follows
    if (!button.contains(document.elementFromPoint(e.clientX, e.clientY))) tapped = false;
  });
  button.addEventListener('click', () => {
    byTap = tapped;
    tapped = false; // a screen reader's click comes with no press
    if (opened || pending) close();
    else open();
  });
  button.addEventListener('keydown', (e) => {
    tapped = false;
    if (e.key === 'Escape' && (opened || pending)) close();
  });
  input.addEventListener('input', filter);
  input.addEventListener('keydown', (e) => {
    if (e.isComposing) return;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      body.classList.add('keyed'); // the active row shows a ring while the keys move it
      activate(nextFocusRow(body, active, e.key === 'ArrowDown' ? 1 : -1));
    } else if (e.key === 'Enter') {
      e.preventDefault();
      if (active && e.shiftKey) toggle(active);
      else if (active) pick(active);
    }
  });
  pop.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    e.preventDefault();
    e.stopPropagation(); // the drawer around the list stays open
    close();
  });
  pop.addEventListener('focusout', (e) => { // Tab past its last stop or Shift+Tab before the search box
    const to = e.relatedTarget as Node | null;
    if (opened && to && !pop.contains(to)) close(false);
  });
  setup.addEventListener('click', () => {
    const gear = active?.querySelector<HTMLElement>('.agent-focus-gear');
    if (!gear) return;
    close(false);
    openSetup(gear, button);
  });
  body.addEventListener('pointermove', (e) => {
    const row = (e.target as Element).closest<HTMLElement>('[role=option]');
    body.classList.remove('keyed');
    if (row && row !== active) activate(row, false);
  });
  body.addEventListener('pointerdown', (e) => {
    touched = e.pointerType !== 'mouse';
    if (e.shiftKey) e.preventDefault(); // no text selected, and the search box keeps the keyboard
  });
  body.addEventListener('click', (e) => {
    const target = e.target as Element;
    const gear = target.closest<HTMLElement>('.agent-focus-gear');
    if (gear) {
      close(false);
      openSetup(gear, button);
      return;
    }
    const row = target.closest<HTMLElement>('[role=option]');
    if (!row) return;
    if (e.shiftKey || (touched && target.closest('.agent-focus-tile'))) toggle(row);
    else pick(row);
  });
  document.addEventListener('pointerdown', (e) => {
    const target = e.target as Node;
    if ((opened || pending) && !pop.contains(target) && !button.contains(target)) close(false);
  });
  window.addEventListener('resize', () => {
    if (opened) place();
  });
  for (const type of ['resize', 'scroll']) {
    window.visualViewport?.addEventListener(type, () => { // the phone's keyboard came or went
      if (opened) place();
    });
  }
  sidebar.addEventListener('scroll', () => {
    if (opened) place();
  });
  return sync;
}
