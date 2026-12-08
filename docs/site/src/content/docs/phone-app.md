---
title: Phone app
description: Install Anorak as an app on Android or iPhone from the browser, with no separate app.
---

Anorak installs as an app from the browser, so phones need no separate app. One install covers Android and iPhone.

## Requirements

Anorak must be reached over **HTTPS**: installed with `--domain`, or behind a reverse proxy such as Traefik, Caddy
or nginx (see [Install and upgrade](/install-and-upgrade/#options)).
Browsers allow service workers and push only on HTTPS pages. Over plain `http://`, Anorak still works in the browser,
but the offline page doesn't. `localhost` counts as HTTPS for local testing.

## Installing

- **Android (Chrome, Edge, Samsung Internet):** open Anorak, then the browser menu → **Install app** or **Add to Home
  screen**. Chrome may also offer it on its own.
- **iPhone and iPad (Safari):** open Anorak, then **Share** → **Add to Home Screen**.
- **Desktop Chrome and Edge:** the install icon in the address bar.

The installed app opens in its own window without the browser's address bar. Links to other sites open in an in-app
browser. The app has no back button of its own, so use the system back gesture or Anorak's own links.

## Offline page

The app's service worker shows a short "You're offline" page with a Retry link when a page can't reach the server.
The service worker keeps only that page, which is the same for everyone and holds nothing about you. It stores no
repository pages, code, issues or API answers; the browser's own cache treats those as it does in a browser tab.

## Unread badge

The installed app's icon shows how many unread notifications you have, where the platform supports it: installed
desktop Chrome and Edge, and iPhone and iPad (iOS 16.4 or later) once notifications are allowed for the app. Android
shows a notification dot instead.

## Switching the service worker off

If a release's service worker misbehaves, set this in `app.ini` and restart:

```ini
[ui]
SERVICE_WORKER = false
```

Browsers then replace it with one that removes itself and its cache on their next visit.
