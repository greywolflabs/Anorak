import AgentTaskSide from './AgentTaskSide.vue';
import {createApp, h, nextTick, reactive} from 'vue';
import {sideCards, type SideCard, type TaskLayout} from '../features/agents/side-layout.ts';

const posted = vi.hoisted(() => ({bodies: [] as any[], fail: false, hold: null as Promise<void> | null, stored: null as string[] | null, hidden: [] as string[]}));
vi.mock('../modules/fetch.ts', () => ({
  GET: () => Promise.resolve(posted.stored ? Response.json({task: {order: posted.stored, hidden: posted.hidden}}) : new Response('', {status: 500})),
  POST: async (_url: string, {data}: {data: any}) => {
    posted.bodies.push(data);
    if (posted.hold) await posted.hold;
    if (posted.fail) return new Response('', {status: 500});
    if (data.kind === 'hide') posted.hidden.push(data.card);
    else if (data.kind === 'show') posted.hidden = posted.hidden.filter((id) => id !== data.card);
    else posted.stored = data.kind === 'reset' ? [...sideCards] : data.names;
    if (data.kind === 'reset') posted.hidden = [];
    return Response.json({task: {order: posted.stored ?? [], hidden: posted.hidden}});
  },
}));
vi.mock('../features/comp/ConfirmModal.ts', () => ({confirmModal: () => Promise.resolve(true)}));

const texts: Record<string, string> = {
  artifacts: 'Artifacts', epic_title: 'Epic', issues_title: 'Linked issues', repos_card_title: 'Repos', git_branch: 'Branch', git_commits: 'Commits',
  side_changes_files: 'Changes and Files', git_pull: 'Pull request', git_ci_repo: 'Pipeline change', git_upstream: 'Upstream', pipeline_runs: 'Pipeline runs',
  agents_title: 'Agents', context_title: 'Context used', mcp_title: "This repo's MCP servers", side_customize: 'Customize', side_done: 'Done', side_reset: 'Reset',
  side_reset_header: 'Back?', side_reset_body: 'Back.', side_when_any: 'when the task has any', side_if_any: 'if any', side_when_repos: 'on tasks with added repositories',
  side_when_one_repo: 'on tasks in one repository', side_move: 'Move %s', side_hide: 'Hide %s', side_show: 'Show %s',
  side_is_hidden: '%s is hidden', side_is_shown: '%s is shown', side_hidden: '%d hidden', side_place: '%[1]s, %[2]d of %[3]d', side_first: '%s is already first',
  side_last: '%s is already last', side_reset_done: "Back to Anorak's order", side_not_saved: "The change wasn't saved",
};
const shown: SideCard[] = ['issues', 'branch', 'commits', 'pull'];

function mount(more: {layout?: TaskLayout | null, url?: string, wide?: boolean, viewIn?: SideCard | null} = {}) {
  const props = reactive({
    layout: null as TaskLayout | null, url: '/user/agents/layout', has: Object.fromEntries(shown.map((id) => [id, true])), note: false, wide: true, active: true,
    viewIn: null as SideCard | null,
    foldText: (ids: SideCard[]) => ids.join(' · '), texts, ...more,
  });
  const root = document.createElement('div');
  root.className = 'agent-task-side';
  document.body.append(root);
  const card = (id: SideCard) => () => h('section', {class: 'agent-git-card', style: 'height: 60px'}, [
    h('h3', {class: 'agent-side-handle'}, [texts[{issues: 'issues_title', branch: 'git_branch', commits: 'git_commits', pull: 'git_pull'}[id as string]!], h('button', {type: 'button', class: 'in-title'}, 'x')]),
  ]);
  const app = createApp({render: () => h(AgentTaskSide, props, Object.fromEntries(shown.map((id) => [id, card(id)])))});
  app.mount(root);
  const cards = () => [...root.querySelectorAll<HTMLElement>('.agent-side-list > .agent-side-card')].filter((el) => el.style.display !== 'none').map((el) => el.getAttribute('data-card'));
  const count = () => root.querySelector('.agent-side-cz-note.count')?.textContent;
  const button = (name: string) => [...root.querySelectorAll('button')].find((b) => b.textContent.trim() === name || b.getAttribute('aria-label') === name)!;
  const pointer = (type: string, el: Element | Window, x: number, y: number, pointerType = 'mouse') => el.dispatchEvent(new PointerEvent(type, {bubbles: true, clientX: x, clientY: y, pointerId: 1, pointerType, button: 0}));
  const drag = async (from: Element, toY: number, pointerType = 'mouse') => {
    const r = from.getBoundingClientRect();
    pointer('pointerdown', from, r.left + 5, r.top + 5, pointerType);
    pointer('pointermove', window, r.left + 5, r.top + 12, pointerType);
    pointer('pointermove', window, r.left + 5, toY, pointerType);
    await nextTick();
    pointer('pointerup', window, r.left + 5, toY, pointerType);
    await new Promise((resolve) => { setTimeout(resolve, 0) }); // past the release's swallowed click
  };
  const handle = (id: SideCard) => root.querySelector(`[data-card="${CSS.escape(id)}"] .agent-side-handle`)!;
  return {root, props, cards, count, button, pointer, drag, handle, said: () => root.querySelector('[aria-live]')!.textContent.trim(), unmount: () => { app.unmount(); root.remove() }};
}

