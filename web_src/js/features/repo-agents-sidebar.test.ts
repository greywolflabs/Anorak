import {GET, POST} from '../modules/fetch.ts';
import {listSearch, setListSearch, type ListSearch} from './agents/list-search.ts';
import {initRepoAgentsSidebar} from './repo-agents-sidebar.ts';
import {localUserSettings} from '../modules/user-settings.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('./agents/live-fragment.ts', () => ({liveFragment: () => vi.fn(), taskListedEvent: 'agent-task-listed'}));
vi.mock('./agents/list-layout.ts', () => ({initListLayout: () => ({search: vi.fn(), morphed: vi.fn()})}));

const key = 'agent-sidebar-search';
const handedOver = 'anorak-hand-over';
const hand = (words: string, at = Date.now()) => sessionStorage.setItem(handedOver, JSON.stringify({to: 'search', words, at}));
const hit = (n: number, folded = false) => `<a class="agent-sidebar-hit${folded ? ' agent-sidebar-folded' : ''}" href="#hit-${n}" data-task="/a/b/agents/${n}">Hit ${n}</a>`;
const hitsHtml = `<div class="agent-sidebar-history">${hit(1)}${hit(2, true)}<button class="agent-sidebar-more-hits" data-total="2" data-next="0" data-label="Show %d more"></button></div>`;
const search = () => document.querySelector<HTMLInputElement>('.agent-sidebar-search input')!;
const sidebar = () => document.querySelector<HTMLElement>('#agent-sidebar')!;
const asked = () => vi.mocked(GET).mock.calls.map(([url]) => new URL(url).searchParams.get('q'));
const hits = () => Array.from(document.querySelectorAll('.agent-sidebar-hit:not(.agent-sidebar-folded)'), (el) => el.textContent);

const listHtml = `<aside id="agent-sidebar" data-url="/rows" data-search-url="/search"><a class="agent-sidebar-new"></a><button class="agent-sidebar-collapse"></button>
    <label class="agent-sidebar-search"><input type="search"></label><button class="agent-sidebar-focus"><span class="agent-sidebar-focus-none"></span><span class="agent-sidebar-focus-mark"></span><span class="agent-sidebar-focus-more"></span></button>
    <div id="agent-focus"><input><button class="agent-focus-setup"></button><div class="agent-focus-body"></div></div><p class="agent-sidebar-said"></p>
    <div class="agent-sidebar-rows"><a class="agent-sidebar-task" href="#t" data-title="Fix login"><span class="agent-sidebar-name">Fix login</span></a></div>
    <div id="agent-setup" hidden></div><div class="agent-sidebar-matches"></div><p class="agent-sidebar-no-match"></p></aside>`;

function mount(home = true, arrival = 'reload') {
  vi.spyOn(performance, 'getEntriesByType').mockReturnValue([{type: arrival} as PerformanceNavigationTiming]);
  document.body.innerHTML = `<div class="agent-workspace">${listHtml}
    <div class="agent-sidebar-resize"></div><button class="agent-list-tab"></button><button class="agent-sidebar-toggle"></button>${home ? '<textarea id="agents-home-text"></textarea>' : ''}</div>`;
  initRepoAgentsSidebar();
}

beforeEach(() => {
  vi.mocked(GET).mockReset();
  vi.mocked(GET).mockImplementation(() => Promise.resolve(new Response(hitsHtml)));
  sessionStorage.clear();
  window.history.replaceState(null, '');
  localUserSettings.setBoolean('agents-sidebar-collapsed', false);
});
afterEach(() => {
  vi.restoreAllMocks();
  setListSearch(null);
  document.body.replaceChildren();
  window.history.replaceState(null, '');
});

const wide = matchMedia('(min-width: 768px)').matches;
const isOpen = () => (wide ? !document.querySelector('.agent-workspace')!.classList.contains('sidebar-collapsed') : sidebar().classList.contains('open'));

test('words from the jump box open the list, fill its search and ask, in place of an older kept search', async () => {
  sessionStorage.setItem(key, JSON.stringify({q: 'login', shown: 2, path: window.location.pathname}));
  mount();
  expect(search().value).toBe('login');
  if (wide) document.querySelector<HTMLElement>('.agent-sidebar-collapse')!.click();
  expect(isOpen()).toBe(false);
  (listSearch() as ListSearch)('kubernetes');
  expect(isOpen()).toBe(true);
  expect([search().value, document.activeElement]).toEqual(['kubernetes', search()]);
  expect(document.querySelector('.agent-sidebar-task')!.classList.contains('tw-hidden')).toBe(true); // titles narrow at once
  await vi.waitFor(() => expect(hits()).toEqual(['Hit 1'])); // the older one's second hit stays folded
  expect(asked()).toEqual(['kubernetes']);
  expect(sessionStorage.getItem(key)).toBeNull();
});

