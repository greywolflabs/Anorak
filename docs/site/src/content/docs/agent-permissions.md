---
title: What agents may do
head:
  - tag: title
    content: "AI agent permissions: what agents may do | Anorak"
description: Pick which kinds of work agents do on their own, which they ask you about first, and which they never do.
---

An agent works as you, so it can read everything you can read. What it may change is up to you. Under
**Settings → AI → Agents → What agents may do**, each kind of work has three choices:

- **Do it**: the agent goes ahead.
- **Ask me**: the agent stops and asks you on a card in the task first, and goes ahead only if you click
  **Allow once** (see [the card](/ai-workspace/#answer-the-agent)).
- **Never**: the agent is refused and tells you it can't.

Your choices cover every repository you work in. A task keeps the choices it started with, so a change applies to the
tasks you start or take over after you save it, not to ones already running.

![What agents may do in Settings: one row per kind of work, each with Do it, Ask me and Never, the risky ones marked, and the list of what agents never do](../../assets/settings-agent-permissions.png)

## The kinds of work

| Kind of work | Starts at | What it covers |
|---|---|---|
| Run commands and edit files in the task's copy | Ask me | Building, testing, installing packages and changing files on the task's branch. Was **Allow every tool in my tasks**. |
| Everyday work | Do it | Issues, pull requests and their merges, comments, reviews, labels and label templates, milestones, projects, time estimates, branches (restoring deleted ones too), tags, files, releases, new repositories and forks, how you watch a repository. |
| Pipelines and Actions | Ask me | Making, changing and running pipelines, trying and promoting a pipeline draft, re-running, cancelling or approving Actions runs (every waiting run of a commit at once too), deciding approval nodes, commit statuses, putting the task's draft of the fleet up for promotion. |
| Drive and artifacts | Do it | Writing and moving Drive files and folders (your own Drive's too, in your own tasks), deleting them to Deleted files and restoring them from there, the wiki, copying artifacts into the Drive, publishing the task's artifacts. |
| Your connected services (risky) | Ask me | Sending, posting or changing something through the MCP servers you connected, as you, in your chat tasks (a Slack message, a Linear issue); looking things up never asks. **Do it** also lets an instruction hidden in an issue or a file send something without asking you. See [In your chat tasks](/agent-hosts/#in-your-chat-tasks). |
| Repository settings (risky) | Ask me | Branch and tag rules, webhooks, deploy keys, mirrors, runners, what the tokens of Actions jobs may do, which features a repository has, who can see it (and what people without access see), renames; the same for organizations and your profile. |
| People and access (risky) | Ask me | Collaborators, teams (leaving one, and inviting people by email), organization members and what each may do, blocking users, letting another owner's private repositories use a private repository through Actions. Lending yourself to a pipeline: giving or removing a node's Run as OK, and allowing a program MCP server to start in your account on an agent host. |
| Secrets and variables (risky) | Ask me | Adding, changing or removing Actions secrets and variables. Agents never see a secret's value. |
| Delete and move (risky) | Ask me | Deleting, archiving or transferring a repository (or cancelling a transfer), deleting an organization, packages or LFS objects, deleting Drive files for good (from Deleted files, or emptying it) and deleting artifacts. |
| Site administration (risky) | Never | Users, organizations and settings for the whole site. Only site admins see this row; for everyone else it is always Never. |

**Run commands and edit files** works a little differently, since the engine itself asks about its tools: with Ask me
you answer the engine's own card (**Allow once**, **Always for this task**, **Allow all tools**, **Deny**); with Do it
every tool runs without asking; with Never the agent can still read the code (Claude Code's Read, Grep and Glob,
Codex's read-only commands) but runs no other command and changes no file. With Claude Code, the MCP servers in your
own settings keep the rules your settings give them.

The agent's own tools follow the same rows. Creating, changing and running pipelines, making its pipeline draft
ready to promote (`propose_pipeline_change`), trying it (`run_pipeline` with a draft) and promoting it
(`merge_pipeline_change`, which it calls only when you ask: otherwise you promote from the draft's card), putting
its draft of the fleet up for promotion (`propose_runner_change`; writing that draft asks no card, but stops under
Never), testing a pipeline node or an MCP server, and linking a pipeline repository are **Pipelines and
Actions**; starting its pipeline draft (`start_pipeline_change`) is **Everyday work**; publishing an artifact, and writing, moving, deleting (to Deleted files) and restoring Drive files
or copying an artifact into the Drive, are **Drive and artifacts**; deleting an artifact, which is for good, is
**Delete and move**. With Ask me each call waits for a card with only
**Allow once** and **Deny**; with Do it it goes ahead without one, still changing exactly what it just looked at; with
Never the agent is told the row is set to Never and can tell you what it wanted to do. An agent only proposes a runner
change: merging and applying it stay with people, whatever you pick. An agent may approve or reject an approval node
for you, as one of its approvers, but never one its own task's run waits on (a run it started, or one on its branch,
its pull request or its branch in a pipeline repository), whatever you pick.

Anorak writes the words on each of these cards itself, from what it reads in Anorak, and an **Allow once** lets
through only the change the card showed: the same file, pipeline or pull request, at the revision or commit it named.
If the agent then tries anything else, Anorak refuses it and the card stays unused. An agent host older than Anorak
can't ask this way; update it. An Anorak older than its agent host says so when the agent uses one of these tools.

## What agents never do

Whatever you pick, agents never change your password, two-factor sign-in, tokens, SSH or GPG keys or email addresses,
your engines' sign-ins, or these choices; they never delete your account, and never answer their own cards or
approve their own plans.

## Change them from a script

The same choices are at `/api/v1/user/agents/permissions`. `GET` answers every kind of work by its key, such as
`{"commands": "ask", "everyday": "do", "delete": "ask", ...}`; `PUT` with some of them changes those and keeps the
rest:

```sh
curl -X PUT -H "Authorization: token $TOKEN" -H "Content-Type: application/json" \
  -d '{"delete": "never"}' https://anorak.example.com/api/v1/user/agents/permissions
```

The keys are `commands`, `everyday`, `pipelines`, `drive`, `connections`, `repo_settings`, `access`, `secrets`, `delete` and
`site_admin`; the answers `do`, `ask` and `never`. An agent's own token can't change them.
