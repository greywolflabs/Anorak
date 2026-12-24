import type {QueuedMessage} from './queued.ts';
import {GET} from '../../modules/fetch.ts';
import type {AgentEvent} from './chat-model.ts';
import type {EngineChoices} from './model-choices.ts';
import type {ActionsStatus} from '../../modules/gitea-actions.ts';
import type {TaskIssue} from './task-issues.ts';
import type {TaskEpic} from './task-epic.ts';
import type {TaskArtifact} from './artifacts.ts';
import type {EventRepo} from './added-repos.ts';
import type {TaskPreview} from './task-preview.ts';
import type {AgentsUsed} from './agents-used.ts';

// A task's feed: events and their rendered markdown from the chat routes (routers/web/repo/agents_tasks.go), and for a
// signed-in reader the live socket (agents_live.go), which says when there is more and streams the deltas.

export type AgentUser = {name: string, full_name: string, avatar: string, url: string};
export type EventsPage = {events: AgentEvent[], next: number, html: Record<string, string>, users: Record<string, AgentUser>, issues?: Record<string, {ref: string, title: string, url: string}>, repos?: Record<string, EventRepo>};
export type AgentEngine = EngineChoices & {connected: boolean, signed_in: boolean};
// engines come only for the driver: the repo host's engines with their sign-in to each, for the next turns' picks
export type AIModel = {engine: string, model: string, effort: string, model_server: string, model_server_source: string}; // model_server: the model server the model is on, empty for the sign-in
export type TaskAgent = AIModel & {id: number, name: string, deleted?: boolean}; // one of the driver's agents, or a task's copy of it; id 0 is a one-off model
export type RepoMCP = {servers: string[] | null, digest: string, invalid: boolean}; // the repo's .mcp.json where the task's next turn starts
export type PipelineRun = {id: number, pipeline: string, status: ActionsStatus, status_label: string, ref_label: string, created: string, url: string};
export type PipelineRuns = {runs: PipelineRun[], all_url?: string}; // the task's branch's, pull request's and its own, newest first
export type TaskState = {task: Record<string, any>, may: Record<string, boolean>, users: Record<string, AgentUser>, engines?: AgentEngine[], coding_agents?: TaskAgent[], reviewer_agents?: TaskAgent[], repo_mcp?: RepoMCP, pipeline_runs?: PipelineRuns, artifacts?: TaskArtifact[], issues?: TaskIssue[], issue_lines_stale?: boolean, epic?: TaskEpic, node?: {ended: boolean}, blocked_host?: BlockedHost, agents?: AgentsUsed, preview?: TaskPreview, turn?: string, queued?: QueuedMessage};
export type BlockedHost = {turn: string, name: string, link?: string, own?: boolean}; // the host a blocked turn ran on, for whoever can act on it
export type FeedConnection = 'connecting' | 'live' | 'reconnecting' | 'polling' | 'error' | 'gone' | 'signed_out';

export type TaskFeedOptions = {
  stateUrl: string,
  eventsUrl: string,
  liveUrl: string, // empty for an anonymous reader
  head: () => number,
  status: string, // the task's status as the page has it
  onEvents: (page: EventsPage) => void,
  onDelta: (e: AgentEvent) => void,
  onState: (s: TaskState) => void,
  onConnection: (c: FeedConnection) => void,
  onGit?: () => void, // the task's branch moved
  onContext?: (msg: {turn: string, used_tokens: number, window_tokens: number}) => void, // the running turn's context window
  newSocket?: (url: string) => WebSocket,
  get?: (url: string) => Promise<Response>,
  random?: () => number,
};

const pollActive = 15000; // while a turn may be running, or the socket is down
const pollIdle = 60000;
const silentFor = 75000; // the socket sends the head every 30 seconds
const stableAfter = 10000;
const maxHeld = 1000;
const deleteSoonAfter = 31000; // a held damaged task's lease runs out within 30 seconds
const doneRunStatuses = new Set(['success', 'failure', 'cancelled', 'skipped']);
const activeStatuses = new Set(['queued', 'running', 'needs_you']);

export function feedRetryDelay(attempt: number, random: () => number = Math.random): number {
  return Math.max(250, Math.min(30000, 500 * 2 ** Math.min(attempt, 6)) * (0.75 + random() / 2));
}

class GoneError extends Error {}