beforeEach(() => {
  posted.bodies = [];
  posted.fail = false;
  posted.hold = null;
  posted.stored = null;
  posted.hidden = [];
});
afterEach(() => new Promise((resolve) => { setTimeout(resolve, 0) })); // past a release's swallowed click

test('a mouse drags a card by its title, and the cards the page shows are sent in their new order', async () => {
  const c = mount({layout: {order: ['pull', 'issues']}});
  expect(c.cards()).toEqual(['pull', 'issues', 'branch', 'commits']);
  await c.drag(c.handle('commits'), c.root.getBoundingClientRect().top - 5);
  expect(c.cards()).toEqual(['commits', 'pull', 'issues', 'branch']);
  expect(posted.bodies).toEqual([{kind: 'move', list: 'cards', names: ['commits', 'pull', 'issues', 'branch']}]);
  c.unmount();
});

test('a press without movement, one on a control in a title, a finger and a signed-out reader move nothing', async () => {
  const c = mount();
  const title = c.handle('pull');
  const r = title.getBoundingClientRect();
  c.pointer('pointerdown', title, r.left + 5, r.top + 5);
  c.pointer('pointermove', window, r.left + 6, r.top + 7); // under the few pixels of a click
  c.pointer('pointerup', window, r.left + 6, r.top + 7);
  await c.drag(title.querySelector('.in-title')!, 0);
  await c.drag(title, 0, 'touch'); // a finger scrolls outside Customize
  expect(c.cards()).toEqual(shown);
  expect(posted.bodies).toEqual([]);
  c.unmount();

  const anon = mount({url: ''});
  await anon.drag(anon.handle('pull'), 0);
  expect(anon.cards()).toEqual(shown);
  expect(anon.root.querySelector('.agent-side-cz')).toBeNull(); // no Customize, no dots
  expect(anon.root.querySelector('.agent-side-grip')).toBeNull();
  anon.unmount();
});

test('Esc during a drag puts the card back', async () => {
  const c = mount();
  const r = c.handle('pull').getBoundingClientRect();
  c.pointer('pointerdown', c.handle('pull'), r.left + 5, r.top + 5);
  c.pointer('pointermove', window, r.left + 5, 0);
  await nextTick();
  expect(c.cards()).toEqual(['pull', 'issues', 'branch', 'commits']);
  expect(c.root.querySelector('[data-card="pull"]')!.classList.contains('drag')).toBe(true);
  window.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}));
  await nextTick();
  expect(c.cards()).toEqual(shown);
  expect(posted.bodies).toEqual([]);
  c.unmount();
});

test('a second finger anywhere on the page puts the card back', async () => {
  const c = mount();
  c.button('Customize').click();
  await nextTick();
  const dots = c.button('Move Linked issues');
  const r = dots.getBoundingClientRect();
  c.pointer('pointerdown', dots, r.left, r.top, 'touch');
  c.pointer('pointermove', window, r.left, c.root.getBoundingClientRect().top - 5, 'touch');
  await nextTick();
  expect(c.cards()[0]).toBe('issues');
  document.body.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true, pointerId: 2, pointerType: 'touch'}));
  await nextTick();
  expect(c.cards()).toEqual([...sideCards]);
  c.pointer('pointercancel', window, r.left, 0, 'touch'); // the browser took the first finger away
  c.pointer('pointerup', window, r.left, 0, 'touch');
  c.button('Done').click(); // the next tap counts
  await nextTick();
  expect(c.cards()).toEqual(shown);
  expect(posted.bodies).toEqual([]);
  c.unmount();
});

