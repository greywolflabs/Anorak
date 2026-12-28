import {Idiomorph} from 'idiomorph';
import {htmlEscape} from '../../utils/html.ts';
import {engineLetter, engineName, tileClass} from './agent-profiles.ts';
import {usageStore, type UsageState} from './usage-store.ts';
import {
  compact, current, dayBars, dayLabel, dayName, engineTotals, fill, modelRows, ranges, span,
  type DayBar, type Range, type Texts, type Tokens,
} from './usage.ts';

// The Tokens view: the popup's Tokens tab (docs/anorak/design/agents/token-usage.html frame 2) and the All usage page's
// Tokens section (frame 6), from the page's usage store.

export type TokensOpts = {tasks: number, big: boolean};
type View = {range: Range, picked: number | null};

const lang = () => document.documentElement.lang || 'en';

const swatch = (engine: string) => `<i class="${htmlEscape(tileClass(engine))}"></i>`;

const tile = (engine: string) => `<span class="agent-eng agent-usage-tile ${htmlEscape(tileClass(engine))}" aria-hidden="true">${htmlEscape(engineLetter(engine))}</span>`;

function dayAlt(bar: DayBar, texts: Texts): string {
  const name = dayName(bar.day, lang());
  if (!bar.tokens) return fill(texts.day_none, name);
  return `${fill(texts.day_alt, name, compact(bar.tokens))}. ${bar.parts.map((p) => fill(texts.engine_tokens, engineName(p.engine), compact(p.tokens))).join(', ')}`;
}

// the legend: the range's engines with their totals, or the picked day's
function legendHTML(t: Tokens, bars: DayBar[], picked: number | null, texts: Texts): string {
  if (picked !== null && bars[picked]) {
    const bar = bars[picked];
    if (!bar.tokens) return `<div class="agent-usage-keyl picked"><b>${htmlEscape(fill(texts.day_none, dayName(bar.day, lang())))}</b></div>`;
    const parts = bar.parts.map((p) => `<span>${swatch(p.engine)}${htmlEscape(fill(texts.engine_tokens, engineName(p.engine), compact(p.tokens)))}</span>`);
    return `<div class="agent-usage-keyl picked"><b>${htmlEscape(dayName(bar.day, lang()))}</b>${parts.join('')}</div>`;
  }
  return `<div class="agent-usage-keyl">${engineTotals(t).map((e) => `<span>${swatch(e.engine)}${htmlEscape(fill(texts.engine_tokens, engineName(e.engine), compact(e.tokens)))}</span>`).join('')}</div>`;
}

function chartHTML(t: Tokens, bars: DayBar[], picked: number | null, texts: Texts): string {
  const days = bars.map((b) => b.day);
  const stop = picked ?? bars.length - 1; // the chart's one tab stop
  const cols = bars.map((bar, i) => {
    const alt = htmlEscape(dayAlt(bar, texts));
    const parts = bar.parts.map((p) => `<i class="${htmlEscape(tileClass(p.engine))}" style="height:${p.percent.toFixed(2)}%"></i>`).join('');
    return `<span class="agent-usage-col${i === bars.length - 1 ? ' today' : ''}${i === picked ? ' picked' : ''}" role="img" tabindex="${i === stop ? 0 : -1}" data-i="${i}" aria-label="${alt}" title="${alt}">${parts}</span>`;
  });
  const labels = days.map((_, i) => `<span>${htmlEscape(dayLabel(days, i, texts.today, lang()))}</span>`);
  return `<div class="agent-usage-chart ${t.range === '30d' ? 'month' : ''}" role="group" aria-label="${htmlEscape(texts.per_day)}">${cols.join('')}</div>` +
    `<div class="agent-usage-days ${t.range === '30d' ? 'month' : ''}" aria-hidden="true">${labels.join('')}</div>`;
}

function listsHTML(t: Tokens, opts: TokensOpts, texts: Texts): string {
  const models = modelRows(t).map((r) => {
    const name = r.model.toLowerCase().startsWith(r.engine) ? r.model : [engineName(r.engine), r.model].filter(Boolean).join(' · '); // claude-opus-5-5 names its engine
    const note = r.sub ? texts.sub_agents : r.cached ? fill(texts.cached, `${r.cached}%`) : '';
    return `<div class="agent-usage-row">${tile(r.engine)}<span class="agent-usage-nm" title="${htmlEscape(name)}">${htmlEscape(name)}</span>` +
      `<span class="agent-usage-v">${compact(r.tokens)}</span><span class="agent-usage-s">${htmlEscape(note)}</span></div>`;
  });
  const tasks = t.tasks.slice(0, opts.tasks).map((x) => {
    const v = `<span class="agent-usage-v">${compact(x.tokens)}</span>`;
    if (!x.task) {
      return `<div class="agent-usage-row hidden-task"><span class="agent-usage-dot"></span><span class="agent-usage-nm">${htmlEscape(texts.hidden_task)}</span>${v}<span class="agent-usage-s"></span></div>`;
    }
    const repo = x.task.repository;
    return `<a class="agent-usage-row" href="${htmlEscape(x.task.html_url)}"><span class="agent-usage-dot"></span><span class="agent-usage-nm" title="${htmlEscape(x.task.title)}">${htmlEscape(x.task.title)}</span>${v}` +
      `<span class="agent-usage-s" title="${htmlEscape(repo)}">${htmlEscape(repo.slice(repo.indexOf('/') + 1))}</span></a>`;
  });
  const top = tasks.length ? `<div><div class="agent-usage-ph">${htmlEscape(texts.top_tasks)}</div>${tasks.join('')}</div>` : '';
  return `<div class="agent-usage-lists"><div><div class="agent-usage-ph">${htmlEscape(texts.by_engine)}</div>${models.join('')}</div>${top}</div>`;
}