test('words brought from another page are read once, and an old hand-over is dropped', async () => {
  localUserSettings.setBoolean('agents-sidebar-collapsed', true);
  hand('kubernetes');
  mount(false); // not Home yet
  expect(search().value).toBe('');
  window.history.replaceState({agentSearch: 5, other: 1}, ''); // Home's entry already shows an older one
  sessionStorage.setItem('agent-sidebar-searches', JSON.stringify([{id: 5, q: 'older', shown: 2}]));
  mount();
  expect([search().value, document.activeElement, isOpen()]).toEqual(['kubernetes', search(), true]);
  expect(sessionStorage.getItem(handedOver)).toBeNull();
  expect(window.history.state).toEqual({agentSearch: 5, other: 1}); // never the words
  await vi.waitFor(() => expect(hits()).toEqual(['Hit 1']));
  mount(); // a reload
  expect(search().value).toBe('kubernetes');

  mount(true, 'navigate'); // the AI button, on the same entry or a new one
  expect(search().value).toBe('');
  hand('old', Date.now() - 60_000);
  mount();
  expect(search().value).toBe('');
  expect(sessionStorage.getItem(handedOver)).toBeNull();
});

test('the page a hit opens takes the search once: a reload keeps it, a later link to the page does not', () => {
  sessionStorage.setItem(key, JSON.stringify({q: 'login', shown: 1, path: window.location.pathname}));
  mount(false, 'navigate');
  expect(search().value).toBe('login');
  mount(false);
  expect(search().value).toBe('login');
  mount(false, 'navigate');
  expect(search().value).toBe('');
});

test('the page a hit was opened from shows the search again on Back, as many hits unfolded, until it is cleared', async () => {
  mount();
  (listSearch() as ListSearch)('kubernetes');
  await vi.waitFor(() => expect(hits()).toEqual(['Hit 1']));
  document.querySelector<HTMLElement>('.agent-sidebar-more-hits')!.click();
  await vi.waitFor(() => expect(hits()).toEqual(['Hit 1', 'Hit 2']));
  const open = document.querySelector<HTMLElement>('.agent-sidebar-hit')!;
  open.addEventListener('click', (e) => e.preventDefault());
  open.click();
  expect(JSON.parse(sessionStorage.getItem(key)!)).toEqual({q: 'kubernetes', shown: 2, path: '/a/b/agents/1'});
  mount();
  expect(search().value).toBe('kubernetes');
  await vi.waitFor(() => expect(hits()).toEqual(['Hit 1', 'Hit 2']));
  search().value = 'kubernetes ingress'; // refined, then reloaded
  search().dispatchEvent(new Event('input', {bubbles: true}));
  mount();
  expect(search().value).toBe('kubernetes ingress');
  search().value = '';
  search().dispatchEvent(new Event('input', {bubbles: true}));
  mount();
  expect(search().value).toBe('');
});

test('repositories opened one right after the other are saved one at a time', async () => {
  mount();
  document.querySelector('.agent-sidebar-rows')!.innerHTML = [1, 2].map((id) => `<div><div class="agent-sidebar-repo-line"><span class="agent-sidebar-chev"></span>
    <button type="button" class="agent-sidebar-repo" aria-expanded="false" data-open-url="/open/${id}"></button></div></div>`).join('');
  const answers: Array<(resp: Response) => void> = [];
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockImplementation(() => new Promise((resolve) => { answers.push(resolve) }));
  for (const repo of document.querySelectorAll<HTMLElement>('.agent-sidebar-repo')) repo.click();
  const saved = () => vi.mocked(POST).mock.calls.map(([url]) => url);
  await vi.waitFor(() => expect(saved()).toEqual(['/open/1']));
  answers[0](new Response(null, {status: 500})); // one that fails doesn't hold up the next
  await vi.waitFor(() => expect(saved()).toEqual(['/open/1', '/open/2']));
});

