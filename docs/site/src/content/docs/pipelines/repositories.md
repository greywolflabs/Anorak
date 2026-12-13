---
title: Shared pipeline repositories
head:
  - tag: title
    content: "Shared pipeline repositories | Anorak"
description: Make a pipeline repository for pipelines several repositories share, build its pipelines, run one in the pipeline repository itself, share it with members' own repositories, and see who uses it.
sidebar:
  label: Make one
---

A pipeline several repositories run lives in a **pipeline repository** made for it. The pipeline repository keeps the
files, their drafts and their history, and is built and changed like a repository's own
[Anorak pipelines](/pipelines/anorak/). Each code repository that [uses one of its pipelines](/pipelines/shared/)
decides what starts it there and which versions it takes. A pipeline repository can also run its own pipelines, such as a
nightly clean-up of its issues.

## Make a pipeline repository

Pick **Pipeline repository** under **Repository type** when you create a repository, or turn on **Pipeline repository**
under an existing repository's **Settings → Pipelines**. A repository turned into a pipeline repository stops running
the shared pipelines it used itself. A pipeline repository:

- holds **pipeline files**: Gitea Actions workflow files in any folder you like, such as `team-a/build.yaml`,
  `go/test.yaml` or `build.yaml` at the top, each named by its path. Four kinds of folders are different: Gitea's
  workflow folders (`.gitea/workflows/` and `.github/workflows/`) hold workflows for the pipeline repository itself,
  `nodes/` holds [your own nodes](/pipelines/nodes/#your-own-nodes), `runners/` is kept for [runner templates](/runner-templates/),
  and `mcp/` lists the [MCP servers](/pipelines/mcp-tools/) tool nodes call.
- can be used by every repository with the same owner, and an organization's also by its members' own repositories
  when it [shares with them](#share-with-members-own-repositories).
- has [Used by](#used-by), listing the repositories that use its files.

A file's `on:` doesn't decide when it runs for a code repository; the repository that uses it does. When a repository
[uses it](/pipelines/shared/#use-a-shared-pipeline), the events start from the file's `on:` as a suggestion, Anorak's
own words included. A file's params are its `workflow_call` inputs, or its `on.workflow_dispatch.inputs` when it has no
`workflow_call`.

Of the pipeline repository's own workflows, only those meant for the pipeline repository itself run, and only they are
listed under its **Workflows in the code**: files in `.gitea/workflows/` or `.github/workflows/` whose names start with
`self-`, such as `self-lint.yml`. Since files in those folders run on the repository's own events, they can't hold
agent, prompt, approval or tool nodes, or call pipeline files. A pipeline file can call them like any workflow.

Agents working in a pipeline repository are told all this, and its **Pipelines** pages show a note about it until you
dismiss it.

## Build its pipelines

Everyone who can change a pipeline repository's code builds its pipelines as a repository's own:
[on the canvas](/pipelines/build/#build-on-the-canvas), in [a draft](/pipelines/build/#your-draft) you
[try](/pipelines/build/#try-a-draft) in one of the repositories that use it, then
[Promote to production](/pipelines/build/#promote-to-production), with [History](/pipelines/build/#history-and-roll-back)
and roll back. Everyone who can change its code saves drafts and promotes, and its own **Settings → Pipelines** has
**Before changes go live** to ask for an approval first (see [Who can do what](/pipelines/build/#who-can-do-what)).

A new file runs nowhere until a code repository [uses it](/pipelines/shared/#use-a-shared-pipeline), another file calls
it, or it [runs in its own repository](#run-a-pipeline-in-its-own-repository). Promote's dialog lists the other
repositories that run each file it changes, and renaming or deleting a file that other repositories use warns and names
the ones you can see: they name the file by its path, so once it's live point them at the new name, or stop using it.

![The Pipelines list of a shared pipeline repository, with release.yaml open as a graph](../../../assets/pipelines-tab.png)

In the list, a pipeline that runs here is tagged *live* and says *runs here* and what starts it; the others say how many
repositories use them, or *not used yet*. **Started by** in a file's Details lists the repositories that use it, each as
`owner/repo › name` with its events, linking to its page there. **Runs** lists its `self-` workflows' runs and the runs
of its pipeline files, tagged with the code repository that started them, only from code repositories you can read.

## Run a pipeline in its own repository

A pipeline in a pipeline repository can also run in that repository itself, with no code repository involved: a nightly
agent that tidies the repository's issues, or a pipeline that reacts to files dropped in its Drive. Open the pipeline in
the pipeline repository's **Pipelines** tab, then its **Starts on** card. The first card there, **Runs in this
repository**, is **Off** by default; pick **On**. When it's On, the card says how many other repositories also use the
pipeline: they keep starting their own runs. When it's Off, it links to the repositories that use it.

![The Runs in this repository card on a pipeline's Starts on page](../../../assets/pipelines-runs-here.png)

The switch writes one line in the file's `anorak:` block, beside its other start settings, which you can also write
yourself:

```yaml
on:
  schedule:
    - cron: "0 2 * * *"
  issues:
    types: [opened]
anorak:
  runs-here: true   # the events of on: also start it here; false when left out
```

- With `runs-here: true`, the events of its `on:` start it in the pipeline repository: a schedule on its default
  branch, an issue opened in it, a push to it, a file in its Drive, a release, a package, a pull request, run by hand,
  and every other event and filter [an Anorak pipeline](/pipelines/starts/#in-the-file) takes. Left out (or `false`),
  other repositories start it, and its `on:` is what they get suggested.
- The run works as a pipeline run anywhere: it checks out the pipeline repository, posts `anorak/<name>` on its commits
  when the event has one, uses its runners, secrets and variables, and agent, prompt and tool nodes follow the same
  [Run as](/pipelines/nodes/#who-an-agent-node-runs-as) rules. Its runs show on the pipeline repository's **Runs** page as its own,
  and its **On** switch, history and **Run** page work as for any pipeline (repository admins switch it, people who can
  change the code run it by hand).
- It can run here and be used by other repositories at the same time: each repository's run is its own, with its own
  status.
- Like the rest of the file it is part of your draft and goes live with
  [Promote](/pipelines/build/#promote-to-production), whose dialog says the pipeline starts or stops running
  here. Saving a draft, an agent's draft and Promote's own pull request start nothing; try a draft with
  [Try a draft](/pipelines/build/#try-a-draft).
- A pipeline that runs on pushes to its own repository is [guarded](/pipelines/nodes/#the-loop-guard) against starting
  itself in a loop, as one that writes to its code repository is.
- On a pipeline that runs here, the **On** switch at the top of its Starts on page turns it off or on at once, as for any
  pipeline.
- A repository's own [pipeline store](/pipelines/anorak/#the-pipeline-store) never shows the card, and `runs-here` does
  nothing there (its pipelines always run for its repository); the Starts on page shows a note saying so.

Agents working in a pipeline repository are told about `runs-here`, and their pipeline tools there (list, read, run and
runs, and turning one on or off) work on the pipelines that run there.

## Share with members' own repositories

An organization's pipeline repository can also be used from its members' own repositories, such as `tj/app` using
`org/ci`. A repository admin turns on **Members' own repos may use it** under its **Settings → Pipelines** (off by
default). A member's repository may then use it while one of the member's teams in the organization can read it: to
share with the backend team, give that team read access to the pipeline repository under the organization's
**Teams**. Being a collaborator on the pipeline repository, or the repository being public, doesn't count; teams do.

- Shared pipeline repositories show in **+ Use a shared pipeline** and **⋯ → Change pipeline** of the member's
  repositories after their own, in `GET .../pipelines/links` among those it may link, and to agents working there. Its
  [Used by](#used-by) lists these uses for people who can read the member's repository.
- A run belongs to the member's repository: it runs on that repository's runners, the member's own or the instance's,
  never the organization's, and gets that repository's and the member's Actions secrets, never the organization's.
- People who can read the member's repository see the pipeline repository's name and their runs' logs, but only people
  who can read the pipeline repository see a pipeline's graph.
- A pipeline repository owned by a person is never shared with other people, a repository's own
  [pipeline store](/pipelines/anorak/#the-pipeline-store) isn't shared (who may use it follows its code repository), and
  an organization's repositories use only their own organization's pipeline repositories.

When the member may no longer use it, because the setting was turned off, the member left the team or the organization,
or the team lost its read access, no new run of it starts (a run already queued finishes), and Anorak turns the member's
uses off and says why on their pages, with *Off* in the Pipelines list. Turning the setting off does it at once; a change
of teams shows within a few minutes. The uses, their settings and their activity stay: turn a use back on once access is
back, or change its pipeline or stop using it. Turning it on is refused while the member still can't use the pipeline
repository.

## Used by

A pipeline repository's pipelines are started by the code repositories that use them. Its **Pipelines → Used by**
lists those uses, read only, each as `owner/repo › name` with its pipeline file, whether it's on, and **Open**, which
opens [its page](/pipelines/shared/#a-shared-pipelines-page) in that code repository. The count beside **Used by** is how
many are listed. Only repositories you can read are listed, and nothing says how many others there are. With none yet,
the page says how a repository of the same owner uses one of its files: **Pipelines → + Use a shared pipeline** in that
repository, picking the pipeline repository and the file.

Its **Settings → Pipelines** lists the same repositories under **Used by**, and the tooltip on its header's **Pipeline
repository** label names them.
