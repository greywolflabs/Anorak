import {
  buttonState, checkedText, compact, current, dayBars, dayLabel, engineStates, engineTotals, forModel, lineSaid, lineState, lineText, lineUntil, modelRef, modelRows, nextReset,
  replyLine, span, unlimitedEngines, windowTitle,
  type LimitCard, type LimitWindow, type Limits, type Tokens,
} from './usage.ts';

const now = Date.parse('2026-12-26T12:00:00Z');
const texts = {
  window_5h: '5-hour session', window_5h_of: '5-hour session', window_weekly: 'Weekly', window_weekly_of: 'weekly limit',
  window_days: '%[1]d-day', window_days_of: '%[1]d-day limit', window_hours: '%[1]d-hour', window_hours_of: '%[1]d-hour limit',
  window_minutes: '%[1]d-minute', window_minutes_of: '%[1]d-minute limit', window_other: 'Limit', window_other_of: 'limit',
  window_model: '%[1]s · %[2]s', window_model_of: '%[1]s for %[2]s',
  checked_now: 'Checked just now', checked_min: 'Checked %[1]d min ago', checked_ago: 'Checked %[1]s ago',
  line_low: '%[1]s has %[2]s of its %[3]s left, back to full in %[4]s.', line_out: '%[1]s has used all of its %[2]s. It resets in %[3]s.',
  line_out_now: '%[1]s is at its limit.',
};
const inHours = (h: number) => new Date(now + h * 3600000).toISOString();

function win(o: Partial<LimitWindow>): LimitWindow {
  const used = o.used_percent ?? 50;
  return {
    name: 'seven_day', label: '', minutes: 10080, used_percent: used, left_percent: 100 - used, resets_at: inHours(40),
    checked: inHours(-0.1), reset_since_check: false, limited: false, pace: 'under_pace', pace_percent: 75, ...o,
  };
}
const card = (engine: string, windows: LimitWindow[], limited = false): LimitCard => ({engine, hosts: [{id: 1, name: 'e2e'}], limited, windows});
const limits = (...engines: LimitCard[]): Limits => ({engines, checked: inHours(-0.1)});

test('windowTitle', () => {
  expect(windowTitle(win({}), texts)).toBe('Weekly');
  expect(windowTitle(win({label: 'Fable'}), texts)).toBe('Weekly · Fable');
  expect(windowTitle(win({label: 'Fable'}), texts, true)).toBe('weekly limit for Fable');
  expect(windowTitle(win({name: 'codex.primary', minutes: 300}), texts)).toBe('5-hour session');
  expect(windowTitle(win({name: 'five_hour', minutes: 0}), texts)).toBe('5-hour session');
  expect(windowTitle(win({name: 'x', minutes: 2 * 1440}), texts)).toBe('2-day');
  expect(windowTitle(win({name: 'x', minutes: 0}), texts)).toBe('Limit');
});

test('buttonState follows rule 7', () => {
  const st = (l: Limits) => buttonState(engineStates(l, now));
  expect(st(limits())).toEqual({kind: 'none'});

  const grey = st(limits(card('claude', [win({used_percent: 61}), win({used_percent: 42, label: 'Fable'})]), card('codex', [win({used_percent: 5})])));
  expect(grey.kind).toBe('grey');
  if (grey.kind === 'grey') expect(grey.engines.map((s) => [s.engine, s.left])).toEqual([['claude', 39], ['codex', 95]]);

  const low = st(limits(card('claude', [win({used_percent: 88})]), card('codex', [win({used_percent: 85})])));
  expect(low.kind === 'low' && [low.engine.engine, low.engine.left]).toEqual(['claude', 12]);

  // at a limit beats low, and the wait is the latest reset among the limited windows
  const out = st(limits(card('claude', [win({used_percent: 88})]), card('codex', [win({used_percent: 100, limited: true, resets_at: inHours(2)}), win({used_percent: 100, resets_at: inHours(3)})])));
  expect(out.kind === 'out' && [out.engine.engine, out.engine.back]).toEqual(['codex', now + 3 * 3600000]);

  // a plan that refuses work with no window at its limit gives no wait it can't know
  const refused = st(limits(card('claude', [win({used_percent: 70, resets_at: inHours(5)}), win({used_percent: 60, resets_at: inHours(1)})], true)));
  expect(refused.kind === 'out' && [refused.engine.out, refused.engine.back]).toEqual([true, 0]);

  // two cards of one engine: the tightest window and the latest limited reset over both
  const two = engineStates(limits(card('codex', [win({used_percent: 100, limited: true, resets_at: inHours(1)})]), card('codex', [win({used_percent: 100, limited: true, resets_at: inHours(4)}), win({used_percent: 40})])), now);
  expect(two.map((s) => [s.engine, s.left, s.out, s.back])).toEqual([['codex', 0, true, now + 4 * 3600000]]);

  // one card at its limit with no window saying when, another with a known reset: no wait is promised
  const mixed = engineStates(limits(card('codex', [win({used_percent: 70})], true), card('codex', [win({used_percent: 100, limited: true, resets_at: inHours(1)})])), now);
  expect(mixed.map((s) => [s.out, s.back])).toEqual([[true, 0]]);
});

