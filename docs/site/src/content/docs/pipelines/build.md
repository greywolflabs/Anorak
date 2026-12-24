---
title: Build and edit
head:
  - tag: title
    content: "Build CI pipelines on a canvas | Anorak"
description: Build a pipeline on the canvas, try your changes, save them live, undo or roll back, and test its nodes.
---

Everything about building and changing a pipeline, in the order you meet it: the canvas, its files and nodes, saving
and trying your changes, who may do what, its history, and the reference parts after that.

## Build on the canvas

If you can change the pipeline repository's code, the graph is where you build the pipeline, on the code repository's
Pipelines tab or the pipeline repository's own: on the live version, where your changes stay
[unsaved](#save-your-changes) until you save them:

- **Add nodes** on the right side lists the nodes you can add under **Built in**: Job, Agent, Prompt, Approval, Tool
  and Workflow. Click one (or Tab to it and press Enter) and the new node shows up one row under the lowest card;
  drag one onto the graph and it lands where you drop it, centred under the pointer and on the dots while **Snap to
  grid** is on. It's wired to nothing, marked *starts first* as every card with nothing before it is (the canvas draws
  no arrows from **Started by** while you build); drag a wire to put it in order, then click its card to fill it in.
  **Filter nodes** narrows the list, and a node you can't add right now says why under its name. A job starts on the label most of your runners carry, with one step to
  replace; Workflow calls the first pipeline file that declares `on: workflow_call` (change it on the node's page); an
  agent or prompt node starts on the engine of your first agent host, and an approval node with you as approver.
  Under **Your nodes** it lists the pipeline repository's [own nodes](/pipelines/nodes/#your-own-nodes) that have no
  problems, agents first, then prompts and tools, each with its kind's icon, including node files that are new or
  changed in your unsaved changes. A node from a node file is named after the file and sets none of its inputs, so
  each input takes its default; its card shows its kind's icon and colour, with the file's path under its name.
  **Blank agent node** under **Blank** opens the [New pipeline](#pipeline-files) dialog set to a new agent node file.

  ![Pipelines → Files with Add nodes open on the right of a pipeline file's graph](../../../assets/pipelines-add-nodes.png)
- **⋯** on a card (shown when you point at it) has **Open**, **Add node after** (the same nodes in a list by the card, the
  new node running after this one and placed under it), **Rename** and **Delete**. Renaming changes the node's ID everywhere the file uses it. Deleting a
  node gives the nodes after it its own `needs:`, and the confirm dialog says which: deleting `test` in
  build → test → review leaves build → review. A node that another node's condition or input still reads can't be
  deleted until that's changed.

- **Wires** are the `needs:` between nodes. Drag from the dot at the bottom of a card onto another card to make that
  one run after it; cards it can't go to (itself, the ones it already feeds and the ones it runs after, which would
  make a loop) fade while you drag, and Escape cancels. Click a wire to select it, then **×** removes it; with the
  keyboard, Tab to a wire and press Delete. **Runs after** on a node's page adds a need by keyboard too.
- **Move a card** by dragging it anywhere on the canvas. Where a card sits doesn't change when it runs: the wires and
  *starts first* show that. With **Snap to grid** on (the default, remembered in your browser) cards line up on the
  dots; turn it off to place them freely, or hold Alt while you drag to place one card freely. **Snap to grid** and
  **Tidy up** sit at the bottom right of the graph. Escape puts a dragged
  card back. With the keyboard, Tab to a card and press Shift and an arrow key to move it one dot (Shift+Alt and an
  arrow for one pixel). **Tidy up** forgets where every card was placed and lays them out by run order again.

  Where cards sit is saved in the file, as a comment line above each node, such as `# anorak:at 160,76`, so the layout
  goes with the file through branches and copies, and a move is an unsaved change like any other. The first move on
  a file that has none saves every card where it's shown, so nothing jumps. A node without that line, such as one
  added to the YAML by hand or by an agent, goes to the first free spot below the others. The node page's **Edit in
  YAML** leaves the line out and keeps it when you save.

Changes on the canvas join the same unsaved changes as the node pages, with the same bar under the graph, and
**YAML** shows the file with them.

## Pipeline files

**New pipeline** at the top of the list makes a new pipeline file. Give it a name, a `.yaml` or `.yml` path that may include
folders such as `team-a/deploy.yaml`, and start from **Blank** (just its `name:` and an empty `jobs:`) or **Copy of**
another file, as it is in your unsaved changes (a copy keeps everything, its `name:` and `on:` too). A blank file
opens on the canvas with no nodes: **Add nodes** adds the first one. **Blank agent node**, **Blank prompt node** and
**Blank tool node** make a [node file](/pipelines/nodes/#your-own-nodes) instead: the dialog becomes **New node file**, the name moves
into `nodes/`, and the file starts as a node that already validates (an engine and a prompt, or the
`comment_on_pull_request` tool), whose page opens on its form. **⋯** in the file bar has **Rename…**, **Make a
copy…** (the same dialog starting from that file) and **Delete**. Until you save them, a new file is listed
with a *new* tag, a renamed one under its new name with *renamed*, and a deleted one struck through, and only you see
them.

Opened from a code repository's **Pipelines** tab, the dialog also asks **What starts it?**: **Pushes and pull requests** (picked
at first: a push to the repository's default branch, and pull requests opened, pushed to or reopened), **A schedule**
(every night at 02:00), **A new issue**, **Only ▶ Run now** or **Nothing yet**. The answer is written into the new file's
`on:` ([what starts it](/pipelines/starts/#in-the-file)), which you can change afterwards, and goes live when you
save. A copy keeps the copied file's `on:`, and node and server files aren't asked. In a shared pipeline
repository, nothing runs a new file until a code repository [uses it](/pipelines/shared/#use-a-shared-pipeline), another file calls it, or it
[runs in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository).

Renaming a file changes the `uses:` of every workflow node that calls it, in the same changes. Deleting a file is
refused while another file calls it: the dialog names the file and node, so remove that node first. A file that can't
be read as a pipeline file but mentions the path refuses both, since it may call it. A pipeline keeps its start rule,
runs and history when it's renamed, since the file carries them. Renaming or deleting a file that other
repositories use as a shared pipeline is allowed, but the dialog warns and names the ones you can see: they name the
file by its path, so once it's live point them at the new name, or stop using it. A deleted or renamed file's page
takes no edits until you save or discard the changes. A path your changes delete or rename away can't take a new file
in the same changes, and a pipeline repository with over 1000 pipeline files can't rename or delete them here.

Node files rename and delete the same way: renaming one changes the `uses:` of every step that uses it, and deleting one
is refused while a step uses it (*review.yaml uses it (node security): remove that node first*). A pipeline file too
large to read, or one that names the node file where it can't be read as a node using it, refuses both. A node file
stays in `nodes/`, and a pipeline file can't be renamed into it. [MCP server files](/pipelines/mcp-tools/#mcp-servers-in-the-builder) rename
and delete from their own page, and stay in `mcp/`.

## Edit a node

Clicking a card opens the node's page, at `/{owner}/{repo}/pipelines/{file}/{node}`: on the code repository you
opened it from, with `ci=` naming the pipeline repository, or on the pipeline repository itself. If you can change the code and the page shows
the live version or a branch, its cards are a form. What the node does is in the middle of the page: a job's picked
step, or an agent's, prompt's, approval's, tool's or workflow's own card. When and where it runs is on the right side,
under **Job** (or **Node**), with **Last run** as the tab next to it: **Runs after**, **Only if**, a job's card and its
steps, and **Runs as**:

- **Runs after** lists the nodes it needs. **×** removes one; **+ Add** offers the nodes that don't already need this
  one, so no loop can form.
- **Only if** shows the node's `if:` as rows: an earlier node's output, then equals, is not or contains, then a value;
  or an earlier node, then failed, succeeded or finished. Rows on how a node ended write
  `${{ !cancelled() && needs.<node>.result == 'failure' }}` and so on, so the node still runs after a failure, but not
  after a cancel. A condition the rows can't show, such as `failure()`, stays as it is and is changed in YAML. Picking
  a node that isn't in Runs after adds it there.
- A job's card has **Runs on** (the labels of the runners that can take the pipeline repository's jobs, and the
  [runner template](/pipelines/runs/#runners) that takes the job's labels) and **Timeout** in minutes. Each step is a row: drag the handle (or press Alt+↑ / Alt+↓ on it) to move it, the switch turns it off with
  `if: false`, and **⋯** duplicates, disables or deletes it. Click a step to edit it: its form opens in the middle of
  the page, while the list stays on the right side (where the side is a drawer, picking a step closes it). The form has the
  step's **Name**, **What it does** (run a command or use an action), the **Command** or the **Action**, and **Only if**,
  a condition the step needs to run, such as `github.ref == 'refs/heads/main'` (it can't be changed while the step is
  switched off). Switching what a step does keeps its name and place: type the new command or action and the old one
  goes, an action with its inputs and a command with its `shell` and `working-directory`. A step that uses an
  action shows fields for the inputs it sets and the ones the action requires; **+ Input** adds any other input the
  action declares in its `action.yml` (read from GitHub, this instance or the pipeline repository, as your Anorak's
  `DEFAULT_ACTIONS_URL` says). Clearing a field goes back to the action's default. **Run up to this step**,
  **Duplicate** and **Delete** are at the bottom of the form too. **+ Add step** adds a step that runs a command and
  opens its form.
- A workflow node's card picks the file it calls and fills that file's inputs.
- An agent or prompt node's card has **Engine**, **Model** and **Effort** (the models of the agent hosts you can sign
  in on; **Default** leaves it to the engine, and a new engine clears the old one's model and effort) and the
  **Prompt**, with the values it reads listed below it. An agent node also has **Tools it may use**, **Budget** (its
  turns and time, written as `max-turns` and `timeout`) and **Secrets** (none yet); a prompt node has **Timeout**
  instead, written as `timeout`. **Runs as** and **When no person
  started it** set who it [runs as](/pipelines/nodes/#who-an-agent-node-runs-as): yourself, the person it names, or failing the node.
  **Returns** lists what it returns, a name and a type each (clear a name to remove it), and **Fail the node if**
  fails it when one of them equals, or isn't, a value (**true** or **false** for a boolean).
- An approval node's card has **Who can approve** (**+ Person or team** finds people, and your organization's teams as
  `org/team`), **Give up after**, **Then** (fail the run or skip the rest), **Message on the card** and the switch for
  whether the person who started the run may approve it.
- A tool node's card picks the **Tool** (tools still to come are listed, but can't be picked) and shows that tool's own
  fields. Picking another tool removes the old one's fields. The list also has the tools of the pipeline repository's
  [MCP servers](/pipelines/mcp-tools/), as **MCP · slack › post message**, with their fields; see
  [MCP tools in the editor](/pipelines/mcp-tools/#mcp-tools-in-the-editor). Picking another tool after an MCP tool removes every field but
  **Runs as** and **When no person started it**, also when the MCP tool's list didn't arrive.
- **Insert value** puts a `${{ }}` value at the cursor of a prompt, message or field: `github.*`, the outputs of the
  nodes it needs, and outputs of nodes further up, which joins them to Runs after. Clearing a field removes it from
  the file, so its default applies; picking a default in a list does the same.
- **Edit in YAML** shows just this node's YAML. Change it and go back to **Visual**: the form keeps your changes, and
  anything the form doesn't show stays as YAML. Renaming the node there isn't possible: rename it on the canvas.

Each change shows in the Pipelines bar at the top of the page, on the right: *N unsaved changes* (*in M files* once more than one file changed),
**Discard** and, in a pipeline repository you can change, **Save** (see [Save your changes](#save-your-changes)); on
other branches and for workflow files, **Propose changes**. Changes touch only the lines they're about; comments and the
order of the file stay. They follow you across the files and nodes until you save, discard or propose them: in a
pipeline repository they're kept on the server, elsewhere in your browser tab, where closing the tab or leaving the
Pipelines tab with unsaved changes asks first. People who can read the code but not change it edit the same way and propose [through a
fork](#propose-from-a-fork); signed-out visitors, people who can't fork it, archived repositories and pages of a tag or
commit show the same form read-only, in an amber **Read-only** box that says why. On a tag or commit, its button opens
the node where you can change it, **Edit the current version**, on the default branch with your unsaved changes.
**← Back to pipeline** goes back to
the pipeline's graph, as the file name at the top left does; the **Starts on** page has it too. **▶ Test this node** runs the node on its own: see below.

## Save your changes

In a pipeline repository whose code you can change, each change goes into your unsaved changes as you make it. They're kept on the server, for you alone, so they survive a
closed tab and wait for you on another device. Nothing goes live until you **Save**.

![A pipeline with unsaved changes: two nodes marked unsaved, and the Pipelines bar with 2 unsaved changes, Discard and Save](../../../assets/pipelines-unsaved.png)

- **The bar** has three states:
  - while you edit, in the Pipelines bar at the top of the page: *2 unsaved changes* (*in 2 files* once
    more than one file changed, which lists them, each linking to its page) with **Discard** and **Save**. Problems
    Save finds show just under it. [**▶ Try first**](#try-first) is in **▶ Run ▾**;
  - just after a save, under the graph (under the name on a node's page): *Saved. Live now as version 8.*, then
    which push runs it next, when the pipeline's start rule runs it on pushes to a default branch: *The next push to main in acme/app runs it.* for each code repository
    linking the pipeline repository that you can read (*The next push to main runs it.* when it runs in the pipeline
    repository itself), and **Undo** *(goes back to version 7)*;
  - with nothing unsaved: *Live · version 8 · saved 2 hours ago by* whoever last changed production (*by you* when
    that's you, *Claude for TJ* for an agent's change TJ applied) with [**History**](#history-and-roll-back).
- **Save** puts all your unsaved changes in the repository live, in every file you changed, as one new version that
  [History](#history-and-roll-back) lists under your name. It asks nothing. It runs the usual checks first: problems
  show on their fields and are listed with links, and nothing goes live until they're fixed (a new pipeline needs at
  least one node; a start rule that can't be read, or whose status another pipeline of the repository already posts, is
  a problem too, and so is one that wouldn't start in a code repository linking the pipeline repository: see
  [What starts it where](#what-starts-it-where)). A start rule your changes leave as it was, such as in a file where
  you only moved cards, keeps a problem it already had without holding Save up; its
  [Starts in](/pipelines/starts/#starts-in) card still shows it. Branch protection and push rules apply, and what starts the pipelines follows at once. Your own
  [Run as OKs](/pipelines/nodes/#who-an-agent-node-runs-as) move to the new version and other people's clear.
- **Someone saved the same file since you started:** Save lists those files instead, each with **Keep mine** (your
  change goes on top of the live version) or **Take the live one** (yours is dropped), and saves once you've picked.
  Files nobody else changed save as they are.
- **Undo**, right after a save, puts production back to the version before it, as a new version, as a
  [restore](#history-and-roll-back) does. When production changed again since, it says so: History has every version
  to restore from. Under a review rule, Undo waits for a review too: *Undo waits for a review* · **Open pull request**.
- **Discard** asks first, naming the files whose changes will be lost, then drops all your unsaved changes and shows
  the live version.
- **The graph** marks your unsaved changes: *unsaved* (amber) on a node whose content differs from the live version,
  *new · unsaved* (green) on a node it doesn't have, and a chip above the graph such as *1 node removed: lint*. Moving
  a card is a change but gets no mark, and a file that's new as a whole has no marks on its nodes. A change counts once
  per marked or removed node, and once per new, removed or renamed file, node file or MCP server file.
- **The list** tags each pipeline *live* when something starts it, *off* when all its starts are switched off, and
  *unsaved* when you changed it. A new pipeline of yours is listed *new · unsaved*, one you renamed *renamed* under
  its new name, and one you deleted is struck through, *deleted*.
- **Linked to many repositories:** while you edit a pipeline repository that more than one repository uses, the bar
  says *Saving puts this live in 6 repositories. Turn on Needs a review in Settings if you want a second pair of
  eyes.*, linking to [**Before changes go live**](#who-can-do-what).
- **Two tabs, or an agent:** when your unsaved changes to a file changed somewhere else since the page read them (in
  another tab, on another device, or by an agent you allowed to), the page says so, with **Keep mine** and **Take
  theirs**; when they were saved or discarded somewhere else, **Keep mine** puts yours back. Nothing you typed is
  dropped without that choice. A change that couldn't be kept yet (say the network dropped) says *aren't kept yet*
  with **Retry**: Save, Save and ask, Try first and Take back wait until it's kept, and so does leaving the page.
- **Your draft from before:** a draft you saved before Save went live is offered once above the bar, *You have a
  draft from before: 3 changes in build.yaml, lint.yaml.*, with **Take it in** (its changes become your unsaved
  changes) and **Discard it**. Its page, `drafts/<your user ID>`, is read-only and links back to the live version.
  Changes your browser tab still held from before move to the server the first time you open the pipeline. When the
  page already shows other changes to the same file (your newer unsaved changes on the server, or another copy the
  tab held), it says *This browser still holds older edits to build.yaml…* with **Keep both** (the browser's copy
  becomes a new file beside it, `build-browser-copy.yaml`, to compare and copy from) and **Discard it**. Save waits
  for that pick.
- **Too large to open together:** past 8 MiB of changes and the files they start from, the page opens what fits and
  lists the rest under *Some unsaved changes are too large to open here*, each with its own **Discard** and **Save**
  (**Save and ask for review** when Save asks).

### What starts it where

Before anything goes live, Save checks each changed pipeline's start rule in the pipeline repository itself (when it
[runs there](/pipelines/repositories/#run-a-pipeline-in-its-own-repository)) and in every code repository linking the
pipeline repository that you can read, as it will be set up there. The Save and ask, Restore and Apply dialogs show it
under each file:

- *Starts in acme/app, acme/web.* and *Starts on: Push to main · adds Pull request*: where it starts and what changes
  in what starts it, the same in each of them;
- *Switched off in acme/web.* when that repository's admins turned it off there (it stays off);
- *The next push to main in acme/app runs it.* for each repository whose next push to its default branch runs it;
- *Stops starting in acme/app.* for a pipeline you delete.

![The Save and ask for review dialog for build.yaml: the diff, Starts in alex/api, alex/webapp, Starts on: changes Push, and the next push to main in alex/webapp runs it](../../../assets/pipelines-starts-in.png)

A change that would leave a pipeline without its start rule in one of them is refused, naming the repository: *in
acme/app: the pipeline deploy already posts anorak/deploy: set another anorak.status*, or a `workflow_run` waiting for
a pipeline nobody there posts. A `workflow_run` waiting for another repository's pipeline is checked with your access.
Code repositories you can't read aren't checked and never named: when the pipeline can't start in one of them, its own
[Starts in](/pipelines/starts/#starts-in) card says why, for its admins. A code repository's start rules are set up
with the access of whoever linked it, so a `workflow_run` waiting for a repository they can't read shows on that card
too.

## Try first

**▶ Run ▾** above the graph has **▶ Try my unsaved changes** while you have some. It runs one pipeline once as the live
version with your unsaved changes on it, on a branch, tag or open pull request of the code repository, before anything
goes live: how a feature branch that needs a new build step gets checked with it, and how a new pipeline gets checked
before its first save. Your changes stay unsaved. On a node's or server file's page, which has no ▶ Run ▾, the bar has
**▶ Try first** instead.

![▶ Run ▾ open with Run now and Try my unsaved changes](../../../assets/pipelines-try-first.png)

- **The dialog:** **Pipeline** when your changes touch more than one (the page's pipeline first), **Run in** for a
  [shared pipeline repository](/pipelines/repositories/) (the repositories that use it), **Run it on** (a branch, the default
  first, a tag, or an open pull request between branches of the repository; a fork's can't be picked), the pipeline's
  inputs, and **Try**. The page then draws the run live (see [run results](#the-list-and-the-graph)).
- **As whom:** as you, with the code repository's runners and secrets, as a run by hand gets. Agent nodes act as you
  and never with anyone's [Run as OK](/pipelines/nodes/#who-an-agent-node-runs-as); a node whose `when-no-starter:` names someone else
  fails with *A draft run acts only as you, and this node is set to act as them*. Approval nodes wait for their
  approvers as usual, and the approval card says it's a draft run.
- **What the steps see:** a run by hand with the pipeline's inputs, or on a pull request, that pull request's details,
  as a real run on it would.
- **It changes nothing live:** it posts no status, isn't the pipeline's last run, doesn't count in the dots or in what
  started the pipeline, and never cancels or is cancelled by real runs (also through Actions `concurrency:` groups).
  **Runs** lists it tagged *draft run*, with **Show on graph**. It can be cancelled and opened like any run, but not
  re-run: try it again. A newer try of the same pipeline stops your earlier one still running.
- **Who can:** someone who can keep unsaved changes in the pipeline repository and change the code and run the
  Actions of the repository it runs in: what it takes to push a workflow file and run it with that repository's
  secrets anyway. A pipeline needs no start rule to be tried. An [agent's draft](#an-agents-draft) can be tried the same
  way, by you or by the agent after you approve its card.

## Save and ask for review

When [**Before changes go live**](#who-can-do-what) asks for approvals, or you can change the code but not put
changes live yourself (**Who can put changes live**), **Save** reads **Save and ask for review**. It checks the changes as Save
does and opens a dialog with each file's changes and [what starts it where](#what-starts-it-where), **Ask** with the people and teams who can put
changes live (**+ Person or team**), and an optional note, then **Ask for review**.

![The Save and ask for review dialog: the changes, what starts the pipeline, who to ask and the note](../../../assets/pipelines-save-ask.png)

- It opens a pull request into production in the pipeline repository from a branch of yours, asks them there (line
  comments and approvals work as on any pull request), and your unsaved changes go with it. Under a review rule it goes
  live by itself once approved; if you can't put changes live, it waits for someone who can to merge it.
- The bar then reads *Waiting for sam's review* (*sam asked for changes* when they did) with the files, **Open pull
  request** and **Take back**.
- **Take back** closes the pull request and makes its changes your unsaved changes again. If you changed one of the
  same files meanwhile, the page says so and offers *Your request for review #12 was taken back* with **Take it in**
  (once you've saved or discarded yours) and **Discard it**.
- With pull requests turned off in the pipeline repository, Save and ask can't take changes: the button says why, and
  **Discard** still works.

## Unsaved changes over the API

The editor and agents use the same calls, over the REST API on the pipeline repository. Every call checks that the changes are yours and that you can still keep them there: once you lose
that access, they read as not found. In an archived repository you can still read and discard them, but not change
them. Each file is within 1 MiB, at most 200 files and 5 MiB per pipeline, and unsaved changes to at most 100
pipelines per person and repository; changes untouched for 90 days are deleted, and so are they when you or the
repository is deleted. Workflow files aren't kept.

| Call | Does |
|---|---|
| `GET /repos/{owner}/{repo}/pipelines/unsaved` | lists yours, without the files' text, your draft from before when offered, and your taken-back requests for review (`taken_back`) |
| `GET /repos/{owner}/{repo}/pipelines/unsaved/files/{path}` | reads your changes to one file, with their text |
| `PUT /repos/{owner}/{repo}/pipelines/unsaved/files/{path}` | keeps them: `version` you read (0 for new), `base` commit, `files` |
| `DELETE /repos/{owner}/{repo}/pipelines/unsaved/files/{path}?version=N` | discards them |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/old-draft` | takes your draft from before in, at the `head` you read; with `branch`, a taken-back request for review |
| `DELETE /repos/{owner}/{repo}/pipelines/unsaved/old-draft?head=…` | discards your draft from before (`&branch=…` a taken-back request) |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/check` | says what saving the picked `rows` (each `path` and `version`) would do: each file's changed steps, who uses it, what it starts on (`starts_on`) and where (`starts_in`: the linking code repositories you can read, each with `on` and `next_push`, and `stops` for a pipeline that stops starting there), and whether Save or Save and ask can take them |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/save` | saves them as one version, with an optional `note`; `next_push` names, per file, the pipeline repository's default branch when its next push runs it, and `next_push_in` the linked code repositories you can read (`repo`, `branch`) whose next push runs it |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/ask` | Save and ask: a pull request asking `reviewers` or `teams`; with the check's `head`, a production that moved since refuses (also for `save`) |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/take-back` | Take back: closes your Save and ask pull request `pull`, at the `head` you read, and makes its changes unsaved again |
| `POST /repos/{owner}/{repo}/pipelines/unsaved/try` | Try first: runs `file` once with them, in `repo_id` (the only code repository when left out) on `ref` (its default branch when left out), with `params` |
| `POST /repos/{owner}/{repo}/pipelines/undo` | undoes the save that made `commit` |

A conflict answers `409` with the stored copy in `current.unsaved` (`null` when it was saved or discarded meanwhile).

### What Save, Save and ask and Undo do

- **Save** puts the unsaved changes you pick live together, as one new version of production that History lists
  under your name. It goes through the repository's usual checks: the files validate, branch protection and push
  rules, and what starts the pipelines follows at once. It needs someone who can put changes live, and no review rule on
  production. Anything that keeps it out refuses it with your changes kept, saying whether **Save and ask** can take
  them. If production changed one of the files since your changes started, the answer (`409`, `moved`) carries
  production's copy of each such file, so you keep yours or take theirs and save again; files nobody else changed
  save as they are. Changes production already has, say from a save cut short, are dropped with a note instead.
- **Save and ask** sends the changes out as a pull request into production from a branch of yours
  (`asks/<your user ID>/<file>`), asking the people or teams you pick (the check lists who can be asked). Your
  unsaved changes go, as the pull request holds them. Then production's rules apply: if you can't put changes live, it
  waits for someone who can; under a review rule it merges by itself once approved; otherwise it merges now, or once
  production's other rules let it. Asking again with the same changes carries on the pull request already open.
- **Try first** runs one pipeline once as production with the unsaved changes you pick on it, on a branch, tag or
  open pull request of the code repository, as [Try first](#try-first) does; the changes stay unsaved. The tried
  files are kept as a commit under `refs/anorak/tries/<run>`, not on a branch: like any branch there, anyone who can read
  the pipeline repository can read it, and its files show on the run page. A newer try of the same pipeline stops
  the older one, and a try's commit goes 30 days after its run ends, or once it has ended when the repository stops
  being a pipeline repository.
- **Agents** in a task you drive can read, write and try your unsaved changes, and save, send, discard or undo them
  only after you allow it on a card; see [What agents may do](/agent-permissions/#your-unsaved-pipeline-changes).
- **Undo** puts production back to the version before a save, as a [restore](#history-and-roll-back) does, while that
  save is still production's newest version. After that, History has every version to restore from.

## Who can do what

Who can read and change a pipeline repository's pipelines is set as on any repository, with its collaborators and
teams. Its **Settings → Pipelines** has **Drafts and promote**, where a repository admin picks **Who can put changes
live**: *Everyone who can change the code* (the default) or *Repository admins*, and saves with **Update settings**.

![A pipeline repository's Settings → Pipelines: Drafts and promote, with Who can put changes live and Before changes go live](../../../assets/settings-pipelines.png)

| On the pipeline repository, you… | You can… |
|---|---|
| can read the code | read it: see its pipelines, clone it, read its pull requests |
| can change the code, and only admins put changes live | also keep your own unsaved changes, try them, push your agent tasks' pipeline branches, and [Save and ask for review](#save-and-ask-for-review) |
| can change the code, and everyone who can change it puts changes live | also Save |
| are an admin | do everything: Save (change production, or merge into it) and change its settings |
| own it, or are a site administrator | as on any repository |

- Your unsaved changes are yours alone. Save and ask uses a branch of yours, `asks/<your user ID>/<file>`, and a draft
  from before stays at `drafts/<your user ID>` until you take it in or discard it; you can push to, edit and delete
  those with git or the web editor. While only admins put changes live, someone else who can change the code can't
  push to production, to another person's branches, to any other branch or to a tag, nor merge a pull request or
  remove other people's Run as OKs on production.
- An agent working for you gets the same: its task's pipeline branch is [its draft](#an-agents-draft),
  yours while you drive the task, and passes to whoever the task is handed to.
- Someone who can only read can still suggest a change through their own fork.
- **Before changes go live**, in the same card, is *No review needed* (the default), *1 approval* or *2 approvals*.
  With a review, [Save becomes Save and ask for review](#save-and-ask-for-review), only approvals from people who can
  put changes live count, nobody pushes straight to production, and a newer commit on the pull request cancels earlier
  approvals. It's kept as a protection rule on the production branch; if someone changed production's rules by hand,
  the setting reads *Custom rules* with a link to them, and picking a value replaces the rule named after production
  while other rules stay. An agent asked to apply its draft meets the same rule: when a review is needed it leaves
  that to you, on the draft's card, which asks for the review.
- Changing who can put changes live counts for every repository that links the pipeline repository, since they all
  run its production.

### Settings over the REST API

`GET /api/v1/repos/<owner>/<pipeline repo>/pipelines/settings` reads these settings, for anyone who can read the
repository, and `PATCH` on the same path changes them, for its admins, as the card does:

```sh
tea api -X PATCH /repos/org/ci/pipelines/settings -d '{"admins_put_live":true,"review_approvals":1}'
```

```json
{"admins_put_live": true, "review_approvals": 1, "review_custom": false, "members_own_repos": false}
```

- `admins_put_live`: only admins put changes live (`false`: everyone who can change the code).
- `review_approvals`: **Before changes go live**, `0`, `1` or `2`. While `review_custom` is `true` (production has
  rules set by hand) it reads `null`; sending a number then replaces or removes only the rule named after production,
  as the card does, and the other rules stay.
- `members_own_repos`: [shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories),
  only on an organization's pipeline repository; a person's leaves it out and refuses it.

A value left out, or `null`, stays as it is, and `{}` changes nothing. Every value is checked before any is saved
(`422` names the wrong one); a repository that isn't a pipeline repository answers `404`, an archived one `423`. A
server error can leave the values before it saved, in the order above, so read them again after one. Changes are
recorded in the audit log, as from the card.

## History and roll back

Every save is a version. **History**, in the sub-menu of a repository's Pipelines tab (once it has pipelines) and of
a pipeline repository's, lists production's versions, newest first, 30 a page: its number (*v7*), its note, the
pipelines it changed, who saved it (for a commit pushed by hand, its author) and when, and *reviewed by sam* when
someone approved it. An agent's change reads
*Claude for TJ*. The newest is tagged *in production*. **View** opens the Pipelines page on that version, read-only,
with *Version 4 · Add lint* and **Back to live** above the graph. The **⋯** menu of each row has **Export this
version**, which downloads that version as a .zip.

**Pipeline** beside the list shows one pipeline's versions. A pipeline's page says *In production: version 6* (the
newest version that changed it) among the chips above its graph, which opens History on that pipeline.

**Restore** on an older row puts production back to how it was at that version. With **Pipeline** set to one pipeline,
it puts back only that pipeline's file, its start rule included, and leaves the others at their newest. It opens the
Restore dialog: what will change in each file, with the diff and [what changes in what starts it](#what-starts-it-where), and the note filled
with *Restore version 4*. **Restore** there is a save: it makes a new version on top, so nothing is lost and a
restore can itself be restored. It runs the same checks, needs the same right, and follows **Before changes go live**:
when production asks for an approval, it asks the people you pick and goes live once they approve, and History says
*Your restore is waiting for review* with **Open review** and **Take back**. If you can't put changes live yourself,
the button is **Ask to restore**, which asks as [Save and ask for review](#save-and-ask-for-review) does; people who can put changes live see
*sam asks: Restore version 4* · **Review** above the Pipelines page, which opens its pull request to merge. One restore
waits at a time. Restoring one pipeline whose node files changed since may not pass the checks: History then says what's
wrong and offers **Restore everything to version 4**. If production changed while the dialog was open, nothing is
restored and the page shows production as it is now. Unsaved changes are left as they are; Save then asks about any
file the restore changed (see [Save your changes](#save-your-changes)).

**Clone** opens a box with the clone address (HTTPS, and SSH when the server has it on) and **Copy**: the pipelines
are plain Actions files in a normal git repository, and pushing to it works too. **Open it as a repository →** opens
it. **Export .zip** downloads production as it is now. Anyone who can read the pipelines sees History, View, Clone and
Export.

Underneath, a version is a commit on the pipeline repository's default branch, following first parents, numbered from
the oldest (1). A save makes exactly one. A push by hand makes one per commit, with the commit's first line as its
note; a merge counts once, as what it brought in. A restore commits the old files on the branch `restores/<your user ID>` and merges
it into production as Save and ask does (squash-merged, its pull request kept as the record).

## An agent's draft

An agent task that changes pipelines writes into a draft of its own, never into yours, so the agent's pushes and your
edits in the browser don't overwrite each other. The task's driver sees it here; nobody else does until a review is
asked for.

- A line above the graph says *Claude has a draft in Label new issues* with **Open**. On the task's draft a chip
  above the graph says *Claude's change: Label new issues* with **Back to live**.
- On the task's draft the bar reads *Claude's draft in Label new issues · saved …*, linking to the task, with
  **▶ Try my draft** (in **▶ Run ▾**), **Discard draft**, **Update draft** (when production changed since it started)
  and **Apply**. Your saves there go onto the task's draft, and the agent sees them on its branch.
- **Apply** puts the draft live as one version, with the same dialog and checks as a restore, and History names the
  agent (*Claude for TJ*). After that, or a discard, the agent's next pipeline change starts a new draft from production.
  The draft's card in the task's chat has the same **Apply**.
- If you can't put changes live yourself, Apply becomes **Ask to promote**, and the people you ask see *you ask to
  promote N changes* with **Review**.

Underneath, a task's draft is its branch in the pipeline repository, named after the code repository and the task's
branch.

## The list and the graph

**Pipelines** on a code repository lists the pipelines of the pipeline repositories it links, the files it uses from other ones, and **Workflows in the code**
(see [The Pipelines tab](/pipelines/#the-pipelines-tab)); on a pipeline repository it lists its own pipeline
files. Pipelines are listed by folder, with the files at the top first. YAML without
`jobs:`, such as a config file, isn't listed. The graph shows the live version with your unsaved changes (see
[Save your changes](#save-your-changes)). Filter the list, and click a file to see it as a graph: each job is a card, with an arrow from each job it needs and the condition from its
`if:` on that arrow. Cards sit where they were placed on the canvas (see [Build on the canvas](#edit-a-node));
a file nobody placed is drawn top to bottom in the order its `needs:` sets. Chips under the file's name sum it up: who
starts it, its last run, the branch or tag and repository it's read from, and *Read-only* when you can't change it.
**Called by** in Details lists the other pipeline
files that call this one through a local `uses:`, such as `uses: ./team-a/deploy.yaml`. A workflow card can call any
pipeline file of the pipeline repository, or a file in its `.gitea/workflows/`, read at the same commit. Files in
`.gitea/workflows/` run ordinary CI jobs only: agent, prompt, approval and tool nodes, and calls to pipeline files, go
in pipeline files. On a shared pipeline repository, **Started by** in Details lists the repositories that use a file, each as
`owner/repo › name` with its events, linking to its page there. Under each file's name the list says what starts it: on
a code repository its start rule, such as *Push: main · Pull request*, *not started*, or *called by 2* when other
pipelines call it, and *running* or *waiting* while its last run is going (where the repository
[uses the file with its own settings](/pipelines/shared/), the row says what starts it there instead); on a pipeline repository *runs here* and what
starts it, how many repositories use it, or *not used yet*.
Point at a file to see its description. **Last run** in Details
shows the file's newest run (*No runs yet.* before the first), with each node's status and time, and **Open run** opens
it; the dot next to each file shows that run's status: green succeeded, purple
running, amber waiting for approval, red failed or cancelled. **File** in Details names the file, the repository and
version it's read from, with **History** (on the live version the pipeline's
[versions](#history-and-roll-back), elsewhere the commits that changed it) and **Open in Code**. **▶ Run ▾** has
[**▶ Run now**](/pipelines/starts/#run-now) when you can change the code of a repository it runs in (one per
repository and pipeline when it runs in several) and the Try item while you have changes. **YAML** shows the file itself, and clicking a card opens that job on its own
page.

On a computer the page fills the window and doesn't scroll itself: the list, the right side, and in the middle the
graph (or, on a node's page, its form) each scroll by themselves, so the title with its buttons and the save bar never
move out of reach. The graph is drawn as large as its room allows, a little smaller when that keeps it whole, and
scrolls when it's longer than that, with **Snap to grid** and its other buttons kept at the bottom of what shows. The
list and the right side show no scroll bar; the wheel, a finger and the keys scroll them. On a phone, and in a window
less than 760 pixels tall, the whole page scrolls.

**Show last run** draws that run on the graph, as the file was at the run's own commit: each card gets its status
badge, and under its name how long it took, *running · 0:41*, or *not started*. **Hide run** goes back. Where you can
edit the file, the button reads **Show run results** (**Hide run results**) and puts the badges on the graph you edit,
which stays editable: a card you've changed since the run is tagged *edited since run*, as its result is about the old
version, and a card added since gets no status. A card with a status opens its node with that run. When that can't be told, as
for a workflow whose folder has moved since, it draws the version that ran instead. **Show on graph** under **Last
run** in Details does the same. A traditional workflow whose last run has finished has
[**View latest run**](/pipelines/workflows/#the-list) instead, which opens the run's page.

![Run results on the graph you edit while run #5 goes, with one unsaved change: build passed, test running, deploy tagged edited since run, notify added since without a status](../../../assets/pipelines-run-results.png)

A file whose last run is still going opens with it drawn and **Live · run #N** among the chips: the badges, the times and the nodes
in Details move as the jobs finish, until the run ends. A chip then says *Run #N · started 2 minutes ago* (on a code
repository, for its own runs) or *Run #N from owner/repo · 2 minutes ago* (on a pipeline repository). **Show on graph** on
[Runs](/pipelines/runs/) opens the file the same way with that run drawn, live too while it runs, and Details then shows that run. A card then opens that job's page with a **Last run** panel: its status and
time, one line per matrix job, and, if you can read the code repository's Actions, **Input** (the commit and what the
jobs it needs returned, as they recorded it), **Output** (what it returned) and **Log** (its last lines). An agent
node also has **Transcript**: the tools its agent called, what it said and what it returned, with a link to its task. On a node's page the panel is the **Last run** tab, next to
**Job** or **Node**, where you [edit when and where it runs](#edit-a-node); a test of the node opens on it.
Clicking a card without the trace shows the same panel for the file's last run. While the node runs, the panel updates
by itself every 2 seconds, with *running for 1m12s* in its head (*Starting…* until the run's jobs exist), keeping the tab
you picked and following the end of the log. It leaves an approval card you're filling in alone, and stops once the node
is done.

![A job's page while a run goes: the Last run tab, next to Job, with running for 2m40s, its Input, and The log updates by itself while the node runs](../../../assets/pipelines-node-live.png)

Uses and runs come only from code repositories you can read, so the page never shows names, counts or statuses
from one you can't. On a code repository's tab they come only from that repository: **Last run**, the dots and
**▶ Run now** leave other repositories that run the same file out. Renaming or deleting the file still warns of
every repository that uses it. A run stays in **Last run** after what started it is changed or removed. Debug runs, started over the API on another version, don't count.

The tab lists the first 200 files; a file past that still opens by its address. A file that has problems, such as a
`needs:` that names no job, shows them above the graph.

**Your nodes** under the files lists the pipeline repository's [own nodes](/pipelines/nodes/#your-own-nodes), one row per node file in
`nodes/`: agents first, then prompts and tools, each by name, in its kind's colour, with how many nodes use it
(*agent · used by 1 node*, or *not used yet*). A node file that has problems is listed last as *broken*. The line under
them counts what **Add nodes** offers, such as *1 agent · 1 prompt · 1 tool*, for people who can change the code on a
branch, and the number of node files for everyone else. The list reads the first 100 node files by path and says so
when there are more. When a pipeline file can't be read, the counts say *at least*. Clicking a row opens the node
file's page.

**MCP servers** under them lists the pipeline repository's [MCP servers](/pipelines/mcp-tools/), one row per file in `mcp/`, each with
its description and how many nodes name its tools (*Team Slack · used by 3 nodes*, or *used by no node*). A server
file that has a problem is red and says *has a problem*. **+ Add server** under the rows adds one (see
[MCP servers in the builder](/pipelines/mcp-tools/#mcp-servers-in-the-builder)). Clicking a row opens the server's page.

A code repository's list groups the pipelines under each linked pipeline repository you can read, *From owner/name*,
and ends with *Linked:* and their names (see
[Pipeline repositories you link](/pipelines/anorak/#pipeline-repositories-you-link)). Linked repositories you can't read are only counted,
and their pipelines aren't listed.

Every page you open from a code repository's list (a node, a node file, a last run) stays on the code repository, with
`ci=` naming the pipeline repository: the pipeline repository's own pages are still there too. Unsaved changes belong
to the pipeline repository, so changes started on one page carry on in the other. You edit with your own rights in the
pipeline repository (see [Pipelines from linked repositories](/pipelines/#pipelines-from-linked-repositories)).

When a linked pipeline repository has no pipelines yet, the list shows *Build this repo's first pipeline*, with
**+ New pipeline** and, for people who can run the repository's agents, **Ask an agent to write one**, which opens Home's
prompt box with the request filled in. The list says *None yet* under it. **Create** in the New pipeline dialog adds
the file and opens the builder on it; cancelling makes nothing. People who can't change it see *No pipelines
yet*. With nothing linked, the tab offers **Make one**, **Link one you have** and **Use a single shared pipeline**
instead. See [Your first pipeline](/pipelines/anorak/#your-first-pipeline).

## Test a node

**▶ Test this node** runs only this node again, with the input it had in the run its **Last run** panel shows (the
file's last run, or the one **Show last run** opened), like n8n's pinned data:

- **What's pinned:** what the jobs it needs returned and its `inputs.*`, as that run gave them, and the run's commit
  and event. The nodes it needs don't run again. Pick a run where the node ran, and one that has every node it needs
  now.
- **What runs:** the node as the page shows it, your unsaved changes included, also those in the node files it uses.
  Its `if:` is left out, so a test always runs it.
- **As whom:** as you, in the run's code repository, with that repository's runners and secrets. A test of a fork's
  run gets no secrets and a read-only token, as the run did.
- **Who can:** someone who may [▶ Run now](/pipelines/starts/#run-now) the run's pipeline and read that
  repository's Actions. Testing unsaved changes also takes keeping unsaved changes in the pipeline repository when the page
  shows the live version, and changing its code on that branch on any other branch.
- **What it leaves:** an Actions run in the code repository titled *Test of node · pinned from run #N*. It posts no
  status, isn't one of the pipeline's runs, and the run it's pinned from doesn't change. It can't be re-run: click
  **▶ Test this node** again.

The page then shows the test in the panel, live: **Test** · *pinned from #N*, its status, **Input** (what was pinned),
**Output**, **Transcript** for an agent node and **Log**, with **Open the run** and **Show run #N**, which goes back to
the run. Only you see your tests here. A new test of the node stops your one still running. Approval nodes and
workflow nodes can't be tested: an approval waits for people, and a workflow node's file has its own nodes to test.
The REST API starts a test too, of the node as a branch, tag or commit has it (never unsaved changes), with the same
checks: `POST /api/v1/repos/<owner>/<repo>/pipelines/node-tests` on the repository holding the file, with `ref_type`,
`ref`, `commit` (optional: the commit you read, refused once the ref moved), `file`, `node`, `run` (the run it's pinned
from: a pipeline run, or for a workflow file its Actions run), and `kind` `upto` with `step` (1 is the first) to run up
to a step. `GET .../pipelines/node-tests/<id>` reads one of your tests: its status, its jobs and the failed jobs' last
log lines.
Jobs of [workflow files](/pipelines/workflows/#test-a-job) can be tested too.

**Run up to this step**, in a job step's form and its **⋯** menu, is the same test of the job that stops after that step: the steps
before it and the step itself run, the ones after it don't. The panel shows it as **Test up to step N**. It takes the
same input, rights and rules as **▶ Test this node**, and is off for the same reasons.

## Propose changes

On branches other than the live version, and for workflow files, nothing is saved as you make changes:
**Propose changes** turns all of them, in every file you changed, into one commit, in a new pull request or, on the
branch of an open pull request, added to that pull request.
It first checks each file. If one has errors, they show on their fields, and errors on other nodes
or files are listed above the bar with links to them; fix them first. A new file needs at least one node. If someone
changed a file on the branch since your changes started, or made a file where yours is new, the page says which:
**Discard and reload** drops that file's changes and shows it as it is now.

The dialog suggests a **New branch** and a **Pull request title** (a [Conventional
Commits](https://www.conventionalcommits.org/) title naming the node and what changed, `ci(deploy): add deploy.yaml`
for a new file, `ci(nodes): update security-review` for a node file, `ci(mcp): add slack` for an MCP server, or the
files changed), both yours to change. It shows each file's changes as a diff, a new file marked
*new file*, a renamed one *renamed from* its old path and a deleted one *deleted*, and which repositories' uses pick
them up, as `owner/repo › name` (for a renamed or deleted file, the ones that name it and need changing after the
merge): a use following the branch takes them on its next run after the merge, a use pinned to a tag keeps the old file
until it moves to a newer tag, and a use following the newest release takes them from the next tag made after the
merge. Added to the branch's own pull request, they need no merge first: a use following that branch takes them on its
next run, and a newest-release use from the next tag made after you add them. If other people hold [Run as
OKs](/pipelines/nodes/#who-an-agent-node-runs-as) in the pipeline repository, it says how many your push clears. For a
node file or an MCP server, it lists the nodes that use it and the repositories that run their files.

A changed, renamed or deleted node file is checked against every pipeline file that uses it, as it is with your changes
on top: what the change breaks there, such as an input a step sets that the node file no longer has, is listed on that
file, so fix the file in the same changes or keep the input. A changed MCP server file is checked the same way against
every pipeline and node file naming its tools, and removing one is refused while a file outside your changes still
names its tools.

**Open pull request** creates the branch from the one you're on, with one commit by you holding just your changes to
every file, and opens the pull request into that branch. The page then links to the pull request and your changes are cleared.
It needs pull requests turned on in the pipeline repository, and protected branch rules apply to the new branch as to any
push.

When the branch you're on is the head of an open pull request in the pipeline repository (any branch but the default one), the
dialog opens on **Add to #N** with that pull request's title, and **Open a new pull request** is the other choice. Adding
puts your changes onto the branch as one commit by you, with the suggested title as its **Commit message** (yours to
change), so the pull request shows one more commit and no second pull request is made. If protected branch rules keep
you from pushing to the branch, **Add to #N** is greyed out with the reason. If the pull request was closed or merged
meanwhile, the dialog says so and waits for you to pick **Open a new pull request**. If someone pushed to the branch
while your commit was being written, nothing is added: **Add to pull request** again checks your changes against the
branch as it is now. Afterwards the page reloads to show the branch with your commit and links to the pull request.

For a code repository's own [workflow files](/pipelines/workflows/#edit-a-workflow), a branch that heads no open pull
request also offers **Save to `<branch>`**, and the dialog opens on it when you may use it: your changes go onto the
branch as one commit by you, with the suggested title as its **Commit message**, and no pull request is made. It's
greyed out, with the reason, when the branch's protection rule asks for approvals or status checks before changes land,
or keeps you from pushing the files; the rule is checked again as you save. If someone pushed to the branch meanwhile,
nothing is saved: **Save** again checks your changes against the branch as it is now. Afterwards the page reloads to show
the branch with your commit and links to it. Pipeline repositories don't offer it: their default branch is the live
version, which [Save](#save-your-changes) puts changes into.

### Propose from a fork

If you can read the repository but not change its code, you still edit on a branch, and the bar says *Your changes go
through your fork `you/repo`* (or that one is made in your account when you propose). **Propose changes** runs the same
checks; the dialog has the **New branch** and **Pull request title** but no **Add to #N**, and says which fork the pull
request comes from. **Open pull request** makes your fork of the repository if you have none yet (always in your own
account, private when the repository is, as Gitea's **Fork** does), creates the new branch there from exactly the
commit your changes were checked against, adds one commit by you with your changes, and opens the pull request from it
into the branch you were on. It's reviewed and merged as any pull request from a fork, under the branch's protection
rules; any Run as OKs it clears go when it's merged. If the branch name is taken in your fork, pick another. If
something fails after the branch was made, the branch is removed again unless it moved on meanwhile or an open pull
request uses it, and the message then names it; the fork stays.

The page stays read-only, saying why, when you can't propose through a fork: pull requests are off in the repository,
its owner blocked you, your fork of it is archived or a mirror, or you have as many repositories as you may and no
fork yet. The same works for a code repository's own [workflow files](/pipelines/workflows/#edit-a-workflow).
