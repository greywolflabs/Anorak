---
title: Anorak pipelines
head:
  - tag: title
    content: "Anorak pipelines: CI with AI agent steps"
description: Pipelines kept apart from the code in the repository's hidden pipeline store, built on a canvas, saved as drafts, tried and promoted to production, with history and roll back.
sidebar:
  label: Overview
---

An Anorak pipeline is kept apart from the code, in a hidden CI repository that belongs to the code repository: its
**pipeline store**. Changing CI never needs a change to the code, and there's nothing to set up: the store is made the
first time you create a pipeline. You build a pipeline on a canvas, save it as a draft, try it, and **Promote to
production** puts it live. Every promote is a version you can look at and restore. Each pipeline says what starts it,
such as a push, a schedule or a new issue, and each run reports one commit status, `anorak/<name>`. Besides jobs, a
pipeline can have [agents, prompts, approvals and tools](/pipelines/nodes/) as steps. Pipelines run on Gitea Actions
runners.

## Your first pipeline

1. **Open Pipelines.** In a repository with no pipelines, the **Pipelines** tab says *Build this repo's first
   pipeline*.

   ![The Pipelines tab of a repository with no pipelines: Build this repo's first pipeline, with + New pipeline and the card for a workflow already in the code](../../../assets/pipelines-first.png)

2. **New pipeline.** Click **+ New pipeline** and give it a file name, such as `build.yaml`. **What starts it?**
   offers the usual starts: every push (picked at first), a nightly schedule, a new issue, only by hand, or nothing
   yet. Pick one; you can change it later. **Create** makes the repository's pipeline store and opens the new pipeline
   on the canvas.
   **Ask an agent to write one** has an agent write it for you instead (see
   [Agents and pipelines](/pipelines/nodes/#agents-and-pipelines)).

   ![The New pipeline file dialog: the file name, Start from, and What starts it?](../../../assets/pipelines-new.png)

3. **Build it.** **Add nodes** on the right lists what a pipeline can do: a **Job** runs commands on a runner, an
   **Agent** node has an agent do a step, an **Approval** waits for a person, a **Tool** calls one Anorak tool. Click
   one to add it, drag from the dot under a card onto another card to make that one run after it, and click a card to
   fill it in (see [Build on the canvas](/pipelines/build/#build-on-the-canvas)).
4. **Save draft.** The bar above the graph counts your unsaved changes. **Save draft** keeps them on the server, as
   your draft: only you see it, it waits for you on any device, and saving starts nothing.

   ![A draft on the canvas: a changed node and a new one, Production / Your draft above the graph, and the bar with Try draft, Discard draft and Promote to production](../../../assets/pipelines-draft.png)

5. **Try draft.** **▶ Try draft** runs the pipeline as your draft has it, once, on the code you pick, and draws the run
   on the graph as it goes. A try posts no status and changes nothing in production (see
   [Try a draft](/pipelines/build/#try-a-draft)).
6. **Promote to production.** **Promote to production** shows what changes and what starts the pipeline, takes a note
   for the history if you like, and puts it live. From then on, what it starts on runs it: the next push, for a
   pipeline started by pushes.

   ![The Promote to production dialog: the pipeline's changes, what starts it, Goes live now, and the note](../../../assets/pipelines-promote.png)

7. **Watch it run.** **Runs**, beside **Pipelines**, lists every run. **Show on graph** draws a run on the pipeline,
   card by card, and each run opens on its own page with its logs (see [Runs](/pipelines/runs/)).

A repository that already has workflow files in its code shows them under **Workflows in the code**, and keeps running
them (see [Traditional pipelines](/pipelines/workflows/)).

## Change a pipeline

Open the pipeline and change it: your changes go into your draft again, and **Promote to production** puts them live
as the next version. While you have a draft, the Pipelines tab opens on it, the list tags each pipeline *draft*, *new
draft* or *live*, and the graph marks what isn't in production yet. **Production / Your draft** above the graph
switches between the two. If someone promoted changes since you started, **Update draft** brings them in (see
[Your draft](/pipelines/build/#your-draft)).

What starts a pipeline is its **Starts on** card, the first card of its graph: open it to pick events and their
filters, such as pushes to `main` that change `src/**`. It's part of the draft and goes live with the rest (see
[What starts a pipeline](/pipelines/starts/)). Only the **On** switch on that page works at once, so a pipeline
that misbehaves can be stopped straight away.

Repository admins promote, and everyone who can change the code can save drafts and **Ask to promote**; a repository
can let everyone who can change the code promote, or ask for an approval before changes go live (see
[Who can do what](/pipelines/build/#who-can-do-what)). An agent working for you writes
[a draft of its own](/pipelines/build/#an-agents-draft), which you try and promote like yours.

## Look back and roll back

Every promote is a version. **History**, in the Pipelines sub-menu, lists them, newest first: what changed, the note,
who promoted it and when. **View** shows the pipelines as they were at that version, and **Restore** puts an older
version back, as a new version on top, so nothing is lost (see
[History and roll back](/pipelines/build/#history-and-roll-back)).

![Pipelines › History: versions newest first, the newest in production, with View and Restore](../../../assets/pipelines-history.png)

## The pipeline store

A repository's Anorak pipelines are kept in its **pipeline store**, a hidden CI repository named `<repository>-ci` (or
`<repository>-ci-2` and so on when that name is taken). You never make it yourself: Anorak makes it the first time
something needs it, when you create a pipeline in the [New pipeline dialog](#your-first-pipeline), when an agent starts a
pipeline change (see [Agents and pipelines](/pipelines/nodes/#agents-and-pipelines)), or when you
[move existing workflows](/pipelines/workflows/#move-them-to-anorak-pipelines). Anyone who can change the repository's
code can set this off. It has the repository's owner and visibility, only **Code** and **Pull requests** turned on, and
a README that says whose store it is. The store:

- is left out of repository lists and search, on the web and over the API: Explore, the dashboard, the repository
  switcher and pickers, an organization's or a person's repositories (and the number beside **Repositories**), teams,
  stars and watching, and the AI sidebar. Site administrators still see it under **Site Administration → Repositories**,
  tagged *store of owner/name*. It keeps its own address, clone link and API address. Its header says *This is the
  pipeline store of owner/name*, and its **Pipelines** tab opens that repository's.
- doesn't count against a repository limit.
- follows its repository: it is renamed to `<new name>-ci` with it while it still has the name it was given and the new
  one is free, transferred with it to the new owner (as `<name>-ci-2` or the like when its name is taken there), and
  made private or public with it. It can't be made public while its repository is private. Archiving the repository
  leaves the store alone and makes the repository's pipelines read-only.
- is deleted with its repository, as the delete dialog says, unless other repositories use its pipelines: then it stays,
  as an ordinary pipeline repository, and shows in the lists again. Deleting the store itself warns that it removes the
  repository's pipelines.
- gives access as its repository does: whoever works on the repository works on its pipelines (see
  [Who can do what](/pipelines/build/#who-can-do-what)). Unlike a pipeline repository you make, it can't be
  [shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories).
- has no **Pipeline repository** switch under its **Settings → Pipelines**.

The repository's **Settings → Pipelines** starts with a **Pipeline store** card: the store's clone address with **Copy**,
and **Open as a repository**. Before the store exists it says *No pipelines yet. The store is made when the first one is
saved.* Below it come **Drafts and promote** and **Before changes go live** (see
[Who can do what](/pipelines/build/#who-can-do-what)).

![A code repository's Settings → Pipelines: its Pipeline store card, then Drafts and promote](../../../assets/settings-pipelines.png)

The foot of the Pipelines list says *Stored in git · Clone · Export*: **Clone** shows the clone address (HTTPS, and
SSH when the server has it on) with **Copy**, and **Export** downloads production as a .zip. History has the same
buttons. People and agents who'd rather edit text can clone the store, change the files and push them to their draft,
then promote it as usual.

Underneath, git does the work. Your draft is the branch `drafts/<your user ID>`; **Promote to production** opens a
pull request from it into the store's default branch and squash-merges it, so one promote is one commit; a version is
a commit on that branch. A push straight to it, by someone who may promote, counts as a version too, and Anorak
brings what starts each pipeline in line with the files whenever production moves.

## The pipeline file

Each pipeline is one file, a Gitea Actions workflow in any folder of the store, such as `build.yaml` or
`team-a/deploy.yaml`. A pipeline file looks like this:

```yaml
name: Build
on:                            # what starts it: Actions' events and filters
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize, reopened, labeled]
    labels: [deploy-preview]   # Anorak's own filter
  workflow_dispatch:           # it can be run by hand
anorak:
  status: build                # the status it posts, anorak/build; the file's name when left out
  cancel-older: true           # a newer run cancels the older one; false when left out
jobs:
  # anorak:at 160,76
  build:
    runs-on: docker
    steps:
      - uses: actions/checkout@v4
      - run: make build
  # anorak:at 160,236
  review:
    needs: build
    runs-on: anorak            # Anorak runs this node itself
    steps:
      - uses: anorak/agent@v1
        with:
          engine: claude
          prompt: Review the change at ${{ github.sha }}.
```

- `on:` takes Actions' events and filters, and Anorak's own words where Actions has none, such as `labels` on pull
  requests, `commands` on comments and the `drive` event. [In the file](/pipelines/starts/#in-the-file) lists
  them all. Gitea's own Actions never start these files, so only Anorak reads them.
- `anorak:` holds the start settings that aren't events: `status` and `cancel-older`.
- Each job is a card on the graph. Jobs with `runs-on: anorak` are Anorak's own [nodes](/pipelines/nodes/):
  `anorak/agent@v1`, `anorak/prompt@v1`, `anorak/approval@v1` and `anorak/tool@v1`. The `# anorak:at` line above a job
  is where its card sits on the canvas.
- Three folders are different: `nodes/` holds [your own nodes](/pipelines/nodes/#your-own-nodes), `mcp/` the
  [MCP servers](/pipelines/mcp-tools/) tool nodes call, and `runners/` is kept for
  [runner templates](/runner-templates/).
