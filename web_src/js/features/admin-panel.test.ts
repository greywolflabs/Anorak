import {GET} from '../modules/fetch.ts';
import {initAdminPanel} from './admin-panel.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));

const answer = (counts: Record<string, unknown> | null) => Promise.resolve(counts ? Response.json(counts) : new Response('', {status: 500}));
const text = (key: string) => [...document.querySelectorAll('[data-admin-count]')].find((el) => el.getAttribute('data-admin-count') === key)!.textContent;

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true };
  HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) { this.open = false };
  document.body.innerHTML = `<button class="navbar-admin" aria-label="Admin" data-tooltip-content="Admin"></button>
    <dialog id="admin-panel" data-url="/-/admin/panel"><button class="admin-panel-close"></button>
    <div class="admin-panel-release tw-hidden"><b data-release="version" data-format="Anorak v%s is out"></b>
    <span data-release="running" data-format="You run v%s"></span><a data-release="notes"></a>
    <button data-how="button" data-upgrade-version="">Upgrade</button><div data-how="command"></div><div data-how="token"></div></div>
    <b data-admin-count="selfCheck" data-ok="Healthy"></b><span data-admin-count="users"></span><span data-admin-count="runners"></span>
    <p class="admin-panel-failed tw-hidden"></p></dialog>`;
  initAdminPanel();
});

const openPanel = async () => {
  document.querySelector<HTMLButtonElement>('.navbar-admin')!.click();
  await vi.waitFor(() => expect(text('users')).not.toBe('…'));
};

test('each opening fills the numbers, and a failed load says so with dashes', async () => {
  const panel = document.querySelector<HTMLDialogElement>('#admin-panel')!;
  vi.mocked(GET).mockReturnValueOnce(answer({selfCheck: 0, users: 12, runners: -1}));
  await openPanel();
  expect([text('selfCheck'), text('users'), text('runners')]).toEqual(['Healthy', '12', '–']);
  expect(document.querySelector('.admin-panel-failed')!.classList.contains('tw-hidden')).toBe(true);

  document.querySelector<HTMLButtonElement>('.admin-panel-close')!.click();
  expect(panel.open).toBe(false);
  vi.mocked(GET).mockReturnValueOnce(answer(null));
  await openPanel();
  expect([text('selfCheck'), text('users')]).toEqual(['–', '–']);
  expect(document.querySelector('.admin-panel-failed')!.classList.contains('tw-hidden')).toBe(false);
  panel.close();
});

test('an answer for an earlier opening is dropped', async () => {
  const panel = document.querySelector<HTMLDialogElement>('#admin-panel')!;
  let late!: (r: Response) => void;
  vi.mocked(GET).mockReturnValueOnce(new Promise((resolve) => late = resolve));
  document.querySelector<HTMLButtonElement>('.navbar-admin')!.click();
  panel.close();
  vi.mocked(GET).mockReturnValueOnce(answer({selfCheck: 2, users: 5}));
  await openPanel();
  late(Response.json({selfCheck: 0, users: 99}));
  await new Promise((r) => setTimeout(r, 0));
  expect([text('selfCheck'), text('users')]).toEqual(['2', '5']);
});

test('the box shows the release as text and the dot goes, until a release is no longer offered', async () => {
  const panel = document.querySelector<HTMLDialogElement>('#admin-panel')!;
  const box = document.querySelector('.admin-panel-release')!;
  panel.close(); // the test before leaves it open
  const cog = document.querySelector('.navbar-admin')!;
  cog.innerHTML = '<i class="navbar-admin-dot"></i>';
  cog.setAttribute('aria-label', 'Admin: a new release is out');
  vi.mocked(GET).mockReturnValueOnce(answer({users: 1, release: {version: '<b>1.0.0</b>', running: '0.9.0', notes: 'https://docs.anorak.sh/changelog/#100', how: 'button'}}));
  await openPanel();
  expect(box.classList.contains('tw-hidden')).toBe(false);
  expect(box.querySelector('b')!.innerHTML).toBe('Anorak v&lt;b&gt;1.0.0&lt;/b&gt; is out');
  expect(box.querySelector('span')!.textContent).toBe('You run v0.9.0');
  expect(box.querySelector('a')!.getAttribute('href')).toBe('https://docs.anorak.sh/changelog/#100');
  expect(cog.querySelector('.navbar-admin-dot')).toBeNull();
  expect(cog.getAttribute('aria-label')).toBe('Admin');
  const shown = () => [...box.querySelectorAll('[data-how]')].filter((el) => !el.classList.contains('tw-hidden')).map((el) => el.getAttribute('data-how'));
  expect(shown()).toEqual(['button']);
  expect(box.querySelector('button')!.getAttribute('data-upgrade-version')).toBe('<b>1.0.0</b>');
  panel.close();

  vi.mocked(GET).mockReturnValueOnce(answer(null));
  await openPanel();
  expect(box.classList.contains('tw-hidden')).toBe(false); // a failed load keeps what it showed
  panel.close();
  vi.mocked(GET).mockReturnValueOnce(answer({users: 1, release: {version: '1.0.1', running: '0.9.0', notes: 'https://example.com/changelog', how: 'token'}}));
  await openPanel();
  expect(box.querySelector('a')!.hasAttribute('href')).toBe(false);
  expect(shown()).toEqual(['token']);
  panel.close();
  vi.mocked(GET).mockReturnValueOnce(answer({users: 1, release: null}));
  await openPanel();
  expect(box.classList.contains('tw-hidden')).toBe(true);
  panel.close();
});

test("the page's keys rest while it is open", () => {
  const seen = vi.fn();
  document.addEventListener('keydown', seen);
  document.querySelector('#admin-panel')!.dispatchEvent(new KeyboardEvent('keydown', {key: 'k', ctrlKey: true, bubbles: true}));
  expect(seen).not.toHaveBeenCalled();
  document.removeEventListener('keydown', seen);
});