test('a window past its reset has no percent and is never at its limit', () => {
  const reset = engineStates(limits(card('claude', [win({used_percent: 100, limited: true, resets_at: inHours(-1)})])), now);
  expect(reset).toEqual([{engine: 'claude', left: null, window: null, out: false, back: 0, backWindow: null}]);
  expect(buttonState(reset).kind).toBe('grey');
  const flagged = engineStates(limits(card('claude', [win({reset_since_check: true, used_percent: null, left_percent: null})])), now);
  expect(flagged[0].left).toBeNull();
});

test('span, compact, checkedText and nextReset', () => {
  expect(span((43 * 60 + 1.5) * 60000)).toBe('1d 19h');
  expect(span(86.5 * 60000)).toBe('1h 26m');
  expect(span(5000)).toBe('1m');
  expect([compact(950), compact(212_400), compact(4_800_000), compact(2_000_000)]).toEqual(['950', '212k', '4.8M', '2M']);
  expect(checkedText(new Date(now - 30000).toISOString(), now, texts)).toBe('Checked just now');
  expect(checkedText(new Date(now - 125000).toISOString(), now, texts)).toBe('Checked 2 min ago');
  expect(checkedText(new Date(now - 65 * 60000).toISOString(), now, texts)).toBe('Checked 1h 5m ago');
  expect(nextReset(limits(card('claude', [win({resets_at: inHours(-1)}), win({resets_at: inHours(3)})]), card('codex', [win({resets_at: inHours(2)})])), now)).toBe(now + 2 * 3600000);
});

test('unlimitedEngines are those with tokens and no limits', () => {
  const tokens = {range: '7d', models: [
    {engine: 'gemini', model: 'a', tokens: 200_000, sub_agents: 0},
    {engine: 'gemini', model: 'b', tokens: 12_000, sub_agents: 0},
    {engine: 'claude', model: 'opus', tokens: 9, sub_agents: 0},
    {engine: 'opencode', model: '', tokens: 0, sub_agents: 0},
    {engine: 'codex', model: 'x', tokens: 300_000, sub_agents: 5},
  ]};
  expect(unlimitedEngines(tokens, limits(card('claude', [win({})])))).toEqual([{engine: 'codex', tokens: 300_005}, {engine: 'gemini', tokens: 212_000}]);
  expect(unlimitedEngines(null, limits())).toEqual([]);
});

function sum(ns: number[]): number {
  let n = 0;
  for (const x of ns) n += x;
  return n;
}

function tokens(days: [string, Record<string, number>][], o: Partial<Tokens> = {}): Tokens {
  return {
    range: '7d', time_zone: 'UTC', from: '', total: {input: 0, output: 0, cache_read: 0, sub_agents: 0, tokens: 1}, models: [], tasks: [],
    days: days.map(([day, engines]) => ({day, tokens: sum(Object.values(engines)), engines: Object.entries(engines).map(([engine, n]) => ({engine, tokens: n}))})),
    ...o,
  };
}

test('engineTotals and dayBars: most first, stacked in that order, the busiest day full', () => {
  const t = tokens([['2026-12-25', {codex: 100, claude: 100}], ['2026-12-26', {}], ['2026-12-27', {claude: 300, gemini: 0}]]);
  expect(engineTotals(t)).toEqual([{engine: 'claude', tokens: 400}, {engine: 'codex', tokens: 100}]);
  expect(dayBars(t).map((b) => b.parts.map((p) => [p.engine, p.percent]))).toEqual([
    [['claude', 100 / 3], ['codex', 100 / 3]],
    [],
    [['claude', 100]],
  ]);
});

