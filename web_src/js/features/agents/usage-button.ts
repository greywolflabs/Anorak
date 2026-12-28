import {Idiomorph} from 'idiomorph';
import {htmlEscape} from '../../utils/html.ts';
import {engineLetter, engineName, tileClass} from './agent-profiles.ts';
import {usageStore, type UsageState} from './usage-store.ts';
import {tokensView} from './usage-tokens.ts';
import {
  buttonState, checkedText, compact, current, engineStates, fill, left, lowBelow, span, stale, unlimitedEngines, windowTitle,
  type EngineState, type LimitCard, type LimitWindow, type Texts,
} from './usage.ts';

// The usage button in the task list's footer (templates/repo/agents/sidebar.tmpl) and its popup with its Limits and
// Tokens tabs, a sheet from the bottom on a phone, both from the page's usage store:
// docs/anorak/design/agents/token-usage.html frames 1, 2, 3 and 5.

export const usageTexts = (): Texts => JSON.parse(document.querySelector('#agent-usage-texts')!.getAttribute('data-texts')!);

const phone = window.matchMedia('(max-width: 767.98px)');

const tile = (engine: string) => `<span class="agent-eng agent-usage-tile ${htmlEscape(tileClass(engine))}" aria-hidden="true">${htmlEscape(engineLetter(engine))}</span>`;

// who names the engine, and the model when the window is of one: "Claude · Fable"
const who = (s: EngineState, w: LimitWindow | null, texts: Texts) => (w?.label ? fill(texts.window_model, engineName(s.engine), w.label) : engineName(s.engine));

const outWords = (s: EngineState, texts: Texts, now: number) =>
  (s.back ? fill(texts.back_in, who(s, s.backWindow, texts), span(s.back - now)) : fill(texts.at_limit, engineName(s.engine)));

function engineAlt(s: EngineState, texts: Texts, now: number): string {
  const name = engineName(s.engine);
  if (s.out) return outWords(s, texts, now);
  if (s.left === null) return fill(texts.engine_reset, name, texts.window_other_of);
  return fill(texts.engine_left, name, `${s.left}%`, windowTitle(s.window!, texts, true));
}

function mini(s: EngineState, kind: string): string {
  const width = kind === 'out' ? Math.max(s.left ?? 0, 2) : s.left ?? 0; // a sliver stays at 0, as the mockup
  return `<span class="agent-usage-m">${tile(s.engine)}<span class="agent-usage-mini ${kind}"><i style="width:${width}%"></i></span></span>`;
}

const gauge = '<svg class="agent-usage-icon" width="13" height="13" viewBox="0 0 16 16" aria-hidden="true"><path d="M2.5 11.5a5.5 5.5 0 1 1 11 0M8 11.5l2.6-3.4" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>';

// buttonHTML is the button's inside and its label for screen readers
export function buttonHTML(state: UsageState, texts: Texts, now: number): {html: string, kind: string, label: string} {
  const b = buttonState(state.limits ? engineStates(state.limits, now) : []);
  if (b.kind === 'none') return {html: `${gauge}<span class="agent-usage-lbl">${htmlEscape(texts.usage)}</span>`, kind: 'none', label: texts.label_none};
  if (b.kind === 'grey') {
    return {html: b.engines.map((s) => mini(s, '')).join(''), kind: 'grey', label: fill(texts.label, b.engines.map((s) => engineAlt(s, texts, now)).join('; '))};
  }
  const s = b.engine;
  const words = b.kind === 'out' ? outWords(s, texts, now) : fill(texts.low, who(s, s.window, texts), `${s.left}%`);
  return {html: `${mini(s, b.kind)}<span class="agent-usage-words">${htmlEscape(words)}</span>`, kind: b.kind, label: fill(texts.label, words)};
}

