// A sign-in waiting while the host installs its engine (the engine's agent.EnginePin): what the latest state means.

export type InstallWait = {since: number, seen: boolean};
export type InstallStep = 'open' | 'seen' | 'wait' | 'gone' | 'offline' | 'failed';

// a failure older than the Connect that started an install ends it only after this
export const installWaitMs = 60000;

// installStep is what to do once the host's state comes: open the sign-in once installed; a failure counts only once
// this install was seen starting, or after installWaitMs, as an answer may still say how the last try ended
export function installStep(wait: InstallWait, host: {online: boolean} | undefined, problem: string | undefined, now: number): InstallStep {
  if (!host || problem === undefined) return 'gone';
  if (!host.online) return 'offline';
  if (!problem) return 'open';
  if (problem === 'installing') return wait.seen ? 'wait' : 'seen';
  return wait.seen || now - wait.since > installWaitMs ? 'failed' : 'wait';
}
