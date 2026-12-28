import {initRepoAgentsSidebar} from '../repo-agents-sidebar.ts';
import {GET, POST} from '../../modules/fetch.ts';
import {confirmModal} from '../comp/ConfirmModal.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../../modules/toast.ts', () => ({showErrorToast: vi.fn()}));
vi.mock('../comp/ConfirmModal.ts', () => ({confirmModal: vi.fn(() => Promise.resolve(true)), createConfirmModal: vi.fn()}));
const events = vi.hoisted(() => ({handlers: [] as Array<() => void>}));
vi.mock('../../modules/worker.ts', () => ({onUserEvent: (type: string, cb: () => void) => { if (type === 'agent-tasks') events.handlers.push(cb); }}));

const names: Record<number, string> = {1: 'app', 2: 'site', 3: 'docs', 9: 'Plans'};
const linkText: Record<string, string> = {code: 'Code', issues: 'Issues', pulls: 'Pulls', drive: 'Drive', shell: 'Terminal'};
const linksOf = (id: number, keys: string[]) => `<div class="agent-sidebar-links" style="display: flex; flex-wrap: wrap; gap: 4px; width: 212px; padding: 0">
  ${keys.map((k) => `<a href="#${k}" id="agent-move-link-${id}-${k}" data-link="${k}" draggable="false" style="width: 100px; height: 20px; padding: 0; border: 0">${linkText[k]}</a>`).join('')}
  <button type="button" class="agent-sidebar-setup" data-repo="${id}" data-setup-url="/setup/${id}">+</button></div>`;
const group = (id: number, links?: string[]) => `<div class="agent-sidebar-repo-group" data-repo="${id}" data-name="${names[id]}"><div class="agent-sidebar-repo-line" style="height: 30px">
  <button type="button" class="agent-sidebar-grip" id="agent-move-repo-${id}" aria-label="Move ${names[id]}">dots</button><span class="agent-sidebar-chev">▶</span>
  <button type="button" class="agent-sidebar-repo-tile" data-repo="${id}" data-setup-url="/setup/${id}">icon</button>
  <button type="button" class="agent-sidebar-repo" aria-expanded="false" data-open-url="/open/${id}"><span class="agent-sidebar-repo-name">${names[id]}</span></button></div>${links ? linksOf(id, links) : ''}</div>`;
const words = (own: boolean) => ` <span class="agent-sidebar-order${own ? ' mine' : ''}" data-automatic="automatic order" data-own="your order">${own ? 'your order' : 'automatic order'}</span>`;
type List = {ids: number[], own: boolean, sections: string[], pins: number[], waits?: boolean, links?: Record<number, string[]>};
const list = (): List => ({ids: [1, 2, 3], own: false, sections: ['pinned', 'needs', 'running', 'repos'], pins: []});
const titles: Record<string, string> = {pinned: 'Pinned', needs: 'Needs you', running: 'Running', projects: 'Projects', repos: 'Repositories'};
const task = (name: string, attrs = '') => `<a class="agent-sidebar-task" href="#${name}" data-title="${name}" ${attrs}><span class="agent-sidebar-name">${name}</span></a>`;
const pinned = (id: number) => `<div class="agent-sidebar-pinned" data-pin="${id}" data-name="pin ${id}" style="height: 30px"><button type="button" class="agent-sidebar-grip" id="agent-move-pin-${id}">dots</button>${task(`pin-${id}`, `draggable="false" data-unpin-url="/unpin" data-rename-url="/rename/${id}"`)}</div>`;
const rowsHTML = ({ids, own, sections, pins, waits, links}: List) => `<div class="agent-sidebar-sections${own ? ' mine' : ''}">${sections.map((id) => {
  const inside: Record<string, string> = {
    pinned: `<div class="agent-sidebar-pins">${pins.map(pinned).join('')}</div>`, needs: waits ? task('waits', 'style="display: block; height: 30px"') : '', running: '',
    projects: group(9, links?.[9]), repos: `<div class="agent-sidebar-repos">${ids.map((x) => group(x, links?.[x])).join('')}</div><p class="agent-sidebar-empty">more</p>`,
  };
  const kind = {projects: 'agent-sidebar-projects', repos: ''}[id] ?? 'agent-sidebar-group';
  const empty = id === 'running' || (id === 'needs' && !waits) || (id === 'pinned' && !pins.length);
  return `<div class="agent-sidebar-section ${kind}${empty ? ' ghost' : ''}" data-section="${id}" data-name="${titles[id]}"><div class="agent-sidebar-head" style="height: 30px"><button type="button" class="agent-sidebar-grip" id="agent-move-section-${id}">dots</button><b>${titles[id]}</b>${id === 'repos' ? words(own) : ''}</div>${inside[id]}</div>`;
}).join('')}</div><div class="agent-sidebar-more agent-sidebar-new-links">New repository</div>`;

