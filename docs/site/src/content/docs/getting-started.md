---
title: Getting started
head:
  - tag: title
    content: "Getting started with Anorak, a self-hosted Git forge"
description: Your first steps after installing Anorak, and what works the same as in Gitea.
---

Anorak is a self-hosted forge built on [Gitea](https://about.gitea.com/). Git hosting, issues, pull requests
and packages work the way they do in Gitea. On top of that, Anorak adds AI agents that plan and write code
in your repositories, and Pipelines, which you build on a canvas, try first and save live, kept apart from the code.

This page covers the first steps after you've installed Anorak, as [Install and upgrade](/install-and-upgrade/)
describes.

## 1. Sign in

The install script ends with the address Anorak answers on, such as `http://<your machine>:3000/`, or
`https://<your domain>/` when you installed it with a domain. Open it and sign in with the owner account you made
during the install.

The owner account is a site administrator and the instance's owner. Out of the box, it's the only
account that runs agents ([Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team)).

## 2. Home

After you sign in, Anorak opens **Home**: the [AI workspace](/ai-workspace/) with no task open. On the left is
[the task list](/ai-workspace/#the-task-list), which stays beside nearly every page you open, with your [projects](/ai-workspace/projects/) and all your repositories; **New task** at its
top is Home's own prompt box. Click a repository's icon there to give it a colour and an icon, for you alone, so a
list that mixes repositories is easy to scan ([Set up a repository](/ai-workspace/#set-up-a-repository)). The task list
is the one list of your tasks: **Needs you**, **Ready to review** and **Running** at its top, and each repository's
tasks under it. Hover a task for why it waits and the agent's last line; right-click it to stop it or ask its agent to
fix failing checks. Point at a repository for its **New task** button, which starts a task in it
([The task list](/ai-workspace/#the-task-list)).

The middle of Home is just a question, "What should we build in webapp?", and the prompt box under it, in the middle
of the page the way other AI chat apps start. The question names the project or repository picked in the box and
follows it when you pick another; with nothing to start in, it asks "What should we build?".

With a [focus](/ai-workspace/#focus-on-a-project-or-repository) on a project or repository, a chip above the question
names it, the prompt box starts on it, and Overview shows only its pull requests and failing pipelines; the chip's
**×** shows everything again. With several in the focus, each has its chip, and a chip's **×** takes just that one
out.

The prompt box [starts a task](/ai-workspace/#start-a-task) without leaving Home: type what the agent
should do, pick the project or repository, the branch, the agent and **Work** or **Plan**, and press **Start task** or `Enter`.
The branch chip starts on the repository's default branch and lists its other branches; picking another repository
puts it back on that one's default. With a project picked, a **Same files** or **Own branch** chip takes its place and
says [where the chat works](/ai-workspace/projects/#where-a-chat-works). Under the box, suggestions for the picked repository offer a start from its newest
open issue, pull request or failing run, or a question about it. **+** attaches files when the picked repository's
agent host takes them; pick another repository and they go with the task there, or the box asks you to remove them
when its host takes none. The box starts on the repository of your latest task, or on the repository you were in when
you clicked the **Ai** mark in the top bar, else on the first it lists, and lists the same repositories as the task list, without empty ones. If the repository can't run a task for you yet, for
example because it has no agent host or you aren't signed in to an engine there, the box says why under it, with a link
to fix it when you can.

The first time you open Home, Anorak makes you one project, **General questions**
([Your first project](/ai-workspace/projects/#your-first-project)). With nothing else to start in, it's picked in the
box, so your first question needs no setup: type it and press `Enter`. If you have repositories already, the box starts
where it did and the project waits in the task list. Without it (your administrator switched it off, or you can't
make repositories), when every repository Home lists is empty, Home shows no box. It says instead that a task needs a commit to start from, with a link to an empty repository, where **New
File** or **Upload File** adds the first one.

The agent chip shows the engine and name of the agent the task runs as. It starts on your
[default for the repository](/agent-hosts/#repository-defaults) when you have one, else on the first of your
[coding agents](/agent-hosts/#your-agents), in both cases only when you're signed in to its engine on the
repository's agent host; otherwise it starts on the first coding agent whose engine you are signed in to. Its
menu lists your coding agents by engine, with whether you're signed in to it there, and each agent's model and effort.
An agent whose engine you aren't signed in to is greyed out with "Sign in to <engine>" and can't be picked, and one
whose engine the host doesn't have isn't listed. **Default for <repository>** makes the chip's agent your default for
that repository, or, when it already is, takes the repository back to your first coding agent. **Manage agents…**
opens your agents in **Settings → AI → Agents**. When none of them can run there, sending says so instead of starting
a task.

![The agent chip's menu on Home: Claude agents with their model and effort, a Codex agent greyed out with Sign in to Codex, and Default for user2/repo1 ticked](../../assets/home-agent-chip.png)

Press `/` to type in the prompt box from anywhere on Home; `?` lists every key
([Keyboard shortcuts](/ai-workspace/keyboard-shortcuts/)). The box lists the repositories where you can run agents,
your own, ones you collaborate on and your organizations', among the 100 most recently updated (archived ones and
mirrors left out), plus any other repository where a task of yours waits for you. Repositories past those 100 are on
the **Git dashboard**.

### Overview

The tab on Home's right edge opens **Overview**, a panel beside the prompt box with what else needs a look. It starts
closed, and this browser remembers whether you leave it open or closed. Its button at the top, or `Esc`, closes it
again. When an approval or a sign-in waits for you, the tab carries an amber number, and while Overview is closed a
line above the question says so: one approval with its time left and **Open**, one sign-in with **Connect**, or
"2 wait for you" with **Open Overview**. On a phone, **Overview** is a button beside **Tasks** and opens full screen;
**‹ Home** goes back. In a narrow window it opens over the page instead of beside the box.

- **Needs your connection** lists the [MCP servers that sign each person in](/pipelines/mcp-tools/#servers-that-sign-each-person-in)
  a pipeline node needed you to connect, one per server, with **Connect**, **Open run** and **×** on each node.
- **Waiting for your approval** lists up to ten [approval nodes](/pipelines/nodes/#approval-nodes) you can decide now,
  each with its repository, node, message and time left, linking to its card.
- **Agent pull requests** lists the open pull requests of your tasks, red when CI failed.
- **Failing pipelines** lists the workflows and pipelines that failed on a repository's default branch in the last 30
  days and haven't passed there since, each only where you can see its runs.
- **Agent hosts** shows, on one line per host, whether it is online and which of its engines are connected, with
  **Sign-ins** to manage them, or **Connect** when nothing is connected yet.

On every page, a pill in the top bar sums up your agent hosts: **Agents ok** while one that's online has Claude or
Codex connected, **Host offline** when the hosts you're signed in on are all offline, and **Not signed in** when a
host is online but nothing is connected. Hover it for each host, or click it to manage your sign-ins. It covers the
hosts you may sign in on, and catches up within about two minutes when a host stops answering. In a narrow window its
words can be cut short; hovering it still tells you each host's state.

Also on every page, the **Ai** mark at the left of the top bar is the way back to Home: the Anorak logo's A followed
by an i. The number beside it is how many tasks need you across all your repositories, the same number as **Needs you** in the task
list. It changes by itself when a task starts or stops needing you. Clicked from inside a repository where you can
run agents, it opens Home with that repository already picked in the prompt box and its group open in the task list.

When a task of yours is queued but its agent host can't start it, for example because the host is offline or you
aren't signed in to the engine there, a red line at the top of Home, above everything else, names the problem and how
many tasks it holds up; the task's own page says why too. A task that only waits for the host to finish others isn't paused.

Your repositories are in the task list's **Repositories**, up to 30 of them, the ones with tasks that need you first,
or [in your own order](/ai-workspace/#put-the-list-in-your-order) once you drag one.
Under them are **New repository**, **Import** and **Git dashboard**, Gitea's own dashboard with your activity feed and
every repository you can see.

![Home: the task list on the left with three projects above the repositories, each with its colour and icon, the question "What should we build in webapp?" above the prompt box on webapp's blue rocket in the middle, and the Overview tab on the right edge](../../assets/home.png)

People who don't use agents get Gitea's dashboard instead of Home.

## 3. Connect Claude, Codex, OpenCode, Gemini CLI or Antigravity

Agents run with your own Claude or ChatGPT account, with OpenCode and your own provider's account or API key, or with
Gemini CLI and your Gemini Code Assist Standard or Enterprise or Code Assist for GitHub sign-in, or with Antigravity
and your personal Google account.
Anorak runs each tool's own sign-in on the agent host, and the tool keeps its sign-in where it always does, in your
account's home folder there: `~/.claude` for Claude Code, `~/.codex` for Codex, `~/.local/share/opencode` for
OpenCode, `~/.gemini` for Gemini CLI and `~/.gemini/antigravity-cli` for Antigravity, or where your login shell's `CLAUDE_CONFIG_DIR`, `CODEX_HOME` or
`GEMINI_CLI_HOME` pointed when the install ran. OpenCode is there only if the install was run with `--opencode`, and
Gemini CLI only with `--gemini`. Antigravity installs itself the first time you click **Connect** next to it (or ahead
of time with `--antigravity`).
Anorak's server never gets your tokens: it keeps only whether you're connected, the kind of sign-in and plan, and
when it last checked.

1. Open **Settings → AI → Agents**, or click **Connect** under **Agent hosts** in Home's [Overview](#overview).
2. Under **Built-in**, the agent host that came with your install, click **Connect** next to Claude, Codex, OpenCode, Gemini CLI or Antigravity.
3. A terminal opens on the page and runs that tool's sign-in. Click **Open the sign-in page** above the terminal
   and sign in there.
   - Codex shows a one-time code to enter on that page. **Copy** copies it.
   - Claude may show a code after you sign in. Paste it back into the terminal.
   - OpenCode asks in the terminal which provider to use, then for its API key or its own sign-in.
   - Gemini CLI asks for the code the sign-in page gives you. Paste it into the terminal, and once Gemini CLI has
     started, type `/quit`.
   - Antigravity asks for the code the sign-in page gives you. Paste it into the terminal; it ends by itself. If it
     isn't installed yet, the page says **Installing Antigravity** first, for a minute or two, and opens its sign-in
     when that's done.
4. When the sign-in program ends, the page shows **Connected** within a few seconds.

![Claude connected on the built-in host, with Reconnect and Disconnect](../../assets/settings-agents-connected.png)

Your sign-in is yours: other people's agents on that host never use it. To sign out, click **Disconnect**.
[Agent hosts and connections](/agent-hosts/) has more on hosts, sign-ins and your agents.

## 4. Create or import a repository

No code yet, just something to ask or plan? [Make a project](/ai-workspace/projects/#make-a-project) from a name instead:
click **+ New project** in the task list, and skip to the [first task](#5-start-a-first-task).

For code, click **New repository** or **Import** under the task list's repositories. Importing works as in Gitea, from GitHub, GitLab, another Gitea
and more (see Gitea's [migration docs](https://docs.gitea.com/28/usage/repository/migration/)).

Workflows in the code run as they are. Anorak pipelines live in a pipeline repository that the code repository links:
the **Pipelines** tab makes or links one in a click (see [Set up CI](#6-set-up-ci-optional)).

The import page also has **Offer to move workflows to pipelines**, ticked by default: if the imported repository has
workflow files, its **Pipelines** tab offers to have an agent move them into pipelines (see
[Move them to Anorak pipelines](/pipelines/workflows/#move-them-to-anorak-pipelines)). Nothing moves until you click it.

A repository opens on its code. Its tasks live on Home, in [the task list](/ai-workspace/#the-task-list) with your
tasks of every repository: the **Ai** mark in the top bar, clicked inside a repository, opens Home with that repository picked
and its group open in the list. A task's page leaves out the repository's header: the purple box with the repository's
name, under the task's title, opens its code and tabs.

## 5. Start a first task

Your first question needs nothing set up: on Home, **General questions** is picked in the prompt box while you have
nothing else, so type the question and press `Enter`. For a repository:

1. In the repository, click the **Ai** mark in the top bar: Home opens with the repository picked in its prompt box.
   For a project, pick it in the box; one you just made is picked already.
2. Describe what you want, in your own words.
3. Pick **Work** to have the agent change the code, or **Plan** to have it read the code, answer and suggest a plan
   first.
4. Press **Start task** or `Enter`.

![Home with a new repository picked in the prompt box, on its default branch, with suggestions under it](../../assets/home-repo.png)

In Work mode, the agent works on a new branch named after the task, such as `task/1-fix-login`. When it wants to run
a command, it may ask first, and the task shows **Needs you** until you answer. When it's done, the task shows
**Your turn**: reply to keep going, or open a pull request from the task's branch.

A change that spans several repositories can be one task: **+ Add repo** beside the repository chip adds the others,
and the task gets a branch and a pull request in each ([Tasks across repos](/ai-workspace/repos/)).

Everyone who can read the repository's code can read its tasks' conversations. [AI workspace and tasks](/ai-workspace/)
covers tasks in full.

## 6. Set up CI (optional)

Every repository has pipelines. Workflow files already in the code keep running as they are
(see [Traditional pipelines](/pipelines/workflows/)). Your first [Anorak pipeline](/pipelines/anorak/):

1. Open your repository's **Pipelines** tab. It says *Anorak pipelines live in a pipeline repository*: click
   **Make one**, **Create Repository**, then **Link** when the tab asks. Then click **+ New pipeline**, or **Ask an
   agent to write one**.
2. Give it a file name, such as `build.yaml`, and pick **What starts it?**, such as every push. **Create** opens it on
   the canvas.
3. Add nodes from **Add nodes** on the right, wire them in order and click a card to fill it in.
4. Your changes are kept unsaved on the server as you go: **▶ Run ▾ › Try first** runs them once on the code you pick, and
   **Save** puts them live.
5. Each run reports one commit status, `anorak/<name>`, which branch protection can require.

[Your first pipeline](/pipelines/anorak/#your-first-pipeline) walks through it with pictures, and
[Pipelines](/pipelines/) explains the three kinds a repository can run: traditional pipelines, Anorak pipelines and
shared pipeline repositories.

Workflows still need an Actions runner to run on. When the install set up containers with rootless Podman (on a
single-user install), a site administrator clicks **Add runners** under **Site Administration → Actions → Runners**,
picks how many and clicks Deploy: see [Add runners](/runner-templates/#add-runners). Their jobs clone
from Anorak's address, so that address has to work from inside a container: `localhost` doesn't. Otherwise, set one up as
Gitea's
[runner docs](https://docs.gitea.com/28/usage/actions/runner/) describe.

## Site administration

Site administrators get a cogwheel at the top, next to the bell. It lists every page of **Site Administration**, in
the groups of its side menu, under three boxes that show how the site is doing: the self check, Actions jobs waiting
for a runner, and system notices. It also counts people, organizations and runners online, and **Open admin
dashboard** opens the full page. On a phone the list slides up from the bottom. The menu under your avatar still has
**Site Administration** too.

## People you invite

Sign-up is off. To add someone, open **Site Administration → User Accounts → Invite links** and make a link. Anorak
sends no email, so send the link yourself. It works once, and lasts 7 days unless you pick 1 to 30
([more on invites](/install-and-upgrade/#invite-people)).

Invited people use Git, issues, pull requests and comments, and can read the tasks of repositories whose code they
can read. Out of the box they can't start tasks, because the built-in agent host runs only the owner's agents:
[Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team) says how to let them.

## What works as in Gitea

Anything this site doesn't cover works as Gitea documents it. Anorak is built on Gitea 28, so these links go to
Gitea 28's docs:

| Topic | Gitea docs |
|---|---|
| Pushing, cloning, mirrors, templates, webhooks | [Repository](https://docs.gitea.com/28/usage/repository/push/), [mirrors](https://docs.gitea.com/28/usage/repository/repo-mirror/), [webhooks](https://docs.gitea.com/28/usage/repository/webhooks/) |
| Issues, pull requests, labels | [Pull requests](https://docs.gitea.com/28/usage/issues-prs/pull-request/), [labels](https://docs.gitea.com/28/usage/issues-prs/labels/) |
| Permissions, protected branches and tags | [Permissions](https://docs.gitea.com/28/usage/access-control/permissions/), [protected branches](https://docs.gitea.com/28/usage/access-control/protected-branches/) |
| Packages | [Package registry](https://docs.gitea.com/28/usage/packages/overview/) |
| Gitea Actions | [Actions](https://docs.gitea.com/28/usage/actions/overview/) |
| Signing in with other providers, two-factor | [Authentication](https://docs.gitea.com/28/administration/authentication/), [2FA](https://docs.gitea.com/28/usage/user-setting/multi-factor-authentication/) |
| Settings in `app.ini`, email, reverse proxies | [Config cheat sheet](https://docs.gitea.com/28/administration/config-cheat-sheet/), [email](https://docs.gitea.com/28/administration/email-setup/), [reverse proxies](https://docs.gitea.com/28/administration/reverse-proxies/) |
| The REST API | [API usage](https://docs.gitea.com/28/development/api-usage/); your instance's API browser is at `/api/swagger` |

Where Gitea's docs say `gitea`, the command is `anorak`, and the install script keeps its settings in
`/etc/anorak/app.ini`. [What's different from Gitea](/differences/) lists everything else that changed.
