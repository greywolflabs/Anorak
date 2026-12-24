// The task page's Agents card: who worked on a task, as the task's state gives it (`agents`, routers/common/anorak_agents_used.go)

type Texts = Record<string, string>;

export type UsedAgent = {
  id: number, name: string, engine: string, model: string, effort: string, model_server: string, deleted?: boolean,
  roles: string[], turns: number, worked_seconds: number, last_active: string, running: boolean,
  reviews?: number, verdict?: string, findings?: number,
};
export type SubAgent = {
  seq: number, parent_seq: number, depth: number, turn: number, turn_mode: string,
  turn_agent: {id: number, name: string, engine: string, model: string, effort: string, deleted?: boolean},
  name: string, type: string, engine: string, model: string, effort: string, background: boolean,
  status: 'running' | 'ok' | 'error' | 'denied' | 'unanswered' | 'launched', started: string, ended: string | null, // launched: in the background on an engine that doesn't say when it ends
  steps: number, failed_steps: number, duration_ms?: number, steps_claimed?: number, tokens?: number, last_step: string,
  children: SubAgent[],
};
export type AgentsUsed = {agents: UsedAgent[], sub_agents: {running: SubAgent[], previous: SubAgent[], previous_total: number, total: number}};
export type SubAgentRow = {sa: SubAgent, depth: number}; // depth from the list's top, so one started by another is a step in
export type TurnGroup = {turn: number, mode: string, agent: SubAgent['turn_agent'], rows: SubAgentRow[]};

const format = (text: string, ...args: Array<string | number>) => text.replace(/%\[(\d+)\][sd]/g, (m, n) => (Number(n) <= args.length ? String(args[Number(n) - 1]) : m));
const counted = (texts: Texts, key: string, n: number) => format(texts[n === 1 ? key : `${key}_n`], n);

export function duration(ms: number): string {
  const s = Math.round(ms / 1000), m = Math.floor(s / 60), h = Math.floor(m / 60);
  if (h) return `${h}h ${m % 60}m`;
  return m ? `${m}m ${s % 60}s` : `${s}s`;
}

// minutes is a finished time as the card writes it: seconds under a minute, else whole minutes
export function minutes(ms: number): string {
  const s = Math.round(ms / 1000), m = Math.floor(s / 60), h = Math.floor(m / 60);
  if (!m) return `${s}s`;
  return h ? `${h}h ${m % 60}m` : `${m}m`;
}

// ago is a short age, as the card's right column says when an agent last worked
export function ago(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000)), m = Math.floor(s / 60), h = Math.floor(m / 60), d = Math.floor(h / 24);
  if (d) return `${d}d`;
  if (h) return `${h}h`;
  return m ? `${m}m` : `${s}s`;
}

export const runningCount = (nodes: SubAgent[]): number => nodes.reduce((n, sa) => n + (sa.status === 'running' ? 1 : 0) + runningCount(sa.children), 0);

export function flatten(nodes: SubAgent[], depth = 0): SubAgentRow[] {
  return nodes.flatMap((sa) => [{sa, depth}, ...flatten(sa.children, depth + 1)]);
}

// mergePrevious puts the pages Show all loaded under the state's first page, which is newer: a tree in both is the
// state's, and the order is the server's, newest turn first, then by start
export function mergePrevious(first: SubAgent[], loaded: SubAgent[]): SubAgent[] {
  const bySeq = new Map<number, SubAgent>();
  for (const sa of [...loaded, ...first]) bySeq.set(sa.seq, sa);
  return bySeq.values().toArray().sort((a, b) => b.turn - a.turn || a.seq - b.seq);
}

export function groups(nodes: SubAgent[]): TurnGroup[] {
  const out: TurnGroup[] = [];
  for (const sa of nodes) {
    if (out.at(-1)?.turn !== sa.turn) out.push({turn: sa.turn, mode: sa.turn_mode, agent: sa.turn_agent, rows: []});
    out.at(-1)!.rows.push(...flatten([sa]));
  }
  return out;
}

export type Dot = 'running' | 'ok' | 'failed' | 'none';
export const dot = (sa: SubAgent): Dot => ({running: 'running', ok: 'ok', error: 'failed', denied: 'failed', unanswered: 'none', launched: 'none'} as const)[sa.status] ?? 'none';
export const stateWord = (sa: SubAgent, texts: Texts) => (sa.status === 'launched' ? texts.agents_in_background : texts[`agents_state_${dot(sa)}`]); // for screen readers

