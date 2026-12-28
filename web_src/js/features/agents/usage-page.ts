import {Idiomorph} from 'idiomorph';
import {htmlEscape} from '../../utils/html.ts';
import {cardsHTML, usageTexts} from './usage-button.ts';
import {usageStore} from './usage-store.ts';
import {tokensView} from './usage-tokens.ts';
import {checkedText} from './usage.ts';

// The All usage page in user settings (templates/user/settings/agents_usage.tmpl): the popup's limit cards side by side
// and its Tokens view at full width, 30 days first (docs/anorak/design/agents/token-usage.html frame 6), from the same
// usage store, which this page refreshes each minute as the AI page's task list does.
export function initAgentUsagePage() {
  const page = document.querySelector<HTMLElement>('#user-settings-agent-usage');
  if (!page) return;
  const texts = usageTexts();
  const signIns = page.getAttribute('data-sign-ins')!;
  const cards = page.querySelector<HTMLElement>('.agent-usage-cards')!;
  const checked = page.querySelector<HTMLElement>('.agent-usage-checked')!;
  const store = usageStore();
  const tokens = tokensView(page.querySelector<HTMLElement>('.agent-usage-tokens')!, 'page', '30d', {tasks: 10, big: true}, texts);
  let state = store.state;
  let on: boolean | null = null;

  const render = () => {
    if (on !== !state.off) {
      on = !state.off;
      store.want('cards', on ? '7d' : null); // the engines without limits show their last 7 days
      tokens.show(on);
      if (!on) page.querySelector('.agent-usage-tokens')!.textContent = '';
    }
    const now = Date.now();
    if (state.off) {
      cards.innerHTML = `<p class="agent-usage-tstat">${htmlEscape(texts.off)}</p>`;
    } else if (state.limits) {
      Idiomorph.morph(cards, cardsHTML(state, texts, now, signIns), {morphStyle: 'innerHTML'}); // a focused link stays
    }
    const words = state.limits?.engines.length ? checkedText(state.limits.checked, now, texts) : '';
    checked.hidden = !words;
    checked.querySelector('span')!.textContent = words;
    tokens.update(state);
  };
  render(); // asks for its ranges before the store's first read, so that one read brings them
  store.subscribe((s) => {
    state = s;
    render();
  });
  setInterval(() => { // no task list here to refresh the store with; the waits and ages count down too
    if (document.hidden) return;
    store.refresh();
    render();
  }, 60000);
}
