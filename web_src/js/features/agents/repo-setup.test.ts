import {GET, POST} from '../../modules/fetch.ts';
import {initRepoSetup} from './repo-setup.ts';

vi.mock('../../modules/fetch.ts', () => ({GET: vi.fn(), POST: vi.fn()}));
vi.mock('../../modules/toast.ts', () => ({showErrorToast: vi.fn()}));
Element.prototype.scrollIntoView = vi.fn(); // jsdom has none

const group = (links: string) => `<div class="agent-sidebar-repo-group" data-repo="1"><div class="agent-sidebar-links">${links}<button type="button" class="agent-sidebar-setup" data-repo="1" data-setup-url="/o/r/agents/sidebar/setup" aria-expanded="false">+</button></div></div>`;
const popupHTML = (issues: boolean) => `<label class="agent-setup-row"><input type="checkbox" name="link" value="code" checked></label><label class="agent-setup-row"><input type="checkbox" name="link" value="issues"${issues ? ' checked' : ''}></label><button type="button" data-do="reset">Reset</button>`;

function setup() {
  document.body.innerHTML = `<aside id="agent-sidebar" data-setup-failed="failed"><div class="agent-sidebar-rows">${group('<a href="/o/r/issues">Issues</a>')}</div><div id="agent-setup" hidden></div></aside>`;
  const sidebar = document.querySelector<HTMLElement>('#agent-sidebar')!;
  const rows = sidebar.querySelector<HTMLElement>('.agent-sidebar-rows')!;
  const refresh = vi.fn(async () => {});
  const {morphed, openUnder} = initRepoSetup(sidebar, rows, refresh);
  return {rows, popup: sidebar.querySelector<HTMLElement>('#agent-setup')!, refresh, morphed, openUnder, sidebar};
}

async function openPopup(rows: HTMLElement) {
  vi.mocked(GET).mockResolvedValueOnce(new Response(popupHTML(true)));
  rows.querySelector<HTMLButtonElement>('.agent-sidebar-setup')!.click();
  await vi.waitFor(() => expect(document.activeElement).toBe(document.querySelector('#agent-setup input')));
}

test('a tick saves at once and refreshes the links, no reload', async () => {
  const {rows, popup, refresh} = setup();
  await openPopup(rows);
  expect(popup.hidden).toBe(false);
  expect(rows.querySelector('.agent-sidebar-setup')!.getAttribute('aria-expanded')).toBe('true');

  vi.mocked(POST).mockResolvedValueOnce(new Response(popupHTML(false)));
  const issues = popup.querySelector<HTMLInputElement>('input[value="issues"]')!;
  issues.click();
  await vi.waitFor(() => expect(refresh).toHaveBeenCalledWith(true));
  expect(POST).toHaveBeenCalledWith('/o/r/agents/sidebar/setup', {data: new URLSearchParams({link: 'issues', on: 'false'})});
  expect(issues.checked).toBe(false);
});

test('Escape closes the popup and gives the focus back to its "+"', async () => {
  const {rows, popup} = setup();
  await openPopup(rows);
  popup.querySelector('input')!.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));
  expect(popup.hidden).toBe(true);
  expect(document.activeElement).toBe(rows.querySelector('.agent-sidebar-setup'));
});

test('a sidebar refresh keeps an open popup, its focus too', async () => {
  const {rows, popup, morphed} = setup();
  await openPopup(rows);
  const focused = document.activeElement;
  rows.innerHTML = group(''); // the refreshed rows, their "+" a new button
  morphed();
  expect(popup.hidden).toBe(false);
  expect(document.activeElement).toBe(focused);
  expect(rows.querySelector('.agent-sidebar-setup')!.getAttribute('aria-expanded')).toBe('true');

  rows.replaceChildren(); // the repo closed or gone
  morphed();
  expect(popup.hidden).toBe(true);
});