export class TaskFeed {
  private opts: TaskFeedOptions;
  private socket: WebSocket | null = null;
  private live = false;
  private wasLive = false; // a socket was live before, so a ready one is a reconnect
  private fetching: Promise<void> | null = null;
  private fetchAgain = false;
  private held: AgentEvent[] = []; // deltas sent after a durable event the feed hasn't fetched yet
  private attempts = 0;
  private status: string;
  private stateStale = false; // the last state fetch failed, or the state changed without an event
  private soonTimer = false;
  private runsTimer = false;
  private connection: FeedConnection = 'connecting';
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private lastMessage = 0;
  private timers = new Set<ReturnType<typeof setTimeout>>();
  private pollTimer: ReturnType<typeof setTimeout> | null = null;
  private stopped = false;

  constructor(opts: TaskFeedOptions) {
    this.opts = opts;
    this.status = opts.status;
  }

  start() {
    window.addEventListener('online', this.onOnline);
    document.addEventListener('visibilitychange', this.onVisible);
    this.refresh();
    if (this.opts.liveUrl) this.connect();
    else this.setConnection('polling');
    this.schedulePoll();
  }

  stop() {
    this.stopped = true;
    window.removeEventListener('online', this.onOnline);
    document.removeEventListener('visibilitychange', this.onVisible);
    for (const t of this.timers) clearTimeout(t);
    this.timers.clear();
    if (this.pollTimer) clearTimeout(this.pollTimer);
    if (this.reconnectTimer) clearTimeout(this.reconnectTimer);
    this.socket?.close(1000);
    this.socket = null;
  }

  private onOnline = () => {
    if (this.opts.liveUrl && !this.live && !this.socket) this.connect();
    this.refresh();
  };

  private onVisible = () => {
    if (!document.hidden) this.refresh();
  };

  private setConnection(c: FeedConnection) {
    if (this.connection === 'gone') return; // for good
    this.connection = c;
    this.opts.onConnection(c);
  }

  private later(fn: () => void, ms: number) {
    const t = setTimeout(() => {
      this.timers.delete(t);
      if (!this.stopped) fn();
    }, ms);
    this.timers.add(t);
  }

  // refresh asks for the events after the head, and the task's state when there were any or state asks for it, once at
  // a time; one asked for meanwhile follows
  refresh({state = false} = {}): Promise<void> {
    if (state) this.stateStale = true;
    if (this.fetching) {
      this.fetchAgain = true;
      return this.fetching;
    }
    this.fetching = (async () => {
      try {
        do {
          this.fetchAgain = false;
          const before = this.opts.head();
          await this.fetchEvents();
          if (this.opts.head() !== before || this.stateStale) await this.fetchState();
          if (this.connection === 'error') this.setConnection(this.live ? 'live' : this.opts.liveUrl ? 'reconnecting' : 'polling');
        } while (this.fetchAgain && !this.stopped);
      } catch (err) {
        if (err instanceof GoneError) this.gone();
        else this.setConnection('error'); // the next event, head or poll tries again
      }
      this.fetching = null;
    })();
    return this.fetching;
  }

  private async fetchEvents() {
    for (;;) {
      const url = new URL(this.opts.eventsUrl, window.location.href);
      url.searchParams.set('after', String(this.opts.head()));
      url.searchParams.set('limit', '256');
      const page: EventsPage = await this.getJSON(url.href);
      if (this.stopped) return;
      this.opts.onEvents(page);
      this.releaseHeld();
      if (!page.next || !page.events.length) return;
    }
  }

  private async fetchState() {
    this.stateStale = false; // so one asked for while this read runs reads again
    let state: TaskState;
    try {
      state = await this.getJSON(this.opts.stateUrl);
    } catch (err) {
      this.stateStale = true;
      throw err;
    }
    if (this.stopped) return;
    if (state.task.status !== this.status) {
      this.status = state.task.status;
      this.schedulePoll(); // how often depends on it
    }
    this.opts.onState(state);
    this.watchState(state);
    this.watchRuns(state);
  }

  // watchState reads the state again once a held damaged task's host must have let go, which writes no event
  watchState(state: TaskState) {
    if (!state.may.delete_soon || this.soonTimer) return;
    this.soonTimer = true;
    this.later(() => {
      this.soonTimer = false;
      this.refresh({state: true});
    }, deleteSoonAfter);
  }

  // watchRuns reads the state again while the task has pipeline runs, whose status changes write no task event: often
  // while one hasn't finished, rarely once all have, and on return while the page was hidden
  watchRuns(state: TaskState) {
    if (!state.pipeline_runs || this.runsTimer) return;
    const active = state.pipeline_runs.runs.some((r) => !doneRunStatuses.has(r.status));
    this.runsTimer = true;
    this.later(() => {
      this.runsTimer = false;
      if (document.hidden) this.stateStale = true;
      else this.refresh({state: true});
    }, active ? pollActive : pollIdle);
  }

