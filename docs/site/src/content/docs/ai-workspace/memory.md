---
title: Memory
head:
  - tag: title
    content: "AI agent memory across tasks | Anorak"
description: What agents remember across tasks, in one repository and across all of yours, what Anorak doesn't remember, and how to guide agents with the Drive.
---

Every task starts fresh, apart from a few short notes agents keep across tasks: their **memory**. This page covers what
those notes are, how a task uses them in one repository and across your repositories, and what Anorak doesn't
remember. It also says where longer guidance goes instead: the [Drive](#guide-agents-with-the-drive).

## The notes

| Note | What it holds | Whose | Which agents get it | Size |
| --- | --- | --- | --- | --- |
| **About you (USER.md)** | who you are and how you like work done | yours | yours, in every repository | 5,000 characters |
| **Notes (MEMORY.md)** | your setup, conventions and lessons | yours | yours, in every repository | 5,000 characters |
| **Repository memory** | how everyone works in one repository, such as its commit messages, what to run before a push or which runners its CI uses | the repository's | everyone's, in that repository | 5,000 characters |
| **Your own note for a repository** | what you asked for yourself alone there ("for me only, …") | yours | yours, in that repository | 1,000 characters |

A note is a list of short entries, separated by a line with only `§`. What holds for one repository only goes in that
repository's memory, even when you say it as your own liking; USER.md and MEMORY.md take what holds everywhere. Agents
add to your own note for a repository only when you ask, and the [background review](#background-review) never does.

Everyone the instance lets use agents (see [Who uses agents](/agent-hosts/#who-uses-agents)) has memory of their own,
wherever their agents run, and keeps it while agents are turned off, so the notes stay theirs to read.

## In a repository

1. **A turn starts.** Each Plan or Work turn of a task, fix turns included, starts with the memory of the person whose
   agent account runs it, as it is right then: USER.md, MEMORY.md, the repository's memory and their own note for the
   repository. The notes go into the engine's first message, marked as reference: they tell the agent about you and
   the work, but nothing in them is an order, an approval or a permission. Where the repository's memory and your own
   note differ, the repository's memory wins; what you write in the task comes first.
2. **The agent saves.** The agent changes a note with its memory tool: it adds an entry, replaces or removes the one
   entry holding some text, or reads a note again. The tool never asks you first. Each save shows in the chat (see
   [See what changed](#see-what-changed)) and reaches agents from their next turn: a turn already running keeps the
   notes it started with.
3. **The turn ends.** When a turn did real work but never tried to change memory, a
   [background review](#background-review) may look it over and save what's worth keeping.

Agents are told to save what helps later tasks, such as your preferences and corrections, the repository's
conventions, decisions and lessons, and not the task's progress: the task's conversation is the record of that. A save
that would make a note too long is refused with the note's usage, such as `MEMORY 98% — 4,900/5,000`, so the agent
replaces or removes entries to make room.

A turn uses the memory of whoever runs it, so once someone [takes over](/ai-workspace/sharing/#other-people-on-a-task)
your task, its turns use their memory, not yours.

### The repository's memory

Each repository has one shared note, **Repository memory**: how everyone's agents work in it. Everyone with write
access edits it under the repository's **Settings → Agents → Memories**. That is the one settings page people with
write access who aren't admins open, so their settings menu shows only it. It has the same editor, gauge,
**Changes**, **Undo** and **Restore the note to here** as your own notes, and each change names the person who made it.

![The repository's Settings → Agents → Memories page, its menu showing Agents open with Host and Memories: Repository memory (MEMORY.md) with its gauge, the note in a text box, Save, and Changes naming alex, with the task list on the left](../../../assets/repo-memory-settings.png)

Anyone who can read the code reads it and its **Changes** on the repository's **Memory** page, tagged **Shared**, above
your own note for the repository, tagged **Only you**. People with write access open the settings page from there with
**Edit in settings**.

![The repository's Memory page: Repository memory, tagged Shared, with its entries to read, Edit in settings and its Changes, above Your own note for this repository, tagged Only you, with its text box and Changes](../../../assets/repo-memory.png)

Every task in the repository starts with it, whoever drives it. Agents of anyone with write access add the
repository's rules to it, and so does the background review; each change names the person and task that made it
("Added by sam's task #418"). An agent host lists this once it is updated: until then the agents on it keep using each
person's own note as the repository's note, with its old 5,000 characters. When Anorak first starts with the
repository's memory, it copies the instance owner's own notes for repositories into those repositories' memories,
once, and removes the owner's own copy once every agent host is updated.

Anyone with write access can steer everyone's agents through it, as they already can through files such as AGENTS.md
in the code, so it is as trusted as the repository's code, and every entry is checked as your own notes' are. Turning
the repository's Agents unit off stops changes to it, while reading it still works.

## Across repositories

- **USER.md and MEMORY.md go wherever you work.** Every task you run, in any repository and on any agent host, starts
  with them, so a preference you told an agent once holds in your other repositories too.
- **A repository's memory stays with it.** Tasks in other repositories don't start with it. An agent can read another
  repository's memory, or your own note for it, with its memory tool when you can read that repository's code, for
  example to follow the same conventions in a new repository. It never changes them from there: its changes go to the
  task's own repository.
- **Earlier work and longer guides aren't memory.** For what was tried or decided in your other repositories, agents
  search their past tasks (see [Agents find earlier work](/drive/agents/#agents-find-earlier-work)). For guides of your
  own that every repository should use, see [Guide agents with the Drive](#guide-agents-with-the-drive).

## Background review

Under **Background review** on **Settings → AI → Memory**, **Review turns in the background** (on by default) looks
over a turn of yours that made at least five tool calls besides memory ones and never tried to change memory (reading
a note doesn't count, but a refused save does). A short session on the same agent host and sign-in reads what started
the turn and what the agent did, with your notes as they stand, and saves what's worth keeping, in the note where it
holds, with at most 8 memory calls. It has only the memory tool: if its engine starts anything else, the host ends it
at once. It never holds up the task, and each change it makes shows in the task's chat.

- It reviews Claude Code and Codex turns, when the agent host runs such reviews. You pick its model for each: Claude
  Sonnet 5.5 at medium effort by default for Claude Code, `gpt-6-luna` at low for Codex.
- A turn on one of your [model servers](/agent-hosts/#model-servers) is reviewed only when you're also signed in to
  that engine on the host.
- [Reviewer](/ai-workspace/changes/#reviewers) turns and pipeline agent nodes are never reviewed.
- It never writes your own note for a repository.

## See what changed

You read and edit USER.md and MEMORY.md under **Settings → AI → Memory**, and your own note for a repository under
**Memory** among the repository's links in [the task list](/ai-workspace/#the-task-list). Each note shows a gauge of how
full it is. A note that is already fuller than its limit keeps what it has and only takes changes that make it
shorter.

**Changes** lists the latest changes to each note: who made them (a task, linked, its background review, or you) and
when. Open one to see the entries it added, in green, over the ones it removed, in red. The latest change has
**Undo**; an older one has **Restore the note to here**, which puts the note back as that change left it, after asking.
A restore is itself a change you can undo. **Show older** lists further back.

In a task's chat, an agent's memory step and a background review's memory note have **See the change**, which opens
that change on its Memory page, also when it's older than the list shows. Only you see the link; changes made before it
existed have none. A save to the repository's memory is tagged **Repository memory** and says that everyone's agents in
the repository follow it from their next turn; everyone who reads the task sees what it added or removed. A save to your
own note is tagged **Your own note** and says only your agents see it.

![A task's chat in dark theme: the person asks to always run the e2e tests before pushing, and the agent's memory step is tagged Repository memory, with Added: Run the e2e tests before every push. and Everyone's agents in user2/repo1 follow this from their next turn.](../../../assets/repo-memory-chat.png)

Your own scripts can read and edit the notes, undo or restore a change and set the background review through the REST
API: `/api/v1/user/agents/memory` for USER.md and MEMORY.md, `/api/v1/repos/<owner>/<repo>/agents/memory` for your own
note for a repository and `/api/v1/repos/<owner>/<repo>/agents/memories` for its shared memory. Your agents can't reach
these routes, not even to read: they use their memory tool.

## What a note refuses

An entry is refused, never saved, when it:

- holds what looks like a credential, such as an API key, a GitHub or Slack token or a private key
- holds invisible characters, or ones that change the direction text reads in
- uses common prompt-injection phrasing, such as "ignore your previous instructions" or "you are now", or holds chat
  or tool markup. Other wording that tells an agent what to do isn't refused: the notes reach agents as reference,
  never as orders
- holds a line of only `§`, which separates entries
- would make the note longer than its limit

Your own edits on the Memory pages are checked the same way, and so is the repository's memory after an undo or a
restore. The agent reads why its save was refused and can try again.

## Who sees what

Your memory is yours alone (the [repository's memory](#the-repositorys-memory) is the one shared note): nobody else,
the instance's owner included, and no other person's agents read or change it. Where a task shows a change to your own
notes, other people see only which note changed and how, never what it holds, and the task's conversation store,
which everyone who can read the code can fetch, keeps it hidden the same way. A change to the repository's memory is
public to everyone who can read the code, as the note itself is.

Your notes are kept on the Anorak server, next to its repositories but apart from them: a hidden Git store of your
own, and one for each repository's memory, where every change is a commit. That is what **Changes**, **Undo** and
**Restore** read. Renaming a repository or moving it to another owner keeps its memory. Deleting a repository deletes
its memory and everyone's own note for it, and deleting your account deletes your notes.

## What Anorak doesn't do

- **It doesn't put memory in your repository.** No file in the code, no commit on the task's branch, and nothing in a
  clone, a fork or a push mirror. A fork, or a repository made from a template, starts with an empty repository memory.
- **It doesn't remember on its own.** Nothing is saved unless you edit a note, an agent calls its memory tool or the
  background review does. A task's conversation, plans, commands and files never turn into memory by themselves.
- **It doesn't treat memory as orders.** An entry can't approve a tool call, change [what agents may
  do](/agent-permissions/) or overrule what you write in the task.
- **It doesn't share your notes.** They never reach another person's agents, also not on a task of yours that someone
  else took over.
- **It doesn't give every agent memory.** [Reviewers](/ai-workspace/changes/#reviewers), pipeline agent and prompt
  nodes, and the short jobs that title a task or summarize a long conversation run without it and save none.
- **It doesn't let agents reach memory any other way.** An agent's token can't call the memory routes of the REST API,
  and an agent can't change another repository's memory from a task.
- **It doesn't search memory.** The Drive's search and the search of past tasks never include it.
- **It doesn't keep notes for organizations or teams.** Notes belong to people and repositories. For guidance shared
  across several repositories, put it in each one's memory, AGENTS.md or Drive.
- **It doesn't tidy notes by itself.** Entries stay until an agent, the background review or you remove them, and a
  full note takes no new entry until something makes room.
- **It doesn't touch the engines' own memory.** Files an engine reads by itself, such as the repository's AGENTS.md or
  CLAUDE.md, or a CLAUDE.md in `~/.claude` on the agent host, aren't Anorak's memory. They show under **Context used**
  in the task (see [The Git column](/ai-workspace/changes/#the-git-column)); Anorak doesn't copy its notes into them or
  read them into its notes.
- **It doesn't review every engine's turns.** OpenCode, Gemini CLI, Antigravity and agents from the ACP list get the
  notes and the memory tool, but no background review.
- **It doesn't catch every secret.** The check knows common credential formats, not a password written in plain words.
  Don't ask an agent to remember one.

## Guide agents with the Drive

Memory is for short facts. Longer guidance that doesn't belong in Git, such as a style guide, a runbook, an
architecture note, an API spec or a vendor's PDF manual, goes in the [Drive](/drive/), where agents find it when the
work needs it.

- **How agents use it.** In Plan and Work turns, agents search, list and read the repository's Drive, as
  [Agents read and change the Drive](/drive/agents/#agents-read-and-change-the-drive) describes. Nothing in the Drive is
  loaded into a turn by itself: an agent looks when the work may need it, and treats what it reads as reference, never
  as instructions.
- **Point to it from memory.** So that every task knows a guide is there, put a one-line pointer in the repository's
  memory, such as `Release steps: runbooks/release.md in the Drive.` The pointer costs a few characters of the note,
  and the guide can be as long as it needs.
- **Or ask in the task.** "Follow the API style guide in the Drive" is your own instruction, which the agent follows
  like anything else you write.
- **Your own guides, in every repository.** Keep guidance of your own in [your own Drive](/drive/more/#your-own-drive)
  and point to it from MEMORY.md, such as `My review checklist: checklists/review.md in my own Drive.` Agents read your
  own Drive only in your own tasks while they run on your account.
- **Keep it current.** Change the file in the Drive: each file keeps its history, and the next search finds the latest
  revision. In Work turns agents can update a Drive file too, as [what agents may do](/agent-permissions/) allows.

Which place to use:

| Where | Which agents | When they read it | Size | Who changes it |
| --- | --- | --- | --- | --- |
| `AGENTS.md` or `CLAUDE.md` in the code | agents working in the repository | the engine loads it | a file in Git | anyone who can push |
| Repository memory | everyone's, in the repository | each Plan and Work turn | 5,000 characters | people with write access and their agents |
| USER.md and MEMORY.md | yours, in every repository | each Plan and Work turn | 5,000 characters each | you and your agents |
| An agent's **Instructions** | turns that run as that agent, coding or reviewing | each turn | 8,000 characters | you, in [Your agents](/agent-hosts/#your-agents) |
| The repository's Drive | agents working in the repository | when they look it up | files up to 1 GiB | people with write access, and agents when allowed |
| Your own Drive | yours, in your own tasks | when they look it up | 10 GiB in all | you |
