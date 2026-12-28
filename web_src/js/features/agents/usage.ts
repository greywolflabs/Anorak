// What the usage button and its popup show, from the answers of /user/agents/usage/limits and /tokens
// (modules/structs/anorak_agent_usage.go)

import type {ModelChoice} from './model-choices.ts';

export type LimitWindow = {
  name: string, label: string, minutes: number, used_percent: number | null, left_percent: number | null,
  resets_at: string, checked: string, reset_since_check: boolean, limited: boolean, pace: string, pace_percent: number | null,
};
export type LimitCard = {engine: string, hosts: {id: number, name: string}[], limited: boolean, windows: LimitWindow[]};
export type Limits = {engines: LimitCard[], checked: string | null};
export type Range = 'today' | '7d' | '30d';
export const ranges: Range[] = ['today', '7d', '30d'];
export type TokenModel = {
  engine: string, model: string, input: number, output: number, cache_read: number, tokens: number, sub_agents: number, cached_percent: number,
};
export type TokenDay = {day: string, tokens: number, engines: {engine: string, tokens: number}[]};
export type TokenTask = {tokens: number, task: {index: number, title: string, repository: string, html_url: string} | null};
export type Tokens = {
  range: Range, time_zone: string, from: string, total: {input: number, output: number, cache_read: number, sub_agents: number, tokens: number},
  days: TokenDay[], models: TokenModel[], tasks: TokenTask[],
};
export type Texts = Record<string, string>;

export const lowBelow = 20; // percent left: the epic's rule 7
export const lineBelow = 10; // percent left: the line under the prompt box (the epic's settled default 4)

export const fill = (text: string, ...values: (string | number)[]) =>
  text.replace(/%\[(\d)\][sd]/g, (_, n) => String(values[Number(n) - 1] ?? ''));

// stale is a window whose reset time passed since its check, here or on the server: no percent until a new check
export const stale = (w: LimitWindow, now: number) => w.reset_since_check || Date.parse(w.resets_at) <= now;

export const left = (w: LimitWindow, now: number): number | null => (stale(w, now) ? null : w.left_percent);

// windowTitle names a window by its length, as the mockup: "Weekly", "5-hour session", "Weekly · Fable"
export function windowTitle(w: LimitWindow, texts: Texts, of = false): string {
  let minutes = w.minutes;
  if (!minutes && w.name === 'five_hour') minutes = 300;
  if (!minutes && w.name.startsWith('seven_day')) minutes = 7 * 24 * 60;
  const k = (key: string) => texts[of ? `${key}_of` : key];
  let title: string;
  if (minutes === 300) title = k('window_5h');
  else if (minutes === 7 * 24 * 60) title = k('window_weekly');
  else if (minutes && minutes % (24 * 60) === 0) title = fill(k('window_days'), minutes / (24 * 60));
  else if (minutes && minutes % 60 === 0) title = fill(k('window_hours'), minutes / 60);
  else title = minutes ? fill(k('window_minutes'), minutes) : k('window_other');
  return w.label ? fill(k('window_model'), title, w.label) : title;
}

export type EngineState = {
  engine: string,
  left: number | null, // the tightest window's, null when every window reset since its check
  window: LimitWindow | null, // the tightest
  out: boolean, // at a limit
  back: number, // when it works again, while out (ms), 0 when no window at its limit says
  backWindow: LimitWindow | null, // the window at its limit that back is of
};

export type ModelRef = {id: string, name: string};
// models are the model each engine would run with, for the windows of one model (labelled) that count for it
export type EngineModels = Map<string, ModelRef | null>;

// modelRef is the model an agent runs: its own, or for '' the engine's default, null when that isn't known
export function modelRef(choices: {models: ModelChoice[]} | undefined, model: string): ModelRef | null {
  const m = choices?.models.find((c) => (model ? c.id === model : c.default));
  if (m) return {id: m.id, name: m.name};
  return model ? {id: model, name: ''} : null;
}

const words = (s: string) => `-${s.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '')}-`;

