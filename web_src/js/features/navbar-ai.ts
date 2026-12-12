import {liveFragment} from './agents/live-fragment.ts';

// The count on the navbar's AI button (templates/base/head_navbar_ai.tmpl), in each copy of the navbar, follows the
// person's tasks: asked again when one changes, every minute and when the page shows again.
export function initNavbarAI() {
  for (const el of document.querySelectorAll<HTMLElement>('.navbar-ai-live[data-url]')) {
    liveFragment(el, el.getAttribute('data-url')!, ['agent-tasks']);
  }
}