let rowsURL = '/rows/0'; // each list its own: one from an earlier test may still ask
let server: List;
let rowsAnswer: (() => Promise<void>) | null; // holds the rows' answer, read before it, until it resolves
let saveAnswer: (() => Promise<void>) | null;
let saveFails: boolean;
const changes = () => vi.mocked(POST).mock.calls.filter(([url]) => url === '/user/agents/layout').map(([, opts]) => opts!.data);
const rowReads = () => vi.mocked(GET).mock.calls.filter(([url]) => url === rowsURL).length;

function mount() {
  rowsURL = `/rows/${Number(rowsURL.slice(6)) + 1}`;
  events.handlers = [];
  document.body.innerHTML = `<aside id="agent-sidebar" data-url="${rowsURL}" data-search-url="/search"><a class="agent-sidebar-new"></a><label class="agent-sidebar-search"><input type="search"></label>
    <button class="agent-sidebar-focus"><span class="agent-sidebar-focus-none"></span><span class="agent-sidebar-focus-mark"></span><span class="agent-sidebar-focus-more"></span></button><div id="agent-focus"><input><button class="agent-focus-setup"></button><div class="agent-focus-body"></div></div>
    <div class="agent-sidebar-rows">${rowsHTML(server)}</div><div id="agent-setup" hidden></div><div class="agent-sidebar-matches"></div><p class="agent-sidebar-no-match"></p>
    <div class="agent-sidebar-cz" data-url="/user/agents/layout" data-place="%[1]s, %[2]d of %[3]d" data-first="%s is already first" data-last="%s is already last" data-link-keys="Left and right arrow keys move this button" data-reset-header="Back?" data-reset-body="Back." data-reset-done="Back to the automatic order">
      <button type="button" class="agent-sidebar-customize" data-customize="Customize" data-done="Done"><span>Customize</span></button><button type="button" class="agent-sidebar-reset tw-hidden">Reset</button>
      <span class="agent-sidebar-not-saved tw-hidden">The change wasn't saved</span><span id="agent-sidebar-cz-why" class="tw-hidden">Clear the search to move things</span><span id="agent-sidebar-link-keys" class="tw-hidden"></span></div>
    <p class="agent-sidebar-said"></p></aside>`;
  initRepoAgentsSidebar();
  const $ = <T extends HTMLElement>(sel: string) => document.querySelector<T>(sel)!;
  const order = () => Array.from(document.querySelectorAll('.agent-sidebar-repos .agent-sidebar-repo-group'), (el) => Number(el.getAttribute('data-repo')));
  const pointer = (type: string, el: EventTarget, y: number, pointerType = 'mouse', pointerId = 1) => el.dispatchEvent(new PointerEvent(type, {bubbles: true, clientX: 5, clientY: y, pointerId, pointerType}));
  const lineTop = (id: number) => $(`[data-repo="${id}"] .agent-sidebar-repo-line`).getBoundingClientRect().top;
  const press = (el: HTMLElement, id: number, toY: number, pointerType = 'mouse') => { // down, and on its way
    pointer('pointerdown', el, lineTop(id) + 15, pointerType);
    pointer('pointermove', window, toY, pointerType);
  };
  const name = (id: number) => $(`[data-repo="${id}"] button.agent-sidebar-repo`);
  const dots = (id: number) => $(`#agent-move-repo-${id}`);
  const key = (el: HTMLElement, k: string) => el.dispatchEvent(new KeyboardEvent('keydown', {key: k, bubbles: true, cancelable: true}));
  const type = (value: string) => {
    const input = $<HTMLInputElement>('input');
    input.focus();
    input.value = value;
    input.dispatchEvent(new Event('input', {bubbles: true}));
  };
  return {
    $, order, pointer, press, name, dots, key, type, lineTop, words: () => $('.agent-sidebar-order').textContent, said: () => $('.agent-sidebar-said').textContent.trim(),
    customize: $('.agent-sidebar-customize'), editing: () => $('#agent-sidebar').classList.contains('editing'), shown: (sel: string) => !$(sel).classList.contains('tw-hidden'),
    held: () => document.querySelector('[data-live-hold]') !== null, event: () => { for (const cb of events.handlers) cb(); },
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  server = list();
  rowsAnswer = saveAnswer = null;
  saveFails = false;
  vi.mocked(GET).mockImplementation(async (url) => {
    if (!url.startsWith('/rows/')) return new Response('');
    const html = rowsHTML(server);
    await rowsAnswer?.();
    return new Response(html);
  });
  vi.mocked(POST).mockImplementation(async (url, opts) => {
    const order = opts?.data instanceof URLSearchParams ? opts.data.get('order') : null;
    if (url !== '/user/agents/layout' && !order) return new Response('');
    await saveAnswer?.();
    if (saveFails) return new Response('', {status: 500});
    if (order) {
      server = {...server, links: {...server.links, [url.slice('/setup/'.length)]: order.split(',')}};
      return new Response('');
    }
    const change = opts!.data as any;
    if (change.kind === 'reset') server = {...list(), pins: server.pins.toSorted((a, b) => b - a), waits: server.waits};
    else if (change.list === 'repos') server = {...server, ids: change.ids, own: true};
    else server = {...server, [change.list]: change.ids ?? change.names};
    return Response.json({});
  });
});
afterEach(() => new Promise((resolve) => { setTimeout(resolve, 0) })); // past a release's swallowed click

