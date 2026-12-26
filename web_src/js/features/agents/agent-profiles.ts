import {serverModelLabel, type EngineChoices, type ModelChoice} from './model-choices.ts';
import {acpTileClass} from '../../modules/acp-agents.ts';

// the Your agents card of Settings → Agents, as routers/web/user/setting/agents_profiles.go answers it

export type Agent = {id: number, name: string, engine: string, model: string, effort: string, model_server: string, model_server_source: string, instructions: string};
export type Lists = {coding: number[], reviewers: number[]};
export type CardState = {agents: Agent[], lists: Lists};
export type RepoUse = {repository: string, coding: boolean, reviewer: boolean, reviewers_left: number[] | null, pull_reviews?: boolean};
export type Uses = {coding_place: number, reviewer_place: number, open_tasks?: number, repos?: RepoUse[]};
export type Texts = Record<string, string>;
export type Badge = 'default' | 'coding' | 'reviewer' | 'none' | 'new';

export const maxName = 64; // services/anorak/agents_profiles.go
export const maxInstructions = 8000;
export const maxList = 16; // modules/anorak/agent MaxAgentList

const fields = ['name', 'engine', 'model', 'effort', 'model_server', 'model_server_source', 'instructions'] as const;

export const fill = (text: string, ...values: (string | number)[]) =>
  text.replace(/%\[(\d)\][sd]/g, (_, n) => String(values[Number(n) - 1] ?? ''));

export const runes = (s: string) => s.length - (s.match(/[\uD800-\uDBFF][\uDC00-\uDFFF]/g)?.length ?? 0); // code points, as the server counts

export function cloneState(s: CardState): CardState {
  return {agents: s.agents.map((a) => pickAgent(a)), lists: {coding: [...s.lists.coding], reviewers: [...s.lists.reviewers]}};
}

function pickAgent(a: Agent): Agent {
  return {id: a.id, name: a.name, engine: a.engine, model: a.model, effort: a.effort, model_server: a.model_server, model_server_source: a.model_server_source, instructions: a.instructions};
}

const engineOf = (engine: string) => window.config.engines.find((e) => e.name === engine); // agent.Engines, from the server

export function engineLetter(engine: string): string {
  return engineOf(engine)?.letter ?? engine.charAt(0).toUpperCase();
}

export const engineName = (engine: string) => engineOf(engine)?.display ?? engine;

// an engine tile's classes: its colour, from its ID for an agent from the ACP list, and a dot for a model server's agent
export function tileClass(engine: string, onServer = false): string {
  const colour = engineOf(engine)?.from_list ? acpTileClass(engine) : `agent-eng-${engine}`;
  return onServer ? `${colour} agent-eng-server` : colour;
}

export function badges(id: number, lists: Lists): Badge[] {
  const out: Badge[] = [];
  const place = lists.coding.indexOf(id);
  if (place === 0) out.push('default');
  else if (place > 0) out.push('coding');
  if (lists.reviewers.includes(id)) out.push('reviewer');
  if (!out.length) out.push('none');
  if (id < 0) out.push('new'); // unsaved, under the card's own negative IDs
  return out;
}

// the model's label from the hosts' choices, else its ID, else the default model's label, then the effort when set; a
// model server's model's, then its server's name
export function modelLabel(a: Pick<Agent, 'engine' | 'model' | 'effort' | 'model_server' | 'model_server_source'>, choices: EngineChoices[], defaultText: string): string {
  const engine = choices.find((c) => c.name === a.engine);
  if (a.model_server) return serverModelLabel(engine, {model: a.model, server: a.model_server, source: a.model_server_source});
  const models = engine?.models ?? [];
  const m = a.model ? models.find((c) => c.id === a.model) : models.find((c) => c.default);
  const label = m?.name || a.model || defaultText;
  return a.effort ? `${label} · ${a.effort}` : label;
}

// the first n code points
export const cut = (s: string, n: number) => (s.match(/./gsu) ?? []).slice(0, Math.max(n, 0)).join('');

// base, else base 2, base 3...: base is cut so the name fits maxName
export function uniqueName(base: string, agents: Agent[]): string {
  const taken = new Set(agents.map((a) => a.name.trim().toLowerCase()));
  for (let i = 1; ; i++) {
    const tail = i === 1 ? '' : ` ${i}`;
    const name = cut(base, maxName - runes(tail)).trimEnd() + tail;
    if (!taken.has(name.toLowerCase())) return name;
  }
}