// forModel says whether a window counts for a model: one with no label is of every model, a labelled one ("Fable") of a
// model whose ID or name has the label as whole words (claude-fable-5-2, Fable 5.2)
export function forModel(label: string, m: ModelRef | null): boolean {
  if (!label) return true;
  return Boolean(m) && [m!.id, m!.name].some((s) => s && words(s).includes(words(label)));
}

// engineStates is each engine's tightest limit over its cards, in the answer's order. With models, a window of one model
// counts only for the model it gives the engine; without (the usage button), every window counts.
export function engineStates(limits: Limits, now: number, models?: EngineModels): EngineState[] {
  const states = new Map<string, EngineState>();
  const unknown = new Set<string>(); // engines with a card at its limit that no window explains
  for (const card of limits.engines) {
    const s = states.get(card.engine) ?? {engine: card.engine, left: null, window: null, out: false, back: 0, backWindow: null};
    states.set(card.engine, s);
    const live = card.windows.filter((w) => !stale(w, now));
    for (const w of live.filter((x) => !models || forModel(x.label, models.get(card.engine) ?? null))) {
      if (s.left === null || w.left_percent! < s.left) {
        s.left = w.left_percent;
        s.window = w;
      }
      if (w.limited || w.left_percent === 0) {
        s.out = true;
        if (Date.parse(w.resets_at) > s.back) {
          s.back = Date.parse(w.resets_at);
          s.backWindow = w;
        }
      }
    }
    if (card.limited && live.length && live.filter((w) => !w.label).every((w) => !w.limited && w.left_percent !== 0)) { // a card is limited by a window of the whole engine
      s.out = true;
      unknown.add(card.engine);
    }
  }
  for (const engine of unknown) Object.assign(states.get(engine)!, {back: 0, backWindow: null}); // no wait to give: another card's may come before it
  return states.values().toArray();
}

export type ButtonState =
  {kind: 'none'} |
  {kind: 'grey', engines: EngineState[]} |
  {kind: 'low' | 'out', engine: EngineState};

// buttonState is rule 7: plain "Usage" with no limits, grey bars while all have 20% left, else the lowest engine
// amber with its words, or the one at its limit red with the wait (the longest when several are)
export function buttonState(states: EngineState[]): ButtonState {
  if (!states.length) return {kind: 'none'};
  let out: EngineState | undefined, low: EngineState | undefined;
  for (const s of states) {
    if (s.out && (!out || s.back > out.back)) out = s;
    if (!s.out && s.left !== null && s.left < lowBelow && (!low || s.left < low.left!)) low = s;
  }
  if (out) return {kind: 'out', engine: out};
  if (low) return {kind: 'low', engine: low};
  return {kind: 'grey', engines: states};
}

export type LineState = {
  engine: string,
  kind: 'low' | 'out',
  window: LimitWindow | null, // the low window, or the one at its limit; null when no window says which
  wait: number, // until it resets (ms), 0 when nothing says
  swap: string | null, // the engine "Use" offers instead
};

// lineState is the line under the prompt box for the picked engine: under lineBelow of a window, or at a limit. Windows
// past their reset are out of the states, so a stale report never shows (rule 2). Another engine the box can switch to
// is offered when it is known to have more left and isn't at a limit.
export function lineState(states: EngineState[], picked: string, others: string[], now: number): LineState | null {
  const s = states.find((x) => x.engine === picked);
  if (!s) return null;
  let line: Omit<LineState, 'swap'>;
  if (s.out) line = {engine: picked, kind: 'out', window: s.backWindow, wait: s.back ? s.back - now : 0};
  else if (s.left !== null && s.left < lineBelow) line = {engine: picked, kind: 'low', window: s.window, wait: Date.parse(s.window!.resets_at) - now};
  else return null;
  const mine = s.out ? 0 : s.left!;
  let swap: EngineState | undefined;
  for (const engine of others) {
    const o = states.find((x) => x.engine === engine);
    if (engine === picked || !o || o.out || o.left === null || o.left <= mine) continue;
    if (!swap || o.left > swap.left!) swap = o;
  }
  return {...line, swap: swap?.engine ?? null};
}

