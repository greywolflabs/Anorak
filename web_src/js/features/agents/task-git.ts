import {GET} from '../../modules/fetch.ts';
import type {SvgName} from '../../svg.ts';

// A task's git (docs/anorak/agents.md, "The task's git") for the page's side column: read on load, when the feed says
// the work moved, and on a timer, since a check finishing changes no task event.

export type GitBranch = {
  name: string, base: string, state: string, head_sha: string, ahead: number, behind: number,
  url: string, base_url: string, compare_url: string, commits_url: string, base_upstream?: boolean,
};
export type GitCommit = {sha: string, summary: string, time: string, url: string, build: number, checkpoint: boolean, note?: string};
export type GitMerge = {state: string, files: string[], more_files: boolean};
export type GitCheck = {context: string, state: string, description: string, url: string, started_at?: string, finished_at?: string};
export type GitChecks = {sha: string, state: string, statuses: GitCheck[], more: number};
export type GitPull = {index: number, title: string, state: string, url: string, checks?: string, approvals: number, changes_requested: number, merged_at?: string};
export type TaskGit = {
  branch: GitBranch | null, commits: GitCommit[], more: number, merge?: GitMerge, checks?: GitChecks, pull?: GitPull,
  blocker?: string, settling: boolean, commit_checks?: Record<string, {state: string, context?: string}>,
  ci_branches?: GitCIBranch[], fleet_draft?: GitFleetDraft, repos?: GitTaskRepo[], repos_merged?: boolean, merge_all?: GitMergeAll,
  files?: GitFiles, project?: GitProject, same_files?: GitSameFiles,
};

// A same-files chat's saves to its project, newest first, and the work a turn left that no save took yet.
export type GitSameFiles = {
  saves: Array<{commit: string, parent: string, time: string, files: {added: number, changed: number, deleted: number}, skipped?: number, build: number}>,
  unsaved?: {reason: string, paths?: string[], message?: string, time: string},
  history_url: string,
};

// changesHead is the commit Changes shows: the branch's head, or a same-files chat's latest save; '' before either
export function changesHead(git: Pick<TaskGit, 'branch' | 'same_files'> | null | undefined): string {
  return git?.branch?.head_sha ?? git?.same_files?.saves[0]?.commit ?? '';
}

// Whether a chat's branch is in its project, only in a project, where nothing opens a pull request.
export type GitProject = {
  state: 'no_branch' | 'not_added' | 'added' | 'nothing' | 'unknown', head?: string, base?: string, files: number, changed_at?: string, compare_url?: string, blocker?: string,
  added?: {head: string, commit: string, time: string, files: {added: number, changed: number, deleted: number}, on_clash?: ClashSide},
};
// Why the last Add added nothing: the refusal's code, the hook's words, the files a clash is in.
export type ClashSide = 'chat' | 'project';
export type AddFailure = {error: string, message?: string, clash?: Clash};
// A clash is between two heads, so an answer is for those: kept is the one that clashed again.
export type Clash = {head: string, base: string, paths: string[], kept?: ClashSide};
export const maxClashPaths = 20; // the server names no more

// The commit the Files tab shows: the task's branch, or before it has one the branch its first Work turn starts from.
export type GitFiles = {of: 'branch' | 'base', name: string, sha: string, upstream?: boolean, pushed_at?: string, edit_url?: string, url?: string};

// Merge all of a task with added repos as the reader sees it: Order and Merged are every repo only when Complete.
export type GitMergeAll = {
  order: number[], run?: string, state?: '' | 'running' | 'stopped' | 'finished', stopped_at?: string, reason?: string, merged?: string[],
  next?: {order: number[], prs: Record<string, {pr_id: number, head: string}>}, complete: boolean, may_reorder: boolean,
};

// An added repo of a task (docs/anorak/agents.md, "Added repos"), only those whose code the reader can read.
export type GitTaskRepo = {
  repo: string, repo_id: number, repo_url: string, branch: string, url: string, base: string, compare_url: string, state: string,
  public_name?: string, position: number, ahead: number, behind: number, merge?: GitMerge, checks?: GitChecks,
  pull?: GitPull, blocker?: string, more_private?: boolean,
};

