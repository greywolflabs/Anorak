import {format} from './added-repos.ts';
import type {AgentEvent} from './chat-model.ts';

// TaskTerminal is what the task page's terminal drawer gets from the server, for a doer who may run the repo's agents
export type TaskTerminal = {socket_url: string, page_url: string, repo_page_url: string, sign_in_url: string, texts: Record<string, string>};

// TerminalFacts is the least of a task the Terminal page opened from it reads, and reads again as the agent host answers
export type TerminalFacts = {status: string, working: boolean, builds: number, drives: boolean, driver: string};

// terminalPlace is where the drawer's shell is: the task's own folder, or the one project folder its repo keeps for
// all the person's tasks, which may be on another task's branch, so it gets no branch
export function terminalPlace(texts: Record<string, string>, task: {index: number, workspace_mode?: string, branch?: string}): {where: string, branch: string} {
  if (task.workspace_mode === 'project') return {where: format(texts.task_project_folder, task.index), branch: ''};
  return {where: texts.task_folder, branch: task.branch ?? ''};
}

// terminalOffer is what the task's Terminal button does: the driver's opens the drawer on a computer and the Terminal
// page full screen on a phone, where a drawer has no room; someone else's shows greyed
export function terminalOffer(may: {terminal?: boolean, terminal_theirs?: boolean}, wide: boolean): 'drawer' | 'link' | 'theirs' | '' {
  if (may.terminal) return wide ? 'drawer' : 'link';
  return may.terminal_theirs ? 'theirs' : '';
}

// the drawer's screen height: at least four lines of xterm's 14px text and its 12px padding, eight lines at first
export const drawerMin = 84;
export const drawerDefault = 150;

// room is what the window leaves for the screen under the task's title and its message box, Infinity before it's measured
export const maxDrawerHeight = (room: number) => Math.max(drawerMin, Math.floor(room));

export function clampDrawerHeight(px: number, room: number): number {
  if (!Number.isFinite(px)) return Math.min(drawerDefault, maxDrawerHeight(room)); // whatever storage held
  return Math.min(Math.max(Math.round(px), drawerMin), maxDrawerHeight(room));
}

const keySteps: Record<string, number> = {ArrowUp: 1, ArrowDown: -1}; // the edge is on top, so Up makes it taller

// drawerHeightKey is the height a key on the edge asks for, null for a key it doesn't handle; Home is the top, the tallest
export function drawerHeightKey(e: {key: string, shiftKey: boolean}, px: number, room: number): number | null {
  if (e.key === 'Home') return maxDrawerHeight(room);
  if (e.key === 'End') return drawerMin;
  const step = keySteps[e.key];
  return step ? clampDrawerHeight(px + step * (e.shiftKey ? 64 : 16), room) : null;
}

export const dragHeight = (start: {y: number, height: number}, clientY: number, room: number) => clampDrawerHeight(start.height + start.y - clientY, room);

// terminalShortcut is Ctrl+` by the key left of 1, wherever the layout puts the backtick; Ctrl also on a Mac, whose ⌘+` switches windows
export const terminalShortcut = (e: Pick<KeyboardEvent, 'code' | 'ctrlKey' | 'altKey' | 'metaKey' | 'shiftKey' | 'isComposing'>) =>
  e.code === 'Backquote' && e.ctrlKey && !e.altKey && !e.metaKey && !e.shiftKey && !e.isComposing;

// turnModeAt is the mode of the turn the task's state at journal seq `at` is about: plan, build (a fix turn too), review or
// node; '' before any, and while the events read so far (to `head`) are behind that state, which the feed reads apart
export function turnModeAt(events: AgentEvent[], head: number, at: number): string {
  if (head < at) return '';
  return events.findLast((e) => e.kind === 'turn.started' && e.seq! <= at)?.data?.mode ?? '';
}

// agentInFolder is the agent being in the drawer's folder now: a build turn under way, also while it waits on an approval;
// plan and review turns read a copy of their own, and the task's phase stays build after a later plan turn, so it can't tell
export const agentInFolder = (status: string, turnMode: string) => turnMode === 'build' && (status === 'running' || status === 'needs_you');

// driverBuildTurns is how many build turns the task's driver has had since they took it, with the events to journal seq
// `at` (the page holds the journal from its start): each person's folders are their own, so only those turns made the
// driver's, and not one whose folder couldn't be prepared; null while the events read are behind
export function driverBuildTurns(events: AgentEvent[], head: number, at: number): number | null {
  if (head < at) return null;
  let builds = 0;
  let building = false; // the latest turn is a build turn
  for (const e of events) {
    if (e.seq! > at) break;
    if (e.kind === 'task.takeover') {
      builds = 0;
      building = false;
    } else if (e.kind === 'turn.started') {
      building = e.data?.mode === 'build';
      if (building) builds++;
    } else if (building && e.kind === 'turn.failed' && String(e.data?.reason ?? '').startsWith('workspace_')) {
      builds--; // the host couldn't prepare its folder
      building = false;
    }
  }
  return builds;
}

export type FolderWords = 'theirs' | 'no_folder' | 'cleaned' | '';

// folderWords is what the task's terminal says when the agent host answers that the folder isn't ready, '' for the
// Terminal page's words: the folder is the driver's, for someone who follows an old link; a completed task's folder is
// cleaned up; before the driver's first build turn has made it, there is none yet
export function folderWords(state: string, task: {status: string, builds: number, working: boolean, drives: boolean}): FolderWords {
  if (state !== 'no_workspace') return '';
  if (!task.drives) return 'theirs';
  if (task.status === 'done') return 'cleaned';
  return task.builds === 0 || task.builds === 1 && task.working ? 'no_folder' : '';
}

// retriesFolder is the drawer trying again by itself: a build turn under way makes the folder or has it
export const retriesFolder = (state: string, status: string, working: boolean) => state === 'no_workspace' && working && status !== 'done';