test('a section folds by its title, and the session remembers it', async () => {
  mount();
  sidebar().setAttribute('data-fold-url', '/fold');
  document.querySelector('.agent-sidebar-rows')!.innerHTML = `<div class="agent-sidebar-section" data-section="running"><div class="agent-sidebar-head">
    <button type="button" class="agent-sidebar-grip"></button><button type="button" class="agent-sidebar-fold" aria-expanded="true"><span class="agent-sidebar-chev">▼</span>Running</button></div></div>`;
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  const section = document.querySelector('.agent-sidebar-section')!;
  const fold = document.querySelector<HTMLElement>('.agent-sidebar-fold')!;
  fold.click();
  expect(section.classList.contains('folded')).toBe(true);
  expect(fold.getAttribute('aria-expanded')).toBe('false');
  expect(fold.textContent).toBe('▶Running');
  await vi.waitFor(() => expect(vi.mocked(POST)).toHaveBeenCalledWith('/fold', {data: new URLSearchParams({section: 'running', folded: 'true'})}));
  document.querySelector<HTMLElement>('.agent-sidebar-grip')!.click(); // Enter on the dots moves nothing and folds nothing
  expect(section.classList.contains('folded')).toBe(true);
  search().value = 'run';
  search().dispatchEvent(new Event('input', {bubbles: true}));
  expect(fold.getAttribute('aria-expanded')).toBe('true'); // its results show
  sidebar().classList.add('searching');
  fold.dispatchEvent(new MouseEvent('click', {bubbles: true, detail: 1}));
  expect(section.classList.contains('folded')).toBe(true);
  sidebar().classList.remove('searching');
  search().value = '';
  search().dispatchEvent(new Event('input', {bubbles: true}));
  expect(fold.getAttribute('aria-expanded')).toBe('false');
  fold.dispatchEvent(new MouseEvent('click', {bubbles: true, detail: 1}));
  expect(section.classList.contains('folded')).toBe(false);
});

test('Show all ends the focus and the button takes the keyboard focus', async () => {
  mount();
  document.querySelector('.agent-sidebar-focus')!.setAttribute('data-failed', 'failed');
  document.querySelector('.agent-sidebar-rows')!.insertAdjacentHTML('afterbegin', '<p class="agent-sidebar-elsewhere"><button type="button" data-focus-all>Show all</button></p>');
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  document.querySelector<HTMLElement>('[data-focus-all]')!.click();
  await vi.waitFor(() => expect(document.activeElement).toBe(document.querySelector('.agent-sidebar-focus')));
  expect((vi.mocked(POST).mock.calls[0][1]!.data as URLSearchParams).toString()).toBe('all=true');
});

test.runIf(wide)('hidden, the list leaves its tab on the edge, which takes the keyboard focus and shows the list again', () => {
  mount();
  const tab = document.querySelector<HTMLElement>('.agent-list-tab')!;
  document.querySelector<HTMLElement>('.agent-sidebar-collapse')!.click();
  expect([isOpen(), document.activeElement]).toEqual([false, tab]);
  tab.click();
  expect([isOpen(), document.activeElement]).toEqual([true, search()]);
});

const told = () => vi.mocked(POST).mock.calls.map(([url, init]) => `${url}?${(init!.data as URLSearchParams).toString()}`); // what the session heard
const roomy = () => { // a window wide enough for the list beside a page that is no AI page
  vi.spyOn(performance, 'getEntriesByType').mockReturnValue([{type: 'navigate'} as PerformanceNavigationTiming]);
  vi.spyOn(window, 'matchMedia').mockReturnValue({matches: true, addEventListener: vi.fn()} as unknown as MediaQueryList);
};

test.runIf(wide)('beside another page the list is read once it shows, and the session hears whether to send the next page with it', async () => {
  roomy();
  localUserSettings.setBoolean('agents-sidebar-collapsed', true);
  document.body.innerHTML = `<div class="agent-list-page sidebar-collapsed" data-shown="false" data-shown-url="/shown" data-whole-url="/whole">
    <aside class="agent-sidebar agent-list-shell"></aside><div class="agent-sidebar-resize"></div><button class="agent-list-tab"></button></div>`;
  const page = document.querySelector<HTMLElement>('.agent-list-page')!;
  const tab = document.querySelector<HTMLElement>('.agent-list-tab')!;
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  initRepoAgentsSidebar();
  expect([vi.mocked(GET).mock.calls, told()]).toEqual([[], []]); // hidden, as the session has it: nothing to read or say

  vi.mocked(GET).mockResolvedValueOnce(new Response(null, {status: 500}));
  tab.click();
  await vi.waitFor(() => expect(page.classList.contains('sidebar-collapsed')).toBe(true)); // the tab is back to ask again
  vi.mocked(GET).mockResolvedValueOnce(new Response(null, {status: 500}));
  expect(await listSearch()).toBeNull(); // the jump box finds no list to read: it hands its words to Home, as from a page without one
  expect(page.classList.contains('sidebar-collapsed')).toBe(true);
  vi.mocked(GET).mockResolvedValueOnce(new Response(listHtml));
  tab.click();
  await vi.waitFor(() => expect(document.activeElement).toBe(search()));
  expect(vi.mocked(GET).mock.calls.map(([url]) => url)).toEqual(['/whole', '/whole', '/whole']);
  expect([page.classList.contains('sidebar-collapsed'), document.querySelector('.agent-list-shell'), told()]).toEqual([false, null, ['/shown?shown=true']]);

  document.querySelector<HTMLElement>('.agent-sidebar-collapse')!.click();
  expect([document.activeElement, told()]).toEqual([tab, ['/shown?shown=true', '/shown?shown=false']]);
  (await listSearch())!('kubernetes'); // the jump box's search stays on the page
  await vi.waitFor(() => expect([search().value, document.activeElement]).toEqual(['kubernetes', search()]));
  expect([page.classList.contains('sidebar-collapsed'), told().length]).toEqual([false, 3]);
});

