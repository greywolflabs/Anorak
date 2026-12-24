// The order of the cards beside a task's chat and the ones a person hid, saved with the account (docs/anorak/agents.md, "The side panels'
// layout"). The rules here mirror services/anorak/agents_layout.go, so a move shows at once as the server saves it.
export const sideCards = ['artifacts', 'epic', 'issues', 'repos', 'project', 'branch', 'commits', 'changes', 'pull', 'ci', 'upstream', 'runs', 'agents', 'context', 'mcp'] as const;
export type SideCard = typeof sideCards[number];
export const gitCards: readonly SideCard[] = ['repos', 'project', 'branch', 'commits', 'changes', 'pull', 'ci', 'upstream'];
// the page text each card is titled with
export const cardTitles: Record<SideCard, string> = {
  artifacts: 'artifacts', epic: 'epic_title', issues: 'issues_title', repos: 'repos_card_title', project: 'project_own_branch', branch: 'git_branch', commits: 'git_commits',
  changes: 'side_changes_files', pull: 'git_pull', ci: 'git_ci_repo', upstream: 'git_upstream', runs: 'pipeline_runs', agents: 'agents_title',
  context: 'context_title', mcp: 'mcp_title',
};
export type TaskLayout = {order: string[], hidden?: string[]};
export type LayoutChange = {kind: 'move', list: 'cards', names: SideCard[]} | {kind: 'hide' | 'show', card: SideCard} | {kind: 'reset', side: 'task'};

// completeOrder is a saved order with every card it lacks, each right after the one before it in Anorak's order
export function completeOrder(saved: readonly string[]): SideCard[] {
  const out = [...new Set(saved)].filter((id): id is SideCard => sideCards.includes(id as SideCard));
  for (const [i, id] of sideCards.entries()) {
    if (!out.includes(id)) out.splice(i ? out.indexOf(sideCards[i - 1]) + 1 : 0, 0, id);
  }
  return out;
}

export const ownOrder = (order: readonly SideCard[]) => order.some((id, i) => id !== sideCards[i]);

// moveShown is the move rule: the shown things take, in their new order, the places they hold, and the rest keep theirs
export function moveShown<T>(order: readonly T[], shown: readonly T[]): T[] {
  let at = 0;
  return order.map((id) => (shown.includes(id) ? shown[at++] : id));
}

// placeAt puts a card at a place among the listed ones
export function placeAt(listed: readonly SideCard[], id: SideCard, to: number): SideCard[] {
  const out = listed.filter((x) => x !== id);
  out.splice(to, 0, id);
  return out;
}

export type SideRow = {kind: 'card', key: string, id: SideCard, ghost: boolean, off: boolean, fold: SideCard | null} |
  {kind: 'fold', key: string, id: SideCard, ids: SideCard[]} |
  {kind: 'note', key: string, fold: SideCard | null};

// sideRows is what the column lists: the cards the task has something for and the person didn't put away, in the
// person's order, or every card while Customize is open. Stacked with the chat, each run of Git cards that are neighbours
// folds under one line. The Git part's own line (loading, stale) comes once, above the first Git card that shows, or
// before any is known, where one could.
export function sideRows(order: readonly SideCard[], has: Partial<Record<SideCard, boolean>>, opts: {all: boolean, folds: boolean, note: boolean, away: readonly SideCard[]}): SideRow[] {
  const rows: SideRow[] = [];
  const shown = order.filter((id) => opts.all || (has[id] && !opts.away.includes(id)));
  const git = order.filter((id) => gitCards.includes(id));
  const noteAt = opts.note ? (git.some((id) => has[id]) ? git.filter((id) => has[id]) : git).find((id) => !opts.away.includes(id)) : undefined;
  let fold: Extract<SideRow, {kind: 'fold'}> | null = null;
  for (const id of order) {
    const listed = shown.includes(id);
    const folds = opts.folds && listed && gitCards.includes(id);
    if (!folds && listed) fold = null; // a card between two Git cards splits their line
    if (folds && !fold) {
      fold = {kind: 'fold', key: `fold-${id}`, id, ids: []};
      rows.push(fold);
    }
    if (id === noteAt) rows.push({kind: 'note', key: 'note', fold: folds ? fold!.id : null});
    if (!listed) continue;
    if (folds) fold!.ids.push(id);
    rows.push({kind: 'card', key: id, id, ghost: !has[id], off: opts.away.includes(id), fold: folds ? fold!.id : null});
  }
  return rows;
}

// foldLine is a fold's one line. The only fold reads as it always did, by the cards that have a short part; when the
// order splits them, or none has one, the line also names its cards without one.
export function foldLine(ids: readonly SideCard[], only: boolean, short: Partial<Record<SideCard, string>>, title: (id: SideCard) => string): string {
  const parts = only ? ids.flatMap((id) => short[id] ?? []) : [];
  return (parts.length ? parts : ids.map((id) => short[id] ?? title(id))).join(' · ');
}

// layoutText fills a text's %s and %[1]s
export const layoutText = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]|%[sd]/g, (m, n) => String(args[n ? Number(n) - 1 : 0] ?? m));

// A page sends its changes one at a time, in the order they were made. When one fails the ones still waiting are
// dropped and the page goes back to the layout the server has, which load asks for: another tab may have changed it, or the
// failed save may have landed without its answer. When that fails too, it is the last one the server answered.
export function saveQueue<Change, Layout>(post: (change: Change) => Promise<Layout | null>, load: () => Promise<Layout | null>, done: (server: Layout | null, failed: boolean) => void) {
  const waiting: Change[] = [];
  let sending = false;
  let server: Layout | null = null;
  async function run() {
    sending = true;
    while (waiting.length) {
      let answer: Layout | null = null;
      try {
        answer = await post(waiting.shift()!);
      } catch {}
      if (!answer) {
        try {
          server = await load() ?? server;
        } catch {}
        waiting.length = 0;
        sending = false;
        done(server, true);
        return;
      }
      server = answer;
    }
    sending = false;
    done(server, false);
  }
  return {
    send(change: Change) {
      waiting.push(change);
      if (!sending) run();
    },
    get busy() { return sending },
  };
}
