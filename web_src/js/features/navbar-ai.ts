import {liveFragment} from './agents/live-fragment.ts';
import {setTitleCount} from '../modules/title-count.ts';

// The count on the navbar's AI button (templates/base/head_navbar_ai.tmpl), in each copy of the navbar, follows the
// person's tasks: asked again when one changes, every minute and when the page shows again. The page's title carries
// it too, kept live in a background tab, where it is the only sign, and so does the hidden task list's tab
// (templates/repo/agents/list_edge.tmpl), which asks for nothing itself.
export function initNavbarAI() {
  for (const el of document.querySelectorAll<HTMLElement>('.navbar-ai-live[data-url]')) {
    const show = () => {
      setTitleCount(Number(el.querySelector('.navbar-ai-count')?.getAttribute('data-count') ?? 0));
      for (const tab of document.querySelectorAll('.agent-list-tab-count')) tab.innerHTML = el.innerHTML;
    };
    show();
    liveFragment(el, el.getAttribute('data-url')!, ['agent-tasks'], show, {whileHidden: true});
  }
}