  private async getJSON(url: string) {
    const resp = await (this.opts.get ?? GET)(url);
    if (resp.status === 404 || resp.status === 403) throw new GoneError();
    if (!resp.ok) throw new Error(String(resp.status));
    return resp.json();
  }

  private gone() {
    this.setConnection('gone');
    this.stop();
  }

  // releaseHeld gives the model the held deltas the head has caught up with, in the order they came
  private releaseHeld() {
    const head = this.opts.head();
    const ready = this.held.filter((d) => (d.after ?? 0) <= head);
    this.held = this.held.filter((d) => (d.after ?? 0) > head);
    for (const d of ready) this.opts.onDelta(d);
  }

  // schedulePoll asks again while the socket isn't live, or always for an anonymous reader: more slowly for a task
  // waiting on someone, and not while the page is hidden
  private schedulePoll() {
    if (this.pollTimer) clearTimeout(this.pollTimer);
    this.pollTimer = setTimeout(() => {
      this.pollTimer = null;
      if (this.stopped) return;
      if ((!this.live || this.connection === 'error') && !document.hidden) this.refresh();
      this.schedulePoll();
    }, activeStatuses.has(this.status) || (this.opts.liveUrl && !this.live) ? pollActive : pollIdle);
  }

  private connect() {
    if (this.stopped) return;
    if (this.reconnectTimer) clearTimeout(this.reconnectTimer);
    this.reconnectTimer = null;
    const previous = this.socket;
    this.socket = null;
    previous?.close(1000);
    const url = new URL(this.opts.liveUrl, window.location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    const socket = (this.opts.newSocket ?? ((u) => new WebSocket(u)))(url.href);
    this.socket = socket;
    this.setConnection(this.attempts ? 'reconnecting' : 'connecting');
    socket.addEventListener('message', (e: MessageEvent) => {
      if (socket !== this.socket) return;
      this.lastMessage = Date.now();
      let msg: any;
      try {
        msg = JSON.parse(e.data);
      } catch {
        return;
      }
      if (msg.type === 'ready') {
        this.live = true;
        this.setConnection('live');
        this.later(() => {
          if (socket === this.socket) this.attempts = 0;
        }, stableAfter);
        this.watch(socket);
        this.refresh({state: this.wasLive}); // what changed meanwhile without an event, such as an artifact deleted
        this.wasLive = true;
      } else if (msg.type === 'head') {
        if (msg.seq > this.opts.head() || this.connection === 'error') this.refresh();
      } else if (msg.type === 'state') {
        this.refresh({state: true});
      } else if (msg.type === 'git') {
        this.opts.onGit?.();
      } else if (msg.type === 'context') {
        this.opts.onContext?.(msg);
      } else if (typeof msg.kind === 'string' && msg.kind.startsWith('delta.')) {
        if ((msg.after ?? 0) > this.opts.head()) { // it follows an event still on its way
          if (this.held.length >= maxHeld) this.held.shift();
          this.held.push(msg);
          if (!this.fetching) this.refresh(); // one running releases it
        } else {
          this.opts.onDelta(msg);
        }
      } else if (msg.seq > this.opts.head()) {
        this.refresh(); // the rendered markdown and names come with the events route
      }
    });
    socket.addEventListener('close', (e: CloseEvent) => {
      if (socket === this.socket && !this.stopped) this.lost(e.code);
    });
  }

  // lost handles the end of the current socket: for good, or reconnecting after a wait while the poll takes over
  private lost(code: number) {
    this.socket = null;
    this.live = false;
    this.held = [];
    if (code === 4404) {
      this.gone();
      return;
    }
    if (code === 3000) {
      this.setConnection('signed_out'); // a public repo still answers the routes, so the poll goes on
      this.schedulePoll();
      return;
    }
    this.setConnection('reconnecting');
    this.schedulePoll();
    const delay = code === 1013 ? Math.max(5000, feedRetryDelay(this.attempts, this.opts.random)) :
      code === 4409 && !this.attempts ? 0 : feedRetryDelay(this.attempts, this.opts.random);
    if (this.reconnectTimer) clearTimeout(this.reconnectTimer);
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
    this.attempts++;
  }

  // watch drops a socket that went silent, which a sleep or a dropped connection leaves open, and reconnects
  private watch(socket: WebSocket) {
    this.later(() => {
      if (socket !== this.socket) return;
      if (Date.now() - this.lastMessage > silentFor) {
        this.lost(4000);
        socket.close(4000);
      } else {
        this.watch(socket);
      }
    }, silentFor / 3);
  }
}
