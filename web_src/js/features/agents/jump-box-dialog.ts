import {GET} from '../../modules/fetch.ts';
import {jumpKey} from './jump-key.ts';
import {askComposer, focusComposer} from './compose.ts';
import {handOver} from './hand-over.ts';
import {listSearch} from './list-search.ts';
import {onTaskPageChange, taskPage} from './task-actions.ts';
import {openKeyList} from '../key-list.ts';
import {svg} from '../../svg.ts';
import {createElementFromAttrs, createElementFromHTML} from '../../utils/dom.ts';

const typingWait = 100; // ms after the last key before asking

// what the conversation search takes (SidebarSearch): two characters at least, 256 bytes at most
const searchable = (words: string) => Array.from(words).length >= 2 && new TextEncoder().encode(words).length <= 256;

export type JumpDialog = {open: () => void, close: () => void};

// initJumpDialog runs the jump box: a native modal dialog whose keys never reach the page's own handlers, its rows asked
// of the server on each opening and as words are typed, the picked one opened with Enter. On a task's page its actions
// come from the page itself, right under New task. Words typed end in a row that looks for them in conversations and, when
// nothing has that name, one that starts a task with them.
export function initJumpDialog(box: HTMLDialogElement): JumpDialog {
  const input = box.querySelector<HTMLInputElement>('.jump-input input')!;
  const list = box.querySelector<HTMLElement>('.jump-list')!;
  const groups = box.querySelector<HTMLElement>('.jump-groups')!;
  const task = box.querySelector<HTMLElement>('.jump-task')!;
  const taskRows = task.querySelector<HTMLElement>('.jump-task-rows')!;
  const failed = box.querySelector<HTMLElement>('.jump-failed')!;
  const notKept = box.querySelector<HTMLElement>('.jump-not-kept')!;
  const separator = box.querySelector<HTMLElement>('.jump-sep')!;
  const searchRow = box.querySelector<HTMLElement>('.jump-search')!;
  const startRow = box.querySelector<HTMLElement>('.jump-start')!;
  const keysRow = box.querySelector<HTMLElement>('.jump-keys')!;
  const keysLink = box.querySelector<HTMLElement>('.jump-keys-link')!;
  const keysWords = `${keysRow.querySelector('.jump-title')!.textContent} ${keysRow.getAttribute('data-words')}`.toLowerCase().split(/\s+/);
  const newTask = box.querySelector<HTMLAnchorElement>('.jump-new')!;
  const newTaskName = newTask.querySelector('.jump-title')!.textContent.trim().toLowerCase();
  let back: HTMLElement | null = null; // what had the cursor before the box opened
  let asked = 0; // the latest question: an answer to an older one is dropped
  let timer: ReturnType<typeof setTimeout> | undefined;
  let picked = 0;
  let answered = ''; // the words of the answer shown
  let moved = false; // picked by hand since the last key typed
  let due = false; // the words typed have no answer yet
  let entered: ((row: HTMLElement) => void) | null = null; // Enter pressed while it was due: opens the answer's first row
  let wished = 0; // the latest search that waits for the page's list: words typed on, a closed box or a later one take it back

  const rows = () => [...list.querySelectorAll<HTMLElement>('.jump-row:not(.tw-hidden)')];
  const words = () => input.value.trim();
  const typed = () => words().toLowerCase();
  const newTaskFits = () => newTaskName.includes(typed());
  const pick = (index: number, scroll = true) => {
    const all = rows();
    for (const row of list.querySelectorAll('.jump-row.selected')) {
      row.classList.remove('selected');
      row.setAttribute('aria-selected', 'false');
    }
    if (!all.length) {
      input.removeAttribute('aria-activedescendant');
      return;
    }
    picked = (index + all.length) % all.length;
    const row = all[picked];
    row.id ||= `jump-box-row-${picked}-${asked}`;
    row.classList.add('selected');
    row.setAttribute('aria-selected', 'true');
    input.setAttribute('aria-activedescendant', row.id);
    if (scroll) row.scrollIntoView({block: 'nearest'});
  };

  // pickAgain picks the same row after the list around it changed, the first one when it's gone
  const pickAgain = (was: Element | undefined) => {
    const all = rows();
    pick(Math.max(0, all.findIndex((row) => row === was || Boolean(row.id) && row.id === was?.id)));
  };
  // drawTask lists what the page lets the person do with its task, those whose words hold every one typed; how many
  const drawTask = (): number => {
    const page = taskPage();
    const parts = typed().split(/\s+/);
    const actions = (page?.actions() ?? []).filter((a) => parts.every((w) => a.label.toLowerCase().includes(w)));
    task.querySelector('.jump-of')!.textContent = page?.title() ?? '';
    task.classList.toggle('tw-hidden', !actions.length);
    taskRows.replaceChildren(...actions.map((a) => createElementFromAttrs('div',
      {id: `jump-box-action-${a.id}`, class: `jump-row${a.red ? ' jump-red' : ''}`, role: 'option', tabindex: '-1', 'aria-selected': 'false', 'aria-keyshortcuts': a.keys, 'data-action': a.id},
      createElementFromAttrs('span', {class: 'jump-icon'}, createElementFromHTML(svg(a.icon, 13))),
      createElementFromAttrs('span', {class: 'jump-title'}, a.label),
      ...(a.hint ? [createElementFromAttrs('span', {class: 'jump-hint'}, a.hint)] : []),
      ...(a.keys ? [createElementFromAttrs('kbd', {'aria-hidden': 'true'}, a.keys)] : []),
      createElementFromAttrs('kbd', {class: 'jump-enter', 'aria-hidden': 'true'}, '⏎'),
    )));
    return actions.length;
  };
  // drawKeys shows the row of the Keyboard shortcuts list for the words that ask for it, from four letters on: it stands above
  // the names found, and "key" is still on its way to a repository
  const drawKeys = (): boolean => {
    const fits = typed().length >= 4 && typed().split(/\s+/).every((w) => keysWords.some((k) => k.startsWith(w)));
    keysRow.classList.toggle('tw-hidden', !fits);
    return fits;
  };
  // drawOwn draws the rows that need no answer from the server, whether there are any
  const drawOwn = (): boolean => {
    const actions = drawTask(), keys = drawKeys();
    return actions > 0 || keys;
  };
  // drawEnd draws what words lead to besides a name: always the conversations, and a task of their own when nothing has it
  const drawEnd = () => {
    const none = groups.querySelector('.jump-none');
    const found = [newTask, task, keysRow].some((el) => !el.classList.contains('tw-hidden'));
    const nothing = Boolean(none) && !found && typed().includes(answered); // more letters find no more, others may
    none?.classList.toggle('tw-hidden', !nothing);
    for (const el of [searchRow, startRow]) el.querySelector('.jump-words')!.textContent = words();
    searchRow.classList.toggle('tw-hidden', !searchable(words()));
    separator.classList.toggle('tw-hidden', nothing || !searchable(words()));
    startRow.classList.toggle('tw-hidden', !nothing);
  };
  onTaskPageChange(() => {
    if (!box.open) return;
    const was = rows()[picked];
    drawTask();
    drawEnd();
    pickAgain(was);
  });

  const ask = async () => {
    const q = words();
    const question = ++asked;
    let html: string | null = null;
    try {
      const page = taskPage();
      const params = new URLSearchParams(q ? {q} : page ? {task: `${page.repoId}/${page.index}`} : {}); // its own group stands in for its row
      const resp = await GET(params.size ? `${box.getAttribute('data-url')}?${params}` : box.getAttribute('data-url')!);
      if (resp.ok) html = await resp.text();
    } catch {} // shown as the line below
    if (question !== asked) return;
    const was = rows()[picked];
    answered = q.toLowerCase();
    groups.innerHTML = html ?? ''; // drawn by the server, every title escaped
    const own = drawOwn();
    newTask.classList.toggle('tw-hidden', (html !== null || own) && !newTaskFits()); // kept when the answer failed
    failed.classList.toggle('tw-hidden', html !== null);
    drawEnd();
    const enter = html === null ? null : entered; // no answer, nothing to open: the line says so
    due = false;
    entered = null;
    if (moved && !enter) pickAgain(was);
    else pick(0); // the row that searches conversations outlives an answer, so it gives way to a name found
    const first = rows()[picked];
    if (enter && first) enter(first);
  };

  const close = () => { // at once, not on the dialog's close event, which comes a moment later: Mod+K twice is a new opening
    if (!box.open) return;
    clearTimeout(timer);
    asked++; // an answer on its way is for a box that's gone
    wished++;
    due = false;
    entered = null;
    const to = back;
    back = null;
    box.close();
    to?.focus({preventScroll: true});
  };
  const open = () => {
    if (box.open) return;
    back = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : null;
    input.value = '';
    moved = false;
    notKept.classList.add('tw-hidden');
    newTask.classList.remove('tw-hidden');
    drawOwn();
    drawEnd();
    box.showModal();
    input.focus();
    pick(0); // New task, at once; the rest when the answer comes
    ask();
  };

  const startHere = (text = '') => { // New task on Home is its prompt box, right there
    if (!document.querySelector('#agents-home-text')) return false;
    back = null;
    close();
    focusComposer(text);
    return true;
  };
  const leaveFor = (href: string) => {
    back = null;
    close();
    window.location.assign(href);
  };
  const takeWords = async (row: HTMLElement) => { // the words go to the task list's search or Home's prompt box, else they stay here
    const text = words();
    if (row === startRow) {
      if (startHere(text)) return;
      if (askComposer(text)) leaveFor(newTask.href);
      else notKept.classList.remove('tw-hidden');
      return;
    }
    const found = listSearch();
    const wish = ++wished;
    const search = found instanceof Promise ? await found : found; // a page that came without its list reads it first
    if (wish !== wished) return;
    if (search) {
      back = null;
      close();
      search(text);
    } else if (handOver('search', text)) {
      leaveFor(box.getAttribute('data-home')!);
    } else {
      notKept.classList.remove('tw-hidden');
    }
  };
  const showKeys = () => {
    close();
    openKeyList();
  };
  const go = (row: HTMLElement, newTab: boolean) => {
    const action = row.getAttribute('data-action');
    if (action) { // the page's own, after the box is gone: a question it asks shows then
      close();
      taskPage()?.actions().find((a) => a.id === action)?.run();
      return;
    }
    if (row === keysRow) {
      showKeys();
      return;
    }
    if (row === searchRow || row === startRow) {
      takeWords(row);
      return;
    }
    if (!(row instanceof HTMLAnchorElement)) return;
    if (newTab) {
      window.open(row.href, '_blank', 'noopener');
      return;
    }
    if (row.hasAttribute('data-new-task')) { // New task, or New task in a repo: Home's prompt box takes the cursor
      if (row === newTask && startHere()) return;
      askComposer();
    }
    leaveFor(row.href);
  };

  // whether the answer on its way leaves this row where it is: New task and the page's own rows stand above it
  const stays = (row: HTMLElement) => row === newTask && newTaskFits() || row === keysRow || row.hasAttribute('data-action');

  const stop = (e: Event) => e.stopPropagation(); // the page's document handlers get nothing pressed in the box
  box.addEventListener('keyup', stop);
  box.addEventListener('keypress', stop);
  box.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.isComposing) return;
    if (jumpKey(e) || e.key === 'Escape') {
      e.preventDefault();
      close();
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      input.focus();
      moved = true;
      entered = null;
      pick(picked + (e.key === 'ArrowDown' ? 1 : -1));
    } else if (e.key === 'Enter' && !e.shiftKey && !e.altKey && e.target !== keysLink) {
      e.preventDefault();
      const row = rows()[picked];
      const newTab = e.ctrlKey || e.metaKey;
      entered = null; // a later Enter counts, not both
      if (due && !moved && !(row && stays(row))) entered = (first) => go(first, newTab);
      else if (row) go(row, newTab);
    }
  });
  input.addEventListener('input', () => {
    clearTimeout(timer);
    asked++; // an answer on its way is for words no longer there
    wished++;
    moved = false;
    due = true;
    entered = null;
    notKept.classList.add('tw-hidden');
    // the page's actions and the list of keys narrow at once: Enter must never open one the words left behind. New task is
    // back, and picked, as soon as its name holds what is typed
    if (drawOwn() || newTaskFits()) newTask.classList.toggle('tw-hidden', !newTaskFits());
    drawEnd();
    pick(0);
    timer = setTimeout(ask, typingWait);
  });
  list.addEventListener('pointermove', (e) => {
    const row = (e.target as Element).closest<HTMLElement>('.jump-row');
    const index = row ? rows().indexOf(row) : -1;
    if (index < 0 || index === picked) return;
    moved = true;
    pick(index, false);
  });
  list.addEventListener('click', (e) => {
    const row = (e.target as Element).closest<HTMLElement>('.jump-row');
    if (!row || e.button !== 0 || row instanceof HTMLAnchorElement && (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey)) return; // a new tab is the link's own
    e.preventDefault();
    if (row === searchRow) e.stopPropagation(); // the drawer it opens would close on a click outside it
    go(row, false);
  });
  keysLink.addEventListener('click', showKeys);
  box.addEventListener('click', () => entered = null, {capture: true}); // a click is the newer wish, also one that opens a new tab
  box.addEventListener('click', (e) => {
    if (e.target === box) close(); // the backdrop: the box has no padding of its own
  });
  return {open, close};
}