test('a mouse drags a repository by its line, the shown ids are sent in order, and the rows wait for the save', async () => {
  const l = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  saveAnswer = () => promise;
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  expect(l.order()).toEqual([3, 1, 2]);
  expect(l.words()).toBe('your order');
  expect(l.$('[data-repo="3"]').classList.contains('drag')).toBe(true);
  l.event(); // the list would refresh now
  expect(rowReads()).toBe(0);
  l.pointer('pointerup', window, l.lineTop(3) + 5);
  l.name(3).click(); // the click of the release opens nothing
  expect(changes()).toEqual([{kind: 'move', list: 'repos', ids: [3, 1, 2]}]);
  expect(POST).toHaveBeenCalledTimes(1);
  expect(l.held()).toBe(true);
  answer();
  await vi.waitFor(() => expect(rowReads()).toBe(1));
  expect(l.held()).toBe(false);
  expect(l.order()).toEqual([3, 1, 2]);
  expect(l.words()).toBe('your order');
});

test('a press without movement is a click, one on the icon opens its popup, and a finger outside Customize moves nothing', async () => {
  const l = mount();
  l.pointer('pointerdown', l.name(2), l.lineTop(2) + 15);
  l.pointer('pointermove', window, l.lineTop(2) + 17);
  l.pointer('pointerup', window, l.lineTop(2) + 17);
  l.name(2).click();
  expect(l.name(2).getAttribute('aria-expanded')).toBe('true');
  await vi.waitFor(() => expect(POST).toHaveBeenCalledWith('/open/2', expect.anything()));
  const tile = l.$('[data-repo="3"] .agent-sidebar-repo-tile');
  l.press(tile, 3, 0);
  l.pointer('pointerup', window, 0);
  tile.click();
  await vi.waitFor(() => expect(GET).toHaveBeenCalledWith('/setup/3'));
  l.press(l.name(3), 3, 0, 'touch');
  l.pointer('pointerup', window, 0, 'touch');
  expect(l.order()).toEqual([1, 2, 3]);
  expect(changes()).toEqual([]);

  l.customize.click();
  l.press(l.name(3), 3, 0, 'touch'); // in Customize too the rest of the line scrolls
  l.pointer('pointerup', window, 0, 'touch');
  expect(changes()).toEqual([]);
  l.press(l.dots(3), 3, l.lineTop(1) + 5, 'touch');
  expect(l.order()).toEqual([3, 1, 2]);
  l.pointer('pointerdown', document.body, 0, 'touch', 2); // a second finger puts it back
  expect(l.order()).toEqual([1, 2, 3]);
  expect(l.words()).toBe('automatic order');
  expect(changes()).toEqual([]);
});