// replyLine is the task reply box's line: the task's engine and model unless it runs on a model server, which no plan
// limits, for the person who may send there; a done task's box has no picker, so nothing to swap to. useModel is the
// model "Use <engine>" picks.
export function replyLine(limits: Limits | null, task: {engine: string, model: string, status: string, agent: {model_server: string}}, drive: boolean,
  engines: {name: string, signed_in: boolean, models: ModelChoice[]}[], useModel: (engine: string) => string, now: number): LineState | null {
  if (!limits || !drive || task.agent.model_server) return null;
  const others = task.status === 'done' ? [] : engines.filter((e) => e.signed_in).map((e) => e.name);
  const models: EngineModels = new Map(others.map((name) => [name, modelRef(engines.find((e) => e.name === name), useModel(name))]));
  models.set(task.engine, modelRef(engines.find((e) => e.name === task.engine), task.model));
  return lineState(engineStates(limits, now, models), task.engine, others, now);
}

// lineUntil is when the line has to be drawn again: its wait's next minute, or its reset itself, which ends it even
// when the store's read at that time fails
export const lineUntil = (line: LineState) => (line.wait > 0 ? Math.min(line.wait % 60000 || 60000, line.wait) + 250 : 60000);

// lineSaid is what a screen reader is told: once when the line shows or changes what it says, not as the wait counts down
export const lineSaid = (line: LineState | null) => (line ? `${line.engine}|${line.kind}|${line.window?.name ?? ''}|${line.window?.label ?? ''}|${line.window?.left_percent ?? ''}|${line.window?.resets_at ?? ''}|${line.swap ?? ''}` : '');

// lineText is the line's words: "Claude has 8% of its weekly limit left, back to full in 1d 19h."
export function lineText(line: LineState, name: string, texts: Texts): string {
  if (line.kind === 'low') return fill(texts.line_low, name, `${line.window!.left_percent}%`, windowTitle(line.window!, texts, true), span(line.wait));
  if (line.window && line.wait > 0) return fill(texts.line_out, name, windowTitle(line.window, texts, true), span(line.wait));
  return fill(texts.line_out_now, name);
}

// span is a time to wait, in whole minutes, at least one: "1d 19h", "1h 26m", "12m"
export function span(ms: number): string {
  const m = Math.max(1, Math.floor(ms / 60000)), h = Math.floor(m / 60), d = Math.floor(h / 24);
  if (d) return `${d}d ${h % 24}h`;
  return h ? `${h}h ${m % 60}m` : `${m}m`;
}

// compact is a token count as the mockup writes it: 950, 212k, 4.8M
export function compact(n: number): string {
  if (n < 1000) return String(n);
  if (n < 1e6) return `${Math.round(n / 1000)}k`;
  return `${(n / 1e6).toFixed(1).replace(/\.0$/, '')}M`;
}

// unlimitedEngines are the engines with tokens in the answer and no limit card, with their tokens, most first
export function unlimitedEngines(tokens: {models: Pick<TokenModel, 'engine' | 'tokens' | 'sub_agents'>[]} | null | undefined, limits: Limits): {engine: string, tokens: number}[] {
  if (!tokens) return [];
  const sums = new Map<string, number>();
  for (const m of tokens.models) sums.set(m.engine, (sums.get(m.engine) ?? 0) + m.tokens + m.sub_agents);
  const limited = new Set(limits.engines.map((c) => c.engine));
  return [...sums].filter(([engine, n]) => n > 0 && !limited.has(engine)).map(([engine, n]) => ({engine, tokens: n})).sort((a, b) => b.tokens - a.tokens);
}

// nextReset is the earliest reset still ahead, when the limits are asked again
export function nextReset(limits: Limits, now: number): number | null {
  let next: number | null = null;
  for (const card of limits.engines) {
    for (const w of card.windows) {
      const at = Date.parse(w.resets_at);
      if (at > now && (next === null || at < next)) next = at;
    }
  }
  return next;
}

