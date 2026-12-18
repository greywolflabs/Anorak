import type {Agent, Lists, Texts} from './agent-profiles.ts';
import type {PickOption} from './model-choices.ts';

// the Repository defaults card of Settings → Agents, as routers/web/user/setting/agents_repo_defaults.go answers it

// reviewers: null for Your reviewers, else the repository's own
export type Row = {repo_id: number, repository: string, coding_agent: number, reviewers: number[] | null, coding_gone?: string, reviewers_gone?: string};
export type RowChange = {repo_id: number, coding_agent?: number, reviewers_mode?: 'yours' | 'only', reviewers?: number[]};
export type RowsPayload = {rows: RowChange[], removed: number[]};

export const maxReviewers = 8; // modules/anorak/agent MaxReviewers

export function cloneRows(rows: Row[]): Row[] {
  return rows.map((r) => ({...r, reviewers: r.reviewers ? [...r.reviewers] : null}));
}

const sameReviewers = (a: number[] | null, b: number[] | null) => a === b || (a !== null && b !== null && a.length === b.length && a.every((v, i) => v === b[i]));

// what the row shows for its reviewers: Your reviewers, or how many it has of its own
export function reviewerSummary(row: Row, texts: Texts, lang: string): string {
  if (!row.reviewers) return texts.your_reviewers;
  let rule = 'other';
  try {
    rule = new Intl.PluralRules(lang).select(row.reviewers.length);
  } catch {} // an unknown language tag keeps "other"
  const n = row.reviewers.length;
  return (texts[`reviewers_${rule}`] ?? texts.reviewers_other).replace('%[1]d', () => String(n));
}

// the coding agent picker's options: Your default, named after the first Coding agent, then the Coding agents in order,
// then the other agents, each with its model as label gives it
export function codingOptions(agents: Agent[], lists: Lists, texts: Texts, label: (a: Agent) => string): PickOption[] {
  const byID = (id: number) => agents.find((a) => a.id === id);
  const first = lists.coding.map(byID).find(Boolean);
  const ordered = [...lists.coding.map(byID).filter((a): a is Agent => Boolean(a)), ...agents.filter((a) => !lists.coding.includes(a.id))];
  return [
    {value: '0', label: texts.your_default, hint: first?.name},
    ...ordered.map((a) => ({value: String(a.id), label: a.name, tile: a.engine, onServer: Boolean(a.model_server), hint: label(a)})),
  ];
}

// the reviewer checkboxes: the person's Reviewers in order, then the agents the row has of its own that aren't there
export function reviewerChoices(row: Row, agents: Agent[], lists: Lists): Agent[] {
  const ids = [...lists.reviewers, ...(row.reviewers ?? []).filter((id) => !lists.reviewers.includes(id))];
  return ids.map((id) => agents.find((a) => a.id === id)).filter((a): a is Agent => Boolean(a));
}

// a row's own reviewers after ticking or unticking one, in the checkboxes' order
export function toggleReviewer(row: Row, id: number, on: boolean, choices: Agent[]): number[] {
  const picked = new Set(row.reviewers);
  if (on) picked.add(id);
  else picked.delete(id);
  return choices.map((a) => a.id).filter((v) => picked.has(v));
}

export function rowError(row: Row): '' | 'only_none' | 'only_limit' {
  if (row.reviewers && !row.reviewers.length) return 'only_none';
  if (row.reviewers && row.reviewers.length > maxReviewers) return 'only_limit';
  return '';
}

// the changed and new rows, each with only the fields it set, so another tab's or the chip's change to the others
// stays, and the repos whose rows went
export function rowsPayload(saved: Row[], working: Row[]): RowsPayload {
  const rows: RowChange[] = [];
  for (const w of working) {
    const s = saved.find((r) => r.repo_id === w.repo_id);
    const change: RowChange = {repo_id: w.repo_id};
    if (!s || s.coding_agent !== w.coding_agent) change.coding_agent = w.coding_agent;
    if (!s || !sameReviewers(s.reviewers, w.reviewers)) {
      change.reviewers_mode = w.reviewers ? 'only' : 'yours';
      if (w.reviewers) change.reviewers = [...w.reviewers];
    }
    if (Object.keys(change).length > 1) rows.push(change);
  }
  const removed = saved.filter((s) => working.every((w) => w.repo_id !== s.repo_id)).map((s) => s.repo_id);
  return {rows, removed};
}

export function rowsDirty(saved: Row[], working: Row[]): boolean {
  const p = rowsPayload(saved, working);
  return p.rows.length > 0 || p.removed.length > 0;
}

// the card after the server's rows changed under it (agents in gone, by ID, were deleted): a row the card hadn't
// changed is the server's; one it had changed keeps its changes over the server's row, falling back as the server does
// where they name an agent that's gone, with the server's warning or the card's own; rows it removed stay removed and
// rows it added stay
export function mergeRows(saved: Row[], working: Row[], next: Row[], agents: Agent[], gone = new Map<number, string>()): Row[] {
  const exists = (id: number) => agents.some((a) => a.id === id);
  const ownCoding = (row: Row, id: number) => {
    if (id === 0 || exists(id)) {
      row.coding_agent = id;
    } else {
      row.coding_agent = 0;
      row.coding_gone ||= gone.get(id) ?? '';
    }
  };
  const ownReviewers = (row: Row, list: number[] | null) => {
    const kept = list?.filter(exists) ?? null;
    row.reviewers = kept && !kept.length ? null : kept;
    if (list?.length && !kept?.length) row.reviewers_gone ||= Array.from(gone).findLast(([id]) => list.includes(id))?.[1] ?? ''; // the last of them to go emptied it
  };
  const out: Row[] = [];
  for (const n of next) {
    const s = saved.find((r) => r.repo_id === n.repo_id);
    const w = working.find((r) => r.repo_id === n.repo_id);
    if (s && !w) continue; // removed by the card
    const row: Row = {...n, reviewers: n.reviewers ? [...n.reviewers] : null};
    if (w && s && w.coding_agent !== s.coding_agent) ownCoding(row, w.coding_agent);
    if (w && s && !sameReviewers(w.reviewers, s.reviewers)) ownReviewers(row, w.reviewers);
    out.push(row);
  }
  for (const w of working) {
    if (saved.some((s) => s.repo_id === w.repo_id) || next.some((n) => n.repo_id === w.repo_id)) continue;
    const row: Row = {...w};
    ownCoding(row, w.coding_agent);
    ownReviewers(row, w.reviewers);
    out.push(row);
  }
  return out;
}

// a text with %[n]s values as parts, the values marked, so a template can bold them
export function textParts(text: string, ...values: string[]): Array<{text: string, value: boolean}> {
  return text.split(/(%\[\d\]s)/).filter(Boolean).map((part) => {
    const m = /^%\[(\d)\]s$/.exec(part);
    return m ? {text: values[Number(m[1]) - 1] ?? '', value: true} : {text: part, value: false};
  });
}