test('an answer on its way when a drag began is dropped, and Esc puts the repository back and asks again', async () => {
  const l = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  rowsAnswer = () => promise;
  server.ids = [2, 1, 3];
  l.event(); // asked before the drag
  expect(rowReads()).toBe(1);
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  answer();
  await new Promise((resolve) => { setTimeout(resolve, 20) }); // the answer lands
  expect(l.order()).toEqual([3, 1, 2]); // nothing moves under the pointer
  l.key(document.body, 'Escape');
  expect(l.words()).toBe('automatic order');
  await vi.waitFor(() => expect(l.order()).toEqual([2, 1, 3])); // what the list missed
  expect(rowReads()).toBe(2);
  expect(changes()).toEqual([]);
});

test('a press on a repository that a refresh takes away before it moves ends there', async () => {
  const l = mount();
  l.pointer('pointerdown', l.name(3), l.lineTop(3) + 15);
  server.ids = [1, 2];
  l.event();
  await vi.waitFor(() => expect(l.order()).toEqual([1, 2]));
  l.pointer('pointermove', window, 0);
  expect(l.held()).toBe(false);
  l.pointer('pointerup', window, 0);
  l.press(l.name(2), 2, l.lineTop(1) + 5); // and the next one drags
  expect(l.order()).toEqual([2, 1]);
  l.key(document.body, 'Escape');
  expect(changes()).toEqual([]);
});

test('an answer read before the save never brings the old order back', async () => {
  const l = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  rowsAnswer = () => promise;
  l.event();
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  l.pointer('pointerup', window, l.lineTop(3) + 5);
  await vi.waitFor(() => expect(l.held()).toBe(false)); // saved, with the older answer still on its way
  rowsAnswer = null;
  answer();
  await vi.waitFor(() => expect(rowReads()).toBe(2));
  await new Promise((resolve) => { setTimeout(resolve, 20) });
  expect(l.order()).toEqual([3, 1, 2]);
});

test('a save that fails shows the order the server has, says so, and drops a drag begun meanwhile', async () => {
  const l = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  saveAnswer = () => promise;
  saveFails = true;
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  l.pointer('pointerup', window, l.lineTop(3) + 5);
  l.press(l.name(2), 2, l.lineTop(3) + 5);
  expect(l.order()).toEqual([2, 3, 1]);
  server.ids = [1, 3, 2]; // changed meanwhile
  answer();
  await vi.waitFor(() => expect(l.shown('.agent-sidebar-not-saved')).toBe(true));
  expect(l.said()).toBe("The change wasn't saved");
  expect(l.order()).toEqual([2, 3, 1]); // held under the pointer
  l.pointer('pointerup', window, l.lineTop(2) + 5);
  expect(l.order()).toEqual([1, 2, 3]);
  expect(l.words()).toBe('automatic order');
  await vi.waitFor(() => expect(l.order()).toEqual([1, 3, 2]));
  expect(changes()).toHaveLength(1);
});

test('in Customize the arrow keys on the dots move a repository, keep the focus through the refresh and stop at the ends', async () => {
  const l = mount();
  l.customize.click();
  expect(l.customize.textContent).toBe('Done');
  expect(l.shown('.agent-sidebar-reset')).toBe(true);
  l.dots(1).focus();
  l.key(l.dots(1), 'ArrowUp');
  expect(l.said()).toBe('app is already first');
  l.key(l.dots(1), 'ArrowDown');
  l.key(l.dots(1), 'ArrowDown');
  expect(l.order()).toEqual([2, 3, 1]);
  expect(l.said()).toBe('app, 3 of 3');
  expect(document.activeElement).toBe(l.dots(1));
  await vi.waitFor(() => expect(rowReads()).toBe(1));
  expect(changes()).toEqual([[2, 1, 3], [2, 3, 1]].map((ids) => ({kind: 'move', list: 'repos', ids})));
  l.dots(1).click(); // Enter on the dots
  expect(l.name(1).getAttribute('aria-expanded')).toBe('false');

  server.ids = [1, 2, 3]; // moved in another tab: the refresh moves the button in focus
  l.event();
  await vi.waitFor(() => expect(l.order()).toEqual([1, 2, 3]));
  expect(document.activeElement).toBe(l.dots(1));
  expect(l.editing()).toBe(true);
  server.ids = [2, 3]; // gone from the list
  l.event();
  await vi.waitFor(() => expect(document.activeElement).toBe(l.customize));

  l.$('.agent-sidebar-reset').click();
  await vi.waitFor(() => expect(l.words()).toBe('automatic order'));
  expect(confirmModal).toHaveBeenCalledTimes(1);
  expect(changes().at(-1)).toEqual({kind: 'reset', side: 'list'});
  l.dots(2).focus();
  l.key(l.dots(2), 'Escape');
  expect(l.editing()).toBe(false);
  expect(document.activeElement).toBe(l.customize);
});

