import {GET} from '../../modules/fetch.ts';
import {onUserEvent} from '../../modules/worker.ts';
import {nextReset, type Limits, type Range, type Tokens} from './usage.ts';

// The page's one usage store (the epic's rule 8): the person's plan limits, and their tokens over the ranges something
// on the page shows now, asked again with the task list's refresh, on a sign-in change and at the next reset time.
// What it holds feeds the usage button, its popup and the All usage page without a reload.

export type UsageState = {
  off: boolean, // agents are off for the person, or they may not sign in to engines: nothing to show
  limits: Limits | null, // null until the first answer
  tokens: Partial<Record<Range, Tokens>>, // each range's last answer, kept when no longer asked
  at: Partial<Record<Range, number>>, // when it came
  refreshing: Partial<Record<Range, boolean>>, // shown again after a while: asked again, not answered yet
  failed: Partial<Record<Range, boolean>>, // its last read failed
};

type Listener = (state: UsageState) => void;

const maxTimer = 24 * 60 * 60 * 1000;
const freshFor = 90 * 1000; // past the list's one-minute refresh: an answer this old shows as refreshing while it is read

class UsageStore {
  state: UsageState = {off: false, limits: null, tokens: {}, at: {}, refreshing: {}, failed: {}};
  private listeners = new Set<Listener>();
  private fetching = false;
  private again = false;
  private wants = new Map<string, Range>();
  private resetTimer: ReturnType<typeof setTimeout> | undefined;
  private started = false;

  private base: string;

  constructor(base: string) {
    this.base = base;
  }

  subscribe(fn: Listener): () => void {
    this.listeners.add(fn);
    if (!this.started) {
      this.started = true;
      onUserEvent('agent-connections', () => this.refresh(true)); // a sign-in changed: it may be allowed now
      document.addEventListener('visibilitychange', () => {
        if (!document.hidden) this.refresh(true);
      });
      this.refresh();
    } else {
      fn(this.state);
    }
    return () => this.listeners.delete(fn);
  }

  // want: who shows the tokens of range from now on, in place of what it showed before, or none (null). A range
  // nobody shows is no longer asked; one newly shown is asked at once, its old answer marked as refreshing meanwhile.
  want(who: string, range: Range | null) {
    const before = new Set(this.wants.values());
    if (range) this.wants.set(who, range);
    else this.wants.delete(who);
    if (!range || before.has(range)) return;
    if (this.state.tokens[range]) {
      this.state = {...this.state, refreshing: {...this.state.refreshing, [range]: true}};
      for (const fn of this.listeners) fn(this.state);
    }
    this.refresh();
  }

  // refresh asks again; while off only when retrying, on the events that may have changed that
  async refresh(retryOff = false): Promise<void> {
    if (!this.started || this.state.off && !retryOff) return;
    if (this.fetching) {
      this.again = true; // a burst asks once more after this answer, not once each
      return;
    }
    this.fetching = true;
    try {
      do {
        this.again = false;
        await this.read();
      } while (this.again);
    } finally {
      this.fetching = false;
    }
  }

  private async read() {
    const tz = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    const asked = [...new Set(this.wants.values())];
    const old = asked.filter((r) => this.state.tokens[r] && Date.now() - (this.state.at[r] ?? 0) > freshFor && !this.state.refreshing[r]);
    if (old.length) { // a page shown again after a while, or a sign-in back
      this.state = {...this.state, refreshing: {...this.state.refreshing, ...Object.fromEntries(old.map((r) => [r, true]))}};
      for (const fn of this.listeners) fn(this.state);
    }
    const [limits, ...answers] = await Promise.all([
      this.get<Limits>('limits'),
      ...asked.map((range) => this.get<Tokens>(`tokens?range=${range}&tz=${encodeURIComponent(tz)}`)),
    ]);
    if (limits === null) { // not for this person, or signed out
      this.state = {off: true, limits: null, tokens: {}, at: {}, refreshing: {}, failed: {}};
      clearTimeout(this.resetTimer);
    } else {
      // a failed read keeps what was shown, which the button ages by itself (a window past its reset shows as reset)
      // and the tokens say how old they are, and the list's next refresh asks again
      const s: UsageState = {off: false, limits: limits ?? this.state.limits, tokens: {...this.state.tokens}, at: {...this.state.at},
        refreshing: {...this.state.refreshing}, failed: {...this.state.failed}};
      for (const [i, range] of asked.entries()) {
        const answer = answers[i];
        s.refreshing[range] = false;
        s.failed[range] = !answer;
        if (answer) {
          s.tokens[range] = answer;
          s.at[range] = Date.now();
        }
      }
      this.state = s;
      this.timeReset();
    }
    for (const fn of this.listeners) fn(this.state);
  }

  // get answers the JSON, null when the person can't read usage or is signed out, undefined when it failed this time
  private async get<T>(path: string): Promise<T | null | undefined> {
    try {
      const resp = await GET(`${this.base}/${path}`);
      if (resp.status === 404 || resp.status === 403 || resp.redirected) return null;
      return resp.ok ? await resp.json() as T : undefined;
    } catch {
      return undefined; // the next refresh tries again
    }
  }

  private timeReset() {
    clearTimeout(this.resetTimer);
    const next = this.state.limits ? nextReset(this.state.limits, Date.now()) : null;
    if (next === null) return;
    this.resetTimer = setTimeout(() => this.refresh(), Math.min(next - Date.now() + 1000, maxTimer));
  }
}

let store: UsageStore | undefined;

export function usageStore(): UsageStore {
  store ??= new UsageStore(`${window.config.appSubUrl}/user/agents/usage`);
  return store;
}
