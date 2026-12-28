import {GET, POST} from '../../modules/fetch.ts';
import {filterFocusRows, focusEvent, initFocusButton, nextFocusRow, setFocus} from './focus.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../../modules/toast.ts', () => ({showErrorToast: vi.fn()}));
Element.prototype.scrollIntoView = vi.fn(); // jsdom has none
HTMLElement.prototype.showPopover = vi.fn();
HTMLElement.prototype.hidePopover = vi.fn();

const row = (id: string, name: string, picked = false) => `<div role="option" id="agent-focus-${id}" data-repo="${id}" data-name="${name}" aria-selected="${picked}"><span class="agent-focus-tile"><span class="repo-tile"></span></span><button class="agent-focus-gear" data-repo="${id}" data-setup-url="/${name}/agents/sidebar/setup" aria-label="Set up ${name}"></button></div>`;
const listHTML = `<div role="listbox" id="agent-focus-options">${row('all', 'All projects and repositories')}
  <div role="group">${row('7', 'Notes', true)}</div>
  <div role="group">${row('1', 'admin1/example-go-app')}${row('2', 'admin1/pipeline-repo')}</div></div><p class="agent-focus-none tw-hidden"></p>`;
const groupHTML = (id: string, name: string) => `<div class="agent-sidebar-repo-group" data-repo="${id}" data-name="${name}"><button class="agent-sidebar-repo-tile"><span class="repo-tile repo-c-orange"></span></button></div>`;

function mount(focus = '') {
  document.body.innerHTML = `<aside id="agent-sidebar"><button class="agent-sidebar-focus" data-url="/user/agents/focus" data-label="Focus on a project or repository: none" data-label-on="Focus: %s" data-said-on="Focused on %s" data-said-off="Showing all projects and repositories" data-failed="failed">
    <span class="agent-sidebar-focus-none"><svg></svg></span><span class="agent-sidebar-focus-mark tw-hidden"></span><span class="agent-sidebar-focus-more tw-hidden"></span></button>
    <div id="agent-focus"><input><button class="agent-focus-setup"></button><div class="agent-focus-body"></div></div><p class="agent-sidebar-said"></p>
    <div class="agent-sidebar-rows"><div class="agent-sidebar-sections"${focus ? ` data-focus="${focus}" data-focus-name="example-go-app"` : ''}>${groupHTML('1', 'example-go-app')}${groupHTML('2', 'pipeline-repo')}</div></div></aside>`;
  const sidebar = document.querySelector<HTMLElement>('#agent-sidebar')!;
  const rows = sidebar.querySelector<HTMLElement>('.agent-sidebar-rows')!;
  const openSetup = vi.fn();
  const sync = initFocusButton(sidebar, rows, openSetup);
  const button = sidebar.querySelector<HTMLButtonElement>('.agent-sidebar-focus')!;
  const input = sidebar.querySelector<HTMLInputElement>('#agent-focus input')!;
  return {sidebar, rows, sync, button, input, openSetup, said: () => sidebar.querySelector('.agent-sidebar-said')!.textContent.trim()};
}

async function open(button: HTMLButtonElement, input: HTMLInputElement) {
  vi.mocked(GET).mockResolvedValueOnce(new Response(listHTML));
  button.click();
  await vi.waitFor(() => expect(document.activeElement).toBe(input));
}

const press = (el: HTMLElement, key: string) => el.dispatchEvent(new KeyboardEvent('keydown', {key, bubbles: true}));

beforeEach(() => {
  vi.mocked(GET).mockReset();
  vi.mocked(POST).mockReset();
});

test('the search filters rows by name and hides empty headings', () => {
  document.body.innerHTML = listHTML;
  const list = document.body;
  expect(filterFocusRows(list, 'PIPE')).toBe(1);
  expect(list.querySelector('#agent-focus-2')!.classList.contains('tw-hidden')).toBe(false);
  expect(list.querySelector('#agent-focus-1')!.classList.contains('tw-hidden')).toBe(true);
  expect(list.querySelector('[role=group]')!.classList.contains('tw-hidden')).toBe(true);
  expect(filterFocusRows(list, 'nothing')).toBe(0);
  expect(filterFocusRows(list, '')).toBe(4);
});

