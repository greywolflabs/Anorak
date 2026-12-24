import {POST} from '../../modules/fetch.ts';

// taskSeen tells the server how far the person has seen the open task, a moment after events arrive and when the page
// comes back into view, so the lists never mark a task unread while its page is in front of them; only while counts,
// as only the driver's lists mark it. The page's own load counted as seen up to from; poke it whenever the head may
// have moved.
export function taskSeen(url: string, head: () => number, from: number, counts: () => boolean, delay = 1000, retry = 5000): () => void {
  let sent = from;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const send = async () => {
    timer = undefined;
    const seq = head();
    if (document.hidden || seq <= sent || !counts()) return;
    const was = sent;
    sent = seq;
    let ok = false;
    try {
      const resp = await POST(url, {data: new URLSearchParams({seq: String(seq)})});
      ok = resp.ok || resp.status === 404; // a task gone or no longer readable has nothing to mark
    } catch {}
    if (ok || sent !== seq) return;
    sent = was;
    clearTimeout(timer);
    timer = setTimeout(send, retry);
  };
  const poke = () => {
    clearTimeout(timer);
    timer = setTimeout(send, delay);
  };
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) poke();
  });
  return poke;
}