// tokensHTML is the view of a range: the total and the range buttons, then the chart, the legend and the lists, or what
// keeps them from showing; an answer from before today's date never shows (it describes other days)
export function tokensHTML(state: UsageState, view: View, opts: TokensOpts, texts: Texts, now: number): string {
  const t = state.tokens[view.range];
  const shown = current(t, now) ? t : undefined;
  const buttons = ranges.map((r) => `<button type="button" data-range="${r}" aria-pressed="${r === view.range}">${htmlEscape(texts[`range_${r}`])}</button>`).join('');
  const head = `<div class="agent-usage-th"><div class="agent-usage-tot"><b>${shown ? compact(shown.total.tokens) : '–'}</b><span>${htmlEscape(texts[`total_${view.range}`])}</span></div>` +
    `<div class="agent-usage-seg sm" role="group" aria-label="${htmlEscape(texts.range)}">${buttons}</div></div>`;
  if (!shown) {
    return `${head}<p class="agent-usage-tstat">${htmlEscape(state.failed[view.range] ? texts.read_failed : texts.loading)}</p>`;
  }
  let status = '';
  if (state.refreshing[view.range]) status = texts.refreshing; // a retry under way says so, not the failure before it
  else if (state.failed[view.range]) status = fill(texts.stale_tokens, span(now - state.at[view.range]!));
  const statusHTML = status ? `<p class="agent-usage-tstat">${htmlEscape(status)}</p>` : '';
  if (!shown.total.tokens) return `${head}${statusHTML}<p class="agent-usage-tstat">${htmlEscape(texts.no_tokens)}</p>`;
  const bars = dayBars(shown);
  const chart = view.range === 'today' ? '' : chartHTML(shown, bars, view.picked, texts); // one bar compares nothing
  return `${head}${statusHTML}${chart}${legendHTML(shown, bars, view.range === 'today' ? null : view.picked, texts)}${listsHTML(shown, opts, texts)}`;
}

// tokensView runs a Tokens view in el: its range buttons, and the chart's days by keys, hover or a tap, which the legend
// then reads; who is what the store knows it by
export function tokensView(el: HTMLElement, who: string, first: Range, opts: TokensOpts, texts: Texts) {
  const store = usageStore();
  const view: View = {range: first, picked: null};
  let state = store.state;
  let shown = false;

  const render = () => {
    if (!shown) return;
    Idiomorph.morph(el, tokensHTML(state, view, opts, texts, Date.now()), {morphStyle: 'innerHTML'}); // a focused button or link stays
    const t = state.tokens[view.range];
    el.setAttribute('aria-busy', String(Boolean(state.refreshing[view.range] && t)));
  };
  const pick = (i: number | null, focus = false) => {
    view.picked = i;
    render();
    if (focus && i !== null) el.querySelectorAll<HTMLElement>('.agent-usage-col')[i]?.focus();
  };

  el.addEventListener('click', (e) => {
    const target = e.target as HTMLElement;
    const button = target.closest<HTMLButtonElement>('button[data-range]');
    if (button) {
      view.range = button.getAttribute('data-range') as Range;
      view.picked = null;
      store.want(who, view.range);
      render();
      return;
    }
    const col = target.closest<HTMLElement>('.agent-usage-col');
    if (col) pick(Number(col.getAttribute('data-i'))); // a tap picks the day (a touch's mouseover may have already)
  });
  el.addEventListener('keydown', (e) => {
    const col = (e.target as HTMLElement).closest<HTMLElement>('.agent-usage-col');
    if (!col) return;
    const i = Number(col.getAttribute('data-i')), last = el.querySelectorAll('.agent-usage-col').length - 1;
    const to = {ArrowLeft: i - 1, ArrowRight: i + 1, Home: 0, End: last}[e.key];
    if (to !== undefined) {
      e.preventDefault();
      pick(Math.max(0, Math.min(last, to)), true);
    } else if (e.key === 'Escape' && view.picked !== null) {
      e.preventDefault(); // nor the popup, nor the phone's drawer: a second Esc closes them
      e.stopPropagation();
      pick(null); // the range's totals come back
    }
  });
  el.addEventListener('focusin', (e) => {
    const col = (e.target as HTMLElement).closest<HTMLElement>('.agent-usage-col');
    if (col && view.picked !== Number(col.getAttribute('data-i'))) pick(Number(col.getAttribute('data-i')));
  });
  el.addEventListener('focusout', (e) => {
    const chart = (e.target as HTMLElement).closest('.agent-usage-chart');
    if (chart && !chart.contains(e.relatedTarget as Node | null)) pick(null);
  });
  const leave = () => {
    if (view.picked !== null && !el.querySelector('.agent-usage-chart')?.contains(document.activeElement)) pick(null);
  };
  el.addEventListener('mouseover', (e) => {
    const col = (e.target as HTMLElement).closest<HTMLElement>('.agent-usage-col');
    if (!col) {
      if (!(e.target as HTMLElement).closest('.agent-usage-chart')) leave();
    } else if (view.picked !== Number(col.getAttribute('data-i'))) {
      pick(Number(col.getAttribute('data-i')));
    }
  });
  el.addEventListener('mouseleave', leave);

  return {
    // show starts or stops showing: the store asks for the range only while it shows
    show(on: boolean) {
      shown = on;
      view.picked = null;
      store.want(who, on ? view.range : null);
      render();
    },
    update(s: UsageState) {
      state = s;
      render();
    },
  };
}
