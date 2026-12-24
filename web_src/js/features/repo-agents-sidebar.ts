import {liveFragment, taskListedEvent} from './agents/live-fragment.ts';
import {GET, POST} from '../modules/fetch.ts';
import {initTaskActions, renameTexts} from './agents/task-rename.ts';
import {initTaskMenu} from './agents/task-menu.ts';
import {showErrorToast} from '../modules/toast.ts';
import {onPinned, tellPinned} from './agents/task-actions.ts';
import {agentsSidebar, agentsSidebarRoom} from './side-width.ts';
import {initDrawer, initSideResize} from './side-resize.ts';
import {touchScreen} from './agents/enter-sends.ts';
import {focusComposer} from './agents/compose.ts';
import {initListLayout} from './agents/list-layout.ts';
import {takeHandOver} from './agents/hand-over.ts';
import {forgetSearch, keepFor, keepHere, keptSearch, refineHere, setListSearch} from './agents/list-search.ts';
import {projectMadeEvent} from './agents/new-project.ts';
import {initRepoSetup, markTile, repoMarkEvent, type RepoMark} from './agents/repo-setup.ts';

const wideScreen = matchMedia('(min-width: 768px)'); // narrower, the list is a drawer, as in agents.css

// The AI workspace's sidebar (templates/repo/agents/sidebar.tmpl), the doer's tasks and repos: its rows follow the
// tasks live, rename in place and delete from their menu, a repo opens to its parts and tasks, the search box filters
// the rows by title and asks for the doer's other matches and the tasks where the words were said, a repo's "+" sets up
// its links, a drag or Customize puts its sections, pinned tasks, repos and their links in the doer's order, its handle resizes or hides it, and on narrow screens it opens as a drawer.
export function initRepoAgentsSidebar() {
  const sidebar = document.querySelector<HTMLElement>('#agent-sidebar');
  if (!sidebar) return;
  const rows = sidebar.querySelector<HTMLElement>('.agent-sidebar-rows')!;
  const matches = sidebar.querySelector<HTMLElement>('.agent-sidebar-matches')!;
  const search = sidebar.querySelector<HTMLInputElement>('.agent-sidebar-search input')!;
  const noMatch = sidebar.querySelector<HTMLElement>('.agent-sidebar-no-match')!;
  let layout: ReturnType<typeof initListLayout> | undefined;
  const hitsShown = () => matches.querySelectorAll('.agent-sidebar-hit:not(.agent-sidebar-folded)').length;
  const showMoreLabel = (history: HTMLElement) => { // how many hits are left to show
    const more = history.querySelector<HTMLButtonElement>('.agent-sidebar-more-hits');
    if (!more) return;
    const left = Number(more.getAttribute('data-total')) - hitsShown();
    more.textContent = more.getAttribute('data-label')!.replace('%d', () => String(Math.max(left, 1)));
  };

  const markActive = () => { // the hit of the task this page shows
    for (const hit of matches.querySelectorAll<HTMLElement>('.agent-sidebar-hit')) {
      hit.classList.remove('active');
      hit.removeAttribute('aria-current');
      if (hit.getAttribute('data-task') !== window.location.pathname) continue;
      hit.classList.add('active');
      hit.setAttribute('aria-current', 'page');
    }
  };

  const filter = () => {
    const query = search.value.trim().toLowerCase();
    layout?.search(Boolean(query));
    const matchesTitle = (task: HTMLElement) => !query || task.getAttribute('data-title')!.toLowerCase().includes(query);
    const listed = new Set<string>();
    let shown = 0;
    for (const task of rows.querySelectorAll<HTMLElement>('.agent-sidebar-task')) {
      const match = matchesTitle(task);
      task.classList.toggle('tw-hidden', !match);
      if (match) {
        listed.add(task.getAttribute('href')!);
        shown++;
      }
    }
    for (const task of matches.querySelectorAll<HTMLElement>('.agent-sidebar-task')) { // the server's, past the listed ones
      const match = Boolean(query) && !listed.has(task.getAttribute('href')!);
      task.classList.toggle('tw-hidden', !match);
      if (match) {
        listed.add(task.getAttribute('href')!);
        shown++;
      }
    }
    for (const fold of rows.querySelectorAll('.agent-sidebar-fold')) { // a search shows folded sections' results too
      fold.setAttribute('aria-expanded', String(Boolean(query) || !fold.closest('.agent-sidebar-section')!.classList.contains('folded')));
    }
    for (const group of sidebar.querySelectorAll<HTMLElement>('.agent-sidebar-group')) {
      group.classList.toggle('tw-hidden', Boolean(query) && !group.querySelector('.agent-sidebar-task:not(.tw-hidden)'));
    }
    for (const repo of rows.querySelectorAll<HTMLElement>('.agent-sidebar-repo-group')) { // a repo shows while its name or a task of it matches
      const name = repo.querySelector('.agent-sidebar-repo-name')!.textContent.toLowerCase();
      repo.classList.toggle('tw-hidden', Boolean(query) && !name.includes(query) && !repo.querySelector('.agent-sidebar-task:not(.tw-hidden)'));
    }
    for (const section of rows.querySelectorAll('.agent-sidebar-section:not(.agent-sidebar-group)')) { // projects and repositories
      const listShown = Boolean(section.querySelector('.agent-sidebar-repo-group:not(.tw-hidden)'));
      for (const el of section.querySelectorAll<HTMLElement>(':scope > :is(.agent-sidebar-head, .agent-sidebar-more, .agent-sidebar-empty)')) { // a list's links and notes wait while it shows results
        el.classList.toggle('tw-hidden', Boolean(query) && !(listShown && el.matches('.agent-sidebar-head')));
      }
    }
    rows.querySelector(':scope > .agent-sidebar-new-links')?.classList.toggle('tw-hidden', Boolean(query));
    const history = matches.querySelector<HTMLElement>('.agent-sidebar-history'); // tasks found by what was said, those listed by title left out
    if (history) {
      let hits = 0;
      for (const hit of history.querySelectorAll<HTMLElement>('.agent-sidebar-hit')) {
        const dup = listed.has(hit.getAttribute('data-task')!);
        hit.classList.toggle('tw-hidden', dup);
        if (!dup && !hit.classList.contains('agent-sidebar-folded')) hits++;
      }
      shown += hits;
      const none = history.querySelector<HTMLElement>('.agent-sidebar-history-none');
      none?.classList.toggle('tw-hidden', shown > 0);
      history.classList.toggle('tw-hidden', !query || (!hits && !history.querySelector('.agent-sidebar-history-wait') && (!none || shown > 0)));
      showMoreLabel(history);
    }
    noMatch.classList.toggle('tw-hidden', !query || shown > 0 || Boolean(history));
  };

  // a hit's click keeps the search for the task's page and for Back to this one, which show the same hits unfolded
  let kept = keptSearch();

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  let searchSeq = 0;
  let searching: AbortController | undefined;
  const showMore = async (more: HTMLButtonElement) => { // the first answer's folded hits, then the next page; false when nothing came
    const folded = matches.querySelectorAll('.agent-sidebar-folded');
    if (folded.length) {
      for (const el of folded) el.classList.remove('agent-sidebar-folded');
      if (more.getAttribute('data-next') === '0') more.remove();
      filter();
      return true;
    }
    more.disabled = true;
    const url = new URL(sidebar.getAttribute('data-search-url')!, window.location.href);
    url.searchParams.set('q', search.value.trim());
    url.searchParams.set('skip', more.getAttribute('data-next')!);
    const seq = searchSeq;
    try {
      const resp = await GET(url.href);
      if (!resp.ok || seq !== searchSeq) return false;
      more.insertAdjacentHTML('beforebegin', await resp.text()); // inside the history group, which the button closes
      more.remove();
      markActive();
      filter();
      return true;
    } catch {
      more.disabled = false;
      return false;
    }
  };
  const askServer = () => { // the doer's tasks of every repo past those the list holds, and those found by what was said
    clearTimeout(searchTimer);
    searching?.abort();
    const query = search.value.trim();
    const seq = ++searchSeq;
    if (!query) {
      matches.replaceChildren();
      return;
    }
    searchTimer = setTimeout(async () => {
      const url = new URL(sidebar.getAttribute('data-search-url')!, window.location.href);
      url.searchParams.set('q', query);
      searching = new AbortController();
      try {
        const resp = await GET(url.href, {signal: searching.signal});
        if (!resp.ok || seq !== searchSeq) return;
        matches.innerHTML = await resp.text();
        markActive();
        filter();
        if (kept?.q === query) { // back on the page a hit opened: as many hits show again, later pages too
          const want = kept.shown;
          kept = null;
          const nextMore = () => matches.querySelector<HTMLButtonElement>('.agent-sidebar-more-hits');
          let more = nextMore();
          while (more && hitsShown() < want && await showMore(more)) more = nextMore();
        }
      } catch {
        // the listed rows still filter
      }
    }, 250);
  };
  search.addEventListener('input', () => {
    if (search.value.trim()) refineHere(search.value.trim());
    else forgetSearch();
    filter();
    askServer();
  });
  matches.addEventListener('click', async (e) => {
    const target = e.target as Element;
    const hit = target.closest<HTMLAnchorElement>('.agent-sidebar-hit');
    if (hit) {
      const now = {q: search.value.trim(), shown: hitsShown()};
      keepHere(now);
      keepFor(hit.getAttribute('data-task')!, now);
      return;
    }
    const more = target.closest<HTMLButtonElement>('.agent-sidebar-more-hits');
    if (more) await showMore(more);
  });
  const searchFor = (words: string) => {
    search.value = words;
    filter();
    askServer();
  };
  if (kept) {
    keepHere({q: kept.q, shown: kept.shown});
    searchFor(kept.q);
  }

  const newTask = sidebar.querySelector<HTMLAnchorElement>('.agent-sidebar-new')!;
  newTask.addEventListener('click', (e) => { // on its own page New task is the composer right there
    if (newTask.getAttribute('aria-current') !== 'page' || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    if (focusComposer()) e.preventDefault();
  });
  let setupMorphed = () => {};
  const refresh = liveFragment(rows, () => sidebar.getAttribute('data-url')!, ['agent-tasks'], (focused) => { // a refresh drops the filter's classes
    filter();
    setupMorphed();
    layout?.morphed(focused);
  });
  setupMorphed = initRepoSetup(sidebar, rows, refresh);
  layout = initListLayout(sidebar, rows, refresh);
  layout.search(Boolean(search.value.trim())); // a search kept from the page before
  window.addEventListener(repoMarkEvent, (e) => { // the box naming the page's repo, outside every refresh, takes a new colour or icon
    const mark = (e as CustomEvent<RepoMark>).detail;
    for (const box of document.querySelectorAll('.agent-where[data-repo-id]')) {
      const tile = box.querySelector('.repo-tile');
      if (tile && box.getAttribute('data-repo-id') === mark.repo) markTile(tile, mark);
    }
  });
  window.addEventListener(projectMadeEvent, () => refresh(true));
  window.addEventListener(taskListedEvent, () => refresh()); // the lists hear of a task's changes only when it is the reader's own
  let saving: Promise<Response> | undefined;
  const saveAfter = async (before: Promise<Response> | undefined, url: string, data: URLSearchParams) => {
    try {
      await before;
    } catch {} // the click before tells of its own failure
    return POST(url, {data});
  };
  rows.addEventListener('click', async (e) => {
    const target = e.target as Element;
    const head = target.closest<HTMLElement>('.agent-sidebar-section > .agent-sidebar-head');
    if (head && !sidebar.classList.contains('searching') && !(e.detail === 0 && target.closest('.agent-sidebar-grip'))) { // while searching every section shows its results
      const fold = head.querySelector<HTMLButtonElement>('.agent-sidebar-fold')!;
      const folded = !head.parentElement!.classList.contains('folded');
      fold.setAttribute('aria-expanded', String(!folded));
      fold.querySelector('.agent-sidebar-chev')!.textContent = folded ? '▶' : '▼';
      head.parentElement!.classList.toggle('folded', folded);
      const body = new URLSearchParams({section: head.parentElement!.getAttribute('data-section')!, folded: String(folded)});
      const saved = saveAfter(saving, sidebar.getAttribute('data-fold-url')!, body); // the session keeps them all in one value
      saving = saved;
      if ((await saved).ok) await refresh(true);
      return;
    }
    const line = target.closest<HTMLElement>('.agent-sidebar-repo-line');
    if (line && !target.closest('.agent-sidebar-repo-tile') && !(e.detail === 0 && target.closest('.agent-sidebar-grip'))) { // the tile opens the popup instead, and Enter on the dots does nothing
      const repo = line.querySelector<HTMLButtonElement>('button.agent-sidebar-repo')!;
      const open = repo.getAttribute('aria-expanded') !== 'true';
      repo.setAttribute('aria-expanded', String(open));
      line.querySelector('.agent-sidebar-chev')!.textContent = open ? '▼' : '▶';
      if (!open) { // what it showed goes at once; an opened one shows with the refresh
        for (const el of line.parentElement!.querySelectorAll(':scope > :not(.agent-sidebar-repo-line)')) el.remove();
      }
      if (repo.hasAttribute('data-forced')) sidebar.setAttribute('data-url', sidebar.getAttribute('data-url')!.replace('&opened=1', '')); // by hand from here on, as every other repo
      const body = new URLSearchParams({open: String(open)});
      const saved = saveAfter(saving, repo.getAttribute('data-open-url')!, body); // one at a time: the server keeps them all in one value
      saving = saved;
      if ((await saved).ok) await refresh(true);
    }
  });
  initTaskActions(sidebar, '.agent-sidebar-task', (row) => row.querySelector<HTMLElement>('.agent-sidebar-name')!, renameTexts(sidebar), {
    deleted: (row) => {
      if (row.getAttribute('aria-current') === 'page') { // the page shows the task that's gone
        window.location.assign(newTask.href);
        return;
      }
      (row.closest('.agent-sidebar-pinned') ?? row).remove();
      refresh(true);
    },
    closed: () => refresh(true), // a completed or archived task the page shows stays listed
    pinned: tellPinned, // to the task's page too
  });
  onPinned(() => refresh(true));
  const notNow = async (row: HTMLElement) => { // a shared pipeline update goes until a newer version is offered
    const resp = await POST(row.getAttribute('data-dismiss-url')!);
    if (!resp.ok) {
      showErrorToast(sidebar.getAttribute('data-command-failed')!);
      return;
    }
    row.remove();
    refresh(true);
  };
  initTaskMenu(sidebar, '.agent-sidebar-update', (row) => [{label: sidebar.getAttribute('data-not-now')!, icon: 'octicon-x', run: () => { notNow(row) }}]);

  const toggle = document.querySelector<HTMLButtonElement>('.agent-sidebar-toggle');
  const workspace = sidebar.closest<HTMLElement>('.agent-workspace');
  const handle = workspace?.querySelector<HTMLElement>('.agent-sidebar-resize');
  if (!toggle || !workspace || !handle) return;
  const size = initSideResize({ // agentsSidebar's keys are also read before the first paint in workspace_start.tmpl
    ...agentsSidebar, workspace, handle, toggle, side: 'left', cssVar: '--agent-sidebar-width', collapsedClass: 'sidebar-collapsed',
    resizingClass: 'sidebar-resizing', room: () => agentsSidebarRoom(workspace.clientWidth),
  });
  new ResizeObserver(size.apply).observe(workspace);
  const drawer = initDrawer(sidebar, toggle, () => (touchScreen ? null : search)); // on a phone the keyboard would cover the list
  toggle.addEventListener('click', () => { // on a wide screen it only shows while the list is hidden
    if (wideScreen.matches) {
      size.setCollapsed(false);
      search.focus();
    } else {
      drawer.setOpen(!drawer.isOpen());
    }
  });
  const openSearch = () => {
    if (wideScreen.matches) size.setCollapsed(false);
    else drawer.setOpen(true);
    if (wideScreen.matches || !touchScreen) search.focus(); // the drawer may have been open already
  };
  const takeSearch = (words: string) => { // the jump box's Search conversations, in place of what was kept
    kept = null;
    forgetSearch();
    keepHere({q: words, shown: 0});
    searchFor(words);
    openSearch();
  };
  const handed = takeHandOver('search'); // from a page without the list
  if (handed) takeSearch(handed);
  setListSearch(takeSearch);
  wideScreen.addEventListener('change', () => drawer.setOpen(false)); // a drawer left open would come back with the narrow screen
  sidebar.querySelector('.agent-sidebar-collapse')!.addEventListener('click', () => {
    if (wideScreen.matches) {
      size.setCollapsed(true);
      return;
    }
    drawer.close();
  });
}
