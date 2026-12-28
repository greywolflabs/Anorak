---
title: What's different from Gitea
head:
  - tag: title
    content: "Anorak vs Gitea: what's different"
description: What Anorak adds to Gitea, what it changes, what it hides, and how it takes Gitea's updates.
---

Anorak is a fork of Gitea. Repositories, issues, pull requests, packages, organizations, users and settings
work as [Gitea's docs](https://docs.gitea.com/28/) describe. On top of them, Anorak adds AI agents that plan and write
code in your repositories, the machines they run on, and pipelines kept apart from the code, which you change on a
canvas and save live, with agent, approval and tool steps. This page lists what's different.

## Added

### AI agents and tasks

- **[Tasks](/ai-workspace/)** for every repository, on Home. Each piece of work is a **task**, a conversation you
  guide: in **Plan** mode the agent reads the code, answers and proposes a plan you can edit and approve; in **Work**
  mode it changes the code, commits and pushes on a branch of its own, such as `task/3-add-dark-mode`. You pick the
  [agent](/agent-hosts/#your-agents) it runs as and the base branch, and can attach files; on the task page you
  can switch agents or run one of the engines' models with no instructions.
- **[Tool approvals](/ai-workspace/#answer-the-agent).** When the agent wants to run a tool that needs your
  say, the task shows **Needs you**, with **Allow once**, **Always for this task**, **Allow all tools** and **Deny**.
  Changes to pipelines always ask. [What agents may do](/agent-permissions/) sets, per kind of work, whether
  the agent goes ahead, asks you on a card or never does it.
- **[Reviewers](/ai-workspace/changes/#reviewers)** check each Work turn that changed the branch, answer
  **Signed off** or **Changes needed** with findings, and send findings back to the coding agent as fix turns, up to
  twice, before leaving it to you.
- **[The Git column](/ai-workspace/changes/#the-git-column)** beside the chat: the task's branch, commits, diff, pull
  request with its checks and reviews, pipeline runs, and what each turn's engine loaded. **Open pull request** opens
  one from the task's branch, and a merged pull request offers to complete the task.
- **[Preview](/ai-workspace/preview/)**: the web app a task's agent runs, live beside the chat for the task's driver,
  at phone or computer width, with **Ask about this page** to send the agent a picture of it.
- **[Send work upstream](/ai-workspace/changes/#send-work-upstream).** A repository imported from GitHub can push a
  task's work back there and open a pull request on GitHub, then follow its state, checks and reviews.
- **[Memory](/ai-workspace/memory/).** Short notes each person's agents keep across tasks: about you, about your
  work in general, and your own note for each repository, which you read, edit and undo under **Settings → AI → Memory**
  and from the repository's links in the task list. A background review can save what a long turn learned. Each
  repository also has [one shared memory](/ai-workspace/memory/#the-repositorys-memory) that everyone with write
  access edits: every agent working there follows it, and agents add the repository's rules to it.
- **Tasks are saved with the repository**, in a hidden Git repository beside the code that a normal clone never
  touches. Everyone who can read the code can read its tasks, and signed-in people can comment on them; another person who runs agents can
  **Take over** one. Work a removed folder still held shows under
  **[Saved work](/ai-workspace/changes/#saved-work)** as a Git bundle.
- **Ask Anorak** in the code view opens Home's prompt box on the branch, folder or file you're looking at.
- **Home**, the page you land on when you use agents: one question, "What should we build?", over a box to start a
  task in any of your repositories, with your tasks in the task list beside it. **Overview**, a tab on the page's
  edge, holds approvals and sign-ins waiting for you, your agents' pull requests, failing pipelines, and whether each
  agent host is online and signed in (see [Getting started](/getting-started/#2-home)). A pill in the top bar of every page
  sums up your agent hosts, and the **Ai** mark where the logo sits leads back to Home and counts the tasks that need you.

### Agent hosts and the terminal

- **[Agent hosts](/agent-hosts/).** Agents run on machines running `anorak agent-runner`, not in the server.
  The install sets up the built-in host next to the server; more hosts can be registered for the instance, an
  organization or one repository, and a repository admin picks the host and whether each task gets its own worktree or
  shares one project folder. Removing a host saves its people's unfinished work first.
- **[Your own Claude or ChatGPT account](/agent-hosts/#connect-claude-codex-opencode-gemini-cli-or-antigravity).** Each person signs Claude Code
  or Codex in on the host from **Settings → AI → Agents**, through a terminal on the page. The tokens stay on the host;
  the server keeps only whether you're connected, the kind of sign-in, the plan and when it was checked.
- **[Your agents](/agent-hosts/#your-agents)** under **Settings → AI → Agents**: named setups of an engine, a
  model, an effort and your own instructions, and two lists that pick from them, the coding agents for the task's
  picker and the reviewers (up to 8) a new task takes.
- **[Agent switches](/agent-hosts/#who-uses-agents)** under **Site Administration → Agents**: agents on or off
  for the instance, and who may use them.
- **A [terminal](/terminal/)** in the browser, among a repository's links in the task list: a shell on the
  repository's agent host, as your account there, in your own clone. It runs in tmux, so it keeps going when you
  close the page.

### Pipelines

- **[Pipelines kept apart from the code](/pipelines/anorak/#pipeline-repositories-you-link).** A repository's pipelines
  live in a pipeline repository it links, made in one click from its Pipelines tab. Changing CI never needs a change to
  the code, one pipeline repository can serve many repositories, and the pipelines still have git's history, review,
  export and a clone link.
- **[Save and try](/pipelines/anorak/#your-first-pipeline).** Your unsaved changes are kept on the server, for you
  alone, can be [tried](/pipelines/build/#try-first) on any branch without posting a status, and go live with
  **Save**, which can ask for an approval first, and **Undo** right after. Every save is a
  [version](/pipelines/build/#history-and-roll-back) that can be looked at, exported and restored.
- **[Pipelines that say what starts them](/pipelines/starts/).** Each pipeline's file says what starts it, or
  the repository [uses a shared one](/pipelines/shared/#use-a-shared-pipeline): on push, pull request,
  release, package, Drive or issue activity, a comment command, another pipeline's run finishing, a call to its webhook
  URL, a schedule or by hand, with params and **Cancel older runs**. Each reports one commit status, `anorak/<name>`,
  which branch protection can require, and every pipeline with a start rule has **[▶ Run now](/pipelines/starts/#run-now)** for
  whoever can change the code.
- **[A pipeline builder](/pipelines/build/#the-list-and-the-graph)** on the Pipelines tab that lists the
  pipelines and draws each as a graph of its jobs, with which files call it, what starts it, and its last run on the
  graph, down to each job's input, output, log and an agent's transcript.
- **[A node editor](/pipelines/build/#edit-a-node)** on each job's page: what it runs after, its condition, runner
  labels, timeout and steps, with fields for an action's inputs, workflow calls, and the agent, approval and tool
  cards below, or the node's own YAML. It keeps the rest of the file as written.
- **[Agent nodes](/pipelines/nodes/#agent-nodes)** (`anorak/agent@v1`): a job that runs an agent on a read-only
  copy of the run's commit, with the Anorak tools it lists, the tool nodes' reads and writes among them, and returns
  typed outputs that later jobs read and `fail-if` can fail on.
- **[Prompt nodes](/pipelines/nodes/#prompt-nodes)** (`anorak/prompt@v1`): a job that asks a model to classify,
  summarise or decide from its prompt alone, with no code or tools, and returns typed outputs the same way.
- **[Approval nodes](/pipelines/nodes/#approval-nodes)** (`anorak/approval@v1`): a job that waits for a named person
  or team to approve or reject, from the run page, the node's page or Home, with a timeout.
- **[Tool nodes](/pipelines/nodes/#tool-nodes)** (`anorak/tool@v1`): a job that calls one Anorak tool with no agent,
  such as reading an issue, a pull request or its diff, commenting, labelling, opening an issue or a pull request,
  pushing a branch forward, or merging a pull request, with the access of the person the run runs as, and a loop guard
  that stops a node's writes from setting off the same pipeline again.
- **[Agents that write pipelines](/pipelines/nodes/#agents-and-pipelines).** A task's agent writes pipelines in
  a draft of its own, which you try and apply from the chat, and can read what starts the repository's pipelines
  and, for a repository admin (on a card each, unless they let agents change pipelines without asking), use shared
  pipelines and run them.

### Install and access

- **[A one-script install](/install-and-upgrade/)** on Debian or Ubuntu, running everything as your own account:
  the server, the built-in agent host, Claude Code and Codex, and optional HTTPS with Let's Encrypt. Upgrades back up
  first and can be put back with `--restore`, and a nightly backup keeps the last 7.
- **[Container runners](/runner-templates/#add-runners).** With rootless Podman, a site administrator clicks
  **Add runners**, picks the kind and how many, and Anorak runs them as containers, kept as files in a repository.
- **[Invite links](/install-and-upgrade/#invite-people)**, under **Site Administration → User Accounts**, which
  let one person make an account.
- **An [app on your phone](/phone-app/).** Anorak installs from the browser as an app on Android and iPhone,
  with an offline page and an unread badge.

### API

Some Gitea pages have no API route in Gitea. Anorak adds them, so scripts and agents can do the same (see the API
reference at `/api/swagger` on your server):

- **Repository settings:** what people without access see of each part of a repository
  (`/repos/{owner}/{repo}/public_access`), what the tokens of Actions jobs may do (`.../actions/permissions`, and the same
  for an organization and for you), Actions collaborative owners (`.../actions/collaborative_owners`), and listing and
  deleting LFS objects (`.../lfs/objects`).
- **Everyday work:** loading a label template into a repository or an organization (`.../labels/templates/{name}`),
  generating release notes (`.../releases/generate-notes`), listing and restoring deleted branches
  (`.../deleted_branches`), an issue's time estimate (`.../issues/{index}/time_estimate`) and how you watch a
  repository (`.../subscription/options`: watch, participate, ignore or pick events).
- **Pipelines:** approving every Actions run of a commit that waits for approval (`.../actions/approve-all-checks`).
- **Teams and transfers:** leaving a team (`/teams/{id}/leave`), inviting someone to a team by email and withdrawing
  the invite (`/teams/{id}/invites`), and cancelling a repository's pending transfer (`.../transfer/cancel`). Joining a
  team as an organization owner was already there: add yourself with `PUT /teams/{id}/members/{username}`.

## Changed

- **Where you land.** People who use agents land on **Home**. Gitea's dashboard is still there, under
  **Git dashboard**.
- **The repository header.** **[Drive](/drive/)** comes right after Code, next to Issues and Pull Requests
  comes **[Pipelines](/pipelines/#the-pipelines-tab)**, then Boards, Releases, Packages, Activity
  and Wiki. Tabs that don't fit the window fold into the **⋯** button, the last ones first, while Settings stays on
  the right (on a phone it folds too).
- **Boards, not Projects.** Gitea's issue boards, the kanban boards of issues and pull requests it calls Projects,
  are named **Boards**: the tab of a repository, a person and an organization, the issue sidebar and filters, the
  settings, and what an agent's request says. The addresses (`/projects`) and the API keep their names.
- **[One Pipelines tab](/pipelines/#the-pipelines-tab) instead of Actions.** Every repository's pipelines,
  workflows and runs are on its **Pipelines** tab: **Pipelines** (its pipelines, the shared ones it uses, and its
  workflows, with **Run**, **Disable workflow** and the status badge), **Runs** and **History**. Gitea's Actions run pages, badges and addresses keep
  working; runners, secrets and variables stay under **Settings → Actions**.
- **[Drive](/drive/) instead of the wiki.** A repository's documentation and other files are kept outside Git,
  with history, on the Drive tab. New repositories have no wiki; existing ones keep theirs as the **Wiki** tab, and
  `anorak admin docs convert-wikis` [copies a wiki into the Drive](/drive/more/#move-a-wiki-into-the-drive).
- **[Pipeline repositories](/pipelines/repositories/#make-a-pipeline-repository).** A repository can be a
  pipeline repository, for pipelines several repositories share, chosen when you create it or later under **Settings →
  Pipelines**. It has **Used by**, listing the repositories that link it or use its files, and runs only its own workflows whose
  file names start with `self-`, and the pipelines marked to
  [run in it](/pipelines/repositories/#run-a-pipeline-in-its-own-repository). Its other files run for the code
  repositories that use them. Pipeline files go in any folder. A pipeline repository's header shows which repositories
  use it.
- **Commit statuses.** A pipeline run reports one status, `anorak/<name>`, instead of one per Actions job,
  and the buttons on the Actions run pages it started act on the whole pipeline run: Re-run starts a new one.
  The status `anorak-review` is kept for Anorak's pull request reviewer: Gitea lets anyone who can write to a
  repository post a status of any name, and Anorak answers 422 to anyone posting one named `anorak-review`, a CI job or
  an agent too.
- **Agents in every repository.** Every repository has the **Agents** unit, new ones and old ones alike. A repository
  admin can turn it off under **Settings → Repository**.
- **[Staying signed in](/phone-app/#staying-signed-in).** A browser or phone stays signed in until it goes 7 days
  without opening Anorak (Gitea: 31 days, signed back in only from the sign-in page). **Remember This
  Device** starts ticked, and signing in with another site or a passkey remembers the device too. Signing out cancels
  the device's remembered sign-in on the server as well.
- **Sign-up is off** on an install made by the install script. People join with an invite link.
- **[Its own update check](/install-and-upgrade/#new-releases).** Once a day Anorak asks anorak.sh for its latest
  release, never Gitea's servers, and the admin dashboard no longer links Gitea's blog.
- **[Themes](/themes/).** New accounts, and pages for people who aren't signed in, use the dark theme by default. Pick
  another from the cards under **Settings → Appearance**, or set `DEFAULT_THEME` under `[ui]` in `app.ini`
  (`gitea-auto` follows your device). Terminal, Mono and Ember are Anorak's own themes.
- **Help** in the menus opens these docs, as does **How to start a runner** in the runner list's
  **Create new Runner** menu.
- **Names.** The app is called Anorak, the command is `anorak` rather than `gitea`, and the install script keeps
  its settings in `/etc/anorak/app.ini` and its data in `/var/lib/anorak`. Pipeline statuses are posted by a
  built-in user named `gunter`.

## Hidden

- **Scoped workflows.** Gitea's settings pages for scoped workflows (in user, organization and site settings) are
  gone. Pipelines does that job: a shared pipeline repository holds workflow files that other repositories use.

## Gitea's updates

Anorak merges each new Gitea release into its own code, so Gitea's fixes, security fixes included, reach you with
the next Anorak release. This version of Anorak is built on Gitea 28, which is why this site links to Gitea 28's
docs.
