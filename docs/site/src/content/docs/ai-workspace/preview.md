---
title: Preview
head:
  - tag: title
    content: "See the app the agent is running: Preview | Anorak"
description: See the web app a task's agent runs, live beside the chat, at phone or computer width, and show the agent what you see with one click.
---

A task's **Preview** shows the web app its agent is running, live beside the chat. Ask the agent to start the app, or
start it yourself in the Terminal, and look at it without checking out the branch on your own computer. When something
looks wrong, **Ask about this page** puts a picture of it in your reply.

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

![The Preview's bar: the port, the page's path, reload, phone or computer width, open in a new tab and the ⋯ menu](../../../assets/preview-bar.png)

- **Port**: which of the app's ports you're looking at, a list when it listens on more than one.
- **Page**: the path the app is on. It follows the app as you click around in it, go back and forward, or the app moves
  by itself. Type another path and press Enter to go there.
- **Reload**, **Phone width** (375 pixels wide) or **Computer width** (the whole panel), and **Open in a new browser
  tab**, which opens the same page on its own.
- **⋯**: **Stop the app**, **Show the app's output** (what it printed, in the same panel, with **Back** and **Copy**),
  and **Copy address**, which copies the app's own address on the agent host, such as `http://localhost:5173/settings`.
  An app you started in the Terminal says **Started in the Terminal: stop it there** instead of Stop the app, and its
  output is in the Terminal itself.

The line under the app says it's **Live from the agent host**: it's the agent's running app, not a saved copy.

## Ask about this page

**Ask about this page**, under the app, takes a picture of what the Preview shows and puts it in your reply box, named
like "Preview · ∕settings · phone width.png", with the page and width typed after what you'd already written:
"On `/settings` (port 5173, phone width): ". Finish the sentence and send it. Nothing is sent until you do. It's there
whenever your reply box takes a message, also while a turn runs (the message then waits for it).

![Ask about this page: the picture and the typed start of the message in the reply box](../../../assets/preview-ask.png)

The picture is drawn from the page itself, so it can miss what the browser won't let a page copy, such as a picture
from another site, a video or a frame inside the app: those come out blank. When no picture can be taken (the page
isn't a web page, the app's own rules forbid it, or files can't be attached), only the text is typed and the reply box
says so.

## Who can open it

Only the task's **driver** opens its Preview. The app runs under the driver's account on the agent host, with their
files and sign-ins, so it's theirs to look at. Everyone else who can read the task sees that an app runs (the green
dot and the card) and the Preview tab says **Only alex can open this preview**. To see it yourself,
[take the task over](/ai-workspace/sharing/): the old driver's app stops, and the agent can start it again under your
account.

A preview has a web address of its own, apart from Anorak's, so the app's scripts can't act on Anorak as you. Each time
you open it Anorak hands your browser a one-time pass, used up as the page opens; from then on the page works only with
a cookie your browser got for it, so copying the address to another browser or person gets them nothing. On ports
(the usual setup) the pass itself works only in the browser that asked for it; with a
[preview domain](/install-and-upgrade/#a-preview-domain), its single use and its one minute of life guard it.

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

**No app is running in this task** means none has been started in it yet:

![No app running: Ask the agent to start the app, or Start it yourself in the Terminal](../../../assets/preview-no-app.png)

## On a phone

Below 1024 pixels wide, where the side cards sit under the chat, there are no tabs. A line at the top of the chat says
what the Preview would show, such as **Preview · app running on port 5173** with its green dot, **no app running** or
**the app crashed**. Tap it, or **Open preview** on the card, to open the Preview full screen. **‹ Chat**, Esc or your
phone's back gesture go back to the chat. The bar keeps the port, the page, reload and ⋯; the app is shown at your
phone's own width, and **Ask about this page** fills the bottom. Buttons that act in the chat, such as Ask about this
page or Ask the agent to fix it, close it first so you see your reply box.

![The Preview full screen on a phone, with ‹ Chat, the port, the page and Ask about this page](../../../assets/preview-phone.png)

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
- **An app that calls a second port from your browser**, such as a page on port 5173 fetching `localhost:8080`: your
  browser's `localhost` is your own computer. Have the app pass its API through its own port, as dev servers' proxy
  settings do.
- **Live reload pinned to another host or port** (Vite's `hmr.host` or `hmr.clientPort`, for example). Live reload on
  the page's own address works.
- **An app that writes its own full address into its pages**, such as `http://localhost:5173/` in its links: those
  links point at your own computer. Paths like `/settings` work, and so do the app's redirects to its own address.
- **Service workers**, while previews are served on ports (see [Preview](/install-and-upgrade/#preview) for the admin).
- **Showing it to someone else.** A preview is only ever the driver's; share a picture with Ask about this page, or an
  artifact.

On a server that serves previews on ports, every preview shares Anorak's host name, and browsers share cookies across
a host's ports: an app you run could sign you out of Anorak, or with some work into another account (whose name then
shows). What an app saves in your browser stays with its port, where a later app shown on the same port can read it,
so don't leave secrets in an app's browser storage. A server with a
[preview domain](/install-and-upgrade/#a-preview-domain) outside Anorak's own keeps apps and Anorak apart, and gives
each app a fresh address.

## Switch it off

Preview is on by default, at three levels:

- **A repository**: its admins untick **Show drivers their tasks' apps** under **Settings → Agents → Previews**; the
  tab then says **Preview is switched off for this repository.**
- **The whole server**: a site admin unticks **Previews: show drivers their tasks' apps** under **Site Administration →
  Agents**, or sets `PREVIEWS = false` in `[anorak.agents]` of `app.ini`, which decides over the box. Tasks then have
  no Preview tab, and running apps stop. See [Preview](/install-and-upgrade/#preview) for ports and a domain.
- **An agent host**: it runs apps only with `"previews": true` in its sandbox config, which the install sets. A task on
  a host without it says on the tab that the host can't run apps yet: see
  [agent hosts](/agent-hosts/#preview-on-an-agent-host).
