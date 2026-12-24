// What each turn of a task had in its context, from its context.loaded events (docs/anorak/agents.md, "Events"): the
// instruction files, skills, MCP servers and plugins its engine reported, the repo's other tasks it read, and the linked
// issues it was given, the earlier turns its replay gave as a summary or left out, whether it continued its session
// and its engine's compactions.
import type {AgentEvent} from './chat-model.ts';
import {tokens} from './turn-ai.ts';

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
  why: string[], // a new session's reasons
  beforeTokens: number, // a compaction's, 0 when the engine didn't say
};

export type ContextTurn = {turn: string, number: number, engine: string, groups: Record<ContextGroup, ContextRow[]>};

// counted reports whether the row stands for items the reader isn't shown by name
export const counted = (row: ContextRow) => row.kind !== 'tasks_snapshot' && row.count > 0 && !row.path && !row.name;

const mcpDown = (row: ContextRow) => row.kind === 'mcp' && Boolean(row.status) && row.status !== 'connected';

const sessionKinds = new Set(['session', 'compaction']);

// reference reports a row of what the turn read or was given rather than loaded: the repo's tasks, a linked issue, its
// earlier turns, how its session started
export const reference = (row: ContextRow) => row.kind.startsWith('task') || row.kind === 'issue' || row.kind.startsWith('history_') || sessionKinds.has(row.kind);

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
  ['history_summary', 'history'], ['history_left_out', 'history'], ['session', 'history'], ['compaction', 'history'],
]);

// latest are the kinds whose row says what the turn's latest attempt did: how it started its session, and whether that
// session had the block from an earlier turn
const latest = new Set(['session', 'tasks_snapshot', 'issue']);

// historyRank puts how the session started first in its group, then its compactions, then the earlier turns
const historyRanks = new Map([['session', 0], ['compaction', 1]]);
const historyRank = (row: ContextRow) => historyRanks.get(row.kind) ?? 2;

function rowKey(item: any, at: string): string {
  if (item.kind === 'session') return item.kind; // one per turn, the latest attempt's
  if (item.kind === 'compaction') return `${item.kind}\n${at}`; // each its own
  if (item.count && !item.path && !item.name && item.kind !== 'tasks_snapshot') return `${item.kind}\n${item.scope}\n#`;
  if (item.kind === 'task_conversation') return `${item.kind}\n${item.task}\n${item.from_seq}\n${item.to_seq}`;
  if (item.kind.startsWith('history_')) return `${item.kind}\n${item.from_seq}\n${item.to_seq}`;
  if (item.kind === 'issue') return `${item.kind}\n${item.issue}`;
  return `${item.kind}\n${item.scope ?? ''}\n${item.path ?? ''}\n${item.name ?? ''}`;
}