test('arrow keys go round past hidden rows', () => {
  document.body.innerHTML = listHTML;
  const list = document.body;
  filterFocusRows(list, 'admin1');
  const [a, b] = [list.querySelector<HTMLElement>('#agent-focus-1')!, list.querySelector<HTMLElement>('#agent-focus-2')!];
  expect(nextFocusRow(list, null, 1)).toBe(a);
  expect(nextFocusRow(list, a, 1)).toBe(b);
  expect(nextFocusRow(list, b, 1)).toBe(a);
  expect(nextFocusRow(list, a, -1)).toBe(b);
});

test('the list opens on the picked row, Enter picks the active one and the lists refresh', async () => {
  const {button, input} = mount();
  await open(button, input);
  expect(button.getAttribute('aria-expanded')).toBe('true');
  expect(input.getAttribute('aria-activedescendant')).toBe('agent-focus-7');
  press(input, 'ArrowDown');
  expect(input.getAttribute('aria-activedescendant')).toBe('agent-focus-1');
  vi.mocked(POST).mockResolvedValueOnce(new Response(null, {status: 204}));
  const changed = vi.fn();
  window.addEventListener(focusEvent, changed);
  press(input, 'Enter');
  await vi.waitFor(() => expect(changed).toHaveBeenCalled());
  expect((vi.mocked(POST).mock.calls[0][1]!.data as URLSearchParams).toString()).toBe('repo=1');
  expect(button.getAttribute('aria-expanded')).toBe('false');
  expect(document.activeElement).toBe(button);
  window.removeEventListener(focusEvent, changed);
});

test('Escape closes and gives the focus back to the button', async () => {
  const {button, input} = mount();
  await open(button, input);
  press(input, 'Escape');
  expect(button.getAttribute('aria-expanded')).toBe('false');
  expect(document.activeElement).toBe(button);
});

test('the gear opens Set up under the button', async () => {
  const {button, input, openSetup} = mount();
  await open(button, input);
  document.querySelector<HTMLElement>('#agent-focus-1 .agent-focus-gear')!.click();
  expect(openSetup).toHaveBeenCalledWith(document.querySelector('#agent-focus-1 .agent-focus-gear'), button);
  expect(vi.mocked(POST)).not.toHaveBeenCalled();
});

test('the button follows the rows after a refresh and says the change', () => {
  const {rows, sync, button, said} = mount('1');
  sync();
  expect(button.getAttribute('aria-label')).toBe('Focus: example-go-app');
  expect(button.classList.contains('on')).toBe(true);
  expect(button.querySelector('.agent-sidebar-focus-mark:not(.tw-hidden) .repo-tile')).not.toBeNull();
  expect(button.querySelector('.agent-sidebar-focus-none.tw-hidden svg')).not.toBeNull();
  expect(said()).toBe('');
  rows.querySelector('.agent-sidebar-sections')!.removeAttribute('data-focus');
  sync();
  expect(button.getAttribute('aria-label')).toBe('Focus on a project or repository: none');
  expect(button.classList.contains('on')).toBe(false);
  expect(button.querySelector('.agent-sidebar-focus-none:not(.tw-hidden) svg')).not.toBeNull(); // the funnel is back
  expect(button.querySelector('.agent-sidebar-focus-mark.tw-hidden')).not.toBeNull();
  expect(said()).toBe('Showing all projects and repositories');
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus', '2');
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus-name', 'pipeline-repo');
  sync();
  expect(said()).toBe('Focused on pipeline-repo');
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus', '2,1');
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus-name', 'pipeline-repo, example-go-app');
  sync();
  expect(button.getAttribute('aria-label')).toBe('Focus: pipeline-repo, example-go-app');
  expect(button.querySelector('.agent-sidebar-focus-more:not(.tw-hidden)')!.textContent).toBe('+1'); // the first one's tile, and how many more
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus', '9');
  sync();
  expect(button.querySelector('.agent-sidebar-focus-more.tw-hidden')).not.toBeNull();
  expect(button.querySelector('.agent-sidebar-focus-none:not(.tw-hidden)')).not.toBeNull(); // not in the rows: no old icon
});

