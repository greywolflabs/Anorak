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
