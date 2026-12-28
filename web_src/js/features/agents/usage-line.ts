import {toggleElem} from '../../utils/dom.ts';
import {engineName} from './agent-profiles.ts';
import {usageTexts} from './usage-button.ts';
import {usageStore} from './usage-store.ts';
import {engineStates, fill, lineSaid, lineState, lineText, lineUntil, type EngineModels, type LineState} from './usage.ts';

// The line under Home's prompt box (templates/shared/anorak/task_prompt.tmpl) when the picked engine is low or at a
// limit, from the page's usage store: docs/anorak/design/agents/token-usage.html frame 4. AgentTask.vue draws the
// reply box's own from the same lineState.

export const warnIcon = '<svg class="agent-usage-line-icon" width="13" height="13" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 2.5l6 10.5H2zM8 6.5v3M8 11.3v.2" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>';

export type LineBox = {
  picked: () => string | null, // the engine the box sends with on a sign-in, null for none or a model server
  others: () => string[], // the engines the box can switch to on a sign-in
  models: () => EngineModels, // the picked engine's model, and the one switching to another engine picks
  swap: (engine: string) => void, // picks that engine, as the box's own picker does
  busy: () => boolean, // a send on its way, while the picker can't change
};

export function initUsageLine(el: HTMLElement | null, said: HTMLElement | null, box: LineBox): {update: () => void} | null {
  if (!el || !said || !document.querySelector('#agent-usage-texts')) return null; // no task list on the page: no usage either
  const texts = usageTexts();
  const store = usageStore();
  el.innerHTML = `${warnIcon}<span class="agent-usage-line-text"></span><button type="button" class="agent-usage-line-use"></button>`;
  const words = el.querySelector('.agent-usage-line-text')!;
  const use = el.querySelector<HTMLButtonElement>('.agent-usage-line-use')!;
  let shown: LineState | null = null;
  let told = '';
  let again: ReturnType<typeof setTimeout> | undefined;
  const update = () => {
    clearTimeout(again);
    const now = Date.now(), picked = box.picked(), limits = store.state.limits;
    shown = picked && limits ? lineState(engineStates(limits, now, box.models()), picked, box.others(), now) : null;
    toggleElem(el, Boolean(shown));
    if (shown) {
      words.textContent = lineText(shown, engineName(shown.engine), texts); // in place, so a focused Use keeps the focus
      toggleElem(use, Boolean(shown.swap));
      use.textContent = shown.swap ? fill(texts.line_use, engineName(shown.swap)) : '';
      use.title = shown.swap ? (box.busy() ? texts.line_use_busy : fill(texts.line_use_title, engineName(shown.swap))) : '';
      use.setAttribute('aria-disabled', String(box.busy()));
    }
    if (lineSaid(shown) !== told) { // a status outside the line, which shows while it is hidden too, so it is heard
      told = lineSaid(shown);
      said.textContent = shown ? words.textContent : '';
    }
    if (shown) again = setTimeout(update, lineUntil(shown)); // the wait counts down, and the line goes at the reset
  };
  use.addEventListener('click', () => {
    if (shown?.swap && !box.busy()) box.swap(shown.swap);
  });
  store.subscribe(update);
  return {update};
}
