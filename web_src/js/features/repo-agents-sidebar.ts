import {liveFragment} from './agents/live-fragment.ts';
import {GET, POST} from '../modules/fetch.ts';
import {initTaskActions, renameTexts} from './agents/task-rename.ts';
import {agentsSidebar, agentsSidebarRoom} from './side-width.ts';
import {initDrawer, initSideResize} from './side-resize.ts';
import {isMac, keySymbols} from '../utils.ts';

const wideScreen = matchMedia('(min-width: 768px)'); // narrower, the list is a drawer, as in agents.css
const composerSelector = '#agent-start-text, #agents-home-text'; // the AI tab's and Home's prompt boxes

// The AI workspace's sidebar (templates/repo/agents/sidebar.tmpl), the doer's tasks and repos: its rows follow the
// tasks live, rename in place and delete from their menu, a repo opens to its parts and tasks, the search box filters
// the rows by title and asks for the doer's other matches, its handle resizes or hides it, and on narrow screens it
// opens as a drawer.
export function initRepoAgentsSidebar() {
  const sidebar = document.querySelector<HTMLElement>('#agent-sidebar');
  if (!sidebar) return;
  const rows = sidebar.querySelector<HTMLElement>('.agent-sidebar-rows')!;
  const matches = sidebar.querySelector<HTMLElement>('.agent-sidebar-matches')!;
  const search = sidebar.querySelector<HTMLInputElement>('.agent-sidebar-search input')!;
  const noMatch = sidebar.querySelector<HTMLElement>('.agent-sidebar-no-match')!;
  let narrowed = sidebar.hasAttribute('data-only'); // the list holds the page's repo alone
  const withScope = (url: string) => (narrowed ? `${url}&only=1` : url);

  const filter = () => {
    const query = search.value.trim().toLowerCase();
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
      if (match) shown++;
    }
    for (const group of sidebar.querySelectorAll<HTMLElement>('.agent-sidebar-group')) {
      group.classList.toggle('tw-hidden', !group.querySelector('.agent-sidebar-task:not(.tw-hidden)'));
    }
    for (const repo of rows.querySelectorAll<HTMLElement>('.agent-sidebar-repo-group')) { // a repo shows while its name or a task of it matches
      const name = repo.querySelector('.agent-sidebar-repo-name')!.textContent.toLowerCase();
      repo.classList.toggle('tw-hidden', Boolean(query) && !name.includes(query) && !repo.querySelector('.agent-sidebar-task:not(.tw-hidden)'));
    }
    noMatch.classList.toggle('tw-hidden', !query || shown > 0);
  };

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  let searchSeq = 0;
  const askServer = () => { // the doer's tasks of every repo, or the narrowed one, past those the list holds
    clearTimeout(searchTimer);
    const query = search.value.trim();
    const seq = ++searchSeq;
    if (!query) {
      matches.replaceChildren();
      return;
    }
    searchTimer = setTimeout(async () => {
      const url = new URL(sidebar.getAttribute('data-search-url')!, window.location.href);
      url.searchParams.set('q', query);
      if (narrowed) url.searchParams.set('only', '1');
      try {
        const resp = await GET(url.href);
        if (!resp.ok || seq !== searchSeq) return;
        matches.innerHTML = await resp.text();
        filter();
      } catch {
        // the listed rows still filter
      }
    }, 250);
  };
  search.addEventListener('input', () => {
    filter();
    askServer();
  });
  search.addEventListener('keydown', (e) => { // Enter in one repo's list searches all its tasks; every repo's list shows its matches already
    if (!narrowed || e.key !== 'Enter' || e.isComposing || !search.value.trim()) return;
    e.preventDefault();
    const url = new URL(search.closest('[data-all-url]')!.getAttribute('data-all-url')!, window.location.href);
    url.searchParams.set('q', search.value.trim());
    window.location.assign(url.href);
  });

  // Ctrl+K, or ⌘K on a Mac, starts a new task: the composer when the page has it, else the page that has it
  const newTask = sidebar.querySelector<HTMLAnchorElement>('.agent-sidebar-new')!;
  const focusComposer = () => {
    const composer = document.querySelector<HTMLTextAreaElement>(composerSelector);
    if (!composer) return false;
    if (!wideScreen.matches) sidebar.querySelector<HTMLButtonElement>('.agent-sidebar-collapse')!.click(); // the drawer would cover it
    composer.focus();
    return true;
  };
  const hint = newTask.querySelector<HTMLElement>('.agent-sidebar-kbd')!;
  hint.textContent = isMac ? `${keySymbols.Mod}K` : `${keySymbols.Mod}+K`;
  hint.hidden = false;
  document.addEventListener('keydown', (e) => {
    if (e.isComposing || e.altKey || e.shiftKey || !(isMac ? e.metaKey : e.ctrlKey) || e.code !== 'KeyK') return;
    const target = e.target as HTMLElement;
    if (target.matches('input, textarea, select') || target.isContentEditable) return; // editors keep their own Mod+K
    e.preventDefault();
    if (!focusComposer()) window.location.assign(newTask.href);
  });
  newTask.addEventListener('click', (e) => { // on its own page New task is the composer right there
    if (newTask.getAttribute('aria-current') !== 'page' || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    if (focusComposer()) e.preventDefault();
  });
  const refresh = liveFragment(rows, () => withScope(sidebar.getAttribute('data-url')!), ['agent-tasks'], filter); // a refresh drops the filter's classes
  rows.addEventListener('click', async (e) => {
    const showAll = (e.target as Element).closest<HTMLButtonElement>('.agent-sidebar-show-all');
    const repo = (e.target as Element).closest<HTMLButtonElement>('button.agent-sidebar-repo');
    if (showAll) {
      showAll.disabled = true;
      if (!(await POST(showAll.getAttribute('data-url')!)).ok) {
        showAll.disabled = false;
        return;
      }
      narrowed = false;
      newTask.href = newTask.getAttribute('data-all-href')!;
      await refresh(true);
      askServer();
    } else if (repo) {
      const open = repo.getAttribute('aria-expanded') !== 'true';
      repo.setAttribute('aria-expanded', String(open));
      repo.querySelector('.agent-sidebar-chev')!.textContent = open ? '▼' : '▶';
      if (!open) { // what it showed goes at once; an opened one shows with the refresh
        for (const el of repo.parentElement!.querySelectorAll(':scope > :not(.agent-sidebar-repo)')) el.remove();
      }
      const body = new URLSearchParams({open: String(open)});
      if ((await POST(repo.getAttribute('data-open-url')!, {data: body})).ok) await refresh(true);
    }
  });
  initTaskActions(sidebar, '.agent-sidebar-task', (row) => row.querySelector<HTMLElement>('.agent-sidebar-name')!, renameTexts(sidebar), {
    deleted: (row) => {
      if (row.getAttribute('aria-current') === 'page') { // the page shows the task that's gone
        window.location.assign(newTask.href);
        return;
      }
      row.remove();
      refresh(true);
    },
    closed: () => refresh(true), // a completed or archived task the page shows stays listed
    pinned: () => refresh(true),
  });

  const toggle = document.querySelector<HTMLButtonElement>('.agent-sidebar-toggle');
  const workspace = sidebar.closest<HTMLElement>('.agent-workspace');
  const handle = workspace?.querySelector<HTMLElement>('.agent-sidebar-resize');
  if (!toggle || !workspace || !handle) return;
  const size = initSideResize({ // agentsSidebar's keys are also read before the first paint in workspace_start.tmpl
    ...agentsSidebar, workspace, handle, toggle, side: 'left', cssVar: '--agent-sidebar-width', collapsedClass: 'sidebar-collapsed',
    resizingClass: 'sidebar-resizing', room: () => agentsSidebarRoom(workspace.clientWidth),
  });
  new ResizeObserver(size.apply).observe(workspace);
  const drawer = initDrawer(sidebar, toggle, () => search);
  toggle.addEventListener('click', () => { // on a wide screen it only shows while the list is hidden
    if (wideScreen.matches) {
      size.setCollapsed(false);
      search.focus();
    } else {
      drawer.setOpen(!drawer.isOpen());
    }
  });
  wideScreen.addEventListener('change', () => drawer.setOpen(false)); // a drawer left open would come back with the narrow screen
  sidebar.querySelector('.agent-sidebar-collapse')!.addEventListener('click', () => {
    if (wideScreen.matches) {
      size.setCollapsed(true);
      return;
    }
    drawer.close();
  });
}