function windowHTML(card: LimitCard, w: LimitWindow, texts: Texts, now: number): string {
  const title = htmlEscape(windowTitle(w, texts));
  const name = engineName(card.engine);
  if (stale(w, now)) {
    return `<div class="agent-usage-w"><div class="agent-usage-wl">${title}</div>` +
      `<div class="agent-usage-bar" role="img" aria-label="${htmlEscape(fill(texts.engine_reset, name, windowTitle(w, texts, true)))}"></div>` +
      `<div class="agent-usage-ws"><span>${htmlEscape(texts.reset_since)}</span></div></div>`;
  }
  const l = left(w, now)!;
  const kind = w.limited || l === 0 ? 'out' : l < lowBelow ? 'low' : '';
  const pace = w.pace_percent === null ? '' : `<span class="agent-usage-pace" style="left:${100 - w.pace_percent}%"></span>`;
  const paceWords = w.pace ? `<span class="agent-usage-p ${w.pace === 'ahead_of_pace' ? 'ahead' : ''}">${htmlEscape(texts[`pace_${w.pace}`] ?? '')}</span>` : '';
  const alt = fill(texts.engine_left, name, `${l}%`, windowTitle(w, texts, true));
  return `<div class="agent-usage-w"><div class="agent-usage-wl">${title}<span class="agent-usage-pct ${kind}">${htmlEscape(fill(texts.left, `${l}%`))}</span></div>` +
    `<div class="agent-usage-bar ${card.engine === 'claude' ? 'claude' : ''} ${kind}" role="img" aria-label="${htmlEscape(alt)}"><i style="width:${l}%"></i>${pace}</div>` +
    `<div class="agent-usage-ws"><span>↻ ${htmlEscape(fill(texts.resets_in, span(Date.parse(w.resets_at) - now)))}</span>${paceWords}</div></div>`;
}

// cardsHTML is the popup's cards: one per limit card (rule 4), then the engines without limits with their tokens (marker 6)
export function cardsHTML(state: UsageState, texts: Texts, now: number, signIns: string): string {
  const limits = state.limits ?? {engines: [], checked: null};
  const cards = limits.engines.map((card) => {
    const who = card.hosts.length > 1 ?
      `<span class="agent-usage-who" title="${htmlEscape(card.hosts.map((h) => h.name).join(', '))}">${htmlEscape(fill(texts.on_hosts, card.hosts.length))}</span>` :
      `<span class="agent-usage-who">${htmlEscape(card.hosts[0]?.name ?? '')}</span>`;
    return `<div class="agent-usage-card" data-engine="${htmlEscape(card.engine)}"><div class="agent-usage-ch">${tile(card.engine)}${htmlEscape(engineName(card.engine))}${who}</div>` +
      `${card.windows.map((w) => windowHTML(card, w, texts, now)).join('')}</div>`;
  });
  const week = state.tokens['7d'];
  for (const e of unlimitedEngines(current(week, now) ? week : null, limits)) {
    cards.push(`<div class="agent-usage-card" data-engine="${htmlEscape(e.engine)}"><div class="agent-usage-ch">${tile(e.engine)}${htmlEscape(engineName(e.engine))}</div>` +
      `<div class="agent-usage-nolim">${htmlEscape(fill(texts.no_limits, compact(e.tokens)))}</div></div>`);
  }
  if (!cards.length) return `<p class="agent-usage-empty">${htmlEscape(texts.empty)} <a href="${htmlEscape(signIns)}">${htmlEscape(texts.empty_link)}</a></p>`;
  return cards.join('');
}

