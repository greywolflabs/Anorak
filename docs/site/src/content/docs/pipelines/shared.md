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

To use a pipeline of a shared pipeline repository, a repository admin clicks **Use one file** at the foot of the code
repository's Pipelines list (or *Use a shared pipeline* on its first-pipeline page). It saves right away and lands on [its page](#a-shared-pipelines-page). The same pipeline can be used more than once, each with
its own name and settings. Pipeline repositories the repository links aren't
offered: their pipelines say what starts them in their file.

In the list, each one is a row under **From** its pipeline repository, named by its file, saying its version when it
stays on one and what starts it. It's tagged *live*, *update* when a newer version waits, or *off* (point at the tag
to see why). A file used more than once has a row for each, with its name before what starts it. Pipelines of a
repository this one may no longer use are listed under **Not available any more**.
The form asks:

### The pipeline it runs

- **Name** names the status it posts, such as `anorak/build`.
- **Pipeline repository** picks the pipeline repository, with the linked ones first (see [Links](#links)). When the code
  repository links exactly one, it's already picked. A repository of your own also lists the organization pipeline
  repositories [shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories)
  that one of your teams can read, after your own.
- **Version** picks which version of the pipeline repository runs:
  - **Production**: whatever is live in the pipeline repository, so every save there runs here next. To stay on one
    version, or to be asked before new ones run, pick that on [its page](#a-shared-pipelines-page) once it's saved.
  - **Tag**: a tag, picked from a list, newest release first.
  - **Newest tag**: a pattern such as `v*`. Each run takes the highest version among the matching tags, leaving out
    pre-releases, so a new release is picked up without changing anything here.

  A pipeline repository's other branches hold changes waiting for review and agents' drafts, so a use can't follow one.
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
then save. An event's [condition and the settings it fills](/pipelines/starts/#conditions-and-settings-from-the-event) are
copied too.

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
**Change pipeline**, at the foot of its **This repo** tab.

## A shared pipeline's page

A pipeline a code repository uses opens as a pipeline's page, like every other: the file's name as its title, the
chips under it, **Graph**, **YAML** and a third tab, **This repo**, which holds what this repository decides about it.
Which page that is depends on where the file comes from:

- A file of a pipeline repository the code repository [links](#links): the file's own page on the code repository's
  Pipelines tab, where you also edit the file with your own rights in the pipeline repository. It gains **This repo**.
- Any other use (one that stays on a version or a tag, or a file of a pipeline repository that isn't linked): a page
  of its own, at `/pipelines/shared/<id>`, which draws the file read-only at the version this repository runs. A chip
  says which, such as **Read-only: version 12 runs here**, and when a newer version waits a blue chip **Update:
  version 14** opens the tab.

Both say the same things. The chips name what starts it here (**Starts on**, this repository's events, not the
file's own), this repository's last run of it, and **Kept in owner/pipelines**, which opens the file in that
repository for people who can read it. **▶ Run** starts it by hand. The graph shows the last run with **Show last
run**, and a run picked from **Runs** with **Show on graph** opens here too. Its **Starts on** card shows this
repository's events, and its **Edit** opens **This repo**. **Details** lists what starts it, its last run and, for
readers of the pipeline repository, how many repositories use it (only the ones you can read are counted). People who
can't read the pipeline repository see **This repo** only.

**This repo** has one line per setting:

- **Runs here**: the switch. Off keeps it, but events no longer start it.
- **Starts on**: its events, as chips. Click one to change its filters, its condition and the settings it fills (the
  same cards as a pipeline's [Starts on](/pipelines/starts/) page), **×** removes it, **+ Add an event** adds one.
  With no event it says **Only ▶ Run now**: nothing starts it but **▶ Run**.
- **Updates**: how new versions of the pipeline reach this repository, one of three:
  - **Automatically**: whatever is saved in the pipeline repository runs here next.
  - **Ask me**: stays on the version it runs now, and asks this repository's admins when a newer one comes out.
  - **Stay on version N**: stays on the version it runs now, and doesn't ask.

  The line under them says which version runs and who saved it, with **Version history**. A use set to a tag says so;
  pick one of the three to follow versions instead, or change the tag with **Change pipeline**.
- **Settings**: the pipeline's settings, with this repository's values. The line is left out when it takes none.
- **Status on commits**: the status it posts, `anorak/<name>`.
- **When a newer run starts**: let the older runs finish, or cancel them.

Runs here, Starts on, Updates and When a newer run starts save as you pick. A setting or the status name is typed, so
**Save** shows once one differs from what is saved. When going back to Automatically means a version that needs other
settings, the tab shows them and **Save** finishes the change.

When newer versions change the pipeline, the Pipelines list tags it *update*, the tab gets a dot, and a box above the
settings says how many updates there are since its version, each one's note, who saved it and when, with **Update to
version N** and **See what changed**. Both open the update dialog: what changes in the pipeline's files, the
settings the new version takes (new ones marked, with their defaults), and **Update**, which moves this repository to
that version and keeps Ask me or Stay. **Try it first** runs the new version once on a branch, tag or open pull
request you pick, as you, like [Try first](/pipelines/build/#try-first): it posts no check, nothing here changes,
and its result shows in the dialog (running, passed or failed, with **Open run**). It needs write access to the code
and its Actions. **Runs** tags the run *update try*.

At the foot, **Change pipeline** opens the whole form, to pick another pipeline repository or file, and **Activity**
is its change history (see [Activity](/pipelines/runs/#activity)). **Stop using** asks first; its runs stay on
**Runs**. On a page of its own it removes the use. On a linked file's page the file stays in the list, because its
repository is linked: the repository drops its own settings for it, and from then on it starts as the file says.
That page also links **The file's own start rule**, the file's [Starts on](/pipelines/starts/) page, which is what
every repository that links it gets.

Repository admins change the tab, turn it on or off and stop using it; everyone else who can read the code sees it
read-only, without its settings.

![A shared pipeline's page in a code repository: the file's name, its chips, the Graph, YAML and This repo tabs, and This repo open with one line per setting](../../../assets/pipelines-shared.png)

## Links

A link is a choice a repository admin makes, and it makes pipelines run. Linking a pipeline repository to a code
repository makes every pipeline in it start on the code repository's events, as each pipeline's
[Starts on](/pipelines/starts/) says, with the code repository's runners and secrets. Using a single shared pipeline
doesn't link its repository: that use keeps its own settings and events.

To link one, a repository admin opens **Settings → Pipelines** in the code repository. **Linked pipeline repositories**
lists the linked ones, each with how many of its pipelines start here, and **Unlink**. Under it, **Link a pipeline
repository** lists the ones it may link: those of the same owner, and for a repository of your own those
[shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories) that you can
read. **Link** asks first: *People who can change `<pipeline repository>` can change what runs here, with this
repository's secrets.* **Single shared pipelines** lists the pipelines it uses one at a time, each with **Open**.

The code repository's **Pipelines** tab links one too, with the same question: **Link one you have** while nothing is
linked, **Link another** at the foot of the list after that, and **Make one**, which makes a new pipeline repository and
comes back to link it (see [Pipelines from linked repositories](/pipelines/#pipelines-from-linked-repositories)). Its
list then groups the pipelines under each linked repository, and you edit them right there, with your own rights in
the pipeline repository.

![Settings → Pipelines of a code repository: Linked pipeline repositories with Unlink, Link a pipeline repository, and Single shared pipelines](../../../assets/pipelines-links.png)

- Once linked, each pipeline gets a start rule in the code repository, switched on, also a pipeline without events,
  which only [▶ Run now](/pipelines/starts/#run-now) starts. A save in the pipeline repository brings every linked
  repository in line. Each code repository's runs, statuses and secrets are its own, and its admins turn each pipeline
  off or on there, on the pipeline's [Starts in](/pipelines/starts/#starts-in) card.
- **Unlink** removes those start rules; their runs stay on **Runs**, and single shared pipelines from the same
  repository keep running.
- When the code repository may no longer use the pipeline repository (an organization's sharing turned off, or a
  member losing a team's read access), its pipelines from there are turned off, saying why, as single shared pipelines
  are; once access is back, an admin turns them on again. Moving the code repository to another owner removes its links.
- A pipeline used one at a time from a linked repository keeps its own settings, on the **This repo** tab of the
  file's page: the linked start rule of that file isn't made. **Stop using** there, or **Switch to linked** on Starts
  in, goes back to the file's own start rule.
- An [agent](/ai-workspace/) in the code repository may link or unlink with its `link_pipeline_repo` tool, which always asks
  the person driving the task on a card, and may push its own branch to a pipeline repository the code repository links or uses a pipeline from.

Over the REST API, `GET /api/v1/repos/<owner>/<repo>/pipelines/links` lists the linked pipeline repositories you can
read and those you may link, and `PUT` or `DELETE .../pipelines/links/<owner>/<name>` links or unlinks one, as a
repository admin.

Links made before this worked this way only put a pipeline repository first in lists. When Anorak is upgraded, those
are removed, so nothing starts running anywhere new, and the shared pipelines that made them keep running; only a
repository's link to its own pipeline store stayed, and the store became an ordinary pipeline repository (see
[Pipeline stores become pipeline repositories](/install-and-upgrade/#pipeline-stores-become-pipeline-repositories)).
