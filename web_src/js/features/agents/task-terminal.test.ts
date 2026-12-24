import {agentInFolder, clampDrawerHeight, dragHeight, drawerHeightKey, driverBuildTurns, folderWords, maxDrawerHeight, retriesFolder, terminalOffer, terminalPlace, terminalShortcut, turnModeAt} from './task-terminal.ts';
import type {AgentEvent} from './chat-model.ts';

test('terminalPlace', () => {
  const texts = {task_folder: "this task's folder", task_project_folder: 'your project folder, where task #%[1]d runs'};
  expect(terminalPlace(texts, {index: 7, workspace_mode: 'worktree', branch: 'task/7-add-dark-mode'})).toEqual({where: "this task's folder", branch: 'task/7-add-dark-mode'});
  expect(terminalPlace(texts, {index: 7, workspace_mode: 'worktree', branch: ''})).toEqual({where: "this task's folder", branch: ''}); // no Work turn yet
  expect(terminalPlace(texts, {index: 7, workspace_mode: 'project', branch: 'task/7-add-dark-mode'})).toEqual({where: 'your project folder, where task #7 runs', branch: ''});
});

test('drawer height', () => {
  expect(clampDrawerHeight(300, 500)).toBe(300);
  expect(clampDrawerHeight(10, 500)).toBe(84);
  expect(clampDrawerHeight(900, 500.7)).toBe(500);
  expect(clampDrawerHeight(300, 40)).toBe(84); // a window too short for both keeps four lines
  expect(clampDrawerHeight(900, Infinity)).toBe(900); // read before the page is measured
  expect(clampDrawerHeight(Number('tall'), 500)).toBe(150);
  expect(clampDrawerHeight(Number('tall'), 100)).toBe(100);
  expect(clampDrawerHeight(Infinity, 500)).toBe(150);
  expect(clampDrawerHeight(200.4, 500)).toBe(200);
  expect(maxDrawerHeight(Infinity)).toBe(Infinity);

  const key = (k: string, shiftKey = false) => drawerHeightKey({key: k, shiftKey}, 200, 500);
  expect(key('ArrowUp')).toBe(216);
  expect(key('ArrowDown')).toBe(184);
  expect(key('ArrowUp', true)).toBe(264);
  expect(key('ArrowDown', true)).toBe(136);
  expect(key('Home')).toBe(500);
  expect(key('End')).toBe(84);
  expect(key('ArrowLeft')).toBeNull();
  expect(key('Enter')).toBeNull();
  expect(drawerHeightKey({key: 'ArrowUp', shiftKey: true}, 480, 500)).toBe(500);
  expect(drawerHeightKey({key: 'ArrowDown', shiftKey: true}, 100, 500)).toBe(84);

  const start = {y: 600, height: 200};
  expect(dragHeight(start, 600, 500)).toBe(200);
  expect(dragHeight(start, 500, 500)).toBe(300);
  expect(dragHeight(start, 650, 500)).toBe(150);
  expect(dragHeight(start, 0, 500)).toBe(500);
  expect(dragHeight(start, 2000, 500)).toBe(84);
});

test('terminalShortcut', () => {
  const key = (e: Partial<KeyboardEvent>) => terminalShortcut({code: 'Backquote', ctrlKey: true, altKey: false, metaKey: false, shiftKey: false, isComposing: false, ...e});
  expect(key({})).toBe(true);
  expect(key({code: 'IntlBackslash'})).toBe(false); // the key, not what the layout prints on it
  expect(key({ctrlKey: false})).toBe(false);
  expect(key({metaKey: true})).toBe(false); // ⌘+` is the Mac's
  expect(key({altKey: true})).toBe(false);
  expect(key({shiftKey: true})).toBe(false);
  expect(key({isComposing: true})).toBe(false);
});

test('agentInFolder', () => {
  const turn = (seq: number, data: Record<string, unknown>): AgentEvent => ({seq, kind: 'turn.started', time: '', actor: {type: 'system'}, data});
  const user = (seq: number, mode: string): AgentEvent => ({seq, kind: 'message.user', time: '', actor: {type: 'user'}, data: {mode}});
  const events = [turn(2, {mode: 'build'}), turn(5, {mode: 'review'}), turn(7, {mode: 'build', fix: {round: 1}}), user(9, 'plan'), turn(10, {mode: 'plan'})];
  expect(turnModeAt([], 0, 0)).toBe('');
  expect(turnModeAt(events, 10, 10)).toBe('plan'); // a Plan message after the build: the task's phase stays build
  expect(turnModeAt(events, 10, 8)).toBe('build'); // the fix turn, as the state read at 8 is about it
  expect(turnModeAt(events, 10, 6)).toBe('review'); // events newer than the state don't count yet
  expect(turnModeAt(events.slice(0, 2), 5, 7)).toBe(''); // the state is newer than the events: wait for them
  expect(turnModeAt(events, 10, 3)).toBe('build');

  expect(agentInFolder('running', 'build')).toBe(true); // a Work turn, or a fix turn
  expect(agentInFolder('needs_you', 'build')).toBe(true); // waiting on an approval in the middle of it
  expect(agentInFolder('running', 'plan')).toBe(false); // planning reads a copy of its own
  expect(agentInFolder('running', 'review')).toBe(false); // so does a review
  expect(agentInFolder('running', 'node')).toBe(false);
  expect(agentInFolder('running', '')).toBe(false);
  for (const status of ['queued', 'plan_ready', 'idle', 'stopped', 'failed', 'done']) expect(agentInFolder(status, 'build')).toBe(false); // queued: also a lost lease's turn waiting again
});