test('current: an answer whose last day is not today where it was counted', () => {
  const t = tokens([['2026-12-26', {}]], {time_zone: 'Pacific/Kiritimati'}); // UTC+14
  expect(current(t, Date.parse('2026-12-25T10:30:00Z'))).toBe(true);
  expect(current(t, Date.parse('2026-12-26T10:30:00Z'))).toBe(false);
  expect(current(undefined, now)).toBe(false);
});

test('dayLabel: weekdays for 7 days, a date every 7th day back from today for 30', () => {
  const week = ['2026-12-21', '2026-12-22', '2026-12-23', '2026-12-24', '2026-12-25', '2026-12-26', '2026-12-27'];
  expect(week.map((_, i) => dayLabel(week, i, 'Today', 'en'))).toEqual(['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Today']);
  const month = Array.from({length: 30}, (_, i) => new Date(Date.UTC(2026, 9, 7 + i)).toISOString().slice(0, 10)); // over the end of summer time
  const labels = month.map((_, i) => dayLabel(month, i, 'Today', 'en'));
  expect(labels.filter(Boolean)).toEqual(['Oct 8', 'Oct 15', 'Oct 22', 'Oct 29', 'Today']);
  expect(labels[1]).toBe('Oct 8');
});

test('modelRows: own tokens with the cached share, then the sub-agents apart', () => {
  const m = (o: object) => ({engine: 'codex', model: 'gpt', input: 0, output: 0, cache_read: 0, tokens: 0, sub_agents: 0, cached_percent: 0, ...o});
  expect(modelRows(tokens([], {models: [m({tokens: 900, cached_percent: 71, sub_agents: 50}), m({engine: 'gemini', model: '', tokens: 20})]}))).toEqual([
    {engine: 'codex', model: 'gpt', tokens: 900, cached: 71, sub: false},
    {engine: 'codex', model: 'gpt', tokens: 50, cached: 0, sub: true},
    {engine: 'gemini', model: '', tokens: 20, cached: 0, sub: false},
  ]);
});

test('lineState: the picked engine under 10% of a window or at a limit, with an engine to swap to', () => {
  const line = (l: Limits, picked = 'claude', others = ['claude', 'codex']) => lineState(engineStates(l, now), picked, others, now);
  const fine = card('codex', [win({used_percent: 40})]);
  expect(line(limits(card('claude', [win({used_percent: 85})]), fine))).toBeNull(); // amber on the button, no line yet
  expect(line(limits(fine), 'claude')).toBeNull(); // no limits reported for the picked engine

  const fable = new Map([['claude', {id: 'claude-fable-5-2', name: 'Fable 5.2'}]]);
  const low = lineState(engineStates(limits(card('claude', [win({used_percent: 61}), win({used_percent: 92, label: 'Fable', resets_at: inHours(43)})]), fine), now, fable), 'claude', ['claude', 'codex'], now)!;
  expect([low.kind, low.window!.label, low.wait, low.swap]).toEqual(['low', 'Fable', 43 * 3600000, 'codex']);
  expect(lineText(low, 'Claude', texts)).toBe('Claude has 8% of its weekly limit for Fable left, back to full in 1d 19h.');
  expect(line(limits(card('claude', [win({used_percent: 92})]), fine), 'claude', ['claude'])!.swap).toBeNull(); // nothing else the box can pick

  // the other engine with more left, though low too, is offered; one with less, at a limit or without a percent isn't
  expect(line(limits(card('claude', [win({used_percent: 98})]), card('codex', [win({used_percent: 92})])))!.swap).toBe('codex');
  expect(line(limits(card('claude', [win({used_percent: 95})]), card('codex', [win({used_percent: 97})])))!.swap).toBeNull();
  expect(line(limits(card('claude', [win({used_percent: 95})]), card('codex', [win({used_percent: 100, limited: true})])))!.swap).toBeNull();
  expect(line(limits(card('claude', [win({used_percent: 95})]), card('codex', [win({resets_at: inHours(-1)})])))!.swap).toBeNull();
  // the most left of several
  expect(line(limits(card('claude', [win({used_percent: 95})]), card('codex', [win({used_percent: 70})]), card('gemini', [win({used_percent: 20})])), 'claude', ['codex', 'gemini'])!.swap).toBe('gemini');

  const out = line(limits(card('claude', [win({used_percent: 100, limited: true, minutes: 300, name: 'five_hour', resets_at: new Date(now + 130 * 60000).toISOString()}), win({used_percent: 70})]), fine))!;
  expect([out.kind, out.wait, out.swap]).toEqual(['out', 130 * 60000, 'codex']);
  expect(lineText(out, 'Claude', texts)).toBe('Claude has used all of its 5-hour session. It resets in 2h 10m.');
  const refused = line(limits(card('claude', [win({used_percent: 70})], true), fine))!; // at a limit no window explains
  expect([refused.kind, refused.wait]).toEqual(['out', 0]);
  expect(lineText(refused, 'Claude', texts)).toBe('Claude is at its limit.');
  // a card at its limit that no window explains beside one with a known reset: no reset time is made up
  const mixed = line(limits(card('claude', [win({used_percent: 70})], true), card('claude', [win({used_percent: 100, limited: true, resets_at: inHours(1)})]), fine))!;
  expect([mixed.kind, mixed.wait, lineText(mixed, 'Claude', texts)]).toEqual(['out', 0, 'Claude is at its limit.']);

  // past its reset the report is stale: no line, never "back to full"
  expect(line(limits(card('claude', [win({used_percent: 95, resets_at: inHours(-0.1)})]), fine))).toBeNull();
  expect(line(limits(card('claude', [win({used_percent: 100, limited: true, reset_since_check: true})]), fine))).toBeNull();
});

