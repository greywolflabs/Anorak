---
title: Phone app
head:
  - tag: title
    content: "Phone app for Android and iPhone | Anorak"
description: Install Anorak as an app on Android or iPhone from the browser, get notifications, then follow tasks, review pull requests and answer agents from your phone.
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

![Home on a phone: Tasks and Overview at the top, the question "What should we build in Home lab plans?", then the prompt box with the project and its Same files chip on the first row, the agent, Work and Plan and Start task on the second](../../assets/phone-home.png)

- **The Ai mark**, top left (the Anorak logo's A followed by an i), takes you to **Home**: a question and the prompt
  box to start a task. The number beside it is how many tasks need you, and from inside a repository where you can
  run agents, Home opens with that repository picked. **Overview**, top right of Home, opens full screen with the
  approvals and sign-ins waiting for you, your agents' pull requests, failing pipelines and your agent hosts;
  **‹ Home** goes back ([Overview](/getting-started/#overview)).
- **Tasks** (top left of Home and a task's page) slides the task list in from the side: **Needs you**, **Ready to
  review**, your [projects](/ai-workspace/projects/) and your repositories, and dims the page behind it. **+ New
  project** under Projects opens its box at the top of the screen, so the keyboard never covers it or **Create**. Tap the dimmed page to close it. **Customize** at its bottom lets you
  [drag its sections, your pinned tasks and your repositories into your own order](/ai-workspace/#put-the-list-in-your-order) by their dots,
  and the links under an open repository by themselves. Each project and repository has a **New task** button on its
  row, which opens Home with it picked; long-press the row for **Focus on this** and **Set up buttons…**.
- **The funnel** beside **Search tasks** in that list [focuses on a project or
  repository](/ai-workspace/#focus-on-a-project-or-repository): tap it and its list opens across the task list,
  without the keyboard, so every row shows; tap its search box to type. Tap a name to focus on just that one, or a
  row's icon to add it to the focus or take it out. Every row has its gear for [its setup](/ai-workspace/#set-up-a-repository).
  The task list and Home then show only its work, with a chip above Home's question; the chip's **×** ends it.
- **The bell** opens your notifications. **☰** opens the menu: Issues, Pull Requests, Milestones, Explore, **+**
  to create, and your account menu with Settings and Sign Out.
- **The cogwheel**, between the bell and **☰**, is for site administrators only: it slides up every page of Site
  Administration, with the site's health and a few counts on top ([Site administration](/getting-started/#site-administration)).
- **The dot** before the bell is your agent hosts: green when one is online for you, red when none is. Tap it for
  **Settings → AI**.
- **In a repository**, the tabs that fit (Code, Drive, Issues) show across the top and **⋯** holds the rest: Pull
  Requests, Pipelines, Boards, Releases, Packages, Activity and Settings. A project's four tabs (Files, Drive, Memory,
  Settings) all fit in the row.
- **In the prompt box**, a project's **Same files** chip opens its choices from the bottom of the screen.

![The Tasks list slid in from the side on a phone: New task, Search tasks with the focus funnel beside it, Needs you, Projects with General questions, Home lab plans and + New project, then your repositories, each project and repository with its New task button, and Usage and Customize at the bottom](../../assets/phone-tasks.png)

![The open menu on a phone with the account menu open, down to Sign Out](../../assets/phone-account-menu.png)

## What works well on a phone

- **Answer an agent.** Open a task from **Needs you** to read where it stopped, then tap a suggested reply, approve or
  refuse what it asks, or type an answer: the reply box and its send button stay above the keyboard. See
  [AI workspace and tasks](/ai-workspace/). Code boxes work in the reply box as in the prompt box below.
- **Start a task.** Type what you want in the prompt box on Home, pick the repository, the
  branch, **Work** or **Plan**, and tap **Start task**. The box's chips wrap onto two rows, so none is cut off, and the
  box stays above the keyboard while you type.
  For code, paste it: after you paste several lines, tap **Make it a code box** under the text and the lines go in a
  box. Or type <code>```</code> at the start of a line and tap the keyboard's return key: a
  [code box](/ai-workspace/#code-boxes) opens, its long lines scroll sideways, and its **×** is big enough to tap. Tap
  its language for the language menu, a sheet from the bottom; tap its search field to search. The **</>** button
  isn't there on a phone.
- **Review a pull request.** **Files changed** wraps long lines so a diff reads without scrolling sideways, and the
  tabs scroll to keep the one you're on in view. Comment, approve or ask for changes as on a computer.
- **Issues.** Read, comment and close; the comment box and its buttons stay above the keyboard.
- **Pipelines.** A run page shows its status, how long it took, its graph, and **Re-run**.
- **Drive.** Read a repository's documents.
- **Terminal.** A repository's [terminal](/terminal/) (**Tasks** → the repository → **Terminal**) takes the phone's
  keyboard: while the keyboard is open the terminal shrinks to the space above it, so the prompt stays in view.
- **A task's terminal.** On a task you drive, **Terminal** opens a shell in the task's folder full screen, with the
  task's name at the top to go back to its chat. Good for a quick look at the files or running the tests again; long
  commands are still clumsy on a phone keyboard. See [On a phone](/terminal/#on-a-phone).
- **Look at the app.** On a task whose agent runs an app, the **Preview** line at the top of the chat opens it full
  screen, with **‹ Chat** to go back and **Ask about this page** to send the agent a picture of what you see. See
  [On a phone](/ai-workspace/preview/#on-a-phone).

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

## Notifications

Anorak can buzz your phone, or show a notification on your computer, so you don't have to keep checking. Turn it on
in **Settings → Notifications** → **Phone and browser notifications**: open that page on the phone (or in the browser)
you want notified, tap **Turn on for this device**, and allow notifications when the browser asks. Do the same on each
device you want notified, up to 10.

![Settings → Notifications on a phone: Turn on for this device, the device list with Send test, and the events to be notified about](../../assets/phone-notifications.png)

- **Send test** next to a device sends it a test notification, so you can check it arrives.
- **Remove** stops notifications to that device. Removing **This device**, or signing out on it, also turns them off
  in that browser first, so the next person who signs in there doesn't get yours, even if the server didn't hear
  about it.
- **Notify me when** picks what notifies you. A task that needs you, a plan that's ready, a task that failed, being
  mentioned, being assigned and being asked for a review are on to start with; a task that finished is off.
- Tapping a notification opens the task or page it's about in the app. If it's gone by then (it or its repository
  was deleted, or you can no longer open it), the page says so and links to Home.
- While a task or issue is open in front of you, on any of your devices, Anorak doesn't also notify you about it.
  Several notifications about one issue within a few seconds (a new issue that mentions and assigns you) arrive as
  one, and an agent that keeps asking buzzes at most every two minutes.

What a notification shows: only a title, such as "Needs you", and the task's or issue's title with its repository
("Fix the login form · alex/webapp"). It never holds chat text, code or comments. Notifications go encrypted through
the push service of your browser's maker (Google for Chrome and Android, Apple for Safari and iPhone, Mozilla for
Firefox), which can't read them.

Needs:

- **HTTPS**, as for installing (see [Options](/install-and-upgrade/#options)).
- **iPhone and iPad:** iOS 16.4 or later, and Anorak added to the Home Screen and opened from there. Safari tabs can't
  get notifications.
- **Notifications allowed** for the site. If you blocked them, allow them again in the browser's site settings and
  reload the page.

If notifications stop arriving: blocking notifications for the site, clearing the site's data or uninstalling the app
removes the device, and it drops out of the list after the next notification. Turn it on again on that device.

### For admins

- The server sends notifications to the browser makers' push services over HTTPS, so it needs to reach the internet.
  Those sends follow `[security]` `ALLOWED_HOST_LIST` and `EGRESS_MODE` in `app.ini`, like Anorak's other outgoing
  requests: by default any public host is allowed and private addresses are not; when a proxy is set, the proxy
  decides.
- Anorak makes its own signing key for push (a VAPID key) the first time someone opens the page, and keeps it,
  encrypted with `SECRET_KEY`, in the database. It's part of a database backup. If it's ever lost, every device needs
  **Turn on for this device** again.
- A session that simply expires can't turn notifications off on that device: the device stays with its last person
  until someone signs in there or they remove it in their settings.
- With `SERVICE_WORKER = false` (see [below](#switching-the-service-worker-off)) notifications can't be turned on.

## Unread badge

The installed app's icon shows how many unread notifications you have, where the platform supports it: installed
desktop Chrome and Edge, and iPhone and iPad (iOS 16.4 or later) once notifications are allowed for the app. Android
shows a notification dot instead. Each notification also updates the badge.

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
