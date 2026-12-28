---
title: Preview
head:
  - tag: title
    content: "See the app the agent is running: Preview | Anorak"
description: See the web app a task's agent runs, live beside the chat, at phone or computer width, and show the agent what you see with one click.
---

A task's **Preview** shows the web app its agent is running, live beside the chat. Ask the agent to start the app, or
start it yourself in the Terminal, and look at it without checking out the branch on your own computer. It's a live
picture from a browser next to the app, so it works on every Anorak server, behind any reverse proxy, with nothing to
set up. When something looks wrong, **Ask about this page** puts a picture of it in your reply.

![A task with the Preview tab open beside the chat, showing the app's Settings page at phone width](../../../assets/preview-open.png)

## Start the app

The app runs on the agent host, in the task's folder, under your account there, and keeps running between turns.

- **Ask the agent.** Say "start the app", or click **Ask the agent to start the app** on the Preview tab, which sends
  "Start the app and show it in Preview" as a normal message. The agent starts it with its `start_app` tool. A server
  the agent starts with a plain command ends with its turn, so it uses the tool whenever you're meant to see the app.
- **Start it yourself.** **Start it yourself in the Terminal** opens the task's [Terminal](/terminal/#from-a-task).
  Run the app there as you would on your own computer, such as `npm run dev`: its ports show in the Preview, marked
  **from your Terminal**, for as long as it runs in that terminal.

Once the app answers on a port, the chat shows a card: **App is running · port 5173 · started by the agent**, with
**Open preview**. A line in the chat says when the app started, stopped or crashed, and the **Preview** tab shows a
green dot while it runs.

Starting an app counts as running a command: under **Ask me** for
[Run commands and edit files](/agent-permissions/#the-kinds-of-work), the agent asks first, with the exact command, the
folder, your account and the agent host on the card, and that it keeps running after the turn. **Allow once** starts
it this time; **Always for this task** lets the agent start that exact command again in this task without asking.
**Allow all tools** answered on another card doesn't cover starting an app.

A task runs one app at a time, which may listen on several ports. You can run four apps at once across your tasks;
past that, stop one first. An agent host runs up to 16 (its admin can change that).

## The Preview tab

On a wide screen the side of the task page has two tabs: **Details**, the [cards](/ai-workspace/changes/#the-git-column)
you know, and **Preview**, which widens the side to show the app. Drag the line between the chat and the side to
change the widths. The page remembers which tab was open, per task.

Above the app is its bar:

![The Preview's bar: the port, the page's path, reload, phone or computer width and the ⋯ menu](../../../assets/preview-bar.png)

- **Port**: which of the app's ports you're looking at, a list when it listens on more than one.
- **Page**: the path the app is on. It follows the app as you click around in it, go back and forward, or the app moves
  by itself. Type another path and press Enter to go there.
- **Picture** or **Real page**, only on a server with a
  [preview domain](/install-and-upgrade/#a-preview-domain): see [The picture and the real page](#the-picture-and-the-real-page).
- **Reload**, **Phone width** (375 pixels wide) or **Computer width** (the whole panel), and, on the real page,
  **Open in a new browser tab**, which opens the same page on its own.
- **⋯**: **Back** and **Forward** in the app's own history, **Stop the app**, **Show the app's output** (what it
  printed, in the same panel, with **Back** and **Copy**), and **Copy address**, which copies the app's own address on
  the agent host, such as `http://localhost:5173/settings`.
  An app you started in the Terminal says **Started in the Terminal: stop it there** instead of Stop the app, and its
  output is in the Terminal itself.

## The picture and the real page

The app opens in a browser on the agent host, next to it, and the Preview shows a live picture of that browser, sent
over Anorak's own address like the chat. The line under the app says **Live picture from the agent host ·
localhost:5173**. It's the agent's running app, not a saved copy. As the browser sits beside the app, the app works
as it does on the agent host itself: its own links to `http://localhost:5173/`, a second port it calls from the page,
such as an API on `localhost:8080`, and live reload all work. On the agent host itself, that browser reaches only the
app's own ports, never Anorak's or another app's; what the app loads from your network or the internet, such as an API
or a font, it reaches as the agent host does.

The picture doesn't do everything a page in your own browser does:

- **Selecting text with the mouse** selects it in the app, not in your browser. Copy it with Ctrl+C (Cmd+C on a Mac)
  and it lands on your clipboard ([Copy and paste](#copy-and-paste-files-and-new-windows)).
- **Your browser's developer tools**, extensions and saved passwords don't reach the app.
- **The app's sound** isn't played.

On a server with a [preview domain](/install-and-upgrade/#a-preview-domain), the bar has **Picture** and **Real
page**. The real page is the app itself in a frame, at an address of its own under the preview domain, and the line
under it says **Live from the agent host** with that address. Its code runs in your own browser, so the developer
tools, text selection and sound work there, and **Open in a new browser tab** opens it on its own. The task keeps your
pick; in full screen the switch is in the ⋯ menu. Without a preview domain there's no switch: the Preview is always
the picture.

![The Preview on the real page: Picture and Real page in the bar with Real page chosen, the app's Settings page in a frame at phone width, and Live from the agent host with its own address under it](../../../assets/preview-real-page.png)

## Use the app in the picture

Click the picture, or Tab to it, and it takes the keyboard: your clicks, scrolling and typing (accents and other
languages' input too) go to the app, Tab included, and Anorak's own shortcuts wait. A line under the bar says
**Press Esc twice to leave the app**: the first Esc goes to the app like any key, a second right after gives the keyboard
back, and so do **Leave the app** and a click outside the picture. Keys your browser or system keep for themselves,
such as closing or switching tabs, never reach the app; use the bar's Reload and the ⋯ menu's Back and Forward instead.
Screen readers hear the picture named by the page's title and path, such as "Live picture of the app: Settings,
/settings", and hear the Preview's state when it changes.

## Copy and paste, files and new windows

What the app hands to its browser comes to you:

- **Copy and paste.** Text the app copies goes on your own clipboard, ready to paste into your reply box or anywhere
  else. Your browser allows that only right after you click or press a key, so if it didn't arrive, click the picture
  once more. Pasting into the picture (Ctrl+V, or Cmd+V on a Mac) gives the app the text you copied. On a Mac, Cmd+C,
  Cmd+X, Cmd+A and Cmd+Z work in the app as they would in your browser. As on any web page, the app decides what it
  copies, which can be other text than it shows: look before you paste a command into a terminal.
- **Downloads.** A file the app downloads shows in a line under the bar, such as "The app downloaded users.csv (12 KB)".
  **Save** saves it with your browser's own downloads. Only you can save it, while your picture is open.
- **File pickers.** When the app asks for a file, your own computer's file picker opens. The file you choose goes to
  the app as if you had picked it there. If your browser doesn't open the picker by itself, a line says **The app asks
  for a file**: press **Choose a file**.
- **New windows.** A link that opens a new window, such as a help page, shows a line "The app opened a new window:
  /help". **Show it here** shows that window in the picture; when the window closes itself, the picture goes back to
  the page that opened it.

![A line under the Preview's bar: The app downloaded users.csv (15 B), with Save](../../../assets/preview-download.png)

Files are at most 100 MiB each. A picture keeps up to 20 downloads and 16 uploads; past that, the oldest go first.

## Ask about this page

**Ask about this page**, under the app, takes a picture of what the Preview shows and puts it in your reply box, named
like "Preview · ∕settings · phone width.png", with the page and width typed after what you'd already written:
"On `/settings` (port 5173, phone width): ". Finish the sentence and send it. Nothing is sent until you do. It's there
whenever your reply box takes a message, also while a turn runs (the message then waits for it).

![Ask about this page: the picture and the typed start of the message in the reply box](../../../assets/preview-ask.png)

The picture is the one the agent host's browser takes of the page, exactly as you see it. On the real page it's drawn
from the page itself instead, so it can miss what the browser won't let a page copy, such as a picture from another
site, a video or a frame inside the app: those come out blank. When no picture can be taken (the page isn't a web page,
the app's own rules forbid it, or files can't be attached), only the text is typed and the reply box says so.

## Who can open it

Only the task's **driver** opens its Preview. The app runs under the driver's account on the agent host, with their
files and sign-ins, so it's theirs to look at. Everyone else who can read the task sees that an app runs (the green
dot and the card) and the Preview tab says **Only alex can open this preview**. To see it yourself,
[take the task over](/ai-workspace/sharing/): the old driver's app stops, and the agent can start it again under your
account.

The picture's code runs only in the agent host's browser, never in yours, so the app can't act on Anorak as you. Its
picture reaches only the driver's signed-in browser, through a one-time ticket that's used up as it opens, and it stops
at once when someone else takes the task over, the app stops or you sign out.

The real page has a web address of its own, apart from Anorak's, so the app's scripts can't act on Anorak as you. Each
time you open it Anorak hands your browser a one-time pass, used up as the page opens; from then on the page works only with
a cookie your browser got for it, so copying the address to another browser or person gets them nothing; the pass
itself is guarded by its single use and its one minute of life.

## When the app stops

The app keeps running until:

- you choose **Stop the app**, or the agent stops it;
- the task is completed or archived (reopening it doesn't start the app again);
- nobody looked at it for two hours. Looking means the Preview tab open on your screen, the app being used through
  the preview, or a turn of the task running. Your admin can set another time;
- someone else takes the task over;
- a turn of another task moves the folder it runs in, or the folder is saved or removed;
- you can no longer run agents for the repository, or Preview is switched off;
- its agent host is removed, stops or restarts, or can't be reached for two hours. Until then the tab says it
  **Can't reach the agent host**, as the app may still be running there.

The chat says why, and so does the Preview tab.

## When something is wrong

The tab tells these apart:

![The app crashed: its last lines of output, Ask the agent to fix it and Show all output](../../../assets/preview-crashed.png)

- **The app crashed**: when and how it ended, its last 40 lines of output, **Ask the agent to fix it**, which puts
  those lines in your reply box for you to send, and **Show all output**.
- **The app ended**: it stopped by itself without an error, or no longer runs in the Terminal, with **Ask the agent
  to start it again**.
- **The app was stopped**: why, in one sentence, such as "Nobody looked at it for two hours, so it was stopped. Nothing
  is wrong.", with **Ask the agent to start it again**, or **Open preview** when the app still runs in your Terminal.
- **Can't reach the agent host**: the app may still be running there. Anorak keeps trying and shows the page again by
  itself; **Reconnect** tries now.
- **This agent host can't show the app yet**: the agent host has no working preview browser, which comes with an
  upgrade or its own setup, or runs on a Mac, which has none yet. The tab says who sets it up and how (see
  [agent hosts](/agent-hosts/#preview-on-an-agent-host)). On a server with a
  [preview domain](/install-and-upgrade/#a-preview-domain), **Show the real page instead** opens the app in the Preview
  at its own address, and the task keeps that choice.

![This agent host can't show the app yet: it needs the preview browser, which its admin sets up on that machine with sudo anorak agent-runner preview-browser-setup, then restarts the agent host](../../../assets/preview-cant-show.png)

**No app is running in this task** means none has been started in it yet:

![No app running: Ask the agent to start the app, or Start it yourself in the Terminal](../../../assets/preview-no-app.png)

## On a phone

Below 1024 pixels wide, where the side cards sit under the chat, there are no tabs. A line at the top of the chat says
what the Preview would show, such as **Preview · app running on port 5173** with its green dot, **no app running** or
**the app crashed**. Tap it, or **Open preview** on the card, to open the Preview full screen. **‹ Chat**, Esc or your
phone's back gesture go back to the chat. The bar keeps the port, the page, reload and ⋯; the app is shown at your
phone's own width, and taps and swipes on the picture go to it. A tap doesn't open your phone's keyboard: **Keyboard**
in the bar does, for typing into the app, and tapping it again closes it. **Ask about this page** fills the bottom. Buttons that act in the chat, such as Ask about this
page or Ask the agent to fix it, close it first so you see your reply box.

![The Preview full screen on a phone, with ‹ Chat, the port, the page, Keyboard and Ask about this page](../../../assets/preview-phone.png)

## Apps started in the Terminal

An app you start in the task's Terminal belongs to that terminal: it runs as long as the terminal does, and stopping it
there stops it. When a rule above stops its preview, such as nobody looking, the app keeps running in the terminal and
**Open preview** on the tab shows it again; after the task was completed or archived, reopen the task first. While the
agent's own app runs in the task, a Terminal app doesn't show.

In a repository set to **One project folder**, your tasks share one folder and one Terminal. An app you start there
shows in the Preview of the task you last opened the Terminal from (from the repository's Terminal page, the task whose
turn last worked in the folder). Open the Terminal from another task and the app moves to that task's Preview, still
running; the first task's tab says so. An app the agent starts there belongs to its task, one per project folder at a
time, and stops before another task's turn moves the folder to its own branch.

## A preview and an artifact

An [artifact](/drive/agents/#artifacts) is a file the agent saved for you to keep, such as a report or a small web page:
what it saved stays as saved (saving it again adds a revision), and it's kept until the task is deleted. A preview is
the app itself, running, and it's gone when the app stops.
Use an artifact for something to keep or share, the Preview to try the app as it's being built.

## What doesn't work

- **Programs that aren't web pages**, such as a command-line tool or a desktop app.
- **An app that only listens on another address** than `localhost` or every address, such as `10.0.0.5`: start it on
  `localhost`.
- **Showing it to someone else.** A preview is only ever the driver's; share a picture with Ask about this page, or an
  artifact.

The real page runs the app's own code in your browser, at a fresh address under the server's
[preview domain](/install-and-upgrade/#a-preview-domain), which keeps apps and Anorak apart when it's outside Anorak's
own. There, your browser's `localhost` is your own computer, so these work on the picture but not on the real page:

- **An app that calls a second port from the page**, such as a page on port 5173 fetching `localhost:8080`. Have the
  app pass its API through its own port, as dev servers' proxy settings do.
- **Live reload pinned to another host or port** (Vite's `hmr.host` or `hmr.clientPort`, for example). Live reload on
  the page's own address works.
- **An app that writes its own full address into its pages**, such as `http://localhost:5173/` in its links. Paths
  like `/settings` work, and so do the app's redirects to its own address.

## Switch it off

Preview is on by default, at three levels:

- **A repository**: its admins untick **Show drivers their tasks' apps** under **Settings → Agents → Host → Previews**; the
  tab then says **Preview is switched off for this repository.**
- **The whole server**: a site admin unticks **Previews: show drivers their tasks' apps** under **Site Administration →
  Agents**, or sets `PREVIEWS = false` in `[anorak.agents]` of `app.ini`, which decides over the box. Tasks then have
  no Preview tab, and running apps stop. See [Preview](/install-and-upgrade/#preview) for a preview domain, which adds the real page.
- **An agent host**: it runs apps only with `"previews": true` in its sandbox config, which the install sets. A task on
  a host without it says on the tab that the host can't run apps yet: see
  [agent hosts](/agent-hosts/#preview-on-an-agent-host).
