---
title: Use a shared pipeline
head:
  - tag: title
    content: "Use a shared CI pipeline | Anorak"
description: Run a pipeline of a shared pipeline repository in a code repository, pick what starts it there, and choose how its new versions arrive.
sidebar:
  label: Use one
---

A code repository runs a pipeline of a [shared pipeline repository](/pipelines/repositories/) by using it: the pipeline
repository keeps the file, and the code repository decides what starts it, with which settings, and how new versions
reach it. Nothing is copied: each run reads the file from the pipeline repository.

## Use a shared pipeline

To use a pipeline of a shared pipeline repository, a repository admin clicks **+ Use a shared pipeline** under the code
repository's Pipelines list (or *Use a shared pipeline* on its first-pipeline page). It saves right away, with no draft
or promote, and lands on [its page](#a-shared-pipelines-page). The same pipeline can be used more than once, each with
its own name and settings, and each is its own line under **Shared**. The repository's own
[pipeline store](/pipelines/anorak/#the-pipeline-store) isn't offered: its pipelines say what starts them in their file.
The form asks:

### The pipeline it runs

- **Name** names the status it posts, such as `anorak/build`.
- **Pipeline repository** picks the pipeline repository, with the linked ones first (see [Links](#links)). When the code
  repository links exactly one, it's already picked. A repository of your own also lists the organization pipeline
  repositories [shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories)
  that one of your teams can read, after your own.
- **Version** picks which version of the pipeline repository runs:
  - **Production**: whatever the pipeline repository promotes, so every promote runs here next. To stay on one
    version, or to be asked before new ones run, pick that on [its page](#a-shared-pipelines-page) once it's saved.
  - **Tag**: a tag, picked from a list, newest release first.
  - **Newest tag**: a pattern such as `v*`. Each run takes the highest version among the matching tags, leaving out
    pre-releases, so a new release is picked up without changing anything here.

  A pipeline repository's other branches are people's drafts, so a use can't follow one.
- **Pipeline file** picks one of the pipeline repository's pipeline files, grouped by folder, by its path (past 200
  files, you type the path). A file that declares `on: workflow_call`, and not `workflow_dispatch`, runs as one Actions
  run: Actions runs its jobs by their `needs`, and its `workflow_call` inputs are its params. Each job sees the event that
  started it and its payload, in `github.event`, while `github.event_name` reads `workflow_call`, as in any called
  workflow. Any other file runs directly, with its `workflow_dispatch` inputs as params. Each use runs one file: to run
  several, call them from it with workflow nodes. Files in `.gitea/workflows/` and `nodes/` can't be picked.

### What starts it here

**Events** say what starts a run in this repository: the same events and filters as a pipeline's **Starts on** page,
each described under [Events](/pipelines/starts/#events). On a new use they're copied from the file's `on:` once
(see [Events copied from the file](/pipelines/starts/#patterns-and-events-copied-from-the-file)); check them,
then save.

### Other settings

- **Params** shows the inputs the file declares, with one value each for this use.
- **Enabled**: when it's off it's kept but doesn't run on events.
- **Cancel older runs**: a new automatic run cancels this use's older runs still going for the same branch, tag or
  pull request, whatever activity started either: a pull request opened with a label can run opened and then labeled,
  and the labeled run cancels the opened one. Issue activity runs, and comment runs on issues, never cancel or get
  cancelled: each is about its own issue.

![The Use a shared pipeline form, with the pipeline repository, its default branch, the picked pipeline file and its settings](../../../assets/pipelines-use-shared.png)

**Save** checks that the file exists and parses at the pipeline repository's current commit. If someone changed it since
you opened it, saving says so instead of overwriting their change. The same form opens from a shared pipeline's page with
**⋯ → Change pipeline**.

## A shared pipeline's page

Each pipeline a code repository uses from a shared pipeline repository has its own page in the code repository, at
`/pipelines/shared/<id>`. Its bar names it, tagged *from owner/pipelines*, with **▶ Run**, its **On** switch and **Stop
using**. The line under it says it's read-only here, with **Edit it in owner/pipelines →**, which opens the file in
that repository, how many repositories use it (only the ones you can read are counted), and **Activity**, its change
history (see [Activity](/pipelines/runs/#activity)). Below, its graph is drawn read-only at the version this repository
runs, with this repository's last run of it; a run picked from **Runs** with **Show on graph** opens here too. People who
can't read the pipeline repository see the page without the graph.

The card **In this repo it starts on** belongs to the code repository, so what you change there saves at once, with no
draft or promote:

- its events, as chips: click one to change its filters (the same cards as a pipeline's
  [Starts on](/pipelines/starts/) page), **×** removes it, **+ Add an event** adds one. Each change saves
  as you make it.
- **Updates**: how new versions of the pipeline reach this repository, one of three, saved as you pick:
  - **Automatically**: whatever the pipeline repository promotes runs here next.
  - **Ask me**: stays on the version it runs now, and asks this repository's admins when a newer one comes out.
  - **Stay on this version**: stays on the version it runs now, and doesn't ask.

  When newer versions change the pipeline, the Pipelines list tags it *update* and its page shows a box above the
  card: how many updates there are since its version, each one's note, who promoted it and when, with **Update to
  version N** and **See what changed**. Both open the update dialog: what changes in the pipeline's files, the
  settings the new version takes (new ones marked, with their defaults), and **Update**, which moves this repository to
  that version and keeps Ask me or Stay. **Try it first** runs the new version once on a branch, tag or open pull
  request you pick, as you, like [Try draft](/pipelines/build/#try-a-draft): it posts no check, nothing here changes,
  and its result shows in the box (running, passed or failed, with **Open run**). It needs write access to the code and
  its Actions. **Runs** tags the run *update try*.

  Under them the card says which version runs (its number and note from the pipeline repository's
  [History](/pipelines/build/#history-and-roll-back), who promoted it and when), with **Version history**. A use
  set to a tag says so; pick one of the three to follow versions instead, or change the tag with **Change pipeline**.
- **Settings it takes**: the pipeline's settings, with this repository's values.
- the status it posts, `anorak/<name>`, and what happens when a newer run starts.

**Save** saves the settings and name together. When going back to Automatically means a version that needs other
settings, the card shows them and **Save** finishes the change. Repository admins change the card, turn it on or off and
stop using it; everyone else who can read the code sees it read-only, without its settings. **⋯ → Change pipeline**
opens the whole form, to pick another pipeline repository or file. **Stop using** asks first, then removes it; its runs
stay on **Runs**.

![A shared pipeline's page in a code repository: tagged from its pipeline repository, its graph read-only, and the In this repo it starts on card](../../../assets/pipelines-shared.png)

## Links

There's nothing to link by hand: Anorak keeps a code repository's links. Its own
[pipeline store](/pipelines/anorak/#the-pipeline-store) is always linked, and a shared pipeline repository is linked
while the code repository uses a pipeline from it: using the first one links it, and **Stop using** on the last one
unlinks it. Settings has no list of links.

Links decide what's offered first: **Use a shared pipeline** lists linked pipeline repositories first, and agents working
in the code repository are told about them. A repository can still use any pipeline repository it may use: those of
the same owner, and for a repository of your own those
[shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories).

Over the REST API, `GET /api/v1/repos/<owner>/<repo>/pipelines/links` lists the linked pipeline repositories you can
read and those you may link, and `PUT` or `DELETE .../pipelines/links/<owner>/<name>` links or unlinks one, as a
repository admin. A link made that way stays until it's unlinked or the repository's last use of that pipeline
repository goes.
