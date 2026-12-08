// What each turn of a task had in its context, from its context.loaded events (docs/anorak/agents.md, "Events"): the
// instruction files, skills, MCP servers and plugins its engine reported, the repo's other tasks it read, and the linked
// issues it was given, and the earlier turns its replay gave as a summary or left out.
import type {AgentEvent} from './chat-model.ts';

export type ContextGroup = 'history' | 'instructions' | 'skills' | 'mcp' | 'plugins' | 'tasks' | 'issues';

export type ContextRow = {
  key: string,
  kind: string,
  path: string,
  name: string,
  scope: string,
  loaded: boolean, // otherwise the engine only had it at hand
  status: string,
  reason: string,
  count: number, // the unnamed items it stands for; for tasks_snapshot, the tasks it named
  leftOut: number,
  task: number,
  fromSeq: number,
  toSeq: number,
  issue: number,
  fromTurn: number,
  toTurn: number,
  summarySeq: number,
};

export type ContextTurn = {turn: string, number: number, groups: Record<ContextGroup, ContextRow[]>};

// counted reports whether the row stands for items the reader isn't shown by name
export const counted = (row: ContextRow) => row.kind !== 'tasks_snapshot' && row.count > 0 && !row.path && !row.name;

const mcpDown = (row: ContextRow) => row.kind === 'mcp' && Boolean(row.status) && row.status !== 'connected';

// reference reports a row of what the turn read or was given rather than loaded: the repo's tasks, a linked issue, its
// earlier turns
export const reference = (row: ContextRow) => row.kind.startsWith('task') || row.kind === 'issue' || row.kind.startsWith('history_');

// atHandOnly reports an item the engine only had at hand, which the card folds away
export const atHandOnly = (row: ContextRow) => !row.loaded && !counted(row) && !reference(row) && !mcpDown(row);

export type ContextSplit = {main: Record<ContextGroup, ContextRow[]>, atHand: Record<ContextGroup, ContextRow[]>, loaded: number, atHandCount: number};

const noRows = (): Record<ContextGroup, ContextRow[]> => ({history: [], instructions: [], skills: [], mcp: [], plugins: [], tasks: [], issues: []});

// splitContext parts a turn's rows into what the card lists and what it folds, and counts the named items the turn
// loaded: a count of the account's items mixes loaded and at hand (context_private.go keeps no flag), task and issue rows
// say what it read or was given rather than loaded, and an MCP server that didn't connect gave it nothing
export function splitContext(turn: ContextTurn): ContextSplit {
  const split: ContextSplit = {main: noRows(), atHand: noRows(), loaded: 0, atHandCount: 0};
  for (const [group, rows] of Object.entries(turn.groups) as Array<[ContextGroup, ContextRow[]]>) {
    for (const row of rows) {
      if (atHandOnly(row)) {
        split.atHand[group].push(row);
        split.atHandCount++;
        continue;
      }
      split.main[group].push(row);
      if (row.loaded && !counted(row) && !reference(row) && !mcpDown(row)) split.loaded++;
    }
  }
  return split;
}

const groupOf = new Map<string, ContextGroup>([
  ['instructions', 'instructions'], ['config', 'instructions'], ['skill', 'skills'], ['mcp', 'mcp'], ['plugin', 'plugins'],
  ['tasks_snapshot', 'tasks'], ['tasks_list', 'tasks'], ['task_conversation', 'tasks'], ['issue', 'issues'],
  ['history_summary', 'history'], ['history_left_out', 'history'],
]);

function rowKey(item: any): string {
  if (item.count && !item.path && !item.name && item.kind !== 'tasks_snapshot') return `${item.kind}\n${item.scope}\n#`;
  if (item.kind === 'task_conversation') return `${item.kind}\n${item.task}\n${item.from_seq}\n${item.to_seq}`;
  if (item.kind.startsWith('history_')) return `${item.kind}\n${item.from_seq}\n${item.to_seq}`;
  if (item.kind === 'issue') return `${item.kind}\n${item.issue}`;
  return `${item.kind}\n${item.scope ?? ''}\n${item.path ?? ''}\n${item.name ?? ''}`;
}

// contextTurns are the turns that reported any context, in order, each numbered as the task's turns are counted
export function contextTurns(events: AgentEvent[]): ContextTurn[] {
  const numbers = new Map<string, number>();
  const rows = new Map<string, Map<string, ContextRow>>(); // by turn, then row key
  // a count is summed over an attempt's events, which hold different items, and the largest of the turn's attempts,
  // which report the same ones again
  const counts = new Map<ContextRow, Map<string, number>>();
  for (const e of events) {
    if (e.kind === 'turn.started' && e.turn && !numbers.has(e.turn)) numbers.set(e.turn, numbers.size + 1);
    if (e.kind !== 'context.loaded' || !e.turn) continue;
    let turn = rows.get(e.turn);
    if (!turn) rows.set(e.turn, turn = new Map());
    for (const item of e.data?.items ?? []) {
      if (!groupOf.has(item.kind)) continue;
      const key = rowKey(item);
      let row = turn.get(key);
      if (row) {
        row.loaded ||= Boolean(item.confirmed);
        row.status = item.status || row.status;
        row.reason ||= item.reason ?? '';
        row.leftOut = Math.max(row.leftOut, item.left_out ?? 0);
      } else {
        row = {
          key, kind: item.kind, path: item.path ?? '', name: item.name ?? '', scope: item.scope ?? '', loaded: Boolean(item.confirmed),
          status: item.status ?? '', reason: item.reason ?? '', count: 0, leftOut: item.left_out ?? 0,
          task: item.task ?? 0, fromSeq: item.from_seq ?? 0, toSeq: item.to_seq ?? 0, issue: item.issue ?? 0,
          fromTurn: item.from_turn ?? 0, toTurn: item.to_turn ?? 0, summarySeq: item.summary_seq ?? 0,
        };
        turn.set(key, row);
      }
      if (!item.count) continue;
      if (row.kind === 'tasks_snapshot') {
        row.count = Math.max(row.count, item.count);
        continue;
      }
      let byAttempt = counts.get(row);
      if (!byAttempt) counts.set(row, byAttempt = new Map());
      byAttempt.set(e.attempt ?? '', (byAttempt.get(e.attempt ?? '') ?? 0) + item.count);
      row.count = Math.max(...byAttempt.values());
    }
  }
  const turns: ContextTurn[] = [];
  for (const [turn, byKey] of rows) {
    const groups = noRows();
    const all = byKey.values().toArray();
    for (const row of [...all.filter((r) => !counted(r)), ...all.filter(counted)]) groups[groupOf.get(row.kind)!].push(row); // counts after the named
    turns.push({turn, number: numbers.get(turn) ?? 0, groups});
  }
  return turns.sort((a, b) => a.number - b.number);
}
