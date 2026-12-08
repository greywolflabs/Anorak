---
title: Pipelines
description: Build a pipeline in any repository, save it as a draft, try it and promote it to production, with history and roll back. Pipelines are kept apart from the code.
---

Every repository in Anorak has pipelines, with nothing to set up. You build a pipeline on a canvas, save it as a
draft, try it, and **Promote to production** puts it live. Every promote is a version you can look at and restore.
Each pipeline says what starts it, such as a push, a schedule or a new issue, and each run reports one commit status,
`anorak/<name>`. Pipelines run on Gitea Actions runners.

Pipelines are kept apart from the code, in the repository's own pipeline store, so changing CI never needs a change
to the code (see [Stored in git](#stored-in-git)). A repository can still keep its own Actions workflows in the code
(see [Workflows in the code](#workflows-in-the-code)).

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
4. **Save draft.** The bar under the graph counts your unsaved changes. **Save draft** keeps them on the server, as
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

## Use a pipeline from another repository

A pipeline several repositories share lives in a pipeline repository made for it. **+ Use a shared pipeline**, under
a repository's Pipelines list, picks one and what starts it in this repository; it's saved at once and listed under
**Shared**. A pipeline repository can also run its own pipelines, such as a nightly clean-up of its issues. See
[Shared pipelines](/pipelines/repositories/).

## Stored in git

A repository's pipelines are kept in its **pipeline store**, a pipeline repository named `<repository>-ci` that
Anorak makes the first time you create a pipeline. It's left out of repository lists and search, but it's an
ordinary git repository at its own address (see [A repository's own pipeline store](/pipelines/repositories/#a-repositorys-own-pipeline-store)).
The foot of the Pipelines list says *Stored in git · Clone · Export*: **Clone** shows the clone address (HTTPS, and
SSH when the server has it on) with **Copy**, and **Export** downloads production as a .zip. History has the same
buttons, and **Settings → Pipelines** shows the clone address too.

Each pipeline is one file, a Gitea Actions workflow in any folder of the store, such as `build.yaml` or
`team-a/deploy.yaml`. People and agents who'd rather edit text can clone the store, change the files and push them
to their draft, then promote it as usual. A pipeline file looks like this:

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
- `anorak:` holds the start settings that aren't events: `status`, `cancel-older`, and in a shared pipeline repository
  `runs-here` (see [Run a pipeline in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository)).
- Each job is a card on the graph. Jobs with `runs-on: anorak` are Anorak's own [nodes](/pipelines/nodes/):
  `anorak/agent@v1`, `anorak/prompt@v1`, `anorak/approval@v1` and `anorak/tool@v1`. The `# anorak:at` line above a job
  is where its card sits on the canvas.
- Three folders are different: `nodes/` holds [your own nodes](/pipelines/nodes/#your-own-nodes), `mcp/` the
  [MCP servers](/pipelines/mcp-tools/) tool nodes call, and `runners/` is kept for
  [runner templates](/runner-templates/).

Underneath, git does the work. Your draft is the branch `drafts/<your user ID>`; **Promote to production** opens a
pull request from it into the store's default branch and squash-merges it, so one promote is one commit; a version is
a commit on that branch. A push straight to it, by someone who may promote, counts as a version too, and Anorak
brings what starts each pipeline in line with the files whenever production moves.

## Coming from a pipeline repo and triggers

Earlier versions of Anorak kept a repository's pipelines in a pipeline repository you made and linked yourself, with
triggers on a separate page. What moved where:

| Before | Now |
|---|---|
| **Create and link** a CI repository, or **Link a pipeline repo** under Settings | The repository's own [pipeline store](/pipelines/repositories/#a-repositorys-own-pipeline-store), made by itself the first time you create a pipeline. Links are kept for you |
| **Pipelines → Triggers**, a trigger per pipeline file | The pipeline's own **Starts on** card, saved in its file ([What starts a pipeline](/pipelines/starts/)) |
| A trigger running another repository's pipeline file | **+ Use a shared pipeline** ([Shared pipelines](/pipelines/repositories/#use-a-shared-pipeline)) |
| **Propose changes**: a branch, a pull request, a merge | **Save draft** and **Promote to production** |
| A trigger's **History** of changes | The pipeline's [History](/pipelines/build/#history-and-roll-back) of versions; a shared pipeline's **Activity** |
| **Start it from** in the Propose dialog | Gone: the file says what starts it |

**Propose changes** stays where a draft doesn't fit: for workflow files in the code, on other branches, and for
people who can read a pipeline repository but not change it, through their fork (see
[Propose changes](/pipelines/build/#propose-changes)). The old Triggers addresses open the page that took their
place. The REST API and the agents' tools keep the word trigger (see [Over the REST API](/pipelines/runs/#over-the-rest-api)).
A site administrator moves triggers made before start rules lived in files into the files once, with
`anorak admin pipelines convert-triggers` (see [In the file](/pipelines/starts/#in-the-file)).

## The Pipelines tab

Everything about a repository's CI is in one **Pipelines** tab, where Gitea has its Actions tab, in every repository:
code repositories and pipeline repositories alike. Its sub-menu has **Pipelines**, **Runs** and, once there are
pipelines, **History**; a pipeline repository also has **Used by**:

- **Pipelines** on a code repository: one list in three parts. **Pipelines** are the repository's own, kept in its
  store (see [The list and the graph](/pipelines/build/#the-list-and-the-graph)), **Shared** the pipelines it
  uses from pipeline repositories, each tagged *shared* with where it comes from and what starts it (see
  [A shared pipeline's page](/pipelines/repositories/#a-shared-pipelines-page); hidden while there are none),
  and **Workflows in the code** its own workflow files (see [Workflows in the code](#workflows-in-the-code)).
  **+ Use a shared pipeline** under the list adds one (see
  [Use a shared pipeline](/pipelines/repositories/#use-a-shared-pipeline)). On a pipeline repository it lists
  its own pipeline files.
- **Used by** on a pipeline repository: the repositories that use its files (see [Used by](/pipelines/repositories/#used-by)).
- **Runs**: one list of the repository's workflow runs and pipeline runs, newest first (see [Runs](/pipelines/runs/)).
- **History**: production's versions (see [History and roll back](/pipelines/build/#history-and-roll-back)).

**Pipelines** is laid out like a task on the [AI tab](/ai-workspace/#the-ai-tab): the list of files on the left, the
open file in the middle, and, beside a pipeline file, **Details** on the right. When you can edit the file, the right
side has two tabs, **Add nodes** (see [Build on the canvas](/pipelines/build/#build-on-the-canvas)) and **Details**; your browser
remembers the one you picked. Drag the line between a side and the
graph to make that side wider or narrower (or focus the line and use the arrow keys, Home and End); double-click the line
to put it back to its usual width. The button at the top of a side, pulling its line far past its narrowest, or Enter on
the line hides it, and **Show list**, or **Show nodes** (**Show details** when the side is Details alone) above the
graph shows it again. Your browser remembers the widths and what you hid. The graph always keeps at least 480 pixels:
in a window too narrow for both sides beside it, **Show nodes** or **Show details** opens the right side over the page, and on a phone-sized screen **Show list** does the same for the list.
Escape, a click outside or the side's hide button closes them.

A node's page, a [node file's](/pipelines/nodes/#your-own-nodes) and an [MCP server's](/pipelines/mcp-tools/#mcp-servers-in-the-builder) keep this layout:
the same list on the left, with that page's file lit (a node's pipeline file or workflow), the form in the middle, and
the page's own side on the right: the node's **Last run**, or your test of it (see [Test a node](/pipelines/build/#test-a-node)), or
**Used by**. That side resizes and hides like the Pipelines page's right side, with its own width and hidden setting, and
**Show last run**, **Show test** or **Show used by** above the form shows it again. A test you start, or
**Test connection** on a server's page, shows the side even when you hid it.

The repository's Actions setting turns the tab on or off. People who can read the code see Pipelines and the
pipeline runs on Runs, and people who can read the repository's Actions see Runs with its workflow runs too, and how each
workflow last ran. Gitea's Actions addresses keep working: a run's page, workflow badges and status links open as
before, with the Pipelines tab lit; the Actions run list's address opens Runs with the same filters. The old Triggers
page's addresses land on the page that took its place: `/triggers` on Pipelines, `/triggers/new` on Use a shared
pipeline, a pipeline's `/triggers/<id>/edit` on its Starts on page or its shared pipeline page; running by hand and
**Activity** keep their addresses. Runners, secrets and variables stay under **Settings → Actions**.

### Workflows in the code

**Workflows in the code** lists the repository's workflow files, in `.gitea/workflows/` or `.github/workflows/`, each
with a dot for its last run, its folder and the events of its `on:`, or *disabled*. A file that can't be read as a
workflow says so. On a code repository the list has its own branch or tag picker; on a pipeline repository it follows the
picker of the pipeline files, and lists only its `self-` workflows (see [Make a pipeline repository](/pipelines/repositories/#make-a-pipeline-repository)).
Click a file to open it as a graph, in the same editor as pipeline files (**YAML** shows the file as text). Above it:

- **✎ Edit as text** opens the file in Gitea's text editor, on the branch shown, for people who can change the code.
- **▶ Run** opens the form that runs a workflow with `workflow_dispatch` in its `on:`, starting on the branch shown.
  It's greyed, saying why, for a workflow without `workflow_dispatch` or a disabled one.
- **⋯** has **Disable workflow** (or **Enable workflow**) for repository admins, which applies on every branch, and
  **Create status badge**.

**Last run** under the name links to the workflow's newest run, and **All runs of this file** opens Runs showing only
that file's runs. A workflow
runs on the repository's own events, so it needs no start rule. **+ New workflow** under the list opens the editor with a
new file in the workflows folder.

If you can change the repository's code and the list shows a branch, you edit a workflow on its graph as you
[build a pipeline](/pipelines/build/#build-on-the-canvas): add and wire nodes, and click a card to edit its job on its own page. The
changes are saved to **this** repository, the one that holds the file, with the same **Propose changes**: one commit on
a new branch (named `workflow/…`) and a pull request. A workflow file has no right side, so **+ Add node** at the
bottom right of its graph lists the nodes instead. It offers **Job** and **Workflow**, which calls
another file in the workflows folder that has `on: workflow_call`. Agent, Prompt, Approval and Tool are greyed: a
workflow runs on the repository's own events, with no one to act for, so agent nodes go in pipeline files. For
repository admins, the note under the menu ends with **Move this repo's workflows to pipelines**, which opens the move
offer (see [Move existing workflows](#move-existing-workflows)). Renaming and
deleting a workflow stays in the code view, and a file the graph can't be drawn from opens with what's wrong with it.
Viewing a workflow file in the code view shows **Open in pipeline editor**, which opens it here on the same branch.

A workflow's graph starts with a **Starts on** card: what its `on:` says, such as *Push: main · Pull request*. Click it
to see its page, where you can change it on a branch: one card per event (**Push**, **Pull request**, **Pull request review**,
**Branch or tag created**, **Branch or tag deleted**, **Run by hand**, **Schedule**, **Release**, **Package published or deleted**, **Issue activity**, **Comment** and **Webhook**; a workflow's `on: workflow_run` is kept as written, since a pipeline waits for other pipelines with **Pipeline run finished** instead) with its branches, tags, paths, activity types or crons, each a list you add to and
remove from (an empty list means what it says, such as *any branch*). **Run by hand** has the inputs **▶ Run** asks
for: a name, a type (string, boolean, choice with its options, number or environment), whether it's required and its
default. **Add an event** adds one, and **×** on a card removes it (a workflow keeps at least one). What the page
doesn't edit, such as other events, `branches-ignore` or `workflow_call`, is listed under **Kept as written** and stays
in the file exactly as it is; **Edit in YAML** edits the whole file as text. The changes join the same unsaved changes
as the graph. People who can read the repository's Actions also get **Show last run** above a workflow's graph: its
newest run drawn on the graph as the file was at that run's commit, each card with its job's status and time, live while
it runs; clicking a card opens that job's page with the run in its **Last run** panel. A pipeline of the repository's
own store has its own **Starts on** card and page, for its start rule (see [What starts a pipeline](/pipelines/starts/));
a shared pipeline repository's file shows **Started by**, the repositories that use it, instead, unless it
[runs in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository).

### Move existing workflows

A repository imported from GitHub or another Gitea brings its workflow files along, and they keep running on its own
events. To have them in the pipeline builder instead, an agent can move them into pipelines for you. Repository admins
of a code repository with workflow files see on **Pipelines**: on the [first-pipeline page](#your-first-pipeline),
*N workflows already run from the code* with **Move them to pipelines** and **Not now**, or else a smaller one at the top of
**Workflows in the code**, whose button opens the whole card, *N workflows found in `.github/workflows`* with the files'
names, above the open pipeline. **Move them to pipelines** starts a Work task in the repository with your default agent and
opens it. The files always go into the repository's own [pipeline store](/pipelines/repositories/#a-repositorys-own-pipeline-store), made first
when it has none. With no agent host, no agent signed in for you, or if you can't run the repository's agents, the card
says so instead, with a link to fix it. While the task is open, the card links to it rather than starting another.

The task's first message tells the agent the files, their events and the runner labels here, and how a pipeline run
differs from a workflow run. The agent then:

1. writes one pipeline file per workflow in [its own draft](/pipelines/build/#an-agents-draft) in the pipeline
   store, under a folder named after this repository, with the workflow's events in its `on:`
   ([what starts it](/pipelines/starts/#in-the-file); a workflow disabled in Actions gets none), shows you the
   draft's card, and promotes it: under Ask me, each step waits for you to approve a card in the chat. The promote is
   yours, as **Promote to production**: when production asks for a review first, the agent asks you to promote it from
   the draft's card and carries on once it's live;
2. checks that the promote made each moved pipeline's start rule, turned off for now, since this promote was the move
   task's;
3. removes the moved workflow files in this repository and asks you to open the task's pull request and merge it.
   When that pull request merges, Anorak turns those pipelines on (as the task's driver, or as whoever merged it if the
   driver may no longer turn pipelines on or off), so the moved workflows stop and the pipelines start at the same commit: nothing
   runs twice and no push goes without CI. A pipeline you turned on or off yourself in between is left as it is;
4. ends with a table of what moved and what didn't carry over: secrets and variables to add under
   **Settings → Actions** (their values can't be copied), `runs-on` labels no runner here has (such as `ubuntu-latest`),
   calls to other repositories' workflows, workflows that stayed and why, and anything it changed by judgment.

A workflow with events pipelines don't have (such as `watch` or `pull_request_target`) stays in the repository. In a
pipeline run, `actions/checkout` still checks out this repository and a step's local action (`uses: ./path`) is read
from that checkout, but `github.event_name` reads `workflow_call`, so the agent rewrites conditions on it and says so.

The card goes away once the default branch has no workflow files left, or when you click **Dismiss** (**Not now**), which hides it
for the whole repository; the link under a workflow's **+ Add node** still shows it. When importing a repository, untick
**Offer to move workflows to pipelines** to start with the card dismissed.
