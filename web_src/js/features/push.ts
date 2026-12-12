// Push notifications: the Settings → Notifications controls, and unlinking this device on sign-out so the next
// person signing in here doesn't get the last one's notifications.
import {POST} from '../modules/fetch.ts';
import {addDelegatedEventListener, toggleElem} from '../utils/dom.ts';
import {showErrorToast} from '../modules/toast.ts';

const {appSubUrl} = window.config;
const removeUrl = `${appSubUrl}/user/settings/notifications/push/remove`;

function pushSupported(): boolean {
  return window.isSecureContext && 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
}

async function currentSubscription(): Promise<PushSubscription | null> {
  if (!pushSupported()) return null;
  const reg = await navigator.serviceWorker.getRegistration(`${appSubUrl}/`);
  return (await reg?.pushManager.getSubscription()) ?? null;
}

async function sha256Hex(text: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text));
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
}

function urlBase64ToBytes(base64: string): Uint8Array<ArrayBuffer> {
  const raw = atob(base64.replace(/-/g, '+').replace(/_/g, '/'));
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

// unsubscribing first kills the endpoint at the push service, so even if telling the server fails, nothing more
// reaches this browser: the server's next push there gets 410 and forgets the device
async function removeThisDevice(sub: PushSubscription, serverWait = Infinity) {
  const endpoint = sub.endpoint;
  await sub.unsubscribe();
  try {
    await navigator.clearAppBadge?.();
  } catch {}
  const data = new FormData();
  data.set('endpoint', endpoint);
  const told = POST(removeUrl, {data});
  if (serverWait === Infinity) {
    await told;
  } else {
    await Promise.race([told, new Promise((resolve) => setTimeout(resolve, serverWait))]);
  }
}

async function turnOn(box: HTMLElement) {
  if (await Notification.requestPermission() !== 'granted') {
    showState(box, 'denied');
    return;
  }
  const reg = await navigator.serviceWorker.ready;
  const key = urlBase64ToBytes(box.getAttribute('data-public-key')!);
  let sub = await reg.pushManager.getSubscription();
  const oldKey = sub?.options.applicationServerKey;
  if (sub && oldKey && new Uint8Array(oldKey).join(',') !== key.join(',')) {
    await sub.unsubscribe(); // made for another key, e.g. before the server's database was restored
    sub = null;
  }
  sub ??= await reg.pushManager.subscribe({userVisibleOnly: true, applicationServerKey: key});
  const json = sub.toJSON();
  const data = new FormData();
  data.set('endpoint', sub.endpoint);
  data.set('p256dh', json.keys!.p256dh);
  data.set('auth', json.keys!.auth);
  const resp = await POST(`${box.getAttribute('data-url')}/subscribe`, {data});
  const respJson = await resp.json();
  if (!resp.ok) {
    showErrorToast(respJson.errorMessage ?? `Error ${resp.status}`);
    return;
  }
  window.location.assign(respJson.redirect);
}

function showState(box: HTMLElement, state: string) {
  for (const el of box.querySelectorAll<HTMLElement>('[data-push-state]')) {
    toggleElem(el, el.getAttribute('data-push-state') === state);
  }
}

export async function initPushSettings() {
  const box = document.querySelector<HTMLElement>('#push-settings');
  if (!box) return;
  if (!window.isSecureContext) return showState(box, 'https');
  if (!pushSupported()) return showState(box, 'unsupported');
  if (Notification.permission === 'denied') return showState(box, 'denied');

  const sub = await currentSubscription();
  const hash = sub ? await sha256Hex(sub.endpoint) : '';
  const row = hash ? box.querySelector<HTMLElement>(`.push-device[data-endpoint-hash="${CSS.escape(hash)}"]`) : null;
  showState(box, row ? 'on' : 'off');
  if (row) {
    toggleElem(row.querySelector('.push-this-device')!, true);
    row.querySelector('.push-remove')!.addEventListener('submit', async (e) => {
      e.preventDefault();
      e.stopImmediatePropagation(); // instead of the fetch action: this device also unsubscribes
      await removeThisDevice(sub!);
      window.location.reload();
    }, {capture: true});
  }
  box.querySelector('.push-turn-on')?.addEventListener('click', async () => {
    try {
      await turnOn(box);
    } catch (err) {
      showErrorToast(String(err));
    }
  });
}

export function initPushSignOut() {
  if (!pushSupported()) return;
  addDelegatedEventListener<HTMLAnchorElement, MouseEvent>(document, 'click', `a[href="${appSubUrl}/user/logout"]`, async (link, e) => {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    e.preventDefault();
    try {
      const sub = await currentSubscription();
      if (sub) await removeThisDevice(sub, 2000); // sign-out never waits long on the server
    } catch {}
    window.location.assign(link.href);
  });
}

// While a page showing a task or issue is in view, it tells the server every 30 s, so that item doesn't also buzz the
// person's phone; leaving or hiding the page says so at once.
export function initPushViewing() {
  const tag = document.querySelector<HTMLMetaElement>('meta[name="anorak-push-tag"]')?.content;
  if (!tag) return;
  const report = (clear: boolean) => {
    const data = new FormData();
    data.set('tag', tag);
    if (clear) data.set('clear', '1');
    navigator.sendBeacon(`${appSubUrl}/user/settings/notifications/push/viewing`, data);
  };
  const reportVisible = () => {
    if (document.visibilityState === 'visible') report(false);
  };
  reportVisible();
  setInterval(reportVisible, 30_000);
  document.addEventListener('visibilitychange', () => report(document.visibilityState !== 'visible'));
  window.addEventListener('pagehide', () => report(true));
  window.addEventListener('pageshow', (e) => e.persisted && reportVisible()); // back from the back-forward cache
}