// checkedText is the popup's foot: "Checked just now", "Checked 2 min ago", "Checked 1h 5m ago"
export function checkedText(checked: string | null, now: number, texts: Texts): string {
  if (!checked) return '';
  const m = Math.floor(Math.max(0, now - Date.parse(checked)) / 60000);
  if (!m) return texts.checked_now;
  return m < 60 ? fill(texts.checked_min, m) : fill(texts.checked_ago, span(m * 60000));
}

// dateIn is a day as the answers write it (2006-01-02), in a time zone
export const dateIn = (at: number, timeZone: string) => new Intl.DateTimeFormat('en-CA', {timeZone, year: 'numeric', month: '2-digit', day: '2-digit'}).format(at);

// current is an answer whose last day is still today where it was counted: after midnight it describes other days
export const current = (t: Tokens | undefined, now: number): t is Tokens => Boolean(t?.days.length) && t!.days.at(-1)!.day === dateIn(now, t!.time_zone);

// engineTotals are each engine's tokens over the range, sub-agents included, most first: the legend's order, and the
// order every day's bar stacks in from the bottom, so an engine keeps its place
export function engineTotals(t: Tokens): {engine: string, tokens: number}[] {
  const sums = new Map<string, number>();
  for (const d of t.days) for (const e of d.engines) sums.set(e.engine, (sums.get(e.engine) ?? 0) + e.tokens);
  return [...sums].filter(([, n]) => n > 0).map(([engine, n]) => ({engine, tokens: n})).sort((a, b) => b.tokens - a.tokens || a.engine.localeCompare(b.engine));
}

export type DayBar = {day: string, tokens: number, parts: {engine: string, tokens: number, percent: number}[]};

// dayBars are the days' bars, each part a percent of the busiest day's total, which fills the chart
export function dayBars(t: Tokens): DayBar[] {
  const order = engineTotals(t).map((e) => e.engine);
  const most = Math.max(1, ...t.days.map((d) => d.tokens));
  return t.days.map((d) => ({
    day: d.day,
    tokens: d.tokens,
    parts: order.map((engine) => d.engines.find((e) => e.engine === engine)).filter((e) => e && e.tokens > 0)
      .map((e) => ({engine: e!.engine, tokens: e!.tokens, percent: e!.tokens * 100 / most})),
  }));
}

const calendarDay = (day: string) => Date.parse(`${day}T12:00:00Z`); // a calendar date, so no time zone moves it a day

// dayName is "Tue, Dec 22"
export const dayName = (day: string, lang: string) => new Intl.DateTimeFormat(lang, {weekday: 'short', month: 'short', day: 'numeric', timeZone: 'UTC'}).format(calendarDay(day));

// dayLabel is the label under a day's bar: 7 days by weekday, 30 by a date every 7th day back from today; today as such
export function dayLabel(days: string[], i: number, today: string, lang: string): string {
  const back = days.length - 1 - i;
  if (!back) return today;
  if (days.length <= 7) return new Intl.DateTimeFormat(lang, {weekday: 'short', timeZone: 'UTC'}).format(calendarDay(days[i]));
  return back % 7 ? '' : new Intl.DateTimeFormat(lang, {month: 'short', day: 'numeric', timeZone: 'UTC'}).format(calendarDay(days[i]));
}

export type ModelRow = {engine: string, model: string, tokens: number, cached: number, sub: boolean};

// modelRows are the By engine list: each model's own tokens with the cached share, then, when its turns started any,
// the sub-agents an engine counts apart (Codex), which it doesn't split by model
export function modelRows(t: Tokens): ModelRow[] {
  const rows: ModelRow[] = [];
  for (const m of t.models) {
    if (m.tokens > 0) rows.push({engine: m.engine, model: m.model, tokens: m.tokens, cached: m.cached_percent, sub: false});
    if (m.sub_agents > 0) rows.push({engine: m.engine, model: m.model, tokens: m.sub_agents, cached: 0, sub: true});
  }
  return rows;
}