// A task's branch in a CI repo its repo links to, and its pull request there.
export type GitCIBranch = {
  repo: string, repo_url: string, branch: string, url: string, draft_url: string, base: string, compare_url: string,
  state: 'ok' | 'deleted', ahead: number, behind: number, checks?: GitChecks, pull?: GitPull, draft?: GitCIDraft,
};

// A task's pipeline draft as its chat card shows it.
export type GitCIDraft = {
  state: 'draft' | 'waiting' | 'promoted' | 'none', head?: string, count: number, waiting?: string[], version?: number, mine: boolean,
  open_url: string, promote_url?: string, try_url?: string,
  pipelines: {file: string, name: string, tag: 'newdraft' | 'draft', starts_on: string, runs_as?: string[], nodes: string[], node_count: number}[],
};

// A task's draft of the instance's fleet as its chat card shows it; the links and promoters depend on the viewer.
export type GitFleetDraft = {
  branch: string, state: 'draft' | 'waiting' | 'promoted' | 'none', head?: string, behind?: boolean,
  files: {path: string, op: string}[], counts: string[], waiting?: string[], version?: number,
  open_url: string, edit_url?: string, promote_url?: string, try_url?: string, promoters?: {names: string[], more: number},
};

// The task's changes since its branch left its base, at the head the git answered.
export type DiffFile = {path: string, old_path?: string, status: string, additions: number, deletions: number, binary?: boolean, submodule?: boolean, link?: boolean};
export type TaskDiff = {base_sha: string, head_sha: string, compare_url: string, files: DiffFile[], more: number, additions: number, deletions: number};

// offersPull is whether the task's pull request can be opened now
export const offersPull = (git: TaskGit | null) => Boolean(git?.branch && !git.project && !git.pull && !git.blocker);

// offersAdd is whether the chat's work can be added to its project now
export const offersAdd = (git: TaskGit | null) => git?.project?.state === 'not_added' && !git.project.blocker;

// checkSeconds is how long a check's latest run took, when it ended
export function checkSeconds(c: GitCheck): number | null {
  if (!c.started_at || !c.finished_at) return null;
  const s = Math.round((Date.parse(c.finished_at) - Date.parse(c.started_at)) / 1000);
  return Number.isFinite(s) ? Math.max(0, s) : null;
}

