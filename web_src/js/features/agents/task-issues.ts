import type {SvgName} from '../../svg.ts';

// The task page's linked issues card: the links the state lists,
// and the issue search of the dependency picker for linking more.

export type TaskIssue = {issue_id: number, ref: string, title: string, state: string, url: string, closes: boolean, agent_hidden: boolean, pull_note: '' | 'private' | 'cant_close' | 'cant_reference'};
export type FoundIssue = {id: number, ref: string, title: string, repo: string, state: string};
type SearchedIssue = {id: number, number: number, title: string, state: string, pull_request?: unknown, repository: {id: number, full_name: string}};

export const maxIssueLinks = 10; // the link operation's limit

export function issueIcon(state: string): {icon: SvgName, color: string} {
  return state === 'closed' ? {icon: 'octicon-issue-closed', color: 'tw-text-purple'} : {icon: 'octicon-issue-opened', color: 'tw-text-green'};
}

// issueSearchUrl searches the issues the doer reads in every repo, the task's first
export function issueSearchUrl(appSubUrl: string, repoId: number, query: string): string {
  return `${appSubUrl}/issues/search?q=${encodeURIComponent(query)}&priority_repo_id=${repoId}&type=issues&state=all&limit=10`;
}

// foundIssues are the search's issues the task isn't linked to, named as the card names its links
export function foundIssues(found: SearchedIssue[], linked: TaskIssue[], repoId: number): FoundIssue[] {
  const have = new Set(linked.map((l) => l.issue_id));
  return found.filter((i) => !i.pull_request && !have.has(i.id)).map((i) => ({
    id: i.id, title: i.title, state: i.state, repo: i.repository.full_name,
    ref: i.repository.id === repoId ? `#${i.number}` : `${i.repository.full_name}#${i.number}`,
  }));
}