test('typing in the search box puts a drag back and closes Customize, which stays off until the box is empty', () => {
  const l = mount();
  l.customize.click();
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  expect(l.order()).toEqual([3, 1, 2]);
  l.type('s');
  expect(l.order()).toEqual([1, 2, 3]);
  l.pointer('pointerup', window, 0);
  expect(changes()).toEqual([]);
  expect(l.editing()).toBe(false);
  expect(document.activeElement).toBe(l.$('input'));
  expect(l.customize.getAttribute('aria-disabled')).toBe('true');
  expect(l.customize.getAttribute('aria-describedby')).toBe('agent-sidebar-cz-why');
  expect(l.shown('#agent-sidebar-cz-why')).toBe(true);
  l.customize.click();
  expect(l.editing()).toBe(false);
  l.press(l.name(2), 2, 0);
  l.pointer('pointerup', window, 0);
  expect(changes()).toEqual([]);

  l.type('');
  expect(l.customize.getAttribute('aria-disabled')).toBe('false');
  expect(l.customize.hasAttribute('aria-describedby')).toBe(false);
  expect(l.shown('#agent-sidebar-cz-why')).toBe(false);
  expect(l.editing()).toBe(false);
});

const sections = () => Array.from(document.querySelectorAll('.agent-sidebar-section'), (el) => el.getAttribute('data-section'));
const pins = () => Array.from(document.querySelectorAll('.agent-sidebar-pinned'), (el) => Number(el.getAttribute('data-pin')));
const top = (el: HTMLElement) => el.getBoundingClientRect().top;

test('a section is dragged by its title with everything in it, and only the ones that show are sent', async () => {
  server = {...list(), waits: true, pins: [5]};
  const l = mount();
  const title = l.$('[data-section="repos"] b');
  l.pointer('pointerdown', title, top(title));
  l.pointer('pointermove', window, top(l.$('[data-section="pinned"]')) + 2);
  expect(sections()).toEqual(['repos', 'pinned', 'running', 'needs']); // the empty one keeps its place, as the server keeps it
  expect(l.$('[data-section="repos"]').classList.contains('drag')).toBe(true);
  l.key(document.body, 'Escape');
  expect(sections()).toEqual(['pinned', 'needs', 'running', 'repos']);
  l.pointer('pointerdown', title, top(title));
  l.pointer('pointermove', window, top(l.$('[data-section="pinned"]')) + 2);
  l.pointer('pointerup', window, 0);
  expect(changes()).toEqual([{kind: 'move', list: 'sections', names: ['repos', 'pinned', 'needs']}]);
  expect(l.words()).toBe('automatic order'); // the repositories' own order is another list
  await vi.waitFor(() => expect(l.held()).toBe(false));

  const waits = l.$('[data-title="waits"]'); // Anorak sorts it
  l.pointer('pointerdown', waits, top(waits));
  l.pointer('pointermove', window, 0);
  expect(l.held()).toBe(false);
  l.pointer('pointerup', window, 0);
  expect(changes()).toHaveLength(1);
});

test('a pinned task is dragged inside Pinned, a plain press follows its link, and one being renamed stays', async () => {
  server.pins = [7, 6, 5];
  const l = mount();
  const link = (id: number) => l.$(`[data-pin="${id}"] a`);
  const drag = (id: number, to: number) => {
    l.pointer('pointerdown', link(id), top(link(id)) + 5);
    l.pointer('pointermove', window, to);
    l.pointer('pointerup', window, to);
  };
  const followed = vi.fn((e: Event) => e.preventDefault());
  link(6).addEventListener('click', followed);
  drag(6, top(link(6)) + 7);
  link(6).click();
  expect(followed).toHaveBeenCalledTimes(1);
  expect(changes()).toEqual([]);

  drag(5, top(l.$('[data-pin="7"]')) - 200); // past Pinned's top is Pinned's first place
  link(5).click(); // the click of the release
  expect(changes()).toEqual([{kind: 'move', list: 'pins', ids: [5, 7, 6]}]);
  expect(sections()).toEqual(['pinned', 'needs', 'running', 'repos']);
  await vi.waitFor(() => expect(l.held()).toBe(false));
  await new Promise((resolve) => { setTimeout(resolve, 0) });

  link(6).focus();
  l.key(link(6), 'F2');
  const input = l.$('[data-pin="6"] input');
  l.pointer('pointerdown', input, top(input));
  l.pointer('pointermove', window, 0);
  l.pointer('pointerup', window, 0);
  expect(pins()).toEqual([5, 7, 6]);
  expect(changes()).toHaveLength(1);
});