// formatSeconds is a duration as the CI card shows it: 48s, 1m 12s, 2h 5m
export function formatSeconds(s: number): string {
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m${s % 60 ? ` ${s % 60}s` : ''}`;
  return `${Math.floor(s / 3600)}h${Math.floor(s % 3600 / 60) ? ` ${Math.floor(s % 3600 / 60)}m` : ''}`;
}

export type StateIcon = {icon: SvgName, color: string};
const stateIcons: Record<string, StateIcon> = {
  success: {icon: 'octicon-check', color: 'tw-text-green'},
  pending: {icon: 'octicon-dot-fill', color: 'tw-text-yellow'},
  failure: {icon: 'octicon-x', color: 'tw-text-red'},
  error: {icon: 'octicon-x', color: 'tw-text-red'},
  warning: {icon: 'octicon-alert', color: 'tw-text-yellow'},
  skipped: {icon: 'octicon-skip', color: 'tw-text-text-light'},
};
// checkStateIcon is a commit status state's icon
export const checkStateIcon = (state: string): StateIcon => stateIcons[state] ?? {icon: 'octicon-dot-fill', color: 'tw-text-text-light'};

export type TaskGitOptions = {
  url: string,
  active: () => boolean, // a turn may be running
  onGit: (git: TaskGit) => void,
  onFailed: (failed: boolean) => void, // the last read failed; the shown answer may be old
  get?: (url: string) => Promise<Response>,
};

const pollSettling = 15000;
const pollIdle = 120000;
const pokeDelay = 300; // one read for a burst of events
const minGap = 1500; // between reads, whatever pokes them
const failuresBeforeIdle = 4; // then a task that can't be read is asked as seldom as an idle one

// kinds after which the task's git may have moved
export const gitKinds = new Set(['checkpoint', 'turn.completed', 'turn.failed', 'attempt.started', 'plan.approved', 'message.user', 'pr.opened', 'task.takeover', 'task.closed', 'ci_pull.merged', 'repo_pr.opened', 'repo_pr.merged', 'repo.added', 'repo.removed', 'repo.branch_made', 'merge.ordered', 'merge_all.started', 'merge_all.stopped', 'merge_all.finished', 'pipeline_draft.ready', 'fleet_draft.ready', 'x.project.added', 'x.project.saved', 'x.project.unsaved']);

export class TaskGitFeed {
  private opts: TaskGitOptions;
  private settling = true;
  private failed = false;
  private failures = 0;
  private lastRead = 0;
  private reading: Promise<void> | null = null;
  private next: Promise<void> | null = null;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private pokeTimer: ReturnType<typeof setTimeout> | null = null;
  private stopped = false;

  constructor(opts: TaskGitOptions) {
    this.opts = opts;
  }

  start() {
    window.addEventListener('online', this.onOnline);
    document.addEventListener('visibilitychange', this.onVisible);
    this.refresh();
  }

  stop() {
    this.stopped = true;
    window.removeEventListener('online', this.onOnline);
    document.removeEventListener('visibilitychange', this.onVisible);
    if (this.timer) clearTimeout(this.timer);
    if (this.pokeTimer) clearTimeout(this.pokeTimer);
  }

  // poke reads the git again shortly, once for however many pokes come meanwhile
  poke() {
    if (this.pokeTimer || this.stopped) return;
    this.pokeTimer = setTimeout(() => {
      this.pokeTimer = null;
      this.refresh();
    }, Math.max(pokeDelay, this.lastRead + minGap - Date.now()));
  }

  // refresh reads the git now, or once more after the read on its way, so answers arrive in order. It ends with that read.
  async refresh() {
    if (this.reading) await (this.next ??= this.readNext(this.reading));
    else await (this.reading = this.read());
  }

  private async readNext(before: Promise<void>) {
    try {
      await before;
    } finally {
      this.next = null;
      await this.refresh();
    }
  }

  private async read() {
    try {
      await this.readNow();
    } finally {
      this.reading = null;
    }
    if (!this.next) this.schedule();
  }

  private async readNow() {
    if (this.stopped) return;
    this.lastRead = Date.now();
    let git: TaskGit | null = null;
    try {
      const resp = await (this.opts.get ?? GET)(this.opts.url);
      if (!resp.ok) throw new Error(`git: ${resp.status}`); // a 404 too: the task may not be caught up yet
      git = await resp.json();
    } catch {
      // failed below, with the last answer kept
    }
    if (this.stopped) return;
    if (git) {
      this.settling = git.settling;
      this.failures = 0;
      this.setFailed(false);
      this.opts.onGit(git);
    } else {
      this.failures++;
      this.setFailed(true);
    }
  }

  private setFailed(failed: boolean) {
    if (failed === this.failed) return;
    this.failed = failed;
    this.opts.onFailed(failed);
  }

  private schedule() {
    if (this.timer) clearTimeout(this.timer);
    this.timer = null;
    if (this.stopped || document.hidden) return;
    const delay = this.failures >= failuresBeforeIdle ? pollIdle :
      this.settling || this.failed || this.opts.active() ? pollSettling : pollIdle;
    this.timer = setTimeout(() => {
      this.timer = null;
      this.refresh();
    }, delay);
  }

  private onOnline = () => {
    this.refresh();
  };

  private onVisible = () => {
    if (document.hidden) {
      if (this.timer) clearTimeout(this.timer);
      this.timer = null;
    } else {
      this.refresh();
    }
  };
}

// UpstreamPreview is what sending a task's work upstream would do, as its upstream route answers it.
export type UpstreamPreview = {
  upstream: string,
  target?: string,
  base_branch: string,
  head_branch: string,
  head_sha?: string,
  commits: Array<{sha: string, summary: string, author: string}>,
  more?: boolean,
  pr_number?: number,
  pr_url?: string,
  pr_state?: string,
  pr_checks?: string,
  pr_approvals?: number,
  pr_changes_requested?: number,
  blocker?: string,
  may_send: boolean,
  sign_in?: 'repository' | 'account', // how the reader's send signs in, only for those who may send
  sign_in_login?: string,
  sent_with?: 'repository' | 'account', // whose sign-in sent it last
  sent_by?: string,
  sent_as?: string,
};
