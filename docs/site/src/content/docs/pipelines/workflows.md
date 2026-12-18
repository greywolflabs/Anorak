---
title: Traditional pipelines
head:
  - tag: title
    content: "Traditional pipelines: Gitea Actions workflows | Anorak"
description: Gitea Actions workflow files kept in the code, how to list, edit, run and test them in the Pipelines tab, and how an agent moves them into Anorak pipelines.
sidebar:
  label: Workflows in the code
---

Traditional pipelines are Gitea Actions workflow files kept in the code repository itself, in `.gitea/workflows/` or
`.github/workflows/`, as in Gitea or GitHub. They run on the repository's own events, from whichever branch they're on,
and change like the rest of the code: a commit, usually through a pull request. A repository imported from GitHub or
another Gitea brings its workflow files along, and they keep running.

A workflow runs on the repository's own events, with no one to act for, so it can't have Anorak's agent, prompt,
approval or tool nodes. Those go in [Anorak pipelines](/pipelines/anorak/), and an agent can
[move your workflows](#move-them-to-anorak-pipelines) there for you.

## The list

**Workflows in the code**, the last part of a code repository's **Pipelines** list, shows the repository's workflow
files, each with a dot for its last run, its folder and the events of its `on:`, or *disabled*. A file that can't be
read as a workflow says so. The list has its own branch or tag picker. On a
[pipeline repository](/pipelines/repositories/) it follows the picker of the pipeline files and lists only its `self-`
workflows (see [Make a pipeline repository](/pipelines/repositories/#make-a-pipeline-repository)).

Click a file to open it as a graph, in the same editor as pipeline files (**YAML** shows the file as text). Above it:

- **✎ Edit as text** opens the file in Gitea's text editor, on the branch shown, for people who can change the code.
- **▶ Run** opens the form that runs a workflow with `workflow_dispatch` in its `on:`, starting on the branch shown.
  It's greyed, saying why, for a workflow without `workflow_dispatch` or a disabled one.
- **⋯** has **Disable workflow** (or **Enable workflow**) for repository admins, which applies on every branch, and
  **Create status badge**.

**Last run** under the name links to the workflow's newest run, and **All runs of this file** opens Runs showing only
that file's runs. **+ New workflow** under the list opens the editor with a new file in the workflows folder.
Viewing a workflow file in the code view shows **Open in pipeline editor**, which opens it here on the same branch.

People who can read the repository's Actions also get **View latest run** above a workflow's graph, which opens the
workflow's newest run on its own page. While that run is still going, the graph draws it instead, as the file was at the
run's commit, each card with its job's status and time, updating live; **Hide run** goes back. **Show on graph** in Runs, or
**Open in Pipelines** on a run's page, opens the workflow with that run drawn the same way. Clicking a card on a drawn run
opens that job's page with the run in its **Last run** panel.

## Edit a workflow

If you can change the repository's code and the list shows a branch, you edit a workflow on its graph as you
[build an Anorak pipeline](/pipelines/build/#build-on-the-canvas): add and wire nodes, and click a card to edit its job
on [its own page](/pipelines/build/#edit-a-node). A workflow file has no right side, so **+ Add node** at the bottom
right of its graph lists the nodes instead. It offers **Job** and **Workflow**, which calls another file in the workflows
folder that has `on: workflow_call`. Agent, Prompt, Approval and Tool are greyed. For repository admins, the note under
the menu ends with **Move this repo's workflows to pipelines** (see
[Move them to Anorak pipelines](#move-them-to-anorak-pipelines)).

Nothing is saved as you make changes. **Propose changes** saves them to **this** repository, the one that holds the
file. If you can change the code and the branch you're on heads no open pull request, the dialog offers **Save to
`main`** (or that branch): one commit by you, straight onto it, with no pull request. It opens on that choice unless the
branch's protection rule asks for approvals or status checks, or doesn't let you push the file: then **Save to** is
greyed out with the reason. The other choice is one commit on a new branch (named `workflow/…`) and a pull request, or,
on the branch of an open pull request, a commit added to it (see [Propose changes](/pipelines/build/#propose-changes)).
With pull requests turned off in the repository, **Save to** is the only choice. People who can read the code but not
change it propose [through their fork](/pipelines/build/#propose-from-a-fork). Renaming and deleting a workflow stays in
the code view, and a file the graph can't be drawn from opens with what's wrong with it.

## What starts a workflow

A workflow's graph starts with a **Starts on** card: what its `on:` says, such as *Push: main · Pull request*. Click it
to see its page, where you can change it on a branch: one card per event (**Push**, **Pull request**, **Pull request
review**, **Branch or tag created**, **Branch or tag deleted**, **Run by hand**, **Schedule**, **Release**, **Package
published or deleted**, **Issue activity**, **Comment** and **Webhook**) with its branches, tags, paths, activity types
or crons, each a list you add to and remove from (an empty list means what it says, such as *any branch*). A workflow's
`on: workflow_run` is kept as written.

**Run by hand** has the inputs **▶ Run** asks for: a name, a type (string, boolean, choice with its options, number or
environment), whether it's required and its default. **Add an event** adds one, and **×** on a card removes it (a
workflow keeps at least one). What the page doesn't edit, such as other events, `branches-ignore` or `workflow_call`, is
listed under **Kept as written** and stays in the file exactly as it is; **Edit in YAML** edits the whole file as text.
The changes join the same unsaved changes as the graph, and go in with **Propose changes**.

## Test a job

A workflow's jobs can be tested on their own as an Anorak pipeline's nodes are (see
[Test a node](/pipelines/build/#test-a-node)), pinned to the workflow run their **Last run** panel shows: the run's
commit, event and inputs, and what the jobs it needs gave. It runs as you in the repository, and takes changing its code
**and** running its Actions, which is what it takes to push an edited workflow and run it anyway. A test of a fork's pull
request run gets no secrets and a read-only token, as that run did.

## Move them to Anorak pipelines

To have a repository's workflows in the pipeline builder, with Try first, Save, history and agent steps, an agent can move them
into [Anorak pipelines](/pipelines/anorak/) for you. Repository admins of a code repository with workflow files see on
**Pipelines**: on the [first-pipeline page](/pipelines/anorak/#your-first-pipeline), *N workflows already run from the
code* with **Move them to pipelines** and **Not now**, or else a smaller one at the top of **Workflows in the code**,
whose button opens the whole card, *N workflows found in `.github/workflows`* with the files' names, above the open
pipeline. The files move into a [pipeline repository this repository links](/pipelines/shared/#links):

- with one you can change, the button says **Move them to** *owner/name*;
- with several, **Move into** lets you pick one first;
- with none, the card says so, with **Make one** (a new repository of type Pipeline) and **Link one** (this repository's
  **Settings → Pipelines**); link it, then come back;
- when the ones linked are ones you can't change, it says so: link one you can change, or ask someone who can.

When the pipeline repository is also linked to other repositories, the card says so: the moved pipelines start there
too, like every pipeline of a linked repository, and each of those repositories can switch them off on the pipeline's
[Starts on](/pipelines/starts/) page. Moving them into a pipeline repository of their own keeps them to this
repository. **Move them to pipelines** starts a Work task in the repository with your default agent and opens it. With
no agent host, no agent signed in for you, or if you can't run the repository's agents, the card says so instead, with
a link to fix it. While the task is open, the card links to it rather than starting another.

The task's first message tells the agent the files, their events and the runner labels here, and how a pipeline run
differs from a workflow run. The agent then:

1. writes one pipeline file per workflow on [a branch of its own](/pipelines/build/#an-agents-draft) in the pipeline
   repository, under a folder named after this repository, with the workflow's events in its `on:`
   ([what starts it](/pipelines/starts/#in-the-file); a workflow disabled in Actions gets none), shows you the
   change's card, and applies it: under Ask me, each step waits for you to approve a card in the chat. Applying is
   yours, as **Apply** on its card is: when the pipeline repository asks for a review first, the agent asks you to use
   **Apply** on the card and carries on once it's live;
2. checks that applying made each moved pipeline's start rule here, turned off for now, since that change was the move
   task's;
3. removes the moved workflow files in this repository and asks you to open the task's pull request and merge it.
   When that pull request merges, Anorak turns those pipelines on (as the task's driver, or as whoever merged it if the
   driver may no longer turn pipelines on or off), so the moved workflows stop and the pipelines start at the same
   commit: nothing runs twice and no push goes without CI. A pipeline you turned on or off yourself in between is left
   as it is;
4. ends with a table of what moved and what didn't carry over: secrets and variables to add under
   **Settings → Actions** (their values can't be copied), `runs-on` labels no runner here has (such as `ubuntu-latest`),
   calls to other repositories' workflows, workflows that stayed and why, anything it changed by judgment, and, when
   the pipeline repository is linked to other repositories too, that the moved pipelines start there as well.

A workflow with events Anorak pipelines don't have (such as `watch` or `pull_request_target`) stays in the repository.
In a pipeline run, `actions/checkout` still checks out this repository and a step's local action (`uses: ./path`) is
read from that checkout, but `github.event_name` reads `workflow_call`, so the agent rewrites conditions on it and says
so. Actions waits for other workflows by their `name:` and Anorak for pipelines, and Actions has no Drive event, so a
moved workflow brings neither `on: workflow_run` nor `on: drive`.

The card goes away once the default branch has no workflow files left, or when you click **Dismiss** (**Not now**),
which hides it for the whole repository; the link under a workflow's **+ Add node** still shows it. When importing a
repository, untick **Offer to move workflows to pipelines** to start with the card dismissed.
