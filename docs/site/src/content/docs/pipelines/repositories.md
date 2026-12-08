---
title: Shared pipelines
description: Use a pipeline from a shared pipeline repository, make one, run a pipeline in its own repository, and how a repository's own pipeline store works.
---

A pipeline several repositories share lives in a **pipeline repository** made for it. A code repository uses it with
**+ Use a shared pipeline** and decides what starts it there; the pipeline repository keeps the file, its drafts and its
history. Every code repository also has a pipeline repository of its own, its pipeline store, described at the end
of this page.

## Use a shared pipeline

To use a pipeline of a shared pipeline repository, a repository admin clicks **+ Use a shared pipeline** under the code
repository's Pipelines list (or *Use a shared pipeline* on its first-pipeline page). It saves right away, with no draft
or promote, and lands on [its page](#a-shared-pipelines-page). The same pipeline can be used more than once, each with
its own name and settings, and each is its own line under **Shared**. The repository's own store isn't offered: its
pipelines say what starts them in their file. The form asks:

### The pipeline it runs

- **Name** names the status it posts, such as `anorak/build`.
- **Pipeline repository** picks the pipeline repository, with the linked ones first. When the code repository links exactly one, it's
  already picked. A repository of your own also lists the organization pipeline repositories
  [shared with members' own repositories](#share-with-members-own-repositories) that one of your teams can read, after
  your own.
- **Version** picks which version of the pipeline repository runs:
  - **Production**: whatever the pipeline repository promotes, so every promote runs here next. To stay on one
    version, or to be asked before new ones run, pick that on [its page](#a-shared-pipelines-page) once it's saved.
  - **Tag**: a tag, picked from a list, newest release first.
  - **Newest tag**: a pattern such as `v*`. Each run takes the highest version among the matching tags, leaving out
    pre-releases, so a new release is picked up without changing anything here.

  A pipeline repository's other branches are people's drafts, so a use can't follow one. Uses that followed another
  branch before were moved to production.
- **Pipeline file** picks one of the pipeline repository's pipeline files, grouped by folder, by its path (past 200 files, you type
  the path). A file that declares `on: workflow_call`, and not `workflow_dispatch`, runs as one Actions run: Actions runs its jobs by their `needs`, and its
  `workflow_call` inputs are its params. Each job sees the event that started it and its payload, in
  `github.event`, while `github.event_name` reads `workflow_call`, as in any called workflow. Any other file runs
  directly, with its `workflow_dispatch` inputs as params. Each use runs one file: to run several, call them from
  it with workflow nodes. Files in `.gitea/workflows/` and `nodes/` can't be picked.
- A use saved with several files, in an older stage line, doesn't run: its runs and **Run** say so. **Change pipeline**
  opens with no file picked and asks you to pick one; until you do, saving keeps the old line.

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

### A shared pipeline's page

Each pipeline a code repository uses from a shared pipeline repository has its own page in the code repository, at
`/pipelines/shared/<id>`. Its bar names it, tagged *from owner/pipelines*, with **▶ Run**, its **On** switch and **Stop
using**. The line under it says it's read-only here, with **Edit it in owner/pipelines →**, which opens the file in
that repository, how many repositories use it (only the ones you can read are counted), and **Activity**, its change
history. Below, its graph is drawn read-only at the version this repository runs, with this repository's last run of
it; a run picked from **Runs** with **Show on graph** opens here too. People who can't read the pipeline repository see
the page without the graph.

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
settings, the card shows them and **Save** finishes the change. Repository admins
change the card, turn it on or off and stop using it; everyone else who can read the code sees it read-only, without its settings. **⋯ →
Change pipeline** opens the whole form, to pick another pipeline repository or file. **Stop using** asks first, then
removes it; its runs stay on **Runs**.

![A shared pipeline's page in a code repository: tagged from its pipeline repository, its graph read-only, and the In this repo it starts on card](../../../assets/pipelines-shared.png)

## Make a pipeline repository

A pipeline repository:

- holds **pipeline files**: Gitea Actions workflow files in any folder you like, such as `team-a/build.yaml`,
  `go/test.yaml` or `build.yaml` at the top, each named by its path. Four kinds of folders are different: Gitea's
  workflow folders (`.gitea/workflows/` and `.github/workflows/`) hold workflows for the pipeline repository itself,
  `nodes/` holds [your own nodes](/pipelines/nodes/#your-own-nodes), `runners/` is kept for [runner templates](/runner-templates/),
  and `mcp/` lists the [MCP servers](/pipelines/mcp-tools/) tool nodes call.
- can be used by every repository with the same owner, and an organization's also by its members' own repositories
  when it [shares with them](#share-with-members-own-repositories)
- has [Used by](#used-by), listing the repositories that use its files
- is built and changed like any repository's pipelines: [drafts](/pipelines/build/#your-draft),
  [Promote](/pipelines/build/#promote-to-production) and [History](/pipelines/build/#history-and-roll-back),
  for everyone who can change its code

A code repository gets its own, its [pipeline store](#a-repositorys-own-pipeline-store), by itself. For pipelines several
repositories share, make one by hand: pick **Pipeline repository** under **Repository type** when you create a repository, or
turn on **Pipeline repository** under an existing repository's **Settings → Pipelines**.

In a pipeline repository made by hand, a file's `on:` doesn't decide when it runs for a code repository; the
repository that uses it does. When you [use it](#use-a-shared-pipeline), the events start from the file's `on:` as a
suggestion, Anorak's own words included. A file's params are its `workflow_call` inputs, or its
`on.workflow_dispatch.inputs` when it has no `workflow_call`.

Of the pipeline repository's own workflows, only those meant for the pipeline repository itself run, and only they are listed
under its **Workflows in the code**: files in `.gitea/workflows/` or `.github/workflows/` whose names start with
`self-`, such as `self-lint.yml`. Since files in those folders run on
the repository's own events, they can't hold agent, prompt, approval or tool nodes, or call pipeline files. A pipeline
file can call them like any workflow.

Agents working in a pipeline repository are told all this, and its **Pipelines** pages show a note about it until you dismiss it.

### Run a pipeline in its own repository

A pipeline in a pipeline repository you made by hand can also run in that repository itself, with no code repository
involved: a nightly agent that tidies the repository's issues, or a pipeline that reacts to files dropped in its Drive.
Open the pipeline in the pipeline repository's **Pipelines** tab, then its **Starts on** card. The first card there,
**Runs in this repository**, is **Off** by default; pick **On**. When it's On, the card says how many other repositories
also use the pipeline: they keep starting their own runs. When it's Off, it links to the repositories that use it.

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
  and every other event and filter [a store's pipeline](/pipelines/starts/#in-the-file) takes. Left out (or `false`),
  as every pipeline before, nothing changes: other repositories start it, and its `on:` is what they get suggested.
- The run works as a pipeline run anywhere: it checks out the pipeline repository, posts `anorak/<name>` on its commits
  when the event has one, uses its runners, secrets and variables, and agent, prompt and tool nodes follow the same
  [Run as](/pipelines/nodes/#who-an-agent-node-runs-as) rules. Its runs show on the pipeline repository's **Runs** page as its own,
  and its **On** switch, history and **Run** page work as for any pipeline (repository admins switch it, people who can
  change the code run it by hand).
- It can run here and be used by other repositories at the same time: each repository's run is its own, with its own
  status.
- Like the rest of the file it is part of your draft and goes live with
  [Promote](/pipelines/build/#promote-to-production), whose dialog says the pipeline starts or stops running
  here. Saving a draft, an agent's draft and Promote's own pull
  request start nothing; try a draft with [Try a draft](/pipelines/build/#try-a-draft).
- A pipeline that runs on pushes to its own repository is [guarded](/pipelines/nodes/#the-loop-guard) against starting itself in a loop, as one that writes
  to its code repository is.
- In the pipeline repository's list, a pipeline that runs here is tagged *live* and says *runs here* and what starts it;
  the others say how many repositories use them, or *not used yet*. On a pipeline that runs here, the **On** switch at
  the top of its Starts on page turns it off or on at once, as for any pipeline.
- A repository's own pipeline store never shows the card, and `runs-here` does nothing there (its pipelines always run
  for its repository); the Starts on page shows a note saying so. Shared pipelines a repository used before it became a pipeline repository don't run there any more.

Agents working in a pipeline repository are told about `runs-here`, and their pipeline tools there (list, read, run and
runs, and turning one on or off) work on the pipelines that run there.

### Share with members' own repositories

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
  [pipeline store](#a-repositorys-own-pipeline-store) isn't shared (who may use it follows its code repository), and an
  organization's repositories use only their own organization's pipeline repositories.

When the member may no longer use it, because the setting was turned off, the member left the team or the organization,
or the team lost its read access, no new run of it starts (a run already queued finishes), and Anorak turns the member's uses off and says why on
their pages, with *Off* in the Pipelines list. Turning the setting off does it at once; a change of teams shows within
a few minutes. The uses, their settings and their activity stay: turn a use back on once access is back, or change its
pipeline or stop using it. Turning it on is refused while the member still can't use the pipeline repository.

### Used by

A pipeline repository's pipelines are started by the code repositories that use them. Its **Pipelines → Used by**
lists those uses, read only, each as `owner/repo › name` with its pipeline file, whether it's on, and **Open**, which
opens [its page](#a-shared-pipelines-page) in that code repository. The count beside **Used by** is how many are listed. Only repositories you can read are listed, and
nothing says how many others there are. With none yet, the page says how a repository of the same owner uses one of its
files: **Pipelines → + Use a shared pipeline** in that repository, picking the pipeline repository and the file.

## Links are kept for you

There's nothing to link by hand: Anorak keeps a code repository's links. Its own
[store](#a-repositorys-own-pipeline-store) is always linked, and a shared pipeline repository is linked while the code
repository [uses](#use-a-shared-pipeline) a pipeline from it: using the first one links it, and **Stop using** on the
last one unlinks it. Settings has no list of links.

Links decide what's offered first: **Use a shared pipeline** lists linked pipeline repositories first, and agents working
in the code repository are told about them. A repository can still use any pipeline repository it may use: those of
the same owner, and for a repository of your own those [shared with members' own repositories](#share-with-members-own-repositories).

Over the REST API, `GET /api/v1/repos/<owner>/<repo>/pipelines/links` lists the linked pipeline repositories you can
read and those you may link, and `PUT` or `DELETE .../pipelines/links/<owner>/<name>` links or unlinks one, as a
repository admin. A link made that way stays until it's unlinked or the repository's last use of that pipeline
repository goes. Links from before Anorak kept them, to a pipeline repository nothing uses, were removed once.

A pipeline repository's **Settings → Pipelines** lists the repositories that use it under **Used by**, and the tooltip on its
header's **Pipeline repository** label names them.
## A repository's own pipeline store

Every code repository has one pipeline repository of its own, its **pipeline store**, named `<repository>-ci` (or
`<repository>-ci-2` and so on when that name is taken). You never make it yourself: Anorak makes it the first time something
needs it, when you create a pipeline in the [New pipeline dialog](/pipelines/#your-first-pipeline), when an agent starts a pipeline change
(see [Agents and pipelines](/pipelines/nodes/#agents-and-pipelines)), or when you move existing workflows. Anyone who can change the
repository's code can set this off. It has the repository's
owner and visibility, only **Code** and **Pull requests** turned on, and a README that says whose store it is. A
repository's `<name>-ci` pipeline repository made before stores existed is its store already. The store:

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
- has no **Pipeline repository** switch under its **Settings → Pipelines**.

The repository's **Settings → Pipelines** starts with a **Pipeline store** card: the store's clone address with **Copy**,
and **Open as a repository**. Before the store exists it says *No pipelines yet. The store is made when the first one is
saved.*

Below it come **Drafts and promote** and **Before changes go live** (see
[Who can do what](/pipelines/build/#who-can-do-what)).

![A code repository's Settings → Pipelines: its Pipeline store card, then Drafts and promote](../../../assets/settings-pipelines.png)

Pipeline repositories made by hand, to share pipelines, are listed as before.

What starts a store's pipelines is written in each file (see [In the file](/pipelines/starts/#in-the-file)), and
who may do what in it follows the repository (see [Who can do what](/pipelines/build/#who-can-do-what)). What a
store holds and how to clone it: [Stored in git](/pipelines/#stored-in-git).
