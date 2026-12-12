// The app's service worker: shows the offline page when a navigation can't reach the server. Nothing else is cached.
// The server serves it at {appSubUrl}/serviceworker.js with ANORAK_SW set in front, see routers/web/misc/serviceworker.go.
type WorkerConfig = {version: string, scope: string};
const sw = self as unknown as ServiceWorkerGlobalScope & {ANORAK_SW: WorkerConfig};
const {version, scope} = sw.ANORAK_SW;

const cachePrefix = `anorak:${scope}:`; // other apps on the same origin keep their caches
const cacheName = `${cachePrefix}${version}`;
const offlineUrl = `${scope}-/offline`;

sw.addEventListener('install', (event) => {
  event.waitUntil((async () => {
    const resp = await sw.fetch(offlineUrl, {cache: 'reload', credentials: 'omit'});
    if (!resp.ok || resp.redirected) throw new Error(`offline page: ${resp.status}`); // a failed install keeps the old worker
    await (await caches.open(cacheName)).put(offlineUrl, resp);
    await sw.skipWaiting();
  })());
});

sw.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    for (const key of await caches.keys()) {
      if (key.startsWith(cachePrefix) && key !== cacheName) await caches.delete(key);
    }
    await sw.registration.navigationPreload?.enable();
    await sw.clients.claim();
  })());
});

sw.addEventListener('fetch', (event) => {
  if (event.request.mode !== 'navigate' || event.request.method !== 'GET') return;
  event.respondWith((async () => {
    try {
      return (await event.preloadResponse) ?? await sw.fetch(event.request);
    } catch {
      return (await caches.match(offlineUrl, {cacheName})) ?? Response.error();
    }
  })());
});

// Push notifications, see services/webpush: titles only, a url inside the app, and the unread count for the badge.
type PushPayload = {title: string, body: string, url: string, tag: string, renotify?: boolean, unread: number};
type SubscriptionChangeEvent = ExtendableEvent & {oldSubscription: PushSubscription | null, newSubscription: PushSubscription | null};

sw.addEventListener('push', (event) => {
  event.waitUntil((async () => {
    let data: PushPayload;
    try {
      data = event.data!.json();
    } catch {
      data = {title: 'Anorak', body: '', url: scope, tag: '', unread: 0}; // a push must show something
    }
    await sw.registration.showNotification(data.title, {
      body: data.body,
      tag: data.tag || undefined,
      renotify: Boolean(data.tag && data.renotify),
      icon: `${scope}assets/img/logo-192.png`,
      data: {url: data.url},
    } as NotificationOptions);
    try {
      await (data.unread ? navigator.setAppBadge(data.unread) : navigator.clearAppBadge());
    } catch {} // badges aren't everywhere
  })());
});

sw.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const url = new URL(event.notification.data?.url ?? scope, sw.location.origin);
  if (url.origin !== sw.location.origin || !url.pathname.startsWith(scope)) return; // only pages of this app
  event.waitUntil((async () => {
    const windows = await sw.clients.matchAll({type: 'window'});
    const win = windows.find((w) => w.url === url.href) ?? windows[0];
    if (win) {
      await win.focus();
      if (win.url === url.href) return;
      try {
        await win.navigate(url.href);
        return;
      } catch {} // a window this worker doesn't control yet can't be navigated
    }
    await sw.clients.openWindow(url.href);
  })());
});

async function postForm(path: string, fields: Record<string, string>) {
  const body = new FormData();
  for (const [k, v] of Object.entries(fields)) body.set(k, v);
  return sw.fetch(`${scope}user/settings/notifications/push/${path}`, {method: 'POST', body, credentials: 'same-origin', redirect: 'manual'});
}

// the browser replaced the subscription: tell the server the new one, while the person is still signed in here
sw.addEventListener('pushsubscriptionchange', (event) => {
  const e = event as SubscriptionChangeEvent;
  e.waitUntil((async () => {
    const key = e.oldSubscription?.options.applicationServerKey;
    const sub = e.newSubscription ?? (key ? await sw.registration.pushManager.subscribe({userVisibleOnly: true, applicationServerKey: key}) : null);
    if (sub) {
      const {keys} = sub.toJSON();
      await postForm('subscribe', {endpoint: sub.endpoint, p256dh: keys!.p256dh, auth: keys!.auth, quiet: '1'});
    }
    if (e.oldSubscription && e.oldSubscription.endpoint !== sub?.endpoint) {
      await postForm('remove', {endpoint: e.oldSubscription.endpoint});
    }
  })());
});
