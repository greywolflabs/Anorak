---
title: Terminal
head:
  - tag: title
    content: "Browser terminal on your agent host | Anorak"
description: A shell in your browser, on the agent host that runs a repository's agents.
---

Every repository whose agents you can run gives you a terminal in the browser. It's a shell on the repository's
agent host, running as your account there, in your own clone of the repository on that host. Use it to run builds
and tests, check out a task's branch, or sign in to Claude, Codex or OpenCode.

## Open it

In [the task list](/ai-workspace/#the-task-list), open the repository and click **Terminal** among its links. It's
there for every repository whose agents you can run, also an empty one, unless you
[unticked it](/ai-workspace/#set-up-a-repository) with the repository's **+**. To work in a task's own folder instead,
use the **Terminal** button on the task's page: see [From a task](#from-a-task).

![A terminal in the browser, connected, in the project folder of a repository](../../assets/terminal.png)

The first time you open a terminal in a repository, the host clones the repository for you, which can take a few
minutes. After that it opens straight away, in your project folder for that repository. On the built-in host that
folder is `~/.anorak/worktrees/<repository ID>/project`, in Anorak's own folder in your home.

## From a task

A task works in a folder of its own on the agent host, on the task's branch, with exactly the files the agent has,
also the ones it hasn't committed yet. On a task you're driving, click **Terminal** in the task's buttons to open a
shell in that folder, in a drawer along the bottom of the task. Use it to run the tests on the agent's work or look at
what it changed, without leaving the task.

![A task's page with the terminal open under the chat, in the task's folder, on the task's branch](../../assets/terminal-task.png)

- The drawer's bar says where you are: **This task's folder** and the task's branch. A task that hasn't had a Work turn
  yet has no folder, and the bar says so: see [On a task](#on-a-task).
- The chat and the message box stay above the drawer and keep working, also while the agent works.
- The cross, or **Terminal** again, hides the drawer. The shell keeps running, so it's as you left it when you open it
  again. The arrow opens the same shell on the full-height Terminal page, in a new tab. That page's bar says **This
  task's folder** too, and the page starts with a link back to the task, its name, which opens the task's chat.
- **Ctrl+\`** (the key left of 1, whatever your keyboard prints on it) opens and hides the drawer from anywhere on the
  task's page, also from inside the terminal. It's Ctrl on a Mac too, as ⌘+\` switches windows there. Opening puts the
  keyboard in the terminal; hiding puts it back where it was.
- Drag the drawer's top edge to make it taller or shorter, or focus the edge and use the up and down arrow keys.
  Double-click the edge to put the usual height back. Your browser remembers the height for every task, and shrinks the
  drawer when the window is too small for it, so the task's title and the message box stay in view.
- Reload the page and a drawer you had open comes back. That's kept per task and per browser tab, so a task you open
  for the first time starts with the drawer closed.
- In a repository set to **One project folder**, tasks work in your project folder, so the drawer opens that folder
  and says **Your project folder, where task #7 runs**. A blue line under the bar says it's the same shell as the
  repository's Terminal.
- Only the task's driver can open it. Anyone else who can run the repository's agents sees the button greyed out, and
  its tooltip says who has the folder. Each person's folders are their own, so **Take over** the task to get one: the
  button turns on, and your first Work turn makes your folder.

### On a phone

A drawer has no room on a phone, where the chat, the message box and the keyboard already fill the screen. On a screen
narrower than 768 pixels, **Terminal** opens the terminal full screen instead: the Terminal page, in the task's folder,
in the same tab.

![A task's terminal full screen on a phone: the task's name at the top to go back, the bar, and the shell](../../assets/phone-task-terminal.png)

- The link at the top, with the task's name, takes you back to the task's chat. In the [phone app](/phone-app/) there's
  no browser Back button, so that's the way back. A long name is cut short to fit one line.
- While the keyboard is open the terminal shrinks to the space above it, so the prompt stays in view. **Reconnect** is
  the round-arrow button at the end of the bar.
- The page says what the drawer says when the folder can't open, and shows the yellow line while the agent works in
  the folder. It reads the task's state when it opens and each time it connects again, so after a turn starts or ends,
  **Reconnect** brings the line up to date.
- Turn a tablet upright or make a window narrower with the drawer open, and the drawer closes: the button now opens the
  Terminal page. **Ctrl+\`** is the drawer's, so it works only on the task's page on a wider screen.
- It's best for a quick look at the files or running the tests again: long commands are still clumsy on a phone
  keyboard.

### While the agent works

While the agent's turn is working in the task's folder, a yellow line under the drawer's bar says **Anorak is working
in this folder right now.** You're both in the same folder, and the terminal stays fully yours: nothing is locked or
slowed down.

- Looking around and running the tests is fine, also with a watcher that re-runs them each time the agent saves a file.
- Changing files, switching branches, resetting or deleting files can get in the agent's way in the middle of its
  turn. Wait for the line to go, or stop the task first.
- The line shows for Work turns, and for the turns that fix what a review found, also while the agent waits for you
  to approve something. Plans and reviews read a copy of their own, so the line stays away for them. It comes and goes
  by itself, no reload needed.
- When a turn has to rebuild the folder, the agent host closes your shell first, and the drawer's bar says your
  workspace is being reset. Click **Reconnect** once it's done. Most turns leave your shell alone.
- What the agent runs doesn't show in your terminal: it's your own shell. The agent's commands show in the chat, under
  **Worked**.

The repository's **Terminal** stays as it is: its own shell, in your project folder.

### See an app you start

Start a web app in the task's terminal, such as `npm run dev`, and the task's [Preview](/ai-workspace/preview/) shows
it, marked **from your Terminal**, as soon as it listens on a port. It runs as long as it runs in the terminal: stop it
there with Ctrl+C. Closing the drawer or the page doesn't stop it, as the shell keeps running. While the agent's own
app runs in the task, yours doesn't show.

In a repository set to **One project folder**, the app shows in the task you last opened the Terminal from, and moves
to another task when you open the Terminal from there (see
[Apps started in the Terminal](/ai-workspace/preview/#apps-started-in-the-terminal)).

## Your shell stays

The shell runs inside tmux on the agent host, so it keeps going when you close the page. Reload the page, or click
**Reconnect** after a dropped connection, and you're back in the same shell, with its history and anything still
running. A restart of the agent host starts new shells.

Keys go to the shell while the terminal has focus. **Shift+Esc** moves focus out of it, for example to reach the
page with the keyboard.

## Sign in to an engine from it

Instead of **Connect** on **Settings → AI → Agents**, you can run `claude`, `codex` or `opencode auth login` once in
the terminal and sign in there. The agent host notices the sign-in within two minutes.

## When it can't open

The bar above the terminal says why. The common reasons:

| Message | What to do |
|---|---|
| This repo has no agent host. | A repository admin picks one under **Settings → Agents → Host**. |
| This repo runs agents in each person's own container, and yours isn't set up yet. | Set it up under **Settings → AI → Agents**. |
| The host's admin needs to add you before you can use a terminal on it. | The host doesn't run agents for you. Out of the box, only the owner gets agents and terminals: see [Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team). |
| The repo's agent host has no terminals. | The host's admin adds tmux 3.2 or later to its sandbox config. |
| The agent host is offline. | Anorak keeps trying. Check that the agent host is running. |
| Your workspace is being reset for a save, a removal or a new turn. | Wait a moment, then click **Reconnect**. |
| The agent host has as many terminals open as it takes. | Close a terminal you don't need. Anorak keeps trying. |
| The terminal only connects at the address Anorak is set up with (its ROOT_URL), not the one this page is open at. | Click **Open this page there**, or have the admin set `ROOT_URL` in `app.ini` to the address you use and restart Anorak. |

While the agent host is offline or busy, the last screen stays in place, dimmed, until Anorak connects again.

### On a task

A task's drawer says the same as the Terminal page, with these words of its own when the agent host answers that the
task has no folder:

| Message | What it means |
|---|---|
| This task has no folder yet. It gets one with its first Work turn. | The task has only planned so far, or you took it over and haven't sent a Work turn yet. **Open the repository's terminal** opens your project folder. Once a Work turn makes the folder, the drawer connects by itself. |
| This task is completed, so its folder is cleaned up after anything unsaved in it is saved: **Saved work** | The agent host saves what wasn't pushed, then cleans up a completed task's folder. Find that work under **Saved work**. Until the host starts on it, the terminal opens as usual. |

The **Terminal** button greyed out means someone else drives the task, and the folder is theirs. Its tooltip names
them: **Take over** the task to get a folder of your own. Open the task's Terminal page from an old link while someone
else drives it, and it says the same: **Only Alex has this task's folder.**

## What it can do

The terminal runs as your account on the agent host, with your shell and your profile, so it can do anything your
account can. On the built-in host that's the account Anorak was installed under. Treat it like an SSH session to that
machine.
