// Registers the app's service worker. Switched off, an installed one updates to the server's removal worker, which
// clears its caches and unregisters.
export async function initServiceWorker() {
  if (!('serviceWorker' in navigator) || !window.isSecureContext) return;
  const {appSubUrl, serviceWorker} = window.config;
  const scope = `${appSubUrl}/`;
  try {
    if (serviceWorker) {
      await navigator.serviceWorker.register(`${appSubUrl}/serviceworker.js`, {scope, updateViaCache: 'none'});
    } else {
      await (await navigator.serviceWorker.getRegistration(scope))?.update();
    }
  } catch (err) {
    console.warn('service worker', err);
  }
}