// contextTurns are the turns that reported any context, in order, each numbered as the task's turns are counted
export function contextTurns(events: AgentEvent[]): ContextTurn[] {
  const numbers = new Map<string, number>();
  const engines = new Map<string, string>(); // the engine each turn ran on
  const rows = new Map<string, Map<string, ContextRow>>(); // by turn, then row key
  // a count is summed over an attempt's events, which hold different items, and the largest of the turn's attempts,
  // which report the same ones again
  const counts = new Map<ContextRow, Map<string, number>>();
  for (const e of events) {
    if (e.kind === 'turn.started' && e.turn && !numbers.has(e.turn)) {
      numbers.set(e.turn, numbers.size + 1);
      engines.set(e.turn, e.data?.identity?.engine ?? '');
    }
    if (e.kind !== 'context.loaded' || !e.turn) continue;
    let turn = rows.get(e.turn);
    if (!turn) rows.set(e.turn, turn = new Map());
    for (const [i, item] of (e.data?.items ?? []).entries()) {
      if (!groupOf.has(item.kind)) continue;
      const key = rowKey(item, `${e.seq}\n${i}`);
      let row = turn.get(key);
      if (row) {
        row.loaded ||= Boolean(item.confirmed);
        row.status = item.status || row.status;
        row.reason = latest.has(item.kind) ? item.reason ?? '' : row.reason || (item.reason ?? '');
        row.why = latest.has(item.kind) ? item.why ?? [] : row.why;
        row.leftOut = Math.max(row.leftOut, item.left_out ?? 0);
      } else {
        row = {
          key, kind: item.kind, path: item.path ?? '', name: item.name ?? '', scope: item.scope ?? '', loaded: Boolean(item.confirmed) || sessionKinds.has(item.kind),
          status: item.status ?? '', reason: item.reason ?? '', count: 0, leftOut: item.left_out ?? 0,
          task: item.task ?? 0, fromSeq: item.from_seq ?? 0, toSeq: item.to_seq ?? 0, issue: item.issue ?? 0,
          fromTurn: item.from_turn ?? 0, toTurn: item.to_turn ?? 0, summarySeq: item.summary_seq ?? 0,
          why: item.why ?? [], beforeTokens: item.before_tokens ?? 0,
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
    groups.history.sort((a, b) => historyRank(a) - historyRank(b));
    turns.push({turn, number: numbers.get(turn) ?? 0, engine: engines.get(turn) ?? '', groups});
  }
  return turns.sort((a, b) => a.number - b.number);
}

// EngineName is an engine's name as people read it
type EngineName = (engine: string) => string;

// sessionReasons are the words of a new session's reasons the page knows, in their order: none for the first
export function sessionReasons(row: ContextRow, turn: ContextTurn, texts: Record<string, string>, engineName: EngineName): string[] {
  return row.why.filter((code) => code !== 'first' && texts[`context_session_why_${code}`])
    .map((code) => texts[`context_session_why_${code}`].replace('%[1]s', () => engineName(turn.engine)));
}

// sessionDetail is what the Context used card says after a session or compaction row's words
export function sessionDetail(row: ContextRow, turn: ContextTurn, texts: Record<string, string>, engineName: EngineName): string {
  if (row.kind === 'compaction') return row.beforeTokens ? texts.context_session_shortened_at.replace('%[1]s', () => tokens(row.beforeTokens)) : '';
  return row.reason === 'new' ? sessionReasons(row, turn, texts, engineName).join(', ') : '';
}

// sessionLabel is a session or compaction row's words
export const sessionLabel = (row: ContextRow, texts: Record<string, string>) => {
  if (row.kind === 'compaction') return texts.context_session_shortened;
  return row.reason === 'continued' ? texts.context_session_continued : texts.context_session_new;
};

// sessionLine is what the page says under the message box of how the turn's session started, with its first reason,
// and once that its engine shortened it, and every reason in the tooltip; null for a turn that recorded neither
export function sessionLine(turn: ContextTurn | undefined, texts: Record<string, string>, engineName: EngineName): {line: string, title: string} | null {
  const rows = turn?.groups.history.filter((r) => sessionKinds.has(r.kind)) ?? [];
  if (!turn || !rows.length) return null;
  const line: string[] = [];
  const title: string[] = [];
  const session = rows.find((r) => r.kind === 'session');
  if (session?.reason === 'continued') {
    line.push(texts.context_session_continued);
    title.push(texts.context_session_continued_title);
  } else if (session) {
    const reasons = sessionReasons(session, turn, texts, engineName);
    line.push(reasons.length ? `${texts.context_session_new} · ${reasons[0]}` : texts.context_session_new);
    title.push(reasons.length ? texts.context_session_new_why_title.replace('%[1]s', () => reasons.join(', ')) : texts.context_session_new_title);
  }
  const compaction = rows.findLast((r) => r.kind === 'compaction');
  if (compaction) {
    line.push(texts.context_session_shortened);
    title.push(compaction.beforeTokens ? texts.context_session_shortened_at_title.replace('%[1]s', () => tokens(compaction.beforeTokens)) : texts.context_session_shortened_title);
  }
  return {line: line.join(' · '), title: title.join('\n')};
}
