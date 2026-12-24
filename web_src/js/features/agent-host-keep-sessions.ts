import {POST} from '../modules/fetch.ts';
import {showTemporaryTooltip} from '../modules/tippy.ts';
import {errorMessage} from '../modules/errors.ts';

async function refusal(resp: Response): Promise<string> {
  try {
    const body: {message?: string} = await resp.json();
    return body.message || resp.statusText;
  } catch {
    return resp.statusText;
  }
}

// the host page's kept sessions switch saves as it is clicked, and flips back with the reason when it can't
export function initAgentHostKeepSessions() {
  const el = document.querySelector<HTMLInputElement>('#agent-host-keep-sessions');
  if (!el) return;
  el.addEventListener('change', async () => {
    try {
      const resp = await POST(el.getAttribute('data-url')!, {data: new URLSearchParams({on: String(el.checked)})});
      if (!resp.ok) throw new Error(await refusal(resp));
      showTemporaryTooltip(el, el.getAttribute('data-saved')!);
    } catch (err) {
      el.checked = !el.checked;
      showTemporaryTooltip(el, errorMessage(err));
    }
  });
}
