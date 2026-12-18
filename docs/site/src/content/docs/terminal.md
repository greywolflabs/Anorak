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
[unticked it](/ai-workspace/#set-up-a-repository) with the repository's **+**.

![A terminal in the browser, connected, in the project folder of a repository](../../assets/terminal.png)

The first time you open a terminal in a repository, the host clones the repository for you, which can take a few
minutes. After that it opens straight away, in your project folder for that repository. On the built-in host that
folder is `~/.anorak/worktrees/<repository ID>/project`, in Anorak's own folder in your home.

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
| This repo has no agent host. | A repository admin picks one under **Settings → Agents**. |
| This repo runs agents in each person's own container, and yours isn't set up yet. | Set it up under **Settings → AI → Agents**. |
| The host's admin needs to add you before you can use a terminal on it. | The host doesn't run agents for you. Out of the box, only the owner gets agents and terminals: see [Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team). |
| The repo's agent host has no terminals. | The host's admin adds tmux 3.2 or later to its sandbox config. |
| The agent host is offline. | Anorak keeps trying. Check that the agent host is running. |
| Your workspace is being reset for a save, a removal or a new turn. | Wait a moment, then click **Reconnect**. |
| The agent host has as many terminals open as it takes. | Close a terminal you don't need. Anorak keeps trying. |
| The terminal only connects at the address Anorak is set up with (its ROOT_URL), not the one this page is open at. | Click **Open this page there**, or have the admin set `ROOT_URL` in `app.ini` to the address you use and restart Anorak. |

## What it can do

The terminal runs as your account on the agent host, with your shell and your profile, so it can do anything your
account can. On the built-in host that's the account Anorak was installed under. Treat it like an SSH session to that
machine.
