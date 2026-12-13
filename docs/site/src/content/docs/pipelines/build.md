---
title: Build and edit
head:
  - tag: title
    content: "Build CI pipelines on a canvas | Anorak"
description: Build a pipeline on the canvas, save it as a draft, try it, promote it, roll it back, and test its nodes.
---

Everything about building and changing a pipeline, in the order you meet it: the canvas, its files and nodes, your
draft, trying and promoting it, who may do what, its history, and the reference parts after that.

## Build on the canvas

If you can change the repository's code, the graph is where you build the pipeline: on production, where your first
change starts [your draft](#your-draft), or on your draft. The same goes for a shared pipeline repository whose code you
can change:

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

Changes on the canvas join the same unsaved changes as the node pages, with the same bar above the graph, and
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

In the repository's own store, the dialog also asks **What starts it?**: **Pushes and pull requests** (picked
at first: a push to the repository's default branch, and pull requests opened, pushed to or reopened), **A schedule**
(every night at 02:00), **A new issue**, **Only by hand** or **Nothing yet**. The answer is written into the new file's
`on:` ([what starts it](/pipelines/starts/#in-the-file)), which you can change afterwards, and goes live when you
promote. A copy keeps the copied file's `on:`, and node and server files aren't asked. In a shared pipeline
repository, nothing runs a new file until a code repository [uses it](/pipelines/shared/#use-a-shared-pipeline), another file calls it, or it
[runs in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository).

Renaming a file changes the `uses:` of every workflow node that calls it, in the same changes. Deleting a file is
refused while another file calls it: the dialog names the file and node, so remove that node first. A file that can't
be read as a pipeline file but mentions the path refuses both, since it may call it. A pipeline of the store keeps its
start rule, runs and history when it's renamed, since the file carries them. Renaming or deleting a file that other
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

Clicking a card opens the node's page, at `/{owner}/{repo}/pipelines/{file}/{node}`: on the code repository for its
store's pipelines, on the pipeline repository for a shared one. If you can change the code and the page shows
production, your draft or a branch, its cards are a form:

- **Runs after** lists the nodes it needs. **×** removes one; **+ Add** offers the nodes that don't already need this
  one, so no loop can form.
- **Only if** shows the node's `if:` as rows: an earlier node's output, then equals, is not or contains, then a value;
  or an earlier node, then failed, succeeded or finished. Rows on how a node ended write
  `${{ !cancelled() && needs.<node>.result == 'failure' }}` and so on, so the node still runs after a failure, but not
  after a cancel. A condition the rows can't show, such as `failure()`, stays as it is and is changed in YAML. Picking
  a node that isn't in Runs after adds it there.
- A job's card has **Runs on** (the labels of the runners that can take the pipeline repository's jobs, and the
  [runner template](/pipelines/runs/#runners) that takes the job's labels) and **Timeout** in minutes. Each step is a card: drag the handle (or press Alt+↑ / Alt+↓ on it) to move it, the switch turns it off with
  `if: false`, and **⋯** duplicates, disables or deletes it. Click a step's name or command to change it. A step that uses an
  action shows fields for the inputs it sets and the ones the action requires; **+ Input** adds any other input the
  action declares in its `action.yml` (read from GitHub, this instance or the pipeline repository, as your Anorak's
  `DEFAULT_ACTIONS_URL` says). Clearing a field goes back to the action's default. **+ Add step** runs a command or uses an action.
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

Each change shows the bar at the top, under the node's name: *N unsaved changes* (*in M files* once more than one file changed),
**Discard** and, in a pipeline repository you can change, **Save draft** (see [Your draft](#your-draft)); on other
branches and for workflow files, **Propose changes**. Changes touch only the lines they're about; comments and the
order of the file stay. They stay in your browser tab, across the files and nodes, until you save, discard or
propose them; Discard drops all of them, and closing the tab or leaving the Pipelines tab with unsaved changes asks
first. People who can read the code but not change it edit the same way and propose [through a
fork](#propose-from-a-fork); signed-out visitors, people who can't fork it, archived repositories and pages of a tag or
commit show the same form read-only, in an amber **Read-only** box that says why. On a tag or commit, its button opens
the node where you can change it: **Edit in your draft** when you have one, else **Edit the current version**, on the
default branch. A node opened from one of [your draft runs](#try-a-draft) that you've changed in your draft since shows
the version that ran, saying *This is mine as it ran in draft run #14. You've changed it in your draft since.*
**← Back to draft** beside **Production / Your draft** (**← Back to pipeline** on production or a branch) goes back to
the pipeline's graph, as the file name at the top left does; the **Starts on** page has it too. **▶ Test this node** runs the node on its own: see below.

## Your draft

In a pipeline repository whose code you can change (a repository's own store, or a shared pipeline repository), your
changes go into a draft kept on the server, one per person, so they survive a closed tab and wait for you on another
device. Nobody else sees your draft on their pages.

- **Save draft** in the bar above the graph saves all your unsaved changes, in every file you changed, in one click.
  The first save makes your draft from production as it is then; each save is one commit by you. A draft may be
  unfinished: a node with a missing field or a wire to nothing saves, and the page lists its problems.
  Saving starts nothing and leaves every [Run as OK](/pipelines/nodes/#who-an-agent-node-runs-as) where it is.
- With a draft, the Pipelines tab opens on it. **Production / Your draft** above the graph switches which one the page
  shows. Editing on Production goes into your draft: the page switches to Your draft with your change. A file your
  draft already changes is read-only on Production, with **Open your draft** (**Edit in your draft** on a node's page).
  Someone else's draft, opened from its
  address, is read-only.
- The bar says where you are: *N unsaved changes* with **Discard**, [**▶ Save and try**](#try-a-draft) and **Save draft**
  while you edit; *Draft · saved 1 minute ago · N changes not in production* with [**▶ Try draft**](#try-a-draft),
  **Discard draft** and [**Promote to production**](#promote-to-production) once saved ([**Ask to promote**](#ask-to-promote) if you can save drafts but not promote); *In production · version 7 ·
  promoted 2 hours ago by* whoever last changed production (*by you* when that's you, *Claude for TJ* for an agent's
  change TJ merged) with [**History**](#history-and-roll-back) when you have no draft.
- The graph marks what isn't in production yet, your unsaved changes included: *changed* (amber) on a node whose
  content differs, *new* (green) on a node production doesn't have, and a chip above the graph such as *1 node
  removed: lint* naming the nodes your draft removes. Moving a card is a change but gets no mark, and a file that's new
  as a whole has no marks on its nodes. A change counts once per marked or removed node, and once per new, removed or
  renamed file, node file or MCP server file.
- While you have a draft, the list tags each pipeline: *draft* on one your draft changes, *new draft* on one only your
  draft has (also listed on Production, opening your draft), *live* on one your draft leaves alone. On Your draft, a
  pipeline your draft removes stays listed, struck through, *removed in draft*; on Production it's tagged so. These
  are measured from where your draft left production, so changes others promoted since never show as yours.
- **Discard draft** asks first and says which files' changes will be lost (and that its open pull request closes),
  then removes your draft and shows production.
- When someone promoted changes to production since your draft started, the bar says *Production changed since you
  started* with **Update draft**, which brings production's changes into your draft as one commit (save or discard
  your unsaved changes first). Where you both changed the same file in ways that can't be combined, a dialog lists those
  files and you pick **Keep mine** or **Use production's** for each; there's no line-by-line merge in the browser.
  Changes git can't name a file for refuse with a note to copy what you need and start a new draft.
- If your draft changed after the page opened (in another tab, on your phone, or a push), the page says which file:
  **Discard and reload** drops your unsaved changes to it. Saving from production when you already saved a draft
  elsewhere says so, with **Open your draft**.

Underneath, your draft is the branch `drafts/<your user ID>` in the pipeline repository.

## Try a draft

**▶ Try draft** in the bar above the graph runs the whole pipeline as your saved draft has it, once, on a branch, tag
or open pull request of the code repository, before anything goes live. It's how a feature branch that needs a new
build step gets checked with it, and how a new pipeline gets checked before its first promote. With unsaved changes
the button reads **▶ Save and try**: it saves them to your draft first.

- **The dialog:** **Pipeline** when your draft changes more than one (the page's pipeline first), **Run in** for a
  [shared pipeline repository](/pipelines/repositories/) (the repositories that use it), **Run it on** (a branch, the default
  first, a tag, or an open pull request between branches of the repository; a fork's can't be picked), the pipeline's
  inputs, and **Try**. The page then draws the run live on the graph you edit, with the chip *Draft run #14 · on
  feature/x*: you can keep changing the draft while it runs (see [run results](#the-list-and-the-graph)).
- **Your draft runs:** on [Your draft](#your-draft), **Details** lists your tries of the pipeline from that draft in
  place of production's last run, and keeps them after a reload: the newest on top with its nodes, then up to five
  **Earlier tries**, each with its result, what it ran on and when. **Show** puts one on the graph and on top of the
  card. A node's page on your draft shows the newest try under **Last run**. Production's **Last run** never lists
  them.

  ![Your draft runs in Details on Your draft: draft run #14 with its nodes, and two earlier tries with Show](../../../assets/pipelines-draft-runs.png)
- **As whom:** as you, with the code repository's runners and secrets, as a run by hand gets. Agent nodes act as you
  and never with anyone's [Run as OK](/pipelines/nodes/#who-an-agent-node-runs-as); a node whose `when-no-starter:` names someone else
  fails with *A draft run acts only as you, and this node is set to act as them*. Approval nodes wait for their
  approvers as usual, and the approval card says it's a draft run.
- **What the steps see:** a run by hand with the pipeline's inputs, or on a pull request, that pull request's details,
  as a real run on it would.
- **It changes nothing in production:** it posts no status, isn't the pipeline's last run, doesn't count in the dots
  or in what started the pipeline, and never cancels or is cancelled by real runs (also through Actions
  `concurrency:` groups). **Runs** lists it tagged *draft run*, with **Show on graph**. It can be cancelled and opened
  like any run, but not re-run: click **▶ Try draft** again. A new try of the same pipeline from the same draft stops
  your earlier one still running.
- **Who can:** someone who can save drafts in the pipeline repository and change the code and run the Actions of the
  repository it runs in: what it takes to push a workflow file and run it with that repository's secrets anyway. A
  pipeline needs no start rule to be tried. An [agent's draft](#an-agents-draft) can be tried the same way, by you or by
  the agent after you approve its card.

## Promote to production

**Promote to production** on a saved draft puts it live in one click. The dialog shows each pipeline it changes, as
*build · 2 changes* with a diff (other files by their path, tagged *new file*, *renamed from* or *deleted*), says *Goes
live now.*, says what changes in what starts each pipeline of a repository's own store (*Starts on: adds Pull request*,
or for a new one *Starts on: Push: main · Pull request*, and *The next push to main runs it.* when a push to the
repository's default branch starts it), lists the other repositories that run each file, as `owner/repo › name`, how many [Run as OKs](/pipelines/nodes/#who-an-agent-node-runs-as) other people
hold that promoting clears, and for a node file or MCP server the nodes that use it. **Note for the history
(optional)** becomes the version's title; left empty, the suggested title below is used. **Promote** checks the whole
draft (problems show on their fields and are listed with links, and nothing is promoted
until they're fixed; a new pipeline needs at least one node; a start rule that can't be read, or whose status another
pipeline of the repository already posts, is a problem too), then the page shows production with *In production ·
promoted just now by you*.

- If production changed since your draft started, Promote asks you to **Update draft** first.
- If your draft changed after the dialog opened (another tab or device), nothing is promoted and the page reloads it.
- When [**Before changes go live**](#who-can-do-what) asks for approvals, the dialog says *Production needs
  1 approval before changes go live.* and has **Ask**: pick people or teams who can promote (**+ Person or team**).
  **Ask for review** opens the pull request, asks them, and sets it to merge by itself as you once it's approved: nobody
  has to click again. Until then the bar reads *Waiting for sam's review* with **Open review** (the pull request, where
  they approve) and **Take back**, which closes the pull request and keeps your draft. If they ask for changes it reads
  *sam asked for changes*. Saving your draft again while it waits is fine: the changes join the review, and approvals
  given for the older version no longer count.
- If something else in the pipeline repository stops the merge, such as a required status check or a branch rule set
  by hand, the pull request is set to merge by itself once that clears, and the bar says what it waits for in the
  repository's own words, with **Open review**. If you couldn't merge it even then (no permission, conflicts), the
  dialog says why and links to the pull request, which stays open.
- Who may promote is set per repository: its admins, or everyone who can change its code (see
  [Who can do what](#who-can-do-what)). In a shared pipeline repository, everyone who can change its code may.

Underneath, Promote opens a pull request from your draft into production, titled with your note, and merges it at once as you. It's squash-merged, so one promote is one commit on production;
if the repository has squash merges turned off, its usual merge style is used. The pull request stays as the record.
The merge is the push to production: your own Run as OKs move to the new commit and other people's clear. Afterwards
your draft is gone (its branch is removed) and your next save starts a new one. Merging your draft's pull request on
its own page in the pipeline repository does the same, and removes the draft branch too, unless you saved again
meanwhile.

## Ask to promote

If you can save drafts but not promote, the saved draft's button is **Ask to promote**. It runs the same checks and
opens the same dialog as a promote that needs a review: *Only people who can promote put changes live: ask one of
them.* (or how many approvals production needs), **Ask** with the people and teams who can promote, the note, and
**Ask to promote**. Your draft's pull request opens and they're asked; nothing goes live by itself. The bar then reads
*Waiting for sam's review* with **Open review** and **Take back**, and saving again adds to it.

People who can promote see a line above the Pipelines page: *sam asks to promote 2 changes* · **Review**. **Review**
opens sam's draft on the graph, read-only, where the bar reads *sam asks to promote* · **Open review** · **Promote**.
**Promote** there opens the Promote dialog for sam's draft; it approves it as you when production asks for an approval,
and puts it live (or, when more approvals are needed, sets it to go live once they come in). The pull request in the
pipeline repository has **View on the graph** beside its branch names, which opens the same page. Merging it on its own
page is the same as Promote.

## Who can do what

Access to a repository's pipelines follows the repository, so there's nothing to set up: whoever works on the
repository works on its pipelines, also through a team that was never given the store. On the repository's **Settings → Pipelines**, **Drafts and promote** says who can do what in the store: **Who can save drafts** is always *Everyone who can
change this repo's code*, and **Who can promote** is *Repository admins* (the default) or *Everyone who can change the
code*. A repository admin changes it with **Update settings**. In a shared pipeline
repository, everyone who can change its code saves drafts and promotes.

| On the repository, you… | In its store, you can… |
|---|---|
| can read the code | read it: see its pipelines, clone it, read its pull requests |
| can change the code | also save your own draft and push your agent tasks' pipeline branches, and [ask to promote](#ask-to-promote) your draft |
| can change the code, and **Who can promote** is *Everyone who can change the code* | also promote |
| are an admin | do everything: promote (change the store's production branch, or merge into it) and change its settings |
| own it, or are a site administrator | as on any repository |

- Your draft is the branch `drafts/<your user ID>`, which [**Save draft**](#your-draft) writes. You can also push to it
  with git, edit it in the web editor and delete it. Someone who can save drafts can't push to production, to another person's draft,
  to any other branch or to a tag, nor merge a pull request or remove other people's Run as OKs on production.
- An agent working for you gets the same: its task's pipeline branch is [its draft](#an-agents-draft),
  yours while you drive the task, and passes to whoever the task is handed to.
- Someone who can only read can still suggest a change through their own fork.
- **Before changes go live**, in the same card on the repository's **Settings → Pipelines** (and on a shared pipeline
  repository's own **Settings → Pipelines**), is *No review needed* (the default), *1 approval* or *2 approvals*. With
  a review, [Promote](#promote-to-production) asks for one first, only approvals from people who can promote count,
  nobody pushes straight to production, and saving the draft again cancels earlier approvals. It's kept as a
  protection rule on the store's production branch; if someone changed production's rules by hand in the store, the
  setting reads *Custom rules* with a link to them, and picking a value replaces the rule named after production while
  other rules stay. An agent asked to promote its draft meets the same rule: when a review is needed it leaves
  promoting to you, on the draft's card, which asks for the review.
- The store's **Settings → Collaborators** says *Access follows owner/name*, with a link, in place of its forms. Adding a
  collaborator or a team to a store, on the web or over the API, is refused.
- People the owner blocked, restricted users and anonymous visitors of a public repository get on its store exactly
  what they get on the repository.
- Deploy keys added to the store under its **Settings → Deploy Keys** keep working as set, also with write access: only
  admins can add them. A key added by someone who is no longer an admin stays until an admin removes it, so look there
  now and then.

## History and roll back

Every promote is a version. **History**, in the sub-menu of a repository's Pipelines tab (once it has pipelines) and of
a pipeline repository's, lists production's versions, newest first, 30 a page: its number (*v7*), its note, the
pipelines it changed, who promoted it (for a commit pushed by hand, its author) and when, and *reviewed by sam* when
someone approved it. An agent's change reads
*Claude for TJ*. The newest is tagged *in production*. **View** opens the Pipelines page on that version, read-only,
with *Version 4 · Add lint* and **Back to production** above the graph. The **⋯** menu of each row has **Export this
version**, which downloads that version as a .zip.

**Pipeline** beside the list shows one pipeline's versions. A pipeline's page says *In production: version 6* (the
newest version that changed it) among the chips above its graph, which opens History on that pipeline.

**Restore** on an older row puts production back to how it was at that version. With **Pipeline** set to one pipeline,
it puts back only that pipeline's file, its start rule included, and leaves the others at their newest. It opens the
Promote dialog: what will change in each file, with the diff and what changes in what starts it, and the note filled
with *Restore version 4*. **Restore** there is a promote: it makes a new version on top, so nothing is lost and a
restore can itself be restored. It runs the same checks, needs the same right, and follows **Before changes go live**:
when production asks for an approval, it asks the people you pick and goes live once they approve, and History says
*Your restore is waiting for review* with **Open review** and **Take back**. If you can save drafts but not promote,
the button is **Ask to restore**, which asks as [Ask to promote](#ask-to-promote) does; people who can promote see
*sam asks: Restore version 4* · **Review** above the Pipelines page, which opens its pull request to merge. One restore
waits at a time. Restoring one pipeline whose node files changed since may not pass the checks: History then says what's
wrong and offers **Restore everything to version 4**. If production changed while the dialog was open, nothing is
restored and the page shows production as it is now. Drafts are left as they are; one that's now behind says
*Production changed since you started*.

**Clone** opens a box with the clone address (HTTPS, and SSH when the server has it on) and **Copy**: the pipelines
are plain Actions files in a normal git repository, and pushing to it works too. **Open it as a repository →** opens
it. **Export .zip** downloads production as it is now. Anyone who can read the pipelines sees History, View, Clone and
Export.

Underneath, a version is a commit on the pipeline repository's default branch, following first parents, numbered from
the oldest (1). A promote makes exactly one. A push by hand makes one per commit, with the commit's first line as its
note; a merge counts once, as what it brought in. A restore commits the old files on the branch `restores/<your user ID>` and promotes
it like a draft (squash-merged, its pull request kept as the record).

## An agent's draft

An agent task that changes pipelines writes into a draft of its own, never into yours, so the agent's pushes and your
edits in the browser don't overwrite each other. The task's driver sees it here; nobody else does until a review is
asked for.

- **Production / Your draft** has one more choice per task of yours with a draft, named after the task, and a line
  above the graph says *Claude has a draft in Label new issues* with **Open**.
- On the task's draft the bar reads *Claude's draft in Label new issues · saved …*, linking to the task, with the same
  **▶ Try draft**, **Discard draft**, **Update draft** and **Promote to production** as your own. Your saves there go
  onto the task's draft, and the agent sees them on its branch.
- Promote works as for your own draft, and History names the agent (*Claude for TJ*). After a promote, or a
  discard, the agent's next pipeline change starts a new draft from production.
- If you can save drafts but not promote, Promote becomes **Ask to promote**, and the people you ask see *you ask to
  promote N changes* with **Review**, as for your own draft.

Underneath, a task's draft is its branch in the pipeline repository, named after the code repository and the task's
branch.

## The list and the graph

**Pipelines** on a code repository lists the pipelines of its own store, then **Shared** and **Workflows in the code**
(see [The Pipelines tab](/pipelines/#the-pipelines-tab)); on a pipeline repository it lists its own pipeline
files. Pipelines are listed by folder, with the files at the top first. YAML without
`jobs:`, such as a config file, isn't listed. The graph shows production, or your draft when you have one (see
[Your draft](#your-draft)). Filter the list, and click a file to see it as a graph: each job is a card, with an arrow from each job it needs and the condition from its
`if:` on that arrow. Cards sit where they were placed on the canvas (see [Build on the canvas](#build-on-the-canvas));
a file nobody placed is drawn top to bottom in the order its `needs:` sets. Chips under the file's name sum it up: who
starts it, its last run, the branch or tag and repository it's read from, and *Read-only* when you can't change it.
**Called by** in Details lists the other pipeline
files that call this one through a local `uses:`, such as `uses: ./team-a/deploy.yaml`. A workflow card can call any
pipeline file of the pipeline repository, or a file in its `.gitea/workflows/`, read at the same commit. Files in
`.gitea/workflows/` run ordinary CI jobs only: agent, prompt, approval and tool nodes, and calls to pipeline files, go
in pipeline files. On a shared pipeline repository, **Started by** in Details lists the repositories that use a file, each as
`owner/repo › name` with its events, linking to its page there. Under each file's name the list says what starts it: on
a code repository its start rule, such as *Push: main · Pull request*, *not started*, or *called by 2* when other
pipelines call it, and *running* or *waiting* while its last run is going; on a pipeline repository *runs here* and what
starts it, how many repositories use it, or *not used yet*.
Point at a file to see its description. **Last run** in Details
shows the file's newest run (*No runs yet.* before the first), with each node's status and time, and **Open run** opens
it; the dot next to each file shows that run's status: green succeeded, purple
running, amber waiting for approval, red failed or cancelled. **File** in Details names the file, the repository and
version it's read from, with **History** (on production or your draft the pipeline's
[versions](#history-and-roll-back), elsewhere the commits that changed it) and **Open in Code**. **▶ Run** opens the Run
form of the pipeline when you may run it by hand. **YAML** shows the file itself, and clicking a card opens that job on its own
page.

**Show last run** draws that run on the graph, as the file was at the run's own commit: each card gets its status
badge, and under its name how long it took, *running · 0:41*, or *not started*. **Hide run** goes back. Where you can
edit the file, the button reads **Show run results** (**Hide run results**) and puts the badges on the graph you edit,
which stays editable: a card you've changed since the run is tagged *edited since run*, as its result is about the old
version, and a card added since gets no status. A card with a status opens its node with that run; on your draft, one
you've changed since opens at the version that ran, read-only, with **Edit in your draft**. When that can't be told, as
for a workflow whose folder has moved since, it draws the version that ran instead. **Show on graph** under **Last
run** in Details does the same.

![Run results on the graph of Your draft while draft run #7 runs: build passed, test running, deploy tagged edited since run, notify added since without a status](../../../assets/pipelines-run-results.png)

A file whose last run is still going opens with it drawn and **Live · run #N** among the chips: the badges, the times and the nodes
in Details move as the jobs finish, until the run ends. A chip then says *Run #N · started 2 minutes ago* (on a code
repository, for its own runs) or *Run #N from owner/repo · 2 minutes ago* (on a pipeline repository). **Show on graph** on
[Runs](/pipelines/runs/) opens the file the same way with that run drawn, live too while it runs, and Details then shows that run. A card then opens that job's page with a **Last run** panel: its status and
time, one line per matrix job, and, if you can read the code repository's Actions, **Input** (the commit and what the
jobs it needs returned, as they recorded it), **Output** (what it returned) and **Log** (its last lines). An agent
node also has **Transcript**: the tools its agent called, what it said and what it returned, with a link to its task.
Clicking a card without the trace shows the same panel for the file's last run. While the node runs, the panel updates
by itself every 2 seconds, with *running for 1m12s* in its head (*Starting…* until the run's jobs exist), keeping the tab
you picked and following the end of the log. It leaves an approval card you're filling in alone, and stops once the node
is done.

![A node's page on Your draft while draft run #7 runs it: Last run #7 with running for 2m21s, its Input, and The log updates by itself while the node runs](../../../assets/pipelines-node-live.png)

Uses and runs come only from code repositories you can read, so the page never shows names, counts or statuses
from one you can't. On a code repository's tab they come only from that repository: **Last run**, the dots and
**▶ Run** leave other repositories that run the same file out. Renaming or deleting the file still warns of
every repository that uses it. A run stays in **Last run** after what started it is changed or removed. Debug runs don't count.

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

A code repository's list ends with *Stored in git · Clone · Export* for its store: **Clone** opens the same box as on
[History](#history-and-roll-back), and **Export** downloads production as a .zip (see
[The pipeline store](/pipelines/anorak/#the-pipeline-store)).

Every page you open from a code repository's list (a node, a node file, a last run) stays on the code repository:
the store's own pages open the code repository's. Unsaved changes belong to the store, so changes started on one page
carry on in the other.

When the code repository has no pipelines yet, the list shows *Build this repo's first pipeline*, with **+ New pipeline** and,
for people who can run the repository's agents, **Ask an agent to write one**, which opens Home's prompt box with the request
filled in. The list says *None yet* under **Pipelines**, with **+ New pipeline**, above the repository's own workflows.
**Create** in the New pipeline dialog makes the repository's
[pipeline store](/pipelines/anorak/#the-pipeline-store) and opens the builder on the new file; cancelling makes nothing.
People who can't change the code see *No pipelines yet*. If the store is one you can't read, the list's last line
names it. See [Your first pipeline](/pipelines/anorak/#your-first-pipeline).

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
- **Who can:** someone who may start [debug runs](/pipelines/starts/#manual-and-debug-runs) of the run's pipeline and read that
  repository's Actions. Testing unsaved changes also takes saving drafts in the pipeline repository when the page shows
  production or your draft, and changing its code on that branch on any other branch. On your draft the test reads
  your saved draft with your unsaved changes on top.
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

**Run up to here**, in a job step's **⋯** menu, is the same test of the job that stops after that step: the steps
before it and the step itself run, the ones after it don't. The panel shows it as **Test up to step N**. It takes the
same input, rights and rules as **▶ Test this node**, and is off for the same reasons.

## Propose changes

On branches other than production and your draft, and for workflow files, nothing is saved as you make changes:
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
