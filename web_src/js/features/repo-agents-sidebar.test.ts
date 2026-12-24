import {GET, POST} from '../modules/fetch.ts';
import {listSearch, setListSearch} from './agents/list-search.ts';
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

function mount(home = true, arrival = 'reload') {
  vi.spyOn(performance, 'getEntriesByType').mockReturnValue([{type: arrival} as PerformanceNavigationTiming]);
  document.body.innerHTML = `<div class="agent-workspace"><aside id="agent-sidebar" data-url="/rows" data-search-url="/search"><a class="agent-sidebar-new"></a><button class="agent-sidebar-collapse"></button>
    <label class="agent-sidebar-search"><input type="search"></label>
    <div class="agent-sidebar-rows"><a class="agent-sidebar-task" href="#t" data-title="Fix login"><span class="agent-sidebar-name">Fix login</span></a></div>
    <div id="agent-setup" hidden></div><div class="agent-sidebar-matches"></div><p class="agent-sidebar-no-match"></p></aside>
    <div class="agent-sidebar-resize"></div><button class="agent-sidebar-toggle"></button>${home ? '<textarea id="agents-home-text"></textarea>' : ''}</div>`;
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
  listSearch()!('kubernetes');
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
  listSearch()!('kubernetes');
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
