import {initRepoAgentTasks} from './repo-agents-list.ts';
import {runCommand} from './agents/task-commands.ts';
import {confirmModal} from './comp/ConfirmModal.ts';
import {GET} from '../modules/fetch.ts';
import {onUserEvent} from '../modules/worker.ts';

vi.mock('./agents/task-commands.ts', () => ({runCommand: vi.fn(), deleteTask: vi.fn()}));
vi.mock('./agents/task-delete.ts', () => ({deleteTaskAt: vi.fn()}));
vi.mock('./comp/ConfirmModal.ts', () => ({confirmModal: vi.fn()}));
vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));
vi.mock('../modules/toast.ts', () => ({showErrorToast: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn()}));

const row = (index: number, action: 'complete' | 'archive' | 'reopen') => `<div class="item" data-index="${index}">
  <button class="agent-task-${action}" data-url="/o/r/agents/${index}/${action === 'complete' ? 'close' : action}"></button></div>`;
const tasks = (items: string, more: boolean) => `<div id="repo-agent-tasks" data-complete-header="Complete?" data-complete-body="Sure?" data-command-failed="Failed">${items}</div>
  ${more ? '<a href="?before=1">Older</a>' : '<div class="tw-hidden" id="repo-agent-tasks-empty">None</div>'}`;
const page = (items: string, more: boolean) => `<div id="repo-agent-tasks-wrap">${tasks(items, more)}</div>`;
const rows = () => [...document.querySelectorAll<HTMLElement>('#repo-agent-tasks .item')].map((el) => el.getAttribute('data-index'));

beforeEach(() => {
  vi.mocked(runCommand).mockReset().mockResolvedValue({ok: true, status: 'idle', waiting: 0});
  vi.mocked(confirmModal).mockReset().mockResolvedValue(true);
  vi.mocked(GET).mockReset();
});

test('Complete asks first, then its row leaves and the AI tab follows', async () => {
  document.body.innerHTML = `<span id="repo-agents-waiting">2</span>${page(row(3, 'complete') + row(2, 'complete'), false)}`;
  initRepoAgentTasks();
  const button = document.querySelector<HTMLElement>('[data-index="3"] button')!;
  button.focus();
  button.click();
  await vi.waitFor(() => expect(rows()).toEqual(['2']));
  expect(document.activeElement).toBe(document.querySelector('[data-index="2"] button')); // keyboard focus stays in the list
  expect(confirmModal).toHaveBeenCalledTimes(1);
  expect(runCommand).toHaveBeenCalledWith('/o/r/agents/3/close', {});
  expect(document.querySelector('#repo-agents-waiting')!.classList.contains('tw-hidden')).toBe(true);
});

test('Archive moves its row at once, without asking', async () => {
  document.body.innerHTML = page(row(3, 'archive') + row(2, 'complete'), false);
  initRepoAgentTasks();
  document.querySelector<HTMLElement>('.agent-task-archive')!.click();
  await vi.waitFor(() => expect(rows()).toEqual(['2']));
  expect(confirmModal).not.toHaveBeenCalled();
  expect(runCommand).toHaveBeenCalledWith('/o/r/agents/3/archive', {});
});

test('Reopen moves its row at once, and the last one shows the empty list', async () => {
  document.body.innerHTML = page(row(3, 'reopen'), false);
  initRepoAgentTasks();
  const button = document.querySelector<HTMLElement>('.agent-task-reopen')!;
  button.focus();
  button.click();
  await vi.waitFor(() => expect(document.querySelector('#repo-agent-tasks')).toBeNull());
  expect(document.activeElement).toBe(document.querySelector('#repo-agent-tasks-wrap'));
  expect(confirmModal).not.toHaveBeenCalled();
  expect(document.querySelector('#repo-agent-tasks-empty')!.classList.contains('tw-hidden')).toBe(false);
});

test('the last row leaving brings the older tasks in from the live list, and they act too', async () => {
  document.body.innerHTML = page(row(3, 'complete'), true);
  vi.mocked(GET).mockResolvedValue(new Response(tasks(row(2, 'complete') + row(1, 'complete'), false)));
  initRepoAgentTasks();
  document.querySelector<HTMLElement>('.agent-task-complete')!.click();
  await vi.waitFor(() => expect(rows()).toEqual(['2', '1']));
  const url = new URL(window.location.href);
  url.searchParams.set('fragment', '1');
  expect(GET).toHaveBeenCalledWith(url.href);
  document.querySelector<HTMLElement>('[data-index="2"] button')!.click();
  await vi.waitFor(() => expect(rows()).toEqual(['1']));
});

test('a live answer read before a row left never brings it back', async () => {
  document.body.innerHTML = page(row(3, 'complete') + row(2, 'complete'), false);
  const {promise, resolve: answer} = Promise.withResolvers<Response>();
  vi.mocked(GET).mockReturnValueOnce(promise).mockResolvedValue(new Response(tasks(row(2, 'complete'), false)));
  initRepoAgentTasks();
  const live = vi.mocked(onUserEvent).mock.calls.findLast(([event]) => event === 'agent-tasks')!;
  (live[1] as () => void)(); // a refresh on its way
  document.querySelector<HTMLElement>('[data-index="3"] button')!.click();
  await vi.waitFor(() => expect(rows()).toEqual(['2']));
  answer(new Response(tasks(row(3, 'complete') + row(2, 'complete'), false)));
  await vi.waitFor(() => expect(GET).toHaveBeenCalledTimes(2));
  await vi.waitFor(() => expect(rows()).toEqual(['2']));
});