test('Customize lists the empty sections too, its arrow keys move sections and pinned tasks, and Reset puts them back', async () => {
  server.pins = [7, 6];
  const l = mount();
  l.customize.click();
  l.$('#agent-move-section-running').focus();
  l.key(l.$('#agent-move-section-running'), 'ArrowUp');
  expect(l.said()).toBe('Running, 2 of 4');
  l.$('#agent-move-pin-6').focus();
  l.key(l.$('#agent-move-pin-6'), 'ArrowDown');
  expect(l.said()).toBe('pin 6 is already last');
  l.key(l.$('#agent-move-pin-6'), 'ArrowUp');
  expect(l.said()).toBe('pin 6, 1 of 2');
  await vi.waitFor(() => expect(l.held()).toBe(false));
  expect(changes()).toEqual([{kind: 'move', list: 'sections', names: ['pinned', 'running', 'needs', 'repos']}, {kind: 'move', list: 'pins', ids: [6, 7]}]);
  await vi.waitFor(() => expect(rowReads()).toBe(1));
  expect(document.activeElement).toBe(l.$('#agent-move-pin-6'));

  saveAnswer = () => { saveFails = changes().length > 3; return Promise.resolve() }; // the first lands: what comes after it goes back, and the focus stays
  rowsAnswer = () => Promise.reject(new Error('offline')); // the list can't be asked again
  l.key(l.$('#agent-move-pin-6'), 'ArrowDown');
  l.$('#agent-move-section-repos').focus();
  l.key(l.$('#agent-move-section-repos'), 'ArrowUp');
  expect(sections()).toEqual(['pinned', 'running', 'repos', 'needs']);
  await vi.waitFor(() => expect(l.shown('.agent-sidebar-not-saved')).toBe(true));
  expect(sections()).toEqual(['pinned', 'running', 'needs', 'repos']);
  expect(pins()).toEqual([7, 6]);
  expect(document.activeElement).toBe(l.$('#agent-move-section-repos'));
  saveFails = false;
  saveAnswer = rowsAnswer = null;

  l.$('.agent-sidebar-sections').classList.add('mine'); // as the server draws it
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  saveAnswer = () => promise;
  l.$('.agent-sidebar-reset').click();
  l.$('.agent-sidebar-reset').click(); // asks twice, resets once
  await vi.waitFor(() => expect(changes().at(-1)).toEqual({kind: 'reset', side: 'list'}));
  const sent = changes().length;
  l.key(l.$('#agent-move-section-repos'), 'ArrowUp'); // the old order is still drawn: a move would save it again
  l.press(l.name(3), 3, l.lineTop(1) + 5);
  l.pointer('pointerup', window, l.lineTop(3) + 5);
  expect(l.order()).toEqual([1, 2, 3]);
  const {promise: read, resolve: draw} = Promise.withResolvers<void>();
  rowsAnswer = () => read;
  answer();
  await vi.waitFor(() => expect(l.held()).toBe(false));
  l.key(l.$('#agent-move-section-repos'), 'ArrowUp'); // saved, not drawn yet
  l.$('.agent-sidebar-reset').click(); // on its way already
  draw();
  await vi.waitFor(() => expect(sections()).toEqual(['pinned', 'needs', 'running', 'repos']));
  expect(changes()).toHaveLength(sent);
  expect(changes().filter((change: any) => change.kind === 'reset')).toHaveLength(1);
  expect(confirmModal).toHaveBeenCalledTimes(2);
  expect(pins()).toEqual([7, 6]);
  l.key(l.$('#agent-move-section-repos'), 'ArrowUp');
  expect(sections()).toEqual(['pinned', 'needs', 'repos', 'running']);
});

