// The issue page's Agent tasks section: the linked tasks the
// viewer reads, newest first, as routers/web/repo/issue_agent_tasks.go answers them.

export type IssueTaskRow = {
  id: number, repo: string, title: string, url: string, status_label: string, status_color: string,
  driver: {name: string, full_name: string, avatar: string, url: string},
};
export type IssueTaskPage = {tasks: IssueTaskRow[], next?: number};

export const issueTasksPage = 10;
const maxPage = 50; // the server's

// mergeRows adds rows to those shown, each task once, the latest copy of a row winning, newest task first
export function mergeRows(shown: IssueTaskRow[], add: IssueTaskRow[]): IssueTaskRow[] {
  const byId = new Map(shown.map((r) => [r.id, r]));
  for (const r of add) byId.set(r.id, r);
  return byId.values().toArray().sort((a, b) => b.id - a.id);
}

// refreshedRows are the rows after a fresh read of the first page, which replaces them; of those shown past its end only
// the tasks the viewer linked here stay, so a just-linked older task doesn't vanish until Show more reaches it
export function refreshedRows(shown: IssueTaskRow[], page: IssueTaskPage, linked: Set<number>): IssueTaskRow[] {
  if (!page.next) return mergeRows([], page.tasks);
  return mergeRows(shown.filter((r) => r.id < page.next! && linked.has(r.id)), page.tasks);
}

export function pageUrl(listUrl: string, before: number, limit: number): string {
  const params = new URLSearchParams({limit: String(Math.min(Math.max(limit, issueTasksPage), maxPage))});
  if (before) params.set('before', String(before));
  return `${listUrl}?${params}`;
}

// linkErrorText says why the link operation refused, by its error code
export function linkErrorText(code: string, texts: Record<string, string>): string {
  switch (code) {
    case 'too_many': return texts.err_full;
    case 'forbidden': case 'not_found': case 'invalid': return texts.err_gone;
    default: return texts.err_failed;
  }
}