test.runIf(wide)('a list that came with the page starts as it is, and a hidden one tells the session once', async () => {
  roomy();
  const beside = (collapsed: boolean) => {
    document.body.innerHTML = `<div class="agent-list-page${collapsed ? ' sidebar-collapsed' : ''}" data-shown="true" data-shown-url="/shown">${listHtml}
      <div class="agent-sidebar-resize"></div><button class="agent-list-tab"></button></div>`;
    initRepoAgentsSidebar();
  };
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  beside(false);
  expect(vi.mocked(POST)).not.toHaveBeenCalled();
  (await listSearch())!('login');
  await vi.waitFor(() => expect(vi.mocked(GET).mock.calls.map(([url]) => new URL(url).pathname)).toEqual(['/search'])); // never the whole list
  expect(search().value).toBe('login');

  beside(true);
  expect(told()).toEqual(['/shown?shown=false']);
});

test('a repository\'s row menu focuses on it, takes it out or ends the focus, and sets up its buttons, and its New task link stays a link', async () => {
  mount();
  for (const [name, text] of Object.entries({this: 'Focus on this', end: 'End the focus on %s', 'take-out': 'Take %s out of the focus'})) sidebar().setAttribute(`data-focus-${name}`, text);
  sidebar().setAttribute('data-setup-buttons', 'Set up buttons…');
  document.querySelector('.agent-sidebar-focus')!.setAttribute('data-failed', 'failed');
  const group = (id: number, attrs = '') => `<div class="agent-sidebar-repo-group" data-repo="${id}" data-name="repo${id}"${attrs}><div class="agent-sidebar-repo-line" data-row-menu>
    <span class="agent-sidebar-chev"></span><button type="button" class="agent-sidebar-repo-tile" data-repo="${id}" data-setup-url="/setup/${id}"></button>
    <button type="button" class="agent-sidebar-repo" aria-expanded="false" data-open-url="/open/${id}"></button><a class="agent-sidebar-repo-new" href="#new"></a></div></div>`;
  const show = (focus = '') => {
    document.querySelector('.agent-sidebar-rows')!.innerHTML = `<div class="agent-sidebar-sections"${focus && ` data-focus="${focus}"`}>${group(1, ' data-can-focus')}${group(2)}</div>`;
  };
  const line = (id: number) => document.querySelector<HTMLElement>(`[data-repo="${CSS.escape(String(id))}"] > .agent-sidebar-repo-line`)!;
  const contextmenu = (el: Element) => el.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true}));
  const items = () => Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'));
  const menuOf = (id: number) => {
    contextmenu(line(id).querySelector('.agent-sidebar-repo')!);
    return items().map((el) => el.textContent);
  };
  vi.mocked(POST).mockReset();
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  const sent = () => vi.mocked(POST).mock.calls.map(([, init]) => (init!.data as URLSearchParams).toString());

  show();
  expect(menuOf(2)).toEqual(['Set up buttons…']); // listed for the page alone
  items()[0].click();
  expect(document.activeElement).toBe(line(2).querySelector('.agent-sidebar-repo')); // the row itself takes no focus
  await vi.waitFor(() => expect(GET).toHaveBeenCalledWith('/setup/2'));
  expect(menuOf(1)).toEqual(['Focus on this', 'Set up buttons…']);
  items()[0].click();
  show('1');
  expect(menuOf(1)).toEqual(['End the focus on repo1', 'Set up buttons…']);
  items()[0].click();
  show('1,2');
  expect(menuOf(2)).toEqual(['Take repo2 out of the focus', 'Set up buttons…']);
  items()[0].click();
  await vi.waitFor(() => expect(sent()).toEqual(['repo=1', 'all=true', 'remove=2']));

  const link = line(1).querySelector<HTMLElement>('.agent-sidebar-repo-new')!;
  expect(contextmenu(link)).toBe(true); // the browser's own, with its new tab
  expect(items()).toEqual([]);
  link.click();
  expect(line(1).querySelector('.agent-sidebar-repo')!.getAttribute('aria-expanded')).toBe('false'); // nor does it open the group
  expect(sent()).toHaveLength(3);
});