test('driverBuildTurns', () => {
  const ev = (seq: number, kind: string, data: Record<string, unknown> = {}): AgentEvent => ({seq, kind, time: '', actor: {type: 'system'}, data});
  const events = [ev(1, 'task.created'), ev(2, 'turn.started', {mode: 'plan'}), ev(4, 'turn.started', {mode: 'build'}), ev(6, 'turn.started', {mode: 'review'}),
    ev(7, 'turn.started', {mode: 'build', fix: {round: 1}}), ev(9, 'task.takeover'), ev(11, 'turn.started', {mode: 'build'})];
  expect(driverBuildTurns([], 0, 0)).toBe(0);
  expect(driverBuildTurns(events, 11, 3)).toBe(0); // planned only
  expect(driverBuildTurns(events, 11, 8)).toBe(2); // a fix turn is a build turn; a review isn't
  expect(driverBuildTurns(events, 11, 10)).toBe(0); // the new driver's folders are their own
  expect(driverBuildTurns(events, 11, 11)).toBe(1);
  expect(driverBuildTurns(events.slice(0, 3), 4, 8)).toBeNull(); // the state is newer than the events: keep what was known
  const unprepared = [ev(1, 'turn.started', {mode: 'build'}), ev(2, 'attempt.started'), ev(3, 'turn.failed', {reason: 'workspace_failed', retryable: true})];
  expect(driverBuildTurns(unprepared, 3, 3)).toBe(0); // its folder couldn't be prepared, so there's none yet
  expect(driverBuildTurns([...unprepared, ev(4, 'turn.started', {mode: 'build'}), ev(5, 'turn.failed', {reason: 'engine_failed'})], 5, 5)).toBe(1);
  expect(driverBuildTurns([ev(1, 'turn.started', {mode: 'plan'}), ev(2, 'turn.failed', {reason: 'workspace_busy'})], 2, 2)).toBe(0);
});

test('terminalOffer', () => {
  expect(terminalOffer({terminal: true, terminal_theirs: false}, true)).toBe('drawer');
  expect(terminalOffer({terminal: true, terminal_theirs: false}, false)).toBe('link'); // a phone: the Terminal page full screen
  expect(terminalOffer({terminal: false, terminal_theirs: true}, true)).toBe('theirs');
  expect(terminalOffer({terminal: false, terminal_theirs: true}, false)).toBe('theirs');
  expect(terminalOffer({terminal: false, terminal_theirs: false}, true)).toBe('');
  expect(terminalOffer({}, false)).toBe('');
});

test('folderWords', () => {
  const words = (state: string, status: string, builds: number, working = false, drives = true) => folderWords(state, {status, builds, working, drives});
  expect(words('no_workspace', 'plan_ready', 0)).toBe('no_folder');
  expect(words('no_workspace', 'running', 1, true)).toBe('no_folder'); // the first Work turn is making it
  expect(words('no_workspace', 'idle', 1)).toBe(''); // it had one: the Terminal page's words and Reconnect
  expect(words('no_workspace', 'running', 2, true)).toBe('');
  expect(words('no_workspace', 'done', 3)).toBe('cleaned');
  expect(words('no_workspace', 'done', 0)).toBe('cleaned');
  expect(words('no_workspace', 'running', 2, true, false)).toBe('theirs'); // an old link of someone who doesn't drive it
  expect(words('no_workspace', 'done', 2, false, false)).toBe('theirs');
  expect(words('connected', 'idle', 2, false, false)).toBe(''); // a folder of their own from when they drove it
  for (const state of ['connected', 'connecting', 'offline', 'no_host', 'unmapped', 'reset']) expect(words(state, 'plan_ready', 0)).toBe(''); // only the host's answer picks them

  expect(retriesFolder('no_workspace', 'running', true)).toBe(true);
  expect(retriesFolder('no_workspace', 'needs_you', true)).toBe(true);
  expect(retriesFolder('no_workspace', 'plan_ready', false)).toBe(false);
  expect(retriesFolder('no_workspace', 'done', true)).toBe(false);
  expect(retriesFolder('offline', 'running', true)).toBe(false); // the connection retries that itself
});
