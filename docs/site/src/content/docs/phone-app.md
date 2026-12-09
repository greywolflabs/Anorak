---
title: Phone app
description: Install Anorak as an app on Android or iPhone from the browser, then follow tasks, review pull requests and answer agents from your phone.
---

Anorak installs as an app straight from the browser, so there's no separate app to find in a store. One install covers
Android and iPhone, it opens in its own window with its own icon, and it's always the same version as your server.

A phone is good for keeping work moving while you're away from your desk: see what needs you, answer an agent, start a
task, read a change and comment on it, check a pipeline run. Long edits are still easier on a computer.

## Before you start

Your Anorak must be reached over **HTTPS**: installed with `--domain`, or behind a reverse proxy such as Traefik, Caddy
or nginx (see [Install and upgrade](/install-and-upgrade/#options)). Browsers install apps and run their service
workers only on HTTPS pages. Over plain `http://` Anorak still works in the phone's browser, but you can't install it
and the offline page doesn't show. `localhost` counts as HTTPS for testing on the same machine.

## Install it

- **Android (Chrome, Edge, Samsung Internet):** open Anorak, sign in, then the browser menu → **Install app** or **Add
  to Home screen**, and confirm. Chrome may also offer it on its own.
- **iPhone and iPad (Safari):** open Anorak, then **Share** → **Add to Home Screen**.
- **Desktop Chrome and Edge:** the install icon at the right of the address bar.

![Chrome on Android asking to install Anorak, with the Anorak icon and an Install button](../../assets/phone-install.png)

The app opens from its home-screen icon in its own window, without the browser's address bar. Links to other sites open
in an in-app browser on top of it. The app has no back button of its own: use the phone's back gesture or Anorak's own
links. On Android, Chrome sometimes adds a shortcut with a small Chrome badge on the icon instead of a full app; it
still opens in its own window and works the same.

## Get around

![Home on a phone: the prompt box with Work and Plan, then the tasks that need you](../../assets/phone-home.png)

- **The Anorak logo** takes you to **Home**: the prompt box to start a task, then what needs you, what's ready to
  review and your latest tasks.
- **Tasks** (top left of Home and the AI tab) slides the task list in from the side: **Needs you**, **Ready to
  review** and your repositories, and dims the page behind it. Tap the dimmed page to close it.
- **The bell** opens your notifications. **☰** opens the menu: Issues, Pull Requests, Milestones, Explore, **+**
  to create, and your account menu with Settings and Sign Out.
- **The dot** next to the bell is your agent hosts: green when one is online for you, red when none is. Tap it for
  **Settings → AI**.
- **In a repository**, the tabs that fit (AI, Code, Drive) show across the top and **⋯** holds the rest: Issues,
  Pull Requests, Pipelines, Projects, Releases, Packages, Activity and Settings.

![The Tasks list slid in from the side on a phone: New task, Needs you and your repositories](../../assets/phone-tasks.png)

![The open menu on a phone with the account menu open, down to Sign Out](../../assets/phone-account-menu.png)

## What works well on a phone

- **Answer an agent.** Open a task from **Needs you** to read where it stopped, then tap a suggested reply, approve or
  refuse what it asks, or type an answer: the reply box and its send button stay above the keyboard. See
  [AI workspace and tasks](/ai-workspace/).
- **Start a task.** Type what you want in the prompt box on Home or a repository's AI tab, pick **Work** or **Plan**,
  and tap **Start task**. The box stays above the keyboard while you type.
- **Review a pull request.** **Files changed** wraps long lines so a diff reads without scrolling sideways, and the
  tabs scroll to keep the one you're on in view. Comment, approve or ask for changes as on a computer.
- **Issues.** Read, comment and close; the comment box and its buttons stay above the keyboard.
- **Pipelines.** A run page shows its status, how long it took, its graph, and **Re-run**.
- **Drive.** Read a repository's documents.
- **Terminal.** A repository's [terminal](/terminal/) (**Tasks** → the repository → **Terminal**) takes the phone's
  keyboard: while the keyboard is open the terminal shrinks to the space above it, so the prompt stays in view.

![A task on a phone: the agent's plan with Work on this plan and Edit, and the reply box](../../assets/phone-task.png)

![A pull request's Files changed tab on a phone](../../assets/phone-pr.png)

Pages fit the screen down to small phones (360 pixels wide), with no sideways scrolling: code blocks and long lines
scroll inside their own box. Buttons on a task page are big enough to tap, small controls such as list checkboxes, copy
buttons and the comment **⋯** also answer a tap just beside them, and the button to add a reaction under a comment
shows without hovering.

## Staying signed in

Closing the app doesn't sign you out when you signed in with **Remember This Device** (the default). Anorak remembers
the phone (or browser) and signs it back in when you open the app again, until it goes **7 days** without opening Anorak. Every day you use it, those 7 days
start again. **Sign out** ends it on that device straight away.

![The sign-in page on a phone, with Remember This Device ticked](../../assets/phone-signin.png)

- **Remember This Device** on the sign-in page starts ticked. Untick it on a shared or borrowed device: you stay
  signed in only until that browser closes.
- Signing in with another site (GitHub, an OpenID Connect provider) or a passkey always remembers the device.
- Private or incognito windows forget everything when they close, so they sign you out.
- Admins change the 7 days with `LOGIN_REMEMBER_DAYS` under `[security]` in `app.ini`.

## Unread badge

The installed app's icon shows how many unread notifications you have, where the platform supports it: installed
desktop Chrome and Edge, and iPhone and iPad (iOS 16.4 or later) once notifications are allowed for the app. Android
shows a notification dot instead. Anorak doesn't send push notifications to phones yet: open the app or check the bell.

## Offline page

![The offline page on a phone: You're offline, with a Retry button](../../assets/phone-offline.png)

When a page can't reach the server (no signal, or the server is down), the app shows a short "You're offline" page
with **Retry**. The app keeps only that page, which is the same for everyone and holds nothing about you. It stores no
repository pages, code, issues or API answers; the browser's own cache treats those as it does in a browser tab.

## If something's wrong

- **No Install option.** Check the address starts with `https://`. Private or incognito windows can't install apps.
- **It signs me out after closing.** Check **Remember This Device** was ticked when you signed in, and that you're not
  in a private window. After 7 days without opening Anorak you sign in again; admins can lengthen that.
- **To remove the app**, long-press its icon and remove it like any other app.

## Switching the service worker off

If a release's service worker misbehaves, set this in `app.ini` and restart:

```ini
[ui]
SERVICE_WORKER = false
```

Browsers then replace it with one that removes itself and its cache on their next visit.