test('the keyboard reaches Set up for the marked row after the search box', async () => {
  const {button, input, openSetup, sidebar} = mount();
  await open(button, input);
  press(input, 'ArrowDown');
  const setup = sidebar.querySelector<HTMLButtonElement>('.agent-focus-setup')!;
  expect(setup.classList.contains('tw-hidden')).toBe(false);
  expect(setup.textContent).toBe('Set up admin1/example-go-app');
  setup.click();
  expect(openSetup).toHaveBeenCalledWith(document.querySelector('#agent-focus-1 .agent-focus-gear'), button);
});

test('an open list reads itself again when the focus changes elsewhere', async () => {
  const {button, input, rows, sync} = mount();
  await open(button, input);
  vi.mocked(GET).mockResolvedValueOnce(new Response(listHTML));
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus', '1');
  sync();
  await vi.waitFor(() => expect(vi.mocked(GET)).toHaveBeenCalledTimes(2));
});

test('writes go one after another, and a failed one still refreshes the lists', async () => {
  const answers: Array<(r: Response) => void> = [];
  vi.mocked(POST).mockImplementation(() => new Promise((resolve) => { answers.push(resolve) }));
  const changed = vi.fn();
  window.addEventListener(focusEvent, changed);
  const first = setFocus({repo: '1'}, 'failed');
  const second = setFocus({all: 'true'}, 'failed');
  await vi.waitFor(() => expect(answers).toHaveLength(1)); // the second waits for the first
  answers[0](new Response(null, {status: 500}));
  expect(await first).toBe(false);
  await vi.waitFor(() => expect(answers).toHaveLength(2));
  answers[1](new Response(null, {status: 204}));
  expect(await second).toBe(true);
  expect(changed).toHaveBeenCalledTimes(2);
  window.removeEventListener(focusEvent, changed);
});

test('a list dismissed while its read is on the way never opens', async () => {
  const {button} = mount();
  vi.mocked(HTMLElement.prototype.showPopover).mockClear();
  const {promise, resolve: answer} = Promise.withResolvers<Response>();
  vi.mocked(GET).mockImplementationOnce(() => promise);
  button.click();
  press(button, 'Escape');
  answer(new Response(listHTML));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(button.getAttribute('aria-expanded')).toBe('false');
  expect(HTMLElement.prototype.showPopover).not.toHaveBeenCalled();
});

test('Shift+click and Shift+Enter add a row or take it out, ticks at once and the list stays open', async () => {
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  const {button, input} = mount('7');
  await open(button, input);
  const selected = (id: string) => document.querySelector(`#agent-focus-${id}`)!.getAttribute('aria-selected');
  const sent = () => vi.mocked(POST).mock.calls.map((call) => (call[1]!.data as URLSearchParams).toString());
  document.querySelector<HTMLElement>('#agent-focus-1')!.dispatchEvent(new MouseEvent('click', {bubbles: true, shiftKey: true}));
  expect(selected('1')).toBe('true');
  expect(button.getAttribute('aria-expanded')).toBe('true');
  input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', shiftKey: true, bubbles: true})); // the row stays the active one
  expect(selected('1')).toBe('false');
  document.querySelector<HTMLElement>('#agent-focus-7')!.dispatchEvent(new MouseEvent('click', {bubbles: true, shiftKey: true}));
  expect(selected('all')).toBe('true'); // none left
  await vi.waitFor(() => expect(sent()).toEqual(['add=1', 'remove=1', 'remove=7']));
  expect(button.getAttribute('aria-expanded')).toBe('true');
});

