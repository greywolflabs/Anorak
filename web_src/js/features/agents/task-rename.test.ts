import {initTaskActions, startRename} from './task-rename.ts';
import {runCommand} from './task-commands.ts';
import {deleteTaskAt} from './task-delete.ts';
import {confirmModal} from '../comp/ConfirmModal.ts';
import {showErrorToast} from '../../modules/toast.ts';

vi.mock('./task-commands.ts', () => ({runCommand: vi.fn()}));
vi.mock('../comp/ConfirmModal.ts', () => ({confirmModal: vi.fn()}));
vi.mock('./task-delete.ts', () => ({deleteTaskAt: vi.fn()}));
vi.mock('../../modules/toast.ts', () => ({showErrorToast: vi.fn()}));

const released = vi.fn();
const setup = () => {
  document.body.innerHTML = `<div id="rows"><a class="row" href="#" data-title="Old" data-rename-url="/o/r/agents/1/title"><span class="title">Old</span></a></div>`;
  const row = document.querySelector<HTMLElement>('.row')!;
  row.parentElement!.addEventListener('live-release', released);
  startRename(row, {titleEl: row.querySelector('.title')!, url: '/o/r/agents/1/title', current: 'Old', texts: {rename: 'Rename', label: 'Task title', failed: 'Failed'}});
  return {row, input: document.querySelector<HTMLInputElement>('.agent-rename input')!};
};
const shown = (row: HTMLElement) => [row.querySelector('.title')!.textContent, row.getAttribute('data-title')];
const press = (el: Element, key: string, init: KeyboardEventInit = {}) => el.dispatchEvent(new KeyboardEvent('keydown', {key, bubbles: true, cancelable: true, ...init}));
const blur = (el: Element) => el.dispatchEvent(new FocusEvent('blur'));

beforeEach(() => {
  released.mockReset();
  vi.mocked(runCommand).mockReset().mockResolvedValue({ok: true, status: 'idle', title: 'New ***'});
  vi.mocked(showErrorToast).mockReset();
});

test('Enter saves, the same text too, and the row shows the title as stored', async () => {
  const {row, input} = setup();
  expect(row.classList.contains('tw-hidden')).toBe(true);
  expect(document.querySelector('[data-live-hold] input')).toBe(input);
  expect([input.value, input.selectionStart, input.selectionEnd]).toEqual(['Old', 0, 3]);
  press(input, 'Enter', {isComposing: true}); // the IME's
  expect(runCommand).not.toHaveBeenCalled();
  input.value = 'New secret';
  press(input, 'Enter');
  expect(document.querySelector('.agent-rename')).toBeNull();
  expect(row.classList.contains('tw-hidden')).toBe(false);
  expect(document.activeElement).toBe(row);
  expect(shown(row)).toEqual(['New secret', 'New secret']);
  expect(runCommand).toHaveBeenCalledWith('/o/r/agents/1/title', {title: 'New secret'});
  await vi.waitFor(() => expect(released).toHaveBeenCalledTimes(1));
  expect(shown(row)).toEqual(['New ***', 'New ***']);

  press(setup().input, 'Enter'); // keeps an automatic title for good
  expect(runCommand).toHaveBeenLastCalledWith('/o/r/agents/1/title', {title: 'Old'});
});

test('Esc cancels without closing the drawer, and the blur that follows saves nothing', () => {
  const drawer = vi.fn();
  document.addEventListener('keydown', drawer);
  const {row, input} = setup();
  input.value = 'New';
  press(input, 'Escape');
  blur(input);
  expect(drawer).not.toHaveBeenCalled();
  expect(runCommand).not.toHaveBeenCalled();
  expect(shown(row)).toEqual(['Old', 'Old']);
  expect(document.activeElement).toBe(row);
  expect(released).toHaveBeenCalledTimes(1);
  document.removeEventListener('keydown', drawer);
});

test('leaving the input saves a changed title, and cancels an unchanged or empty one', async () => {
  for (const value of ['Old', '  ']) {
    const {input} = setup();
    input.value = value;
    blur(input);
  }
  expect(runCommand).not.toHaveBeenCalled();
  expect(released).toHaveBeenCalledTimes(2);

  const {row, input} = setup();
  input.value = 'New';
  blur(input);
  expect(runCommand).toHaveBeenCalledWith('/o/r/agents/1/title', {title: 'New'});
  await vi.waitFor(() => expect(released).toHaveBeenCalledTimes(3));
  expect(shown(row)).toEqual(['New ***', 'New ***']);
});

test('a refused rename says so, and the live refresh brings the real title', async () => {
  vi.mocked(runCommand).mockResolvedValue({ok: false, error: 'forbidden'});
  const {input} = setup();
  input.value = 'New';
  press(input, 'Enter');
  await vi.waitFor(() => expect(released).toHaveBeenCalledTimes(1));
  expect(showErrorToast).toHaveBeenCalledWith('Failed');
});

test('the row holds live refreshes until the rename is answered', async () => {
  const {promise, resolve} = Promise.withResolvers<Awaited<ReturnType<typeof runCommand>>>();
  vi.mocked(runCommand).mockReturnValueOnce(promise);
  const {row, input} = setup();
  input.value = 'New';
  press(input, 'Enter');
  expect(row.hasAttribute('data-live-hold')).toBe(true);
  expect(released).not.toHaveBeenCalled();
  resolve({ok: true, status: 'idle', title: 'New'});
  await vi.waitFor(() => expect(released).toHaveBeenCalledTimes(1));
  expect(row.hasAttribute('data-live-hold')).toBe(false);
});

