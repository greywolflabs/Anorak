import IssueAgentTasks from './IssueAgentTasks.vue';
import {createApp} from 'vue';
import {GET} from '../modules/fetch.ts';
import {runCommand} from '../features/agents/task-commands.ts';
import {showErrorToast} from '../modules/toast.ts';
import type {IssueTaskRow} from '../features/agents/issue-tasks.ts';

vi.mock('../modules/fetch.ts', () => ({GET: vi.fn()}));
vi.mock('../modules/worker.ts', () => ({onUserEvent: vi.fn(() => () => {})}));
vi.mock('../modules/toast.ts', () => ({showErrorToast: vi.fn()}));
vi.mock('../features/agents/task-commands.ts', () => ({runCommand: vi.fn()}));

const row = (id: number, title: string, repo = ''): IssueTaskRow => ({
  id, title, repo, url: `/o/r/agents/${id}`, status_label: 'Running', status_color: 'purple',
  driver: {name: 'u', full_name: '', avatar: '/a.png', url: '/u'},
});
const json = (body: any) => Promise.resolve({ok: true, json: () => Promise.resolve(body)} as Response);
const texts = {title: 'Agent tasks', none: 'No tasks yet', start: 'Start a task', link: 'Link a task', search: 'Search', no_results: 'None', more: 'Show more', driver: 'Driven by %[1]s', err_full: 'full', err_gone: 'gone', err_failed: 'failed'};

function mount(props: Record<string, any> = {}) {
  const root = document.createElement('div');
  document.body.append(root);
  const app = createApp(IssueAgentTasks, {
    tasks: [row(9, 'newest')], issueId: 3, signedIn: true, canLink: true, listUrl: '/o/r/issues/1/agent-tasks',
    linkableUrl: '/o/r/issues/1/agent-tasks/linkable', startUrl: '/o/r/agents?issue=%231', texts, ...props,
  });
  app.mount(root);
  return {root, unmount: () => { app.unmount(); root.remove() }};
}
const titles = (root: HTMLElement) => [...root.querySelectorAll('.issue-agent-tasks-title')].map((a) => a.textContent.trim());

async function pickFirst(root: HTMLElement) {
  root.querySelector<HTMLButtonElement>('button')!.click(); // Link a task
  await vi.waitFor(() => { if (!root.querySelector('.issue-agent-tasks-results li')) throw new Error('no results'); });
  root.querySelector('.issue-agent-tasks-results li')!.dispatchEvent(new MouseEvent('mousedown', {bubbles: true}));
}

beforeEach(() => {
  vi.mocked(GET).mockReset();
  vi.mocked(runCommand).mockReset();
  vi.mocked(showErrorToast).mockReset();
});

test('linking an older task shows it at once and asks the list again', async () => {
  const {root, unmount} = mount();
  expect(root.querySelector<HTMLAnchorElement>('a.ui.button')!.getAttribute('href')).toBe('/o/r/agents?issue=%231');
  const older = row(2, 'older', 'org/other');
  vi.mocked(GET).mockImplementation(() => json({tasks: [row(9, 'newest'), older]})); // the picker leaves out the shown one
  vi.mocked(runCommand).mockResolvedValue({ok: true, status: 'idle'});
  await pickFirst(root);
  await vi.waitFor(() => { if (titles(root).length !== 2) throw new Error('not shown'); });
  expect(titles(root)).toEqual(['newest', 'older']);
  expect(root.textContent).toContain('org/other');
  expect(vi.mocked(runCommand)).toHaveBeenCalledWith('/o/r/agents/2/issues', {issue_id: 3, closes: true});
  await vi.waitFor(() => { if (vi.mocked(GET).mock.calls.every(([u]) => !u.startsWith('/o/r/issues/1/agent-tasks?'))) throw new Error('no re-read'); });
  unmount();
});

test('a refusal says why and leaves the list as it was', async () => {
  const {root, unmount} = mount();
  vi.mocked(GET).mockImplementation(() => json({tasks: [row(4, 'full one')]}));
  vi.mocked(runCommand).mockResolvedValue({ok: false, error: 'too_many'});
  await pickFirst(root);
  await vi.waitFor(() => { if (!vi.mocked(showErrorToast).mock.calls.length) throw new Error('no toast'); });
  expect(vi.mocked(showErrorToast)).toHaveBeenCalledWith('full');
  expect(titles(root)).toEqual(['newest']);
  unmount();
});

test('Show more appends the next page; no buttons for whom may not link', async () => {
  const {root, unmount} = mount({next: 9, canLink: false, startUrl: undefined, linkableUrl: undefined});
  expect(root.textContent).not.toContain('Link a task');
  expect(root.textContent).not.toContain('Start a task');
  vi.mocked(GET).mockImplementation(() => json({tasks: [row(5, 'fifth')]}));
  root.querySelector<HTMLButtonElement>('button')!.click();
  await vi.waitFor(() => { if (titles(root).length !== 2) throw new Error('not appended'); });
  expect(vi.mocked(GET)).toHaveBeenCalledWith('/o/r/issues/1/agent-tasks?limit=10&before=9');
  expect(root.textContent).not.toContain('Show more');
  unmount();
});

test('a refresh makes a Show more already on its way stale', async () => {
  const {root, unmount} = mount({next: 9});
  const more = Promise.withResolvers<Response>();
  vi.mocked(GET).mockImplementationOnce(() => more.promise)
    .mockImplementationOnce(() => json({tasks: [row(9, 'newest')]})); // the refresh: task 5 was unlinked
  root.querySelector<HTMLButtonElement>('button')!.click(); // Show more
  document.dispatchEvent(new Event('visibilitychange'));
  await vi.waitFor(() => { if (vi.mocked(GET).mock.calls.length !== 2) throw new Error('no refresh'); });
  await vi.waitFor(() => { if (root.textContent.includes('Show more')) throw new Error('not refreshed'); });
  more.resolve({ok: true, json: () => Promise.resolve({tasks: [row(5, 'unlinked')]})} as Response);
  await new Promise((r) => setTimeout(r, 0));
  expect(titles(root)).toEqual(['newest']);
  unmount();
});

test('a Show more sent while a refresh is on its way is stale once the refresh lands', async () => {
  const {root, unmount} = mount({next: 9});
  const fresh = Promise.withResolvers<Response>();
  const more = Promise.withResolvers<Response>();
  vi.mocked(GET).mockImplementationOnce(() => fresh.promise).mockImplementationOnce(() => more.promise);
  document.dispatchEvent(new Event('visibilitychange')); // the refresh goes first
  root.querySelector<HTMLButtonElement>('button')!.click(); // then Show more
  await vi.waitFor(() => { if (vi.mocked(GET).mock.calls.length !== 2) throw new Error('not both sent'); });
  fresh.resolve({ok: true, json: () => Promise.resolve({tasks: [row(9, 'newest')]})} as Response);
  await vi.waitFor(() => { if (root.textContent.includes('Show more')) throw new Error('not refreshed'); });
  more.resolve({ok: true, json: () => Promise.resolve({tasks: [row(5, 'unlinked')]})} as Response);
  await new Promise((r) => setTimeout(r, 0));
  expect(titles(root)).toEqual(['newest']);
  unmount();
});
