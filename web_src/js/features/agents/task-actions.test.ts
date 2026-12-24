import {isRenameKey, onPinned, taskActions, taskOffers, tellPinned} from './task-actions.ts';
import {offersPull, type TaskGit} from './task-git.ts';

const none = {drive: false, manage: false, take_over: false, reopen: false, rename: false, delete: false};
const driver = {...none, drive: true, manage: true, rename: true};
const offered = (now: Partial<Parameters<typeof taskOffers>[0]>) => {
  const offers = taskOffers({may: driver, status: 'idle', archived: false, signedIn: true, renaming: false, opensPull: false, adds: false, plansNext: false, plans: true, ...now});
  return taskActions.filter((id) => offers[id]);
};

test('the page offers what the task lets the person do now, in the box\'s order', () => {
  const running = ['stop', 'close', 'archive', 'pin', 'rename', 'mode'];
  expect(offered({status: 'running'})).toEqual(running);
  expect(offered({status: 'queued'})).toEqual(running);
  expect(offered({status: 'needs_you', opensPull: true})).toEqual(['stop', 'close', 'archive', 'pin', 'rename', 'pull', 'mode']);
  expect(offered({may: {...driver, delete: true}, status: 'stopped'})).toEqual(['resume', 'close', 'archive', 'pin', 'rename', 'mode', 'delete']);
  expect(offered({may: {...driver, reopen: true, delete: true}, status: 'done'})).toEqual(['reopen', 'archive', 'pin', 'rename', 'mode', 'delete']);
  expect(offered({may: {...driver, reopen: true}, status: 'done', archived: true})).toEqual(['reopen', 'pin', 'rename', 'mode']);
  expect(offered({renaming: true})).not.toContain('rename');
  expect(offered({adds: true})).toContain('add');
});

test('a reader gets Pin, and Take over where a teammate may; signed out there is nothing', () => {
  expect(offered({may: none, status: 'running'})).toEqual(['pin']);
  expect(offered({may: {...none, take_over: true}})).toEqual(['take_over', 'pin']);
  for (const status of ['running', 'needs_you', 'done']) expect(offered({may: {...none, take_over: true}, status})).toEqual(['pin']);
  expect(offered({may: none, signedIn: false})).toEqual([]);
});

test('an engine that can\'t plan offers no switch to Plan, only the way back to Work', () => {
  expect(offered({plans: false})).not.toContain('mode');
  expect(offered({plans: false, plansNext: true})).toContain('mode');
});

test('a pull request opens from a branch without one that nothing blocks', () => {
  const git = {branch: {name: 'task/1'}} as TaskGit;
  expect(offersPull(git)).toBe(true);
  expect([null, {...git, branch: null}, {...git, blocker: 'driver_only'}, {...git, pull: {index: 1}} as TaskGit].map(offersPull)).toEqual([false, false, false, false]);
});

test('F2 is the open task\'s outside a text box, the terminal and the task list\'s rows', () => {
  document.body.innerHTML = '<main id="chat" tabindex="-1"></main><textarea id="reply"></textarea><input id="find"><div contenteditable="true"><i id="editor"></i></div><div class="xterm" tabindex="-1" id="terminal"></div><a class="agent-sidebar-task"><b id="row"></b></a>';
  const pressed = (id: string, more: KeyboardEventInit = {}) => {
    let is = false;
    document.addEventListener('keydown', (e) => { is = isRenameKey(e) }, {once: true});
    document.querySelector(id)!.dispatchEvent(new KeyboardEvent('keydown', {key: 'F2', bubbles: true, ...more}));
    return is;
  };
  expect(['body', '#chat'].map((id) => pressed(id))).toEqual([true, true]);
  expect(['#reply', '#find', '#editor', '#terminal', '#row'].map((id) => pressed(id))).toEqual([false, false, false, false, false]);
  expect([{shiftKey: true}, {ctrlKey: true}, {altKey: true}, {key: 'F3'}].map((more) => pressed('body', more))).toEqual([false, false, false, false]);
});

test('a pin is told until the listener leaves', () => {
  const told = vi.fn();
  const leave = onPinned(told);
  tellPinned({url: '/a/b/agents/1', pinned: true});
  leave();
  tellPinned({url: '/a/b/agents/1', pinned: false});
  expect(told.mock.calls).toEqual([[{url: '/a/b/agents/1', pinned: true}]]);
});