export function initUsageButton(sidebar: HTMLElement) {
  const button = sidebar.querySelector<HTMLButtonElement>('.agent-usage-btn');
  if (!button) return;
  const pop = sidebar.querySelector<HTMLElement>('#agent-usage')!;
  const foot = button.closest<HTMLElement>('.agent-side-cz')!;
  const customize = foot.querySelector<HTMLElement>('.agent-sidebar-customize');
  const texts = usageTexts();
  const signIns = button.getAttribute('data-sign-ins')!;
  const store = usageStore();
  let state = store.state;

  const tabs = [...pop.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
  const cards = pop.querySelector<HTMLElement>('.agent-usage-cards')!;
  const tokensPanel = pop.querySelector<HTMLElement>('.agent-usage-tokens')!;
  const checked = pop.querySelector<HTMLElement>('.agent-usage-checked')!;
  const counted = pop.querySelector<HTMLElement>('.agent-usage-counted')!;
  const tokens = tokensView(tokensPanel, 'tab', '7d', {tasks: 3, big: false}, texts);
  let tab: 'limits' | 'tokens' | null = null; // null while closed: nothing asks for tokens

  const fold = () => { // Customize gives its words to the warning when the row is short of room (rule 7)
    foot.classList.remove('agent-usage-fold');
    if (!button.classList.contains('low') && !button.classList.contains('out') || !customize) return;
    if (button.offsetTop !== customize.offsetTop || foot.scrollWidth > foot.clientWidth) foot.classList.add('agent-usage-fold');
  };
  const place = () => {
    if (phone.matches) {
      pop.style.left = pop.style.bottom = pop.style.maxHeight = '';
      return;
    }
    const list = sidebar.getBoundingClientRect(), line = foot.getBoundingClientRect();
    const bottom = window.innerHeight - line.top + 3;
    pop.style.left = `${Math.max(8, Math.min(list.left + 8, window.innerWidth - pop.offsetWidth - 8))}px`;
    pop.style.bottom = `${bottom}px`;
    pop.style.maxHeight = `${window.innerHeight - bottom - 8}px`;
  };
  const render = () => {
    const now = Date.now();
    button.hidden = state.off;
    if (state.off && pop.matches(':popover-open')) pop.hidePopover();
    const b = buttonHTML(state, texts, now);
    button.innerHTML = b.html;
    button.classList.remove('none', 'grey', 'low', 'out');
    button.classList.add(b.kind);
    button.setAttribute('aria-label', b.label);
    foot.classList.toggle('agent-usage-on', !state.off);
    fold();
    if (!pop.matches(':popover-open')) return;
    Idiomorph.morph(cards, cardsHTML(state, texts, now, signIns), {morphStyle: 'innerHTML'}); // a focused link stays
    const words = state.limits?.engines.length ? checkedText(state.limits.checked, now, texts) : '';
    checked.hidden = !words || tab !== 'limits';
    checked.querySelector('span')!.textContent = words;
    counted.hidden = tab !== 'tokens';
    place();
  };

  const showTab = (to: typeof tab) => {
    tab = to;
    for (const t of tabs) {
      const on = t.id === `agent-usage-tab-${to}`;
      t.setAttribute('aria-selected', String(on));
      t.tabIndex = on ? 0 : -1;
    }
    cards.hidden = to !== 'limits';
    tokensPanel.hidden = to !== 'tokens';
    store.want('cards', to === 'limits' ? '7d' : null); // the engines without limits show their last 7 days
    tokens.show(to === 'tokens');
    render();
  };
  pop.querySelector('[role="tablist"]')!.addEventListener('click', (e) => {
    const t = (e.target as HTMLElement).closest<HTMLButtonElement>('[role="tab"]');
    if (t) showTab(t.id === 'agent-usage-tab-tokens' ? 'tokens' : 'limits');
  });
  pop.querySelector('[role="tablist"]')!.addEventListener('keydown', (e: Event) => {
    const key = (e as KeyboardEvent).key;
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(key)) return;
    e.preventDefault();
    const to = key === 'Home' || (key !== 'End' && tab === 'tokens') ? 'limits' : 'tokens'; // two tabs: each arrow goes to the other
    showTab(to);
    tabs.find((t) => t.id === `agent-usage-tab-${to}`)!.focus();
  });

  store.subscribe((s) => {
    state = s;
    render();
    tokens.update(s);
  });
  let tick: ReturnType<typeof setInterval> | undefined;
  const ticking = () => { // the waits and "Checked N min ago" count down between answers
    clearInterval(tick);
    if (!document.hidden) tick = setInterval(() => {
      render();
      tokens.update(state); // "These numbers are from N min ago" too
    }, 60000);
  };
  ticking();
  document.addEventListener('visibilitychange', ticking);

  let refocus = false;
  pop.addEventListener('beforetoggle', (e) => {
    if (e.newState === 'open') showTab('limits'); // each open starts on Limits
    else refocus = pop.contains(document.activeElement); // closed from inside: the button takes the focus back
  });
  pop.addEventListener('toggle', (e) => {
    const open = e.newState === 'open';
    button.setAttribute('aria-expanded', String(open));
    button.classList.toggle('open', open);
    if (open) {
      render();
      return;
    }
    showTab(null);
    if (refocus && (document.activeElement === document.body || pop.contains(document.activeElement))) button.focus({preventScroll: true});
  });
  window.addEventListener('keydown', (e) => { // Esc closes the popup alone, not the phone's drawer under it
    if (e.key !== 'Escape' || !pop.matches(':popover-open')) return;
    if (document.activeElement?.closest('.agent-usage-col') && pop.querySelector('.agent-usage-keyl.picked')) return; // the chart lets go of its day first
    e.stopPropagation();
    pop.hidePopover();
  }, {capture: true});
  window.addEventListener('resize', () => {
    fold();
    if (pop.matches(':popover-open')) place();
  });
  document.addEventListener('scroll', () => { // the list moved under it
    if (pop.matches(':popover-open')) place();
  }, {capture: true, passive: true});
  new ResizeObserver(fold).observe(foot);
}
