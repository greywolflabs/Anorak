import AgentTaskGit from './AgentTaskGit.vue';
import {createApp, h, nextTick, reactive, ref} from 'vue';
import {page} from 'vitest/browser';
import type {TaskLayout} from '../features/agents/side-layout.ts';
import type {AddFailure, ClashSide, GitProject, TaskGit} from '../features/agents/task-git.ts';

vi.mock('./AgentTaskChanges.vue', () => ({default: {render: () => null}}));
vi.mock('./AgentTaskFiles.vue', async () => { // a file opens and closes as in the real one: through the event, at once
  const vue = await import('vue');
  return {default: vue.defineComponent({
    props: {sameFiles: Boolean},
    emits: ['file'],
    setup(props, {emit, expose}) {
      expose({closeFile: () => emit('file', null)});
      if (new URLSearchParams(window.location.search).get('file')) vue.onMounted(() => emit('file', 'README.md'));
      return () => [
        vue.h('button', {class: 'open-file', onClick: () => emit('file', 'README.md')}),
        vue.h('button', {class: 'close-file', onClick: () => emit('file', null)}),
        props.sameFiles ? vue.h('i', {class: 'same-files'}) : null,
      ];
    },
  })};
});
vi.mock('../modules/fetch.ts', () => ({GET: () => new Promise(() => {}), POST: () => new Promise(() => {})}));

const texts = new Proxy<Record<string, string>>({}, {get: (_, key) => ({side_hide: 'Hide %s', side_show: 'Show %s'}[String(key)] ?? String(key))});
const branch = {name: 'task/1', base: 'main', state: 'ok', head_sha: 'abc', ahead: 1, behind: 0, url: '#', base_url: '#', compare_url: '#', commits_url: '#'};

function mount(layout: TaskLayout | null = null, project?: GitProject, addFailure: AddFailure | null = null) {
  const width: string[] = [];
  const git: TaskGit = {branch, commits: [], more: 0, settling: false, files: {of: 'branch', name: 'task/1', sha: 'abc'}, project};
  const props = reactive({
    layout, layoutUrl: '/user/agents/layout', has: {issues: true}, active: true, failed: false, texts, taskUrl: '/a/b/agents/1', fileRoom: true,
    git,
    homeId: 1, homeName: 'a/b', taskIndex: 1, drives: false, busy: '', working: false, notes: null, driver: 'Mia', addFailure, onAdd: (keep?: ClashSide) => { width.push(keep ? `add ${keep}` : 'add') },
    onMergeClash: () => { width.push('merge') }, onLeaveClash: () => { props.addFailure = null },
    onFileOpen: () => { width.push('wider') }, onFileClose: () => { width.push('back') },
  });
  const root = document.createElement('div');
  document.body.append(root);
  const panel = ref();
  const app = createApp({render: () => h(AgentTaskGit, {...props, ref: panel}, {issues: () => h('p', 'issues')})});
  app.mount(root);
  const click = async (selector: string) => {
    root.querySelector<HTMLElement>(selector)!.click();
    await nextTick();
    await nextTick();
  };
  return {
    root, props, width, click, panel, card: () => root.querySelector('[data-card="changes"]'), editing: () => root.querySelector('.agent-side.editing') !== null,
    unmount: () => { app.unmount(); root.remove() },
  };
}

beforeEach(() => page.viewport(1280, 900));
afterEach(async () => {
  window.history.replaceState(null, '', window.location.pathname);
  await page.viewport(414, 896);
});

test('opening a file closes Customize, and hiding its card closes the file as its own close does', async () => {
  const c = mount();
  await nextTick();
  await c.click('.agent-side-cz-btn');
  expect(c.editing()).toBe(true);
  await c.click('.open-file');
  expect(c.editing()).toBe(false);
  expect(c.width).toEqual(['wider']);
  await c.click('.agent-side-cz-btn'); // Customize leaves the file open and the width alone
  expect(c.width).toEqual(['wider']);
  await c.click('[aria-label="Hide side_changes_files"]');
  expect(c.width).toEqual(['wider', 'back']);
  expect(c.card()!.querySelector('.open-file')).toBeNull();
  await c.click('.agent-side-cz-btn');
  expect(c.card()).toBeNull();
  c.unmount();
});

