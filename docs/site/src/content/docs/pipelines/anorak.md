---
title: Anorak pipelines
head:
  - tag: title
    content: "Anorak pipelines: CI with AI agent steps"
description: "Pipelines kept in a pipeline repository the code repository links: built on a canvas, kept unsaved as you go, tried first, saved live as a version, with history and roll back."
sidebar:
  label: Overview
---

An Anorak pipeline is kept apart from the code, in a [pipeline repository](#pipeline-repositories-you-link) the code
repository [links](/pipelines/shared/#links). Changing CI never needs a change to the code.
You build a pipeline on a canvas, your changes are kept unsaved as you go, **▶ Try
first** runs them once, and **Save** puts them live. Every save is a version you can look at and restore. Each pipeline says what starts it,
such as a push, a schedule or a new issue, and each run reports one commit status, `anorak/<name>`. Besides jobs, a
pipeline can have [agents, prompts, approvals and tools](/pipelines/nodes/) as steps. Pipelines run on Gitea Actions
runners.

## Your first pipeline

1. **Open Pipelines.** In a repository with nothing linked, the **Pipelines** tab says *Anorak pipelines live in a
   pipeline repository*. An admin of the repository clicks **Make one**, or **Link one you have** to use a pipeline
   repository that's already there (see [Pipelines from linked repositories](/pipelines/#pipelines-from-linked-repositories)).

   ![The Pipelines tab of a repository with nothing linked: Make one, Link one you have and Use a single shared pipeline, with the workflows already in the code listed](../../../assets/pipelines-first.png)

   **Make one** opens New repository with **Pipeline** picked and `<repository>-pipelines` suggested. **Create
   Repository** makes it and brings you back to the Pipelines tab, which asks you to link it: **Link** does, and the
   tab lists *From owner/repository-pipelines*.

2. **New pipeline.** Click **+ New pipeline** and give it a file name, such as `build.yaml`. **What starts it?**
   offers the usual starts: every push (picked at first), a nightly schedule, a new issue, only ▶ Run now, or nothing
   yet. Pick one; you can change it later. **Create** adds the file to the linked pipeline repository and opens it on
   the canvas, with *Kept in* that repository under its name.
   **Ask an agent to write one** has an agent write it for you instead (see
   [Agents and pipelines](/pipelines/nodes/#agents-and-pipelines)).

   ![The New pipeline file dialog: the file name, Start from, and What starts it?](../../../assets/pipelines-new.png)

3. **Build it.** **Add nodes** on the right lists what a pipeline can do: a **Job** runs commands on a runner, an
   **Agent** node has an agent do a step, an **Approval** waits for a person, a **Tool** calls one Anorak tool. Click
   one to add it, drag from the dot under a card onto another card to make that one run after it, and click a card to
   fill it in (see [Build on the canvas](/pipelines/build/#build-on-the-canvas)).
4. **Your changes are kept as you go.** The Pipelines bar at the top of the page counts your unsaved changes, beside
   **Discard** and **Save**. They're kept on the server: only you see them, they wait for you on any device, and
   nothing runs them yet.

   ![A pipeline with unsaved changes: two nodes marked unsaved, and the bar with 2 unsaved changes, Discard and Save](../../../assets/pipelines-unsaved.png)

5. **Try first.** **▶ Run ▾ › Try my unsaved changes** runs the pipeline with your changes, once, on the code you pick,
   and draws the run on the graph as it goes. A try posts no status and changes nothing live (see
   [Try first](/pipelines/build/#try-first)).
6. **Save.** **Save** puts your changes live as the next version, after the usual checks. The bar then says *Saved.
   Live now as version 5.* with **Undo**, and what starts the pipeline runs it from then on: the next push, for a
   pipeline started by pushes, which the bar names (*The next push to main in owner/repository runs it.*).

   ![Just saved: Saved. Live now as version 5, the next push to main in alex/webapp runs it, and Undo](../../../assets/pipelines-saved.png)

7. **Watch it run.** **Runs**, beside **Pipelines**, lists every run. **Show on graph** draws a run on the pipeline,
   card by card, and each run opens on its own page with its logs (see [Runs](/pipelines/runs/)).

A repository that already has workflow files in its code shows them under **Workflows in the code**, and keeps running
them (see [Traditional pipelines](/pipelines/workflows/)).

## Change a pipeline

Open the pipeline and change it: your changes are unsaved again until **Save** puts them live as the next version, and
**Undo**, right after, takes that back. The list tags what you changed *unsaved*, and the graph marks your changed and
new nodes. If someone saved the same file since you started, Save asks whether to keep yours or take theirs (see
[Save your changes](/pipelines/build/#save-your-changes)). A pipeline repository that many repositories use says so
before you save.

What starts a pipeline is its **Starts on** card, the first card of its graph: open it to pick events and their
filters, such as pushes to `main` that change `src/**`. It's part of your changes and goes live with the rest (see
[What starts a pipeline](/pipelines/starts/)). Only the **On** switch on that page works at once, so a pipeline
that misbehaves can be stopped straight away.

Everyone who can change the pipeline repository's code saves, unless its admins keep putting changes live to
themselves: then everyone else uses [**Save and ask for review**](/pipelines/build/#save-and-ask-for-review). A pipeline
repository can also ask for an approval before changes go live, which turns Save into Save and ask for review (see
[Who can do what](/pipelines/build/#who-can-do-what)). An agent working for you writes
[a draft of its own](/pipelines/build/#an-agents-draft), which you try and **Apply**.

## Look back and roll back

Every save is a version. **History**, in the Pipelines sub-menu, lists them, newest first: what changed, the note,
who saved it and when. **Undo**, right after a save, takes it back. **View** shows the pipelines as they were at that version, and **Restore** puts an older
version back, as a new version on top, so nothing is lost (see
[History and roll back](/pipelines/build/#history-and-roll-back)).

![Pipelines › History: versions newest first, the newest in production, with View and Restore](../../../assets/pipelines-history.png)

## Pipeline repositories you link

A repository's Anorak pipelines are kept in a **pipeline repository** it links: an ordinary repository with
**Pipeline repository** ticked under its **Settings → Pipelines**, listed and searched like any other. **Make one** on
the Pipelines tab makes `<repository>-pipelines` beside the repository and links it, and **Link one you have** links
one that's already there (see [Links](/pipelines/shared/#links)). A repository can link several, and one pipeline
repository can serve many repositories.

A pipeline repository is set up like any repository: its collaborators and teams decide who reads and changes its
pipelines (see [Who can do what](/pipelines/build/#who-can-do-what)). It's renamed, moved to another owner, made
private or public, archived and deleted on its own, not with the repositories that link it, and it counts toward the
owner's repository limit.

A repository from before this release whose pipelines were in a hidden **pipeline store**, `<repository>-ci`, finds it
turned into an ordinary pipeline repository by the upgrade, linked as before (see
[Pipeline stores become pipeline repositories](/install-and-upgrade/#pipeline-stores-become-pipeline-repositories)).

People and agents who'd rather edit text can clone it, change the files and push them to a branch and open a pull
request, or straight to production if they may put changes live.

Underneath, git does the work. **Save** pushes one commit by you onto the pipeline repository's default branch, through its usual
checks, so one save is one commit; a version is a commit on that branch. Save and ask opens a pull request from
`asks/<your user ID>/<file>`. A push straight to it, by someone who may put changes live, counts as a version too, and Anorak
brings what starts each pipeline in line with the files whenever production moves.

## The pipeline file

Each pipeline is one file, a Gitea Actions workflow in any folder of the pipeline repository, such as `build.yaml` or
`team-a/deploy.yaml`. A pipeline file looks like this:

```yaml
name: Build
on:                            # what starts it: Actions' events and filters
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize, reopened, labeled]
    labels: [deploy-preview]   # Anorak's own filter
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