// line breaks, tabs and what modules/anorak/memory/scan.go ScanHidden refuses: a name can't hold them
const unfitForName = /[\u0000-\u001F\u007F-\u009F\u00AD\u061C\u180E\u200B-\u200F\u202A-\u202E\u2060-\u2064\u2066-\u2069\uFEFF\uFFF9-\uFFFB\u{E0000}-\u{E007F}]|\u034F/u; // U+034F combines, so it stays out of the class

// a new agent of a model with the engine's default effort, named as services/anorak/agents_profiles.go modelAgentName does;
// on server, that model server's (from source)
export function modelAgent(engine: string, m: ModelChoice, agents: Agent[], server = '', source = ''): Omit<Agent, 'id'> {
  const label = m.name.trim();
  return {name: uniqueName(label && !unfitForName.test(label) ? label : m.id, agents), engine, model: m.id, effort: '', model_server: server, model_server_source: source, instructions: ''};
}

// a copy's name, the original cut to leave room for the copy text and a number
export function copyName(name: string, template: string, agents: Agent[]): string {
  const room = maxName - runes(template.replace('%[1]s', '')) - 3;
  return uniqueName(template.replace('%[1]s', () => cut(name.trim(), room).trimEnd()), agents);
}

export function nameError(a: Agent, agents: Agent[]): '' | 'name_needed' | 'name_too_long' | 'name_taken' {
  const name = a.name.trim();
  if (!name) return 'name_needed';
  if (runes(name) > maxName) return 'name_too_long';
  if (agents.some((o) => o.id !== a.id && o.name.trim().toLowerCase() === name.toLowerCase())) return 'name_taken';
  return '';
}

export function valid(working: CardState): boolean {
  return working.agents.every((a) => !nameError(a, working.agents) && runes(a.instructions) <= maxInstructions) &&
    working.lists.coding.length <= maxList && working.lists.reviewers.length <= maxList;
}

function sameAgent(a: Agent, b: Agent): boolean {
  return fields.every((f) => a[f] === b[f]);
}

const sameList = (a: number[], b: number[]) => a.length === b.length && a.every((v, i) => v === b[i]);
const sameLists = (a: Lists, b: Lists) => sameList(a.coding, b.coding) && sameList(a.reviewers, b.reviewers);

// the agents the card changed, whole, and its new ones
function changedAgents(saved: CardState, working: CardState): Agent[] {
  return working.agents.filter((a) => {
    const s = saved.agents.find((o) => o.id === a.id);
    return !s || !sameAgent(s, a);
  });
}

export function isDirty(saved: CardState, working: CardState): boolean {
  return changedAgents(saved, working).length > 0 || !sameLists(saved.lists, working.lists);
}

export type SavePayload = {agents: Agent[], lists: Partial<Lists>};

// the changed and new agents, and only the lists the card changed, so another tab's list edits stay
export function savePayload(saved: CardState, working: CardState): SavePayload {
  const lists: Partial<Lists> = {};
  for (const key of ['coding', 'reviewers'] as const) {
    if (!sameList(saved.lists[key], working.lists[key])) lists[key] = [...working.lists[key]];
  }
  return {agents: changedAgents(saved, working).map((a) => ({...pickAgent(a), name: a.name.trim()})), lists};
}

// the card after deleting an agent: the server's agents with this card's unsaved edits and its new agents kept; each
// list the card hadn't changed is the server's, and one it had changed keeps its changes without the agents that are
// gone, plus the ones the server added to it (the starter agents after the last delete)
export function mergeAfterDelete(saved: CardState, working: CardState, deleted: number, next: CardState): CardState {
  const agents = next.agents.map((s) => {
    const w = working.agents.find((a) => a.id === s.id);
    const old = saved.agents.find((a) => a.id === s.id);
    return w && old && !sameAgent(w, old) ? pickAgent(w) : pickAgent(s);
  });
  agents.push(...working.agents.filter((a) => a.id < 0).map((a) => pickAgent(a)));
  const merged = (key: keyof Lists) => {
    if (sameList(saved.lists[key], working.lists[key])) return [...next.lists[key]];
    const kept = working.lists[key].filter((id) => id !== deleted && (id < 0 || next.agents.some((a) => a.id === id)));
    const added = next.lists[key].filter((id) => saved.agents.every((a) => a.id !== id) && !kept.includes(id));
    return [...kept, ...added].slice(0, maxList); // a full list keeps its own agents first
  };
  return {agents, lists: {coding: merged('coding'), reviewers: merged('reviewers')}};
}

