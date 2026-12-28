// The task list's search as it goes from page to page (repo-agents-sidebar.ts): to the task a hit opens and back to the
// page it was opened from. The words stay in the tab's storage, never in an address or the browser's history.
export type KeptSearch = {q: string, shown: number}; // shown: how many hits were unfolded

const forTask = 'agent-sidebar-search'; // for the page a hit opens
const forEntries = 'agent-sidebar-searches'; // by entry of the tab's history, which holds only the number
const keptEntries = 20;

function read<T>(key: string): T | null {
  try {
    return JSON.parse(sessionStorage.getItem(key) ?? 'null');
  } catch {
    return null;
  }
}
function store(key: string, value: unknown) {
  try {
    if (value) sessionStorage.setItem(key, JSON.stringify(value));
    else sessionStorage.removeItem(key);
  } catch {} // the search just isn't kept
}

type Entry = KeptSearch & {id: number};
const entries = () => read<Entry[]>(forEntries) ?? [];
const here = (): number | undefined => window.history.state?.agentSearch;

// keepHere keeps the search with this page's entry in the tab's history, for Back and a reload
export function keepHere(search: KeptSearch | null) {
  const id = here() ?? Date.now();
  const others = entries().filter((entry) => entry.id !== id);
  store(forEntries, search ? [...others, {...search, id}].slice(-keptEntries) : others);
  if (search && !here()) window.history.replaceState({...window.history.state, agentSearch: id}, '');
}

// refineHere follows the words typed on a page that shows a kept search, so a reload doesn't bring the old ones back
export function refineHere(q: string) {
  if (here()) keepHere({q, shown: 0});
}

export const keepFor = (path: string, search: KeptSearch) => store(forTask, {...search, path});

export function forgetSearch() {
  store(forTask, null);
  keepHere(null);
}

// keptSearch is the search this page shows again; a link to the page starts without its entry's, which Chromium leaves
// there when it was open already
export function keptSearch(): KeptSearch | null {
  const [arrival] = performance.getEntriesByType('navigation') as PerformanceNavigationTiming[];
  if (arrival.type === 'navigate' && here()) keepHere(null);
  const own = entries().find((entry) => entry.id === here());
  const opened = read<KeptSearch & {path: string}>(forTask);
  if (own || opened?.path !== window.location.pathname) return own ?? null;
  store(forTask, null); // by the page it was for: its entry keeps it from here on
  return opened;
}

// what searches the page's own task list: null on a page without one, and from a page whose list can't be read
export type ListSearch = (words: string) => void;
let list: (() => ListSearch | null | Promise<ListSearch | null>) | null = null;
export const setListSearch = (find: typeof list) => { list = find };
export const listSearch = () => list?.() ?? null;