test('a save that fails during a drag drops that drag too', async () => {
  const c = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  posted.hold = promise;
  posted.fail = true;
  const top = c.root.getBoundingClientRect().top - 5;
  await c.drag(c.handle('pull'), top);
  const r = c.handle('commits').getBoundingClientRect();
  c.pointer('pointerdown', c.handle('commits'), r.left + 5, r.top + 5);
  c.pointer('pointermove', window, r.left + 5, top);
  answer();
  await vi.waitFor(() => expect(c.root.querySelector('.agent-side-cz-note')).not.toBeNull());
  expect(c.cards()[0]).toBe('commits'); // nothing changes under the pointer
  c.pointer('pointerup', window, r.left + 5, top);
  await nextTick();
  expect(c.cards()).toEqual(shown);
  expect(posted.bodies).toHaveLength(1);
  c.unmount();
});

test('a save that fails between the press and the first move drops that drag too, for the layout the server has', async () => {
  const c = mount();
  const {promise, resolve: answer} = Promise.withResolvers<void>();
  posted.hold = promise;
  posted.fail = true;
  posted.stored = ['branch', 'issues']; // moved in another tab
  const top = c.root.getBoundingClientRect().top - 5;
  await c.drag(c.handle('pull'), top);
  const r = c.handle('commits').getBoundingClientRect();
  c.pointer('pointerdown', c.handle('commits'), r.left + 5, r.top + 5);
  answer();
  await vi.waitFor(() => expect(c.root.querySelector('.agent-side-cz-note')).not.toBeNull());
  c.pointer('pointermove', window, r.left + 5, top);
  await nextTick();
  c.pointer('pointerup', window, r.left + 5, top);
  await nextTick();
  expect(c.cards()).toEqual(['branch', 'commits', 'pull', 'issues']);
  expect(posted.bodies).toHaveLength(1);
  c.unmount();
});

test('in Customize every card is listed, and the arrow keys on a card\'s dots move it, stop at the ends and keep the focus', async () => {
  const c = mount();
  c.button('Customize').click();
  await nextTick();
  expect(c.cards()).toEqual([...sideCards]);
  expect(c.root.querySelector('[data-card="runs"]')!.textContent).toContain('Pipeline runs· when the task has any');
  expect(c.root.querySelector('[data-card="repos"]')!.textContent).toContain('on tasks with added repositories');
  const key = (name: string, k: string) => c.button(name).dispatchEvent(new KeyboardEvent('keydown', {key: k, bubbles: true, cancelable: true}));

  c.button('Move Artifacts').focus();
  key('Move Artifacts', 'ArrowUp');
  await nextTick();
  expect(c.said()).toBe('Artifacts is already first');
  key('Move Artifacts', 'ArrowDown');
  await nextTick();
  await nextTick();
  expect(c.cards().slice(0, 3)).toEqual(['epic', 'artifacts', 'issues']);
  expect(c.said()).toBe('Artifacts, 2 of 15');
  expect(document.activeElement).toBe(c.button('Move Artifacts'));
  expect(posted.bodies).toEqual([{kind: 'move', list: 'cards', names: c.cards()}]);
  key("Move This repo's MCP servers", 'ArrowDown');
  await nextTick();
  expect(c.said()).toBe("This repo's MCP servers is already last");

  // a finger drags by the dots
  await c.drag(c.button('Move Commits'), c.root.getBoundingClientRect().top - 5, 'touch');
  expect(c.cards()[0]).toBe('commits');

  c.button('Reset').click();
  await vi.waitFor(() => expect(c.cards()).toEqual([...sideCards]));
  expect(posted.bodies.at(-1)).toEqual({kind: 'reset', side: 'task'});
  expect(c.said()).toBe("Back to Anorak's order");
  c.unmount();
});

test('Customize closes with Esc in the column and when Preview opens', async () => {
  const c = mount();
  c.button('Customize').click();
  await nextTick();
  c.button('Move Commits').dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}));
  await nextTick();
  expect(c.cards()).toEqual(shown);
  expect(document.activeElement).toBe(c.button('Customize'));

  c.button('Customize').click();
  await nextTick();
  expect(c.button('Done')).toBeTruthy();
  c.props.active = false;
  await nextTick();
  expect(c.cards()).toEqual(shown);
  expect(c.button('Customize')).toBeTruthy();
  c.unmount();
});

