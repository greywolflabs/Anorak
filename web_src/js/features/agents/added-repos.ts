import {GET} from '../../modules/fetch.ts';
import type {GitMergeAll, GitPull, GitTaskRepo, TaskGit} from './task-git.ts';

// Tasks that change several repos (docs/anorak/agents.md, "Added repos"): what the composer, the Repos card and the
// chat share.

export const maxAddedRepos = 9;

export const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));

// a repo as GET /user/agents/repo-picker answers it
export type RepoPick = {
  id: number, full_name: string, owner: string, name: string, visibility: 'public' | 'internal' | 'private',
  why_not?: string, more_private?: boolean, more_open?: boolean, public_name?: string,
};
export type RepoPicker = {blocked?: string, name_default: string, name_issue?: number, found: RepoPick[], picked: RepoPick[]};

// a repo a person picked: name is the generic name they gave it, empty for the default
export type PickedRepo = {pick: RepoPick, name: string};

export type PickerAsk = {home: number, task?: number, q?: string, picked?: PickedRepo[], text?: string, issues?: number[]};

export function repoPickerUrl(appSubUrl: string, ask: PickerAsk): string {
  const params = new URLSearchParams({home: String(ask.home)});
  if (ask.task) params.set('task', String(ask.task));
  if (ask.q) params.set('q', ask.q);
  for (const p of ask.picked ?? []) params.append('pick', `${p.pick.id}:${p.name}`);
  if (ask.text) params.set('text', firstLine(ask.text));
  if (ask.issues?.length) params.set('issues', ask.issues.join(','));
  return `${appSubUrl}/user/agents/repo-picker?${params}`;
}

// the instruction's first line, which names the task, as much of it as a title takes
export function firstLine(text: string): string {
  return text.trim().split('\n')[0].trim().slice(0, 200);
}

export async function pickRepos(appSubUrl: string, ask: PickerAsk): Promise<RepoPicker> {
  const resp = await GET(repoPickerUrl(appSubUrl, ask));
  if (!resp.ok) throw new Error(String(resp.status));
  return resp.json();
}

// the create's or add's repos: the generic name and the name shown only where the repo takes one
export function addBody(p: PickedRepo, nameDefault: string): {repo: string, name?: string, expect?: string} {
  if (!p.pick.more_open) return {repo: p.pick.full_name};
  return {repo: p.pick.full_name, name: p.name || nameDefault, expect: p.pick.public_name};
}

export function reposFieldValue(picked: PickedRepo[], nameDefault: string): string {
  return picked.length ? JSON.stringify(picked.map((p) => addBody(p, nameDefault))) : '';
}

const shortName = (full: string) => full.slice(full.indexOf('/') + 1);

// the picker's label on a repo's right: why it can't be added, else what joining means
export function pickLabel(p: RepoPick, texts: Record<string, string>, home: string): string {
  if (p.why_not) return format(texts[`repos_why_${p.why_not}`] ?? texts.repos_why_other, shortName(home));
  const vis = texts[`repos_vis_${p.visibility}`] ?? p.visibility;
  if (p.more_open) return format(texts.repos_label_more_open, vis);
  if (p.visibility === 'private' && !p.more_private) return format(texts.repos_label_same, vis);
  return p.more_private ? '' : vis; // more private shows its badge
}

// a row of the Repos card: home's from the task's own branch and pull request, the others from git.repos
export type RepoRow = {
  id: number, full: string, name: string, home: boolean, branch: string, branchUrl: string, base: string, ahead: number, behind: number,
  pull?: GitPull, checks?: string, mergeable?: boolean, conflict?: boolean, morePrivate: boolean, blocker?: string, state: string,
};

export function repoRows(git: TaskGit, homeId: number, homeName: string): RepoRow[] {
  const home: RepoRow = {
    id: homeId, full: homeName, name: shortName(homeName), home: true, branch: git.branch?.name ?? '', branchUrl: git.branch?.url ?? '',
    base: git.branch?.base ?? '', ahead: git.branch?.ahead ?? 0, behind: git.branch?.behind ?? 0, pull: git.pull,
    checks: git.pull?.checks ?? git.checks?.state, mergeable: git.merge?.state === 'clean', conflict: git.merge?.state === 'conflict',
    morePrivate: false, state: 'ready',
  };
  const added = (git.repos ?? []).map((r: GitTaskRepo): RepoRow => ({
    id: r.repo_id, full: r.repo, name: shortName(r.repo), home: false, branch: r.branch, branchUrl: r.url, base: r.base, ahead: r.ahead, behind: r.behind,
    pull: r.pull, checks: r.pull?.checks ?? r.checks?.state, mergeable: r.merge?.state === 'clean', conflict: r.merge?.state === 'conflict',
    morePrivate: Boolean(r.more_private), blocker: r.blocker, state: r.state,
  }));
  const order = git.merge_all?.order ?? [];
  const rank = (row: RepoRow) => {
    const i = order.indexOf(row.id);
    return i >= 0 ? i : order.length + (row.home ? 0 : 1 + (git.repos ?? []).findIndex((r) => r.repo_id === row.id));
  };
  return [home, ...added].sort((a, b) => rank(a) - rank(b));
}

export const rowMerged = (r: RepoRow) => r.pull?.state === 'merged';

// what keeps Merge all off, the first row that does, or '' when nothing does: every row with work has an open or merged
// pull request, and every open one is green and mergeable
export function mergeWait(rows: RepoRow[], mergeAll: GitMergeAll | undefined, texts: Record<string, string>): string {
  if (!mergeAll?.complete) return texts.repos_wait_hidden;
  for (const r of rows) {
    if (!r.pull && r.ahead > 0) return format(texts.repos_wait_no_pull, r.name);
    if (r.pull?.state === 'closed') return format(texts.repos_wait_closed, r.name, r.pull.index);
  }
  for (const r of rows) {
    if (r.pull?.state !== 'open') continue;
    if (r.conflict) return format(texts.repos_wait_conflict, r.name, r.base);
    if (r.checks === 'failure' || r.checks === 'error') return format(texts.repos_wait_failed, r.name);
    if (r.checks === 'pending') return format(texts.repos_wait_checks, r.name);
  }
  return '';
}

// the chat's line for an added-repo event, from the page's repos (names every reader of the task sees, links and pull
// request numbers only where the reader may follow them)
export type EventRepo = {name: string, url?: string, pulls?: boolean};

// the order after moving the row at from to to
export function moved(ids: number[], from: number, to: number): number[] {
  const out = [...ids];
  const [id] = out.splice(from, 1);
  out.splice(Math.max(0, Math.min(to, out.length)), 0, id);
  return out;
}

// how far a run got: the reader's merged pull requests of it, and those left open, which it pinned or will
export function runProgress(rows: RepoRow[], mergeAll: GitMergeAll): {done: number, total: number} {
  const done = mergeAll.merged?.length ?? 0;
  return {done, total: done + rows.filter((r) => r.pull?.state === 'open').length};
}