test('a tap on a row\'s icon adds it, a mouse click on it picks just that one', async () => {
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  const {button, input} = mount('7');
  await open(button, input);
  const tile = document.querySelector<HTMLElement>('#agent-focus-1 .repo-tile')!;
  tile.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'touch'}));
  tile.click();
  expect(button.getAttribute('aria-expanded')).toBe('true');
  await vi.waitFor(() => expect((vi.mocked(POST).mock.calls[0][1]!.data as URLSearchParams).toString()).toBe('add=1'));
  tile.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'mouse'}));
  tile.click();
  expect(button.getAttribute('aria-expanded')).toBe('false');
  await vi.waitFor(() => expect((vi.mocked(POST).mock.calls[1][1]!.data as URLSearchParams).toString()).toBe('repo=1'));
});

test('a read on its way when a row is toggled never takes its tick away', async () => {
  vi.mocked(POST).mockResolvedValue(new Response(null, {status: 204}));
  const {button, input, rows, sync} = mount('7');
  await open(button, input);
  const {promise, resolve: answer} = Promise.withResolvers<Response>();
  vi.mocked(GET).mockImplementationOnce(() => promise);
  rows.querySelector('.agent-sidebar-sections')!.setAttribute('data-focus', '7,1'); // another tab's change
  sync();
  await vi.waitFor(() => expect(vi.mocked(GET)).toHaveBeenCalledTimes(2));
  document.querySelector<HTMLElement>('#agent-focus-2')!.dispatchEvent(new MouseEvent('click', {bubbles: true, shiftKey: true}));
  answer(new Response(listHTML)); // read before the add: 2 unticked
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(document.querySelector('#agent-focus-2')!.getAttribute('aria-selected')).toBe('true');
});

test('a tapped button opens the list without the phone\'s keyboard, a click, a key or a screen reader with the search box ready', async () => {
  const {button, input} = mount();
  vi.mocked(GET).mockResolvedValueOnce(new Response(listHTML));
  button.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'touch'}));
  button.click();
  await vi.waitFor(() => expect(button.getAttribute('aria-expanded')).toBe('true'));
  expect(document.activeElement).not.toBe(input);
  press(button, 'Escape');
  expect(button.getAttribute('aria-expanded')).toBe('false');
  button.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'mouse'}));
  await open(button, input);
  button.click();
  await open(button, input); // a click with no press before it, as a key's or a screen reader's
  button.click();
  button.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'touch'}));
  button.dispatchEvent(new PointerEvent('pointercancel', {bubbles: true, pointerType: 'touch'})); // a scroll, no tap
  await open(button, input);
  button.click();
  button.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerType: 'touch'}));
  button.dispatchEvent(new PointerEvent('pointerup', {bubbles: true, pointerType: 'touch', clientX: -50, clientY: -50})); // lifted off it
  await open(button, input);
});

test('in the drawer the list takes its width and ends above the phone\'s keyboard, at least 160px tall', async () => {
  const wide = {matches: false};
  const media = vi.spyOn(window, 'matchMedia').mockReturnValue(wide as MediaQueryList);
  const seen = Object.assign(new EventTarget(), {offsetTop: 0, height: 600});
  const viewport = vi.spyOn(window, 'visualViewport', 'get').mockReturnValue(seen as unknown as VisualViewport);
  try {
    const {sidebar, button, input} = mount();
    Object.assign(sidebar.style, {position: 'fixed', left: '0', top: '0', width: '280px'});
    await open(button, input);
    const pop = sidebar.querySelector<HTMLElement>('#agent-focus')!;
    expect(pop.style.left).toBe('8px');
    expect(pop.style.width).toBe('264px');
    const top = button.getBoundingClientRect().bottom + 6.5;
    expect(pop.style.top).toBe(`${top}px`);
    expect(pop.style.maxHeight).toBe(`${Math.min(440, 600 - top - 8)}px`);
    Object.assign(seen, {offsetTop: 40, height: 150}); // the keyboard up in a short window, the page scrolled
    seen.dispatchEvent(new Event('resize'));
    expect(pop.style.top).toBe('48px');
    expect(pop.style.maxHeight).toBe('134px');
    wide.matches = true; // the window grew past the drawer
    window.dispatchEvent(new Event('resize'));
    expect(pop.style.width).toBe('');
  } finally {
    media.mockRestore();
    viewport.mockRestore();
  }
});
