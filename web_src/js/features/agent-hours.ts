import {GET} from '../modules/fetch.ts';

// The agent activity pages (templates/shared/agent_hours.tmpl) count days in the viewer's time zone, which only the
// browser knows, so the numbers come as a fragment asked for with it.
export async function initAgentHours() {
  const el = document.querySelector<HTMLElement>('#agent-hours');
  if (!el) return;
  const url = new URL(el.getAttribute('data-url')!, window.location.href);
  url.searchParams.set('tz', new Intl.DateTimeFormat().resolvedOptions().timeZone);
  url.searchParams.set('fragment', '1');
  try {
    const resp = await GET(url.href);
    if (!resp.ok) throw new Error(String(resp.status));
    el.innerHTML = await resp.text();
  } catch {
    el.textContent = el.getAttribute('data-failed')!;
  }
  el.classList.remove('is-loading');
}