test('a window of one model counts only for that model', () => {
  const fable = {id: 'claude-fable-5-2', name: 'Fable 5.2'}, opus = {id: 'claude-opus-5-5', name: 'Opus 5.5'};
  expect([forModel('', null), forModel('Fable', fable), forModel('Fable', {id: 'fable', name: ''}), forModel('Fable', {id: 'x', name: 'Fable 5.2'})]).toEqual([true, true, true, true]);
  expect([forModel('Fable', opus), forModel('Fable', null), forModel('Fab', fable), forModel('GPT-6 Luna', {id: 'gpt-6-luna', name: ''})]).toEqual([false, false, false, true]);
  const choices = {models: [{id: 'claude-opus-5-5', name: 'Opus 5.5', efforts: []}, {id: 'claude-fable-5-2', name: 'Fable 5.2', efforts: [], default: true}]};
  expect([modelRef(choices, ''), modelRef(choices, 'claude-opus-5-5'), modelRef(choices, 'other'), modelRef({models: []}, '')]).toEqual([fable, opus, {id: 'other', name: ''}, null]);
  expect(forModel('Opus', modelRef({models: [{id: 'opus', name: 'Opus', efforts: []}]}, 'opus'))).toBe(true); // an alias

  const l = limits(card('claude', [win({used_percent: 73}), win({name: 'seven_day_overage_included', label: 'Fable', used_percent: 95})]), card('codex', [win({used_percent: 40})]));
  const line = (m: typeof fable | null) => lineState(engineStates(l, now, new Map([['claude', m]])), 'claude', ['codex'], now);
  expect(line(fable)!.window!.label).toBe('Fable'); // a Fable agent warns
  expect(line(opus)).toBeNull(); // another model's doesn't
  expect(line(null)).toBeNull(); // nor one whose model isn't known
  expect(buttonState(engineStates(l, now))).toMatchObject({kind: 'low', engine: {left: 5, window: {label: 'Fable'}}}); // the button has no model: it warns, naming it

  // Fable at its limit: the plan isn't (the agent host reports a model's limit apart), so Opus still runs
  const out = limits(card('claude', [win({used_percent: 73}), win({label: 'Fable', used_percent: 100, limited: true, resets_at: inHours(5)})]));
  expect(lineState(engineStates(out, now, new Map([['claude', opus]])), 'claude', [], now)).toBeNull();
  expect(lineState(engineStates(out, now, new Map([['claude', fable]])), 'claude', [], now)).toMatchObject({kind: 'out', wait: 5 * 3600000});
  expect(buttonState(engineStates(out, now))).toMatchObject({kind: 'out', engine: {backWindow: {label: 'Fable'}}});
  // Fable's report gone stale beside a fresh one of the plan: the plan isn't at a limit
  const gone = limits(card('claude', [win({used_percent: 73}), win({label: 'Fable', used_percent: 100, limited: true, reset_since_check: true})]));
  expect(lineState(engineStates(gone, now, new Map([['claude', opus]])), 'claude', [], now)).toBeNull();
  // the plan at a limit no window of the whole engine explains, beside Fable's: every model waits, with no reset made up
  const both = limits(card('claude', [win({used_percent: 73}), win({label: 'Fable', used_percent: 100, limited: true, resets_at: inHours(5)})], true));
  expect(lineState(engineStates(both, now, new Map([['claude', opus]])), 'claude', [], now)).toMatchObject({kind: 'out', wait: 0});
  expect(lineState(engineStates(both, now, new Map([['claude', fable]])), 'claude', [], now)).toMatchObject({kind: 'out', wait: 0});
});

