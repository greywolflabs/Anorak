import type {AgentUser} from './task-feed.ts';

// the epic a step task works for, as the task page's card shows it (docs/anorak/agents.md, "Pages, API and permissions")
export type EpicIssue = {number?: number, ref: string, title: string, url: string, state: string};
export type TaskEpic = {
  issue: EpicIssue,
  step: number, // the task's step, 0 for the epic's maker when it has none
  steps: EpicIssue[], // each state done, doing or todo
  done: number,
  missing: number[] | null,
  project: {title: string, url: string} | null,
  project_note: string,
  pilot: AgentUser | null,
  stopped: {reason: string, step: number, at: string} | null,
  may: {pilot_on: boolean, pilot_off: boolean, single: boolean},
};