test('a save that fails goes back to the layout the server has and says so', async () => {
  const c = mount({layout: {order: ['pull', 'issues']}});
  posted.fail = true;
  await c.drag(c.handle('commits'), c.root.getBoundingClientRect().top - 5);
  expect(posted.bodies).toHaveLength(1); // the move was sent, and refused
  await vi.waitFor(() => expect(c.root.querySelector('.agent-side-cz-note')?.textContent).toBe("The change wasn't saved"));
  expect(c.cards()).toEqual(['pull', 'issues', 'branch', 'commits']);
  c.unmount();
});

test('stacked with the chat, Customize lists rows and a fold opens to its cards', async () => {
  const c = mount({wide: false});
  expect(c.root.querySelector('.agent-side-fold-line')!.textContent).toBe('branch · commits · pull');
  expect(c.cards()).toEqual(['issues']); // the Git cards wait under their line
  c.root.querySelector<HTMLElement>('.agent-side-fold-line')!.click();
  await vi.waitFor(() => expect(c.cards()).toEqual(shown));
  await c.drag(c.handle('pull'), 0); // nothing moves outside Customize on a narrow page
  expect(posted.bodies).toEqual([]);
  c.button('Customize').click();
  await nextTick();
  expect(c.root.querySelector('.agent-side-fold')).toBeNull();
  expect(c.root.querySelector('[data-card="runs"]')!.textContent).toContain('if any');
  c.unmount();
});

test('the eye hides a card and brings it back, and the count is the hidden cards this task would show', async () => {
  const c = mount({layout: {order: [], hidden: ['runs']}});
  posted.hidden = ['runs'];
  expect(c.count()).toBeUndefined(); // this task has no runs
  c.button('Customize').click();
  await nextTick();
  const eye = c.button('Hide Commits');
  eye.focus();
  eye.click();
  await nextTick();
  const card = c.root.querySelector('[data-card="commits"]')!;
  expect(card.classList.contains('off')).toBe(true);
  expect(card.querySelector('.agent-git-card')).toBeNull(); // folded to its title
  expect(card.textContent).toContain('Commits');
  expect(document.activeElement).toBe(c.button('Show Commits'));
  expect(c.said()).toBe('Commits is hidden');
  expect(c.count()).toBe('1 hidden');
  expect(posted.bodies).toEqual([{kind: 'hide', card: 'commits'}]);
  c.button('Done').click();
  await nextTick();
  expect(c.cards()).toEqual(['issues', 'branch', 'pull']);
  expect(c.count()).toBe('1 hidden');
  await c.drag(c.handle('pull'), c.root.getBoundingClientRect().top - 5); // a move sends only what shows
  expect(posted.bodies.at(-1)).toEqual({kind: 'move', list: 'cards', names: ['pull', 'issues', 'branch']});

  c.button('Customize').click();
  await nextTick();
  c.button('Show Commits').click();
  await nextTick();
  expect(posted.bodies.at(-1)).toEqual({kind: 'show', card: 'commits'});
  expect(c.said()).toBe('Commits is shown');
  expect(c.count()).toBeUndefined();
  c.button('Hide Linked issues').click();
  await nextTick();
  c.button('Reset').click();
  await vi.waitFor(() => expect(c.root.querySelector('.agent-side-card.off')).toBeNull());
  c.button('Done').click();
  await nextTick();
  expect(c.cards()).toEqual(shown);
  c.unmount();
});

test('a hide that fails shows the card again', async () => {
  const c = mount();
  posted.fail = true;
  posted.stored = [...sideCards];
  c.button('Customize').click();
  await nextTick();
  c.button('Hide Commits').click();
  await vi.waitFor(() => expect(c.root.querySelector('.agent-side-cz-note')?.textContent).toBe("The change wasn't saved"));
  expect(c.button('Hide Commits')).toBeTruthy();
  expect(c.root.querySelector('[data-card="commits"] .agent-git-card')).not.toBeNull();
  c.unmount();
});

test('a hidden card shows for as long as a view is open in it, and the focus in it goes to Customize', async () => {
  const c = mount({layout: {order: [], hidden: ['commits']}, viewIn: 'commits'});
  expect(c.cards()).toEqual(shown);
  expect(c.count()).toBeUndefined();
  c.root.querySelector<HTMLElement>('[data-card="commits"] .in-title')!.focus();
  c.props.viewIn = null;
  await vi.waitFor(() => expect(document.activeElement).toBe(c.button('Customize')));
  expect(c.cards()).toEqual(['issues', 'branch', 'pull']);
  expect(c.count()).toBe('1 hidden');
  expect(posted.bodies).toEqual([]);
  c.unmount();
});