function plural(n: number, lang: string): string {
  try {
    return new Intl.PluralRules(lang).select(n);
  } catch {
    return 'other'; // an unknown language tag
  }
}

// the editor's "In: Coding agents (1st), Reviewers (2nd)", else "In no list"
export function usedIn(id: number, lists: Lists, texts: Texts, lang: string): string {
  const coding = lists.coding.indexOf(id), reviewer = lists.reviewers.indexOf(id);
  const places = [
    coding >= 0 ? fill(texts.used_coding, ordinal(coding + 1, lang, texts)) : '',
    reviewer >= 0 ? fill(texts.used_reviewers, ordinal(reviewer + 1, lang, texts)) : '',
  ].filter(Boolean);
  return places.length ? fill(texts.used_in, places.join(', ')) : texts.badge_none;
}

// the save bar's "1 new agent, Reviewers changed", empty while nothing changed
export function changeSummary(saved: CardState, working: CardState, texts: Texts, lang: string): string {
  const added = working.agents.filter((a) => a.id < 0).length;
  const edited = changedAgents(saved, working).length - added;
  const parts: string[] = [];
  if (added) parts.push(fill(texts[`summary_new_${plural(added, lang)}`] ?? texts.summary_new_other, added));
  if (edited) parts.push(fill(texts[`summary_edited_${plural(edited, lang)}`] ?? texts.summary_edited_other, edited));
  if (!sameList(saved.lists.coding, working.lists.coding)) parts.push(texts.summary_coding);
  if (!sameList(saved.lists.reviewers, working.lists.reviewers)) parts.push(texts.summary_reviewers);
  return parts.join(', ');
}

export function ordinal(n: number, lang: string, texts: Texts): string {
  let rule = 'other';
  try {
    rule = new Intl.PluralRules(lang, {type: 'ordinal'}).select(n);
  } catch {} // an unknown language tag keeps "other"
  return fill(texts[`ordinal_${rule}`] ?? texts.ordinal_other, n);
}

// the delete dialog's lines from the server's uses and the card state it answered with: each list the agent is in and
// what happens to it, the repository defaults that use it, then the open tasks that keep their copy of it, named after it
export function deleteLines(uses: Uses, saved: CardState, texts: Texts, lang: string, name = ''): string[] {
  const nameOf = (id: number | undefined) => saved.agents.find((a) => a.id === id)?.name;
  const lines: string[] = [];
  const line = (place: number, list: number[], reviewers: boolean) => {
    if (!place) return;
    const next = nameOf(list[place]);
    let what: string;
    if (list.length === 1) what = reviewers ? texts.delete_empty_reviewers : texts.delete_empty;
    else if (!next) what = texts.delete_leaves;
    else if (!reviewers && place === 1) what = fill(texts.delete_becomes_default, next);
    else what = reviewers ? texts.delete_next_reviewer : texts.delete_next_agent;
    lines.push(fill(reviewers ? texts.delete_reviewers : texts.delete_coding, ordinal(place, lang, texts), what));
  };
  line(uses.coding_place, saved.lists.coding, false);
  line(uses.reviewer_place, saved.lists.reviewers, true);
  for (const r of uses.repos ?? []) { // the repository defaults: a coding agent falls back to the default, reviewers move up
    if (r.coding) lines.push(fill(texts.delete_repo_coding, r.repository));
    if (r.pull_reviews) lines.push(fill(texts.delete_repo_pull_reviews, r.repository));
    if (!r.reviewer) continue;
    const left = (r.reviewers_left ?? []).map(nameOf).filter((n): n is string => Boolean(n));
    if (!left.length) {
      lines.push(fill(texts.delete_repo_reviewers_empty, r.repository));
      continue;
    }
    let names = left.join(', ');
    try {
      names = new Intl.ListFormat(lang).format(left);
    } catch {} // as ordinal
    lines.push(fill(left.length === 1 ? texts.delete_repo_reviewers_one : texts.delete_repo_reviewers_other, r.repository, names));
  }
  const tasks = uses.open_tasks ?? 0;
  if (tasks > 0) lines.push(fill(texts[`delete_tasks_${plural(tasks, lang)}`] ?? texts.delete_tasks_other, tasks, name));
  return lines;
}
