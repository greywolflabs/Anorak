import type {TaskState} from './task-feed.ts';

export type QueuedFile = {id: string, name: string, size: number};
// the driver's message waiting for the turn to end; held says why it isn't on its way, empty while it is
export type QueuedMessage = {id: string, text: string, mode: string, attachments?: QueuedFile[] | null, held: string};

export const nowWith = (state: TaskState) => ({when: 'now', turn: state.turn, queued: state.queued?.id ?? ''});

// when a message goes, by the task's state the page shows: once the turn ends, or now, stopping it and taking the
// waiting message along; with no turn active it is sent as ever
export function sendWhen(state: TaskState, active: boolean, now: boolean, head: number): Record<string, any> {
  if (!active) return {after_seq: head};
  if (now) return nowWith(state);
  return {when: 'queue', turn: state.turn, after_seq: head};
}

// what the box holds after Edit: the message taken back, before anything typed meanwhile
export const takenBack = (text: string, typed: string) => (typed.trim() ? [text, typed].filter(Boolean).join('\n\n') : text);