test("a project's line is dragged nowhere, and the filter keeps each list's own heading", () => {
  server = {...list(), sections: ['repos', 'pinned', 'needs', 'projects'], pins: [5]};
  const l = mount();
  l.press(l.name(9), 9, 0);
  expect(l.held()).toBe(false);
  l.pointer('pointerup', window, 0);
  expect(changes()).toEqual([]);

  const heads = () => Array.from(document.querySelectorAll('.agent-sidebar-section:not(.tw-hidden) > .agent-sidebar-head:not(.tw-hidden) b'), (el) => el.textContent);
  l.type('plan');
  expect(heads()).toEqual(['Projects']);
  l.type('site');
  expect(heads()).toEqual(['Repositories']);
  expect(l.shown('.agent-sidebar-new-links')).toBe(false);
  l.type('pin-5');
  expect(heads()).toEqual(['Pinned']);
  l.type('');
  expect(heads()).toEqual(['Repositories', 'Pinned', 'Needs you', 'Projects']); // with nothing in it Needs you waits for Customize, by its class
  expect(l.shown('.agent-sidebar-new-links')).toBe(true);
});

const linkKeys = (id: number) => Array.from(document.querySelectorAll(`.agent-sidebar-links:has([data-repo="${CSS.escape(String(id))}"]) > *`), (el) => el.getAttribute('data-link') ?? '+');
const linkSaves = () => vi.mocked(POST).mock.calls.filter(([url]) => url.startsWith('/setup/')).map(([url, opts]) => [url, (opts!.data as URLSearchParams).toString()]);

test("a repository's button is dragged among its own, across the rows they wrap into, and the + stays last", async () => {
  server.sections = ['projects', 'repos'];
  server.links = {1: ['code', 'issues', 'pulls', 'drive', 'shell'], 9: ['code', 'drive']}; // two in a row
  const l = mount();
  const link = (id: number, key: string) => l.$(`#agent-move-link-${id}-${key}`);
  const at = (type: string, el: EventTarget, x: number, y: number, pointerType = 'mouse', pointerId = 1) => el.dispatchEvent(new PointerEvent(type, {bubbles: true, cancelable: true, clientX: x, clientY: y, pointerId, pointerType}));
  const to = (el: Element, part: number) => { // onto a button, before or past its middle
    const box = el.getBoundingClientRect();
    return [box.left + box.width * part, box.top + box.height / 2] as const;
  };
  const drag = (el: HTMLElement, x: number, y: number, pointerType = 'mouse') => {
    at('pointerdown', el, ...to(el, 0.5), pointerType);
    at('pointermove', window, x, y, pointerType);
  };
  const followed = vi.fn((e: Event) => e.preventDefault());
  link(1, 'issues').addEventListener('click', followed);
  drag(link(1, 'issues'), to(link(1, 'issues'), 0.5)[0] + 2, to(link(1, 'issues'), 0.5)[1]);
  at('pointerup', window, 0, 0);
  link(1, 'issues').click();
  expect(followed).toHaveBeenCalledTimes(1);

  drag(link(1, 'shell'), ...to(link(1, 'issues'), 0.25)); // from the third row to the first
  expect(linkKeys(1)).toEqual(['code', 'shell', 'issues', 'pulls', 'drive', '+']);
  expect(link(1, 'shell').classList.contains('drag')).toBe(true);
  at('pointermove', window, ...to(link(1, 'drive'), 0.75));
  expect(linkKeys(1)).toEqual(['code', 'issues', 'pulls', 'drive', 'shell', '+']);
  at('pointermove', window, ...to(link(9, 'code'), 0.5)); // another repository's buttons are not a place for it
  expect(linkKeys(9)).toEqual(['code', 'drive', '+']);
  at('pointermove', window, 0, 0);
  expect(linkKeys(1)).toEqual(['shell', 'code', 'issues', 'pulls', 'drive', '+']);
  l.key(document.body, 'Escape');
  expect(linkKeys(1)).toEqual(['code', 'issues', 'pulls', 'drive', 'shell', '+']);
  at('pointerup', window, 0, 0);
  expect(linkSaves()).toEqual([]);
  await vi.waitFor(() => expect(l.held()).toBe(false));

  drag(l.$('.agent-sidebar-repos .agent-sidebar-setup'), 0, 0);
  expect(l.held()).toBe(false);
  at('pointerup', window, 0, 0);
  drag(link(1, 'drive'), 0, 0, 'touch'); // a finger scrolls outside Customize
  at('pointerup', window, 0, 0, 'touch');
  expect(linkKeys(1)[0]).toBe('code');

  drag(link(1, 'pulls'), ...to(link(1, 'code'), 0.25));
  at('pointerup', window, 0, 0);
  link(1, 'pulls').click(); // the click of the release
  expect(linkSaves()).toEqual([['/setup/1', 'order=pulls%2Ccode%2Cissues%2Cdrive%2Cshell']]);
  expect(changes()).toEqual([]);
  expect(l.words()).toBe('automatic order');
  await vi.waitFor(() => expect(l.held()).toBe(false));
  await vi.waitFor(() => expect(rowReads()).toBe(2));
  expect(linkKeys(1)).toEqual(['pulls', 'code', 'issues', 'drive', 'shell', '+']);

  await new Promise((resolve) => { setTimeout(resolve, 0) }); // past the swallowed click
  saveFails = true;
  drag(link(9, 'drive'), ...to(link(9, 'code'), 0.25)); // a project's buttons move too
  at('pointerup', window, 0, 0);
  expect(linkSaves().at(-1)).toEqual(['/setup/9', 'order=drive%2Ccode']);
  await vi.waitFor(() => expect(l.shown('.agent-sidebar-not-saved')).toBe(true));
  expect(linkKeys(9)).toEqual(['code', 'drive', '+']);
});

