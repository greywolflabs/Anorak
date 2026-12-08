import {liveFragment} from './agents/live-fragment.ts';
import {toggleElem} from '../utils/dom.ts';

// The navbar's agents pill (templates/base/head_navbar_icons.tmpl), in each copy of the navbar, follows the person's
// sign-ins: asked again when one changes, every minute and when the page shows again, hidden while it says nothing.
export function initAgentsPill() {
  for (const el of document.querySelectorAll<HTMLElement>('.agents-pill-item[data-url]')) {
    liveFragment(el, el.getAttribute('data-url')!, ['agent-connections'], () => toggleElem(el, el.childElementCount > 0));
  }
}