test('a link to a file opens it while its card is hidden, and the card goes with the file', async () => {
  window.history.replaceState(null, '', '?file=README.md');
  const c = mount({order: [], hidden: ['changes']});
  await vi.waitFor(() => expect(c.width).toEqual(['wider']));
  expect(c.card()!.querySelector('.open-file')).not.toBeNull();
  await c.click('.agent-side-cz-btn'); // listed as hidden, and still open
  expect(c.root.querySelector('[aria-label="Show side_changes_files"]')).not.toBeNull();
  expect(c.card()!.querySelector('.open-file')).not.toBeNull();
  await c.click('.agent-side-cz-btn');
  await c.click('.close-file');
  expect(c.card()).toBeNull();
  expect(c.width).toEqual(['wider', 'back']);
  c.unmount();
});

test('a sub-agent opening in its place closes the open file and full screen, and leaves the focus alone', async () => {
  const c = mount();
  await nextTick();
  await c.click('.open-file');
  c.panel.value.leave();
  expect(c.width).toEqual(['wider', 'back']);
  await c.click('[aria-label="git_full_screen"]');
  const dialog = c.root.querySelector('dialog')!;
  expect(dialog.open).toBe(true);
  c.panel.value.leave();
  expect(dialog.open).toBe(false);
  const elsewhere = document.createElement('button');
  c.root.append(elsewhere);
  elsewhere.focus();
  await new Promise((resolve) => { requestAnimationFrame(resolve) }); // the dialog's close event has come
  await nextTick();
  await nextTick();
  expect(document.activeElement).toBe(elsewhere);
  c.unmount();
});

test('a chat in a project has the Own branch card in place of Branch, Commits and Pull request', async () => {
  const card = (c: ReturnType<typeof mount>) => c.root.querySelector('[data-card="project"]');
  const waiting: GitProject = {state: 'not_added', head: 'abc', files: 3, compare_url: '#compare'};
  const c = mount(null, waiting);
  await nextTick();
  expect([...c.root.querySelectorAll('[data-card]')].map((el) => el.getAttribute('data-card'))).toEqual(['issues', 'project', 'changes']);
  expect(card(c)!.textContent).toContain('project_state_not_added');
  expect(card(c)!.querySelector('a')!.getAttribute('href')).toBe('#compare');
  await c.click('[data-card="project"] button');
  expect(c.width).toEqual(['add']);
  c.unmount();

  const theirs = mount(null, {...waiting, blocker: 'driver_only'}, {error: 'protected', message: 'no pushes on Fridays'});
  await nextTick();
  expect(card(theirs)!.querySelector('button')!.disabled).toBe(true);
  expect(card(theirs)!.textContent).toContain('project_blocker_driver_only');
  expect(card(theirs)!.querySelector('[role="alert"]')!.textContent).toContain('no pushes on Fridays');
  theirs.unmount();

  const added = mount(null, {state: 'added', head: 'abc', files: 0, added: {head: 'abc', commit: 'def', time: '2026-12-21T10:00:00Z', files: {added: 1, changed: 1, deleted: 0}, on_clash: 'chat'}});
  await nextTick();
  expect(card(added)!.querySelector('button')).toBeNull();
  expect(card(added)!.querySelector('a')!.getAttribute('href')).toBe('/a/b/commit/def');
  expect(card(added)!.textContent).toContain('project_kept_chat');
  added.unmount();
});