test('of two "+" clicked quickly, the later one\'s popup shows', async () => {
  const {rows, popup} = setup();
  rows.insertAdjacentHTML('beforeend', group('').replaceAll('data-repo="1"', 'data-repo="2"').replace('/o/r/', '/o/r2/'));
  const first = Promise.withResolvers<Response>();
  vi.mocked(GET).mockReturnValueOnce(first.promise).mockResolvedValueOnce(new Response('<input type="checkbox" value="second">'));
  const [one, two] = rows.querySelectorAll<HTMLButtonElement>('.agent-sidebar-setup');
  one.click();
  two.click();
  await vi.waitFor(() => expect(popup.querySelector('input')?.value).toBe('second'));
  first.resolve(new Response('<input type="checkbox" value="first">'));
  await first.promise;
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(popup.querySelector('input')!.value).toBe('second');
  expect(two.getAttribute('aria-expanded')).toBe('true');
  expect(one.getAttribute('aria-expanded')).toBe('false');
});

test('a closed repo\'s tile opens its popup, and a picked colour saves and tells the page', async () => {
  const {rows, popup, refresh} = setup();
  rows.innerHTML = '<div class="agent-sidebar-repo-group" data-repo="1"><div class="agent-sidebar-repo-line"><button type="button" class="agent-sidebar-repo-tile" data-repo="1" data-setup-url="/o/r/agents/sidebar/setup" aria-expanded="false"></button></div></div>';
  const markPopup = (color: string) => `<div class="agent-setup-head"><span class="repo-tile" data-color="${color}" data-pick=""></span></div>${
    ['grey', 'blue'].map((c) => `<label><input type="radio" name="color" value="${c}"${c === color ? ' checked' : ''}></label>`).join('')}<button type="button" data-do="reset">Reset</button>`;
  vi.mocked(GET).mockResolvedValueOnce(new Response(markPopup('grey')));
  const tile = rows.querySelector<HTMLButtonElement>('.agent-sidebar-repo-tile')!;
  tile.click();
  await vi.waitFor(() => expect(document.activeElement).toBe(popup.querySelector('input[value="grey"]')));
  expect(tile.getAttribute('aria-expanded')).toBe('true');

  const reset = popup.querySelector<HTMLButtonElement>('[data-do]')!; // Tab wraps over the picked radio only, as the browser's Tab does
  reset.focus();
  reset.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', bubbles: true, cancelable: true}));
  expect(document.activeElement).toBe(popup.querySelector('input[value="grey"]'));

  const marked = vi.fn();
  window.addEventListener('agent-repo-mark', marked);
  vi.mocked(POST).mockResolvedValueOnce(new Response(markPopup('blue')));
  const blue = popup.querySelector<HTMLInputElement>('input[value="blue"]')!;
  blue.click();
  await vi.waitFor(() => expect(refresh).toHaveBeenCalledWith(true));
  expect(POST).toHaveBeenCalledWith('/o/r/agents/sidebar/setup', {data: new URLSearchParams({color: 'blue'})});
  expect(marked).toHaveBeenCalledOnce();
  expect(marked.mock.calls[0][0].detail).toEqual({repo: '1', color: 'blue', icon: ''});
  window.removeEventListener('agent-repo-mark', marked);
});

test('opened from outside the rows it sits under the given button through refreshes, and Esc goes back to it', async () => {
  const {popup, morphed, openUnder, sidebar} = setup();
  sidebar.insertAdjacentHTML('afterbegin', '<button class="agent-sidebar-focus" aria-expanded="false"></button><span class="gear" data-repo="1" data-setup-url="/o/r/agents/sidebar/setup"></span>');
  const under = sidebar.querySelector<HTMLElement>('.agent-sidebar-focus')!;
  vi.mocked(GET).mockResolvedValueOnce(new Response(popupHTML(true)));
  openUnder(sidebar.querySelector<HTMLElement>('.gear')!, under);
  await vi.waitFor(() => expect(popup.hidden).toBe(false));
  expect(under.getAttribute('aria-expanded')).toBe('false'); // it says what it opens itself
  morphed();
  expect(popup.hidden).toBe(false);
  popup.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));
  expect(popup.hidden).toBe(true);
  expect(document.activeElement).toBe(under);
});