test('lineUntil: the next minute of the wait, or the reset itself', () => {
  const at = (wait: number) => lineUntil({engine: 'claude', kind: 'low', window: null, wait, swap: null});
  expect(at(43 * 3600000 + 20000)).toBe(20250);
  expect(at(43 * 3600000)).toBe(60250);
  expect(at(5000)).toBe(5250); // past it the window is stale, so the line goes
  expect(at(0)).toBe(60000);
});

test('lineSaid changes with what the line says, not with its wait', () => {
  const l = (used: number, at: number) => lineState(engineStates(limits(card('claude', [win({used_percent: used})]), card('codex', [win({used_percent: 40})])), at), 'claude', ['codex'], at);
  expect(lineSaid(l(95, now))).toBe(lineSaid(l(95, now + 60000)));
  expect(lineSaid(l(95, now))).not.toBe(lineSaid(l(100, now)));
  expect(lineSaid(l(92, now))).not.toBe(lineSaid(l(98, now))); // a new report of the same window
  const moved = lineState(engineStates(limits(card('claude', [win({used_percent: 95, resets_at: inHours(50)})])), now), 'claude', [], now);
  expect(lineSaid(moved)).not.toBe(lineSaid(l(95, now))); // or of a new reset time
  expect(lineSaid(null)).toBe('');
});

test('replyLine: the task\'s engine on a sign-in, for the person who may send, with no swap on a done task', () => {
  const l = limits(card('claude', [win({used_percent: 95})]), card('codex', [win({used_percent: 40})]));
  const engines: Parameters<typeof replyLine>[3] = [{name: 'claude', signed_in: true, models: []}, {name: 'codex', signed_in: true, models: []}, {name: 'gemini', signed_in: false, models: []}];
  const task = (o: {status?: string, server?: string, model?: string} = {}) => ({engine: 'claude', model: o.model ?? '', status: o.status ?? 'idle', agent: {model_server: o.server ?? ''}});
  const reply = (lim: Limits | null, t: ReturnType<typeof task>, drive = true, e = engines) => replyLine(lim, t, drive, e, () => '', now);
  expect(reply(l, task())!.swap).toBe('codex');
  expect(reply(l, task({status: 'done'}))!.swap).toBeNull();
  expect(reply(l, task(), false)).toBeNull(); // only watching: nothing to send
  expect(reply(l, task({server: 'lab'}))).toBeNull(); // a model server is on no plan
  expect(reply(null, task())).toBeNull();
  expect(reply(l, task(), true, [{name: 'claude', signed_in: true, models: []}, {name: 'codex', signed_in: false, models: []}])!.swap).toBeNull();

  // the task's model, or the engine's default for none, picks which of Claude's limits for one model count
  const fableLow = limits(card('claude', [win({used_percent: 50}), win({label: 'Fable', used_percent: 95})]), card('codex', [win({used_percent: 40})]));
  const withDefault = [{name: 'claude', signed_in: true, models: [{id: 'claude-fable-5-2', name: 'Fable 5.2', efforts: [], default: true}]}, engines[1]];
  expect(reply(fableLow, task({model: 'claude-fable-5-2'}))!.window!.label).toBe('Fable');
  expect(reply(fableLow, task({model: 'claude-opus-5-5'}))).toBeNull();
  expect(reply(fableLow, task(), true, withDefault)!.window!.label).toBe('Fable');
  // Use offers the engine with more left for the model it would pick
  const codexModel = limits(card('claude', [win({used_percent: 95})]), card('codex', [win({used_percent: 10}), win({label: 'Spark', used_percent: 99})]));
  expect(replyLine(codexModel, task(), true, engines, () => 'gpt-spark', now)!.swap).toBeNull();
  expect(replyLine(codexModel, task(), true, engines, () => '', now)!.swap).toBe('codex');
});