test('in Customize a finger drags a button itself, a tap opens it, and the left and right arrow keys move it', async () => {
  server.links = {1: ['code', 'issues', 'pulls']};
  const l = mount();
  const link = (key: string) => l.$(`#agent-move-link-1-${key}`);
  const keys = () => l.$('#agent-sidebar-link-keys').textContent;
  link('issues').focus();
  l.key(link('issues'), 'ArrowLeft');
  expect(linkKeys(1)).toEqual(['code', 'issues', 'pulls', '+']);
  expect(keys()).toBe('');
  l.customize.click();
  expect(keys()).toBe('Left and right arrow keys move this button');

  link('issues').focus();
  l.key(link('issues'), 'ArrowUp');
  link('issues').dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowLeft', altKey: true, bubbles: true})); // the browser's Back
  expect(linkSaves()).toEqual([]);
  l.key(link('issues'), 'ArrowLeft');
  expect(l.said()).toBe('Issues, 1 of 3');
  l.key(link('issues'), 'ArrowLeft');
  expect(l.said()).toBe('Issues is already first');
  await vi.waitFor(() => expect(rowReads()).toBe(1));
  l.key(link('issues'), 'ArrowRight');
  l.key(link('issues'), 'ArrowRight');
  expect(l.said()).toBe('Issues, 3 of 3');
  await vi.waitFor(() => expect(rowReads()).toBe(2));
  expect(linkSaves().map(([, body]) => body)).toEqual(['order=issues%2Ccode%2Cpulls', 'order=code%2Cissues%2Cpulls', 'order=code%2Cpulls%2Cissues']);
  expect(document.activeElement).toBe(link('issues'));
  const opened = vi.fn((e: Event) => e.preventDefault());
  link('issues').addEventListener('click', opened);
  link('issues').click(); // Enter
  expect(opened).toHaveBeenCalledTimes(1);

  const box = link('code').getBoundingClientRect();
  const touch = (type: string, el: EventTarget, x: number, y: number) => el.dispatchEvent(new PointerEvent(type, {bubbles: true, clientX: x, clientY: y, pointerId: 1, pointerType: 'touch'}));
  const from = link('issues').getBoundingClientRect();
  touch('pointerdown', link('issues'), from.left + 5, from.top + 5);
  const menu = new MouseEvent('contextmenu', {bubbles: true, cancelable: true});
  link('issues').dispatchEvent(menu); // held before it moves
  expect(menu.defaultPrevented).toBe(true);
  touch('pointermove', window, box.left + 5, box.top + 5);
  touch('pointerup', window, box.left + 5, box.top + 5);
  expect(linkKeys(1)).toEqual(['issues', 'code', 'pulls', '+']);
  await vi.waitFor(() => expect(l.held()).toBe(false));

  server.links = {1: ['code', 'pulls']}; // unticked in another tab, with the focus on it
  l.event();
  await vi.waitFor(() => expect(document.activeElement).toBe(l.customize));
});