// the steps the journal holds under it, else the engine's count when it sent none of them (a Claude Code sub-agent
// started by another)
const stepCount = (sa: SubAgent) => sa.steps || sa.steps_claimed || 0;

// metaLine is the line under a sub-agent's name: running ones say they are sub-agents, finished ones how they ended
export function metaLine(sa: SubAgent, texts: Texts, working: boolean): string {
  const steps = counted(texts, 'agents_steps', stepCount(sa));
  if (working) return [texts.agents_sub_agent, sa.type, steps].filter(Boolean).join(' · ');
  const end = {
    running: steps, ok: steps, error: counted(texts, 'agents_failed_after', stepCount(sa)),
    denied: texts.agents_denied, unanswered: texts.agents_unanswered, launched: texts.agents_in_background,
  }[sa.status] ?? steps;
  return [sa.type, end].filter(Boolean).join(' · ');
}

// ranFor is how long it has run, or ran: the engine's own report when it gave one
export function ranFor(sa: SubAgent, now: number): number {
  if (sa.status === 'running') return now - Date.parse(sa.started);
  return sa.duration_ms || (sa.ended ? Date.parse(sa.ended) - Date.parse(sa.started) : 0);
}

export const subAgentName = (sa: SubAgent, texts: Texts) => sa.name || texts.agents_sub_agent; // a name the size limit left out is empty

// agentLabel names an agent as the chat does, a one-off pick by its model and effort
export function agentLabel(a: {name: string, deleted?: boolean, engine: string, model: string, effort: string}, texts: Texts, engineName: (e: string) => string): string {
  if (a.name) return a.deleted ? format(texts.agent_deleted, a.name) : a.name;
  return [a.model || engineName(a.engine), a.effort].filter(Boolean).join(' · ');
}

export function turnHead(g: TurnGroup, texts: Texts, engineName: (e: string) => string): string {
  return [format(texts.agents_turn, g.turn), g.mode === 'review' ? texts.agents_turn_review : '', agentLabel(g.agent, texts, engineName)].filter(Boolean).join(' · ');
}

// agentLine is the line under an agent: its engine, its turns and time worked, and a reviewer's reviews and last answer;
// a reviewer that only reviewed says its reviews in place of its turns. worked is in seconds
export function agentLine(a: UsedAgent, texts: Texts, engineName: (e: string) => string, worked: number): string {
  const parts = [engineName(a.engine)];
  const reviewed = a.roles.includes('reviewer') && Boolean(a.reviews);
  if (!reviewed || a.roles.length > 1) parts.push(counted(texts, 'agents_turns', a.turns), minutes(worked * 1000));
  if (reviewed) {
    parts.push(counted(texts, 'agents_reviews', a.reviews!));
    if (a.verdict === 'sign_off') parts.push(texts.agents_signed_off);
    else if (a.verdict === 'changes_needed') parts.push(counted(texts, 'agents_changes_needed', a.findings ?? 0));
  }
  return parts.join(' · ');
}

export type Headline = {working: number} | {used: number};
export function headline(u: AgentsUsed): Headline {
  const working = runningCount(u.sub_agents.running);
  return working ? {working} : {used: u.agents.length + u.sub_agents.total};
}

// pageTotal reads a page's X-Total-Count: the main agent's sub-agents with a finished one in their tree
export const pageTotal = (resp: Response) => Number(resp.headers.get('X-Total-Count') ?? 'NaN');

// loadPrevious reads every page of the finished sub-agents, from the first, and starts over when the count changed
// between pages (one ended meanwhile, shifting the pages), at most tries times; null when it never held still
export async function loadPrevious(get: (url: string) => Promise<Response>, url: string, limit: number, tries = 3): Promise<SubAgent[] | null> {
  for (let attempt = 0; attempt < tries; attempt++) {
    const tops: SubAgent[] = [];
    let total = -1, moved = false;
    for (let page = 1; ; page++) {
      const resp = await get(`${url}?page=${page}&limit=${limit}`);
      if (!resp.ok) throw new Error(String(resp.status));
      const count = pageTotal(resp);
      const answer: AgentsUsed = await resp.json();
      if (total === -1) total = count;
      else if (count !== total) {
        moved = true;
        break;
      }
      tops.push(...answer.sub_agents.previous);
      if (answer.sub_agents.previous.length < limit || tops.length >= total) break;
    }
    if (!moved) return tops;
  }
  return null;
}
