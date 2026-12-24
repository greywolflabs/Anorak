// What the jump box asks of the Home this tab opens next: the cursor in its prompt box or in its task list's search,
// with the words typed. It travels in the tab's storage, never in an address; the latest one counts, read once.
type HandOver = {to: 'prompt' | 'search', words: string, at: number};

const key = 'anorak-hand-over';
const goodFor = 30_000; // ms, so a navigation that failed or was cancelled leaves nothing for a later visit

// handOver is false when the browser keeps nothing for the site
export function handOver(to: HandOver['to'], words = ''): boolean {
  try {
    sessionStorage.setItem(key, JSON.stringify({to, words, at: Date.now()}));
    return sessionStorage.getItem(key) !== null;
  } catch {
    return false;
  }
}

// takeHandOver is what was asked of this page, null when nothing was or it isn't Home
export function takeHandOver(to: HandOver['to']): string | null {
  if (!document.querySelector('#agents-home-text')) return null;
  try {
    const asked: HandOver | null = JSON.parse(sessionStorage.getItem(key) ?? 'null');
    if (asked?.to !== to) return null;
    sessionStorage.removeItem(key);
    return Date.now() - asked.at < goodFor ? asked.words : null;
  } catch {
    return null;
  }
}