test('the menu offers Rename and Delete as each row allows, and a deleted row is handed back', async () => {
  document.body.innerHTML = `<div id="rows" data-delete="Delete">
    <a class="row" href="#" data-rename-url="/o/r/agents/1/title" data-delete-url="/o/r/agents/1/delete">One</a>
    <a class="row" href="#" data-delete-url="/o/r/agents/2/delete">Two</a>
    <a class="row" href="#">Three</a></div>`;
  const deleted = vi.fn();
  initTaskActions(document.querySelector('#rows')!, '.row', (row) => row, {rename: 'Rename', label: 'Task title', failed: 'Failed'}, {deleted, pinned: vi.fn()});
  const [one, two, three] = document.querySelectorAll<HTMLElement>('.row');
  const menu = (row: HTMLElement) => {
    const native = row.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true}));
    return native ? null : [...document.querySelectorAll('[role="menuitem"]')].map((el) => el.textContent);
  };
  const escape = () => document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
  expect(menu(one)).toEqual(['Rename', 'Delete']);
  escape();
  expect(menu(three)).toBeNull(); // the browser's own
  expect(menu(two)).toEqual(['Delete']);

  vi.mocked(deleteTaskAt).mockResolvedValueOnce(false); // cancelled or refused
  document.querySelector<HTMLElement>('[role="menuitem"]')!.click();
  await vi.waitFor(() => expect(deleteTaskAt).toHaveBeenCalledWith(two, '/o/r/agents/2/delete'));
  await new Promise((resolve) => { setTimeout(resolve, 0) }); // the first question is over
  expect(deleted).not.toHaveBeenCalled();

  vi.mocked(deleteTaskAt).mockResolvedValueOnce(true);
  menu(two);
  document.querySelector<HTMLElement>('[role="menuitem"]')!.click();
  await vi.waitFor(() => expect(deleted).toHaveBeenCalledWith(two));
});

test('the menu completes after asking and archives at once, handing the row to onClosed', async () => {
  document.body.innerHTML = `<div id="rows" data-delete="Delete" data-complete="Complete" data-archive="Archive" data-complete-header="Complete?" data-complete-body="Sure?" data-command-failed="Failed">
    <a class="row" href="#" data-close-url="/o/r/agents/1/close" data-archive-url="/o/r/agents/1/archive" data-delete-url="/o/r/agents/1/delete">One</a></div>`;
  const deleted = vi.fn(), closed = vi.fn();
  initTaskActions(document.querySelector('#rows')!, '.row', (row) => row, {rename: 'Rename', label: 'Task title', failed: 'Failed'}, {deleted, closed, pinned: vi.fn()});
  const one = document.querySelector<HTMLElement>('.row')!;
  const pick = (label: string) => {
    one.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true}));
    const items = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(items.map((el) => el.textContent)).toEqual(['Complete', 'Archive', 'Delete']);
    items.find((el) => el.textContent === label)!.click();
  };
  vi.mocked(confirmModal).mockResolvedValueOnce(false);
  pick('Complete');
  pick('Complete'); // while the first is still asking
  await vi.waitFor(() => expect(confirmModal).toHaveBeenCalledTimes(1));
  expect(runCommand).not.toHaveBeenCalled();

  pick('Archive');
  await vi.waitFor(() => expect(closed).toHaveBeenCalledWith(one));
  expect(runCommand).toHaveBeenCalledWith('/o/r/agents/1/archive', {});
  expect(confirmModal).toHaveBeenCalledTimes(1);
  expect(deleted).not.toHaveBeenCalled();
});

test('Pin and Unpin lead the menu, also on a row with nothing else, and hand over once saved', async () => {
  document.body.innerHTML = `<div id="rows" data-pin="Pin" data-unpin="Unpin" data-delete="Delete" data-command-failed="Failed">
    <a class="row" href="#" data-pin-url="/o/r/agents/1/pin">One</a>
    <a class="row" href="#" data-unpin-url="/o/r/agents/2/unpin" data-delete-url="/o/r/agents/2/delete">Two</a></div>`;
  const pinned = vi.fn();
  initTaskActions(document.querySelector('#rows')!, '.row', (row) => row, {rename: 'Rename', label: 'Task title', failed: 'Failed'}, {deleted: vi.fn(), pinned});
  const [one, two] = document.querySelectorAll<HTMLElement>('.row');
  const menu = (row: HTMLElement) => {
    row.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true}));
    return [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
  };
  expect(menu(two).map((el) => el.textContent)).toEqual(['Unpin', 'Delete']);
  document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
  const items = menu(one);
  expect(items.map((el) => el.textContent)).toEqual(['Pin']);

  vi.mocked(runCommand).mockResolvedValueOnce({ok: false, error: 'failed'});
  items[0].click();
  await vi.waitFor(() => expect(showErrorToast).toHaveBeenCalledWith('Failed'));
  expect(pinned).not.toHaveBeenCalled();

  menu(one)[0].click();
  await vi.waitFor(() => expect(pinned.mock.calls).toEqual([[{url: '/o/r/agents/1', pinned: true}]]));
  expect(runCommand).toHaveBeenLastCalledWith('/o/r/agents/1/pin', {});
});