test('when the chat and the project changed the same lines, the card asks which to keep', async () => {
  const paths = ['1.md', '2.md', '3.md', '4.md', '5.md', '6.md', '7.md'];
  const c = mount(null, {state: 'not_added', head: 'abc', base: 'def', files: 3, compare_url: '#compare'});
  await nextTick();
  const card = () => c.root.querySelector<HTMLElement>('[data-card="project"]')!;
  const buttons = () => [...card().querySelectorAll('button')].map((b) => b.textContent.trim());
  card().querySelector('button')!.focus();
  c.props.addFailure = {error: 'clash', clash: {head: 'abc', base: 'def', paths}};
  await nextTick();
  await nextTick();
  expect(document.activeElement).toBe(card().querySelector('[role="status"]')); // not lost with the button pressed
  expect(document.activeElement!.textContent).toContain('project_clash_title');
  expect(card().textContent).toContain('project_clash_ask');
  expect(card().querySelector('[role="alert"]')).toBeNull();
  expect(card().querySelectorAll('.agent-git-clash-file')).toHaveLength(5);
  expect(buttons()).toEqual(['project_clash_more', 'project_clash_merge', 'project_clash_keep_chat', 'project_clash_keep_project', 'project_clash_not_now']);
  await c.click('[data-card="project"] .agent-git-link');
  expect(card().querySelectorAll('.agent-git-clash-file')).toHaveLength(7);
  for (let i = 0; i < 3; i++) card().querySelectorAll<HTMLElement>('.agent-git-clash-answers button')[i].click();
  expect(c.width).toEqual(['merge', 'add chat', 'add project']);

  c.props.addFailure = {error: 'clash', clash: {head: 'abc', base: 'def', paths: ['1.md'], kept: 'chat'}}; // a file that is a folder in the project
  await nextTick();
  expect(card().textContent).toContain('project_clash_folder');

  c.props.git.project = {...c.props.git.project!, blocker: 'turn_running'}; // nothing to answer while the agent works
  await nextTick();
  expect(buttons()).toEqual(['project_add']);
  c.props.git.project = {...c.props.git.project, blocker: undefined, base: 'newer'}; // nor for a project that moved on
  await nextTick();
  expect(buttons()).toEqual(['project_add']);
  c.props.git.project = {...c.props.git.project, base: 'def'};
  await nextTick();
  await c.click('.agent-git-clash-rest button');
  expect(buttons()).toEqual(['project_add']);
  expect(card().textContent).toContain('project_state_not_added');
  c.unmount();
});

test('a same-files chat has the Saved card in place of Branch, and no branch, Add or pull request actions', async () => {
  const c = mount();
  const save = {commit: 'def', parent: 'abc', time: '2026-12-22T10:00:00Z', files: {added: 2, changed: 0, deleted: 0}, build: 1};
  c.props.git = {
    branch: null, commits: [], more: 0, settling: false, blocker: 'same_files', files: {of: 'base', name: 'main', sha: 'abc'},
    same_files: {saves: [], history_url: '/a/b/history'},
  };
  c.props.drives = true;
  await nextTick();
  expect([...c.root.querySelectorAll('[data-card]')].map((el) => el.getAttribute('data-card'))).toEqual(['issues', 'branch', 'changes']);
  const card = () => c.root.querySelector('[data-card="branch"]')!;
  expect(card().textContent).toContain('project_saved_title');
  expect(card().textContent).toContain('project_saved_none');
  expect(card().querySelector('a')).toBeNull();
  expect(c.root.querySelector('[data-card="changes"]')!.textContent).toContain('project_saved_none'); // nothing to show yet

  c.props.git = {...c.props.git, same_files: {saves: [save], history_url: '/a/b/history'}};
  await nextTick();
  expect(card().textContent).toContain('project_saved_to_project');
  expect(card().textContent).toContain('project_files_many');
  expect(card().textContent).toContain('project_saved_turn');
  expect(card().querySelector('a')!.getAttribute('href')).toBe('/a/b/history');

  c.props.git = {...c.props.git, same_files: {saves: [save], history_url: '/a/b/history', unsaved: {reason: 'clash', paths: ['plan.md'], time: '2026-12-22T11:00:00Z'}}};
  await nextTick();
  expect(card().querySelector('.agent-git-clash-title')!.textContent).toContain('project_not_saved');
  expect(card().textContent).toContain('plan.md');
  expect(card().textContent).toContain('project_unsaved_do_clash');
  expect(card().textContent).toContain('project_saved_last'); // the last save stays under it

  c.props.git = {...c.props.git, same_files: {saves: [], history_url: '/a/b/history', unsaved: {reason: 'interrupted', time: '2026-12-22T11:00:00Z'}}};
  await nextTick();
  expect(card().querySelector('.agent-git-clash-title')!.textContent).toContain('project_unsaved_interrupted');
  expect(card().textContent).toContain('project_unsaved_kept');
  expect(card().querySelector('button')).toBeNull();
  expect(c.root.querySelector('.agent-repos-menu')).toBeNull();
  expect(c.root.querySelector('[data-card="project"]')).toBeNull(); // the Own branch card is an own-branch chat's
  expect(document.querySelector('.same-files')).not.toBeNull(); // the Files card is told, for its project-files line
  c.unmount();
});
