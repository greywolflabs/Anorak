import type {SvgName} from '../../svg.ts';

// What the open task's page lets the person do right now: its buttons and the jump box's This task group
// both read it, so neither offers what the other doesn't.

export const taskActions = ['take_over', 'stop', 'resume', 'close', 'reopen', 'archive', 'pin', 'rename', 'add', 'pull', 'mode', 'delete'] as const; // in the box's order
export type TaskActionID = typeof taskActions[number];
export type TaskAction = {id: TaskActionID, label: string, icon: SvgName, run: () => unknown, keys?: string, hint?: string, red?: boolean};
export type TaskPage = {repoId: number, index: number, title: () => string, actions: () => TaskAction[]};

type TaskNow = {
  may: Record<string, boolean>, status: string, archived: boolean, signedIn: boolean, renaming: boolean,
  opensPull: boolean, // task-git.ts's offersPull
  adds: boolean, // task-git.ts's offersAdd
  plansNext: boolean, plans: boolean, // the reply box is on Plan, the engine can plan
};

export function taskOffers({may, status, archived, signedIn, renaming, opensPull, adds, plansNext, plans}: TaskNow): Record<TaskActionID, boolean> {
  const active = ['queued', 'running', 'needs_you'].includes(status);
  return {
    take_over: may.take_over && !active && status !== 'done',
    stop: may.manage && active,
    resume: may.drive && (status === 'stopped' || status === 'failed'),
    close: may.manage && status !== 'done',
    reopen: may.reopen,
    archive: may.manage && !archived,
    pin: signedIn,
    rename: may.rename && !renaming,
    add: adds,
    pull: opensPull,
    mode: may.drive && (plansNext || plans),
    delete: may.delete,
  };
}

// isRenameKey is F2 anywhere on the page but in a text box, in the terminal or on a row of the task list, which it renames instead
export function isRenameKey(e: KeyboardEvent): boolean {
  if (e.key !== 'F2' || e.isComposing || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || e.defaultPrevented) return false;
  return !(e.target as Element).closest?.('input, textarea, select, [contenteditable]:not([contenteditable="false"]), .xterm, .agent-sidebar-task');
}

let page: TaskPage | null = null;
let changed: (() => void) | null = null;

export const taskPage = () => page;
export function setTaskPage(p: TaskPage | null) {
  page = p;
  changed?.();
}
export const taskPageChanged = () => changed?.();
export function onTaskPageChange(fn: () => void) { // the jump box, the one listener
  changed = fn;
}

// a pin set or taken off on the task's page or in the task list's menu, for the other to follow; url is the task's page
const pinnedEvent = 'agent-task-pinned';
export type TaskPinned = {url: string, pinned: boolean};
export const tellPinned = (detail: TaskPinned) => window.dispatchEvent(new CustomEvent(pinnedEvent, {detail}));
export function onPinned(fn: (p: TaskPinned) => void): () => void {
  const listener = (e: Event) => fn((e as CustomEvent<TaskPinned>).detail);
  window.addEventListener(pinnedEvent, listener);
  return () => window.removeEventListener(pinnedEvent, listener);
}
