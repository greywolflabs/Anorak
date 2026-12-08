// The issues a composer links the task it starts to, kept in its
// issues field as JSON, which routers/web/shared/anorak.PrefillIssues fills for ?issue=owner/repo%23N.

export type ComposerIssue = {id: number, number: number, repo: string, repo_id: number, title: string, state: string, closes: boolean};
type ApiIssue = {id: number, number: number, title: string, state: string, pull_request?: unknown, repository: {id: number, full_name: string}};

export function readIssuesField(value: string): ComposerIssue[] {
  if (!value) return [];
  try {
    const issues = JSON.parse(value);
    return Array.isArray(issues) ? issues : [];
  } catch {
    return [];
  }
}

export function issuesFieldValue(issues: ComposerIssue[]): string {
  return issues.length ? JSON.stringify(issues) : '';
}

// the create's issues, from the field
export function createIssues(value: string): Array<{issue_id: number, closes: boolean}> {
  return readIssuesField(value).map((i) => ({issue_id: i.id, closes: i.closes}));
}

// composerRef names an issue as the card does, #N in the composer's repo
export function composerRef(issue: {number: number, repo: string}, repoName: string): string {
  return issue.repo.toLowerCase() === repoName.toLowerCase() ? `#${issue.number}` : `${issue.repo}#${issue.number}`;
}

export function refKey(repo: string, number: number): string {
  return `${repo.toLowerCase()}#${number}`;
}

// an issue the search or the issue info route answers, or null for a pull request
export function fromApiIssue(i: ApiIssue): ComposerIssue | null {
  if (i.pull_request) return null;
  return {id: i.id, number: i.number, repo: i.repository.full_name, repo_id: i.repository.id, title: i.title, state: i.state, closes: true};
}

// the search's issues not picked yet
export function foundComposerIssues(found: ApiIssue[], picked: ComposerIssue[]): ComposerIssue[] {
  const have = new Set(picked.map((i) => i.id));
  return found.map(fromApiIssue).filter((i): i is ComposerIssue => i !== null && !have.has(i.id));
}

// a ref starts after a space or punctuation other than a URL's, so "C#1" and a link's #fragment aren't one
const refPattern = /(?<![\w./-])([\w.-]+\/[\w.-]+)?#(\d+)\b/g;

// issueRefs are the issues the instruction names, as keys, in order and once each: #N in repoName (none without it), or
// owner/repo#N
export function issueRefs(text: string, repoName: string): Array<{repo: string, number: number, key: string}> {
  const refs: Array<{repo: string, number: number, key: string}> = [];
  for (const m of text.matchAll(refPattern)) {
    const repo = m[1] ?? repoName;
    const number = Number(m[2]);
    if (!repo || !number) continue;
    const key = refKey(repo, number);
    if (refs.every((r) => r.key !== key)) refs.push({repo, number, key});
  }
  return refs;
}

export function issueInfoUrl(appSubUrl: string, repo: string, number: number): string {
  const [owner, name] = repo.split('/');
  return `${appSubUrl}/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/issues/${number}/info`;
}
