import {Idiomorph} from 'idiomorph';
import {GET} from '../../modules/fetch.ts';
import {onUserEvent} from '../../modules/worker.ts';
import type {UserEventType} from '../../types.ts';

export const taskListedEvent = 'agent-task-listed'; // on window: the page's own task changed what the lists show of it

// keepLive leaves an element marked data-live-keep as it is, what's typed in it too, taking only its data-repos
function keepLive(old: Node, fresh: Node): boolean {
  if (!(old instanceof Element) || !old.hasAttribute('data-live-keep')) return true;
  const repos = fresh instanceof Element ? fresh.getAttribute('data-repos') : null;
  if (repos !== null) old.setAttribute('data-repos', repos);
  return false;
}

// liveFragment keeps el's content in step with url, or the one it gives each time: asked again on the given user events, when the page shows again,
// and every minute (every 10 seconds without live updates). It gives the refresh for callers to ask on their own.
// While el holds an element marked data-live-hold, an editor, it waits, and asks again on a live-release event.
// A refresh asked as invalidating drops an answer already on its way, read before a change the caller made.
// It waits while the page is hidden too, unless whileHidden. onMorph gets the id of el's element that had the focus, which
// a morph can take away.
export function liveFragment(el: HTMLElement, url: string | (() => string), events: UserEventType[], onMorph?: (focused: string) => void, {whileHidden = false} = {}): (invalidate?: boolean) => Promise<void> {
  let timer: ReturnType<typeof setInterval> | undefined;
  let fetching = false;
  let again = false;
  let stale = false;
  let stopped = false;

  const held = () => el.querySelector('[data-live-hold]') !== null;
  const refresh = async (invalidate = false) => {
    if (stopped || (document.hidden && !whileHidden)) return;
    if (fetching) {
      again = true; // a burst of events asks once more after this answer, not once each
      stale ||= invalidate; // also while held: the answer on its way must not land after the hold lets go
      return;
    }
    if (held()) return; // the release asks again
    fetching = true;
    try {
      do {
        again = false;
        stale = false;
        const resp = await GET(typeof url === 'string' ? url : url());
        if (resp.redirected || resp.status === 404) { // signed out, or no longer allowed: what's shown stays
          stopped = true;
          clearInterval(timer);
          return;
        }
        if (resp.ok) {
          const html = await resp.text();
          if (held()) return; // opened meanwhile
          if (stale) continue; // read before a change of the caller's, it may still show what left
          const focused = el.contains(document.activeElement) ? document.activeElement!.id : '';
          Idiomorph.morph(el, html, {morphStyle: 'innerHTML', callbacks: {beforeNodeMorphed: keepLive}});
          onMorph?.(focused);
        }
      } while (again && !stopped);
    } catch {
      // the next event or tick tries again
    } finally {
      fetching = false;
    }
  };
  const every = (ms: number) => {
    clearInterval(timer);
    timer = setInterval(() => refresh(), ms);
  };

  el.addEventListener('live-release', () => refresh());
  for (const event of events) onUserEvent(event, () => refresh());
  onUserEvent('worker-connected', () => {
    refresh();
    every(60000);
  });
  onUserEvent('worker-unavailable', () => every(10000));
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refresh();
  });
  every(document.documentElement.getAttribute('data-user-events-connected') === 'true' ? 60000 : 10000);
  return refresh;
}
