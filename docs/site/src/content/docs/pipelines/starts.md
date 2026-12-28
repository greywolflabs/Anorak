---
title: What starts a pipeline
head:
  - tag: title
    content: "Pipeline triggers, events and schedules | Anorak"
description: The Starts on page, start rules in the pipeline file, every event and its filters, scheduled runs and Run now.
---


A pipeline says what starts it in its own file, like a Jenkins job (see [In the file](#in-the-file)), so what starts
it is part of your unsaved changes and goes live with Save. The first card of its graph is **Starts on**, with
what starts it, such as *Push: main · Pull request*; click it to open its page:

- one card per event with its filters, two across: branches, tags and paths, activity types, and Anorak's own filters
  (labels, review states, package types, names and versions, Drive paths, media types and kinds, comment commands, the
  pipelines it waits for and how they must end, a webhook's branches and event types), each a list you add to and remove from, picked from the values it
  takes where there are only some. **×** removes an event; with none left, nothing starts it.
- **+ Add an event** lists every event a pipeline can start on (see [Events](#events)).
- **Status it posts on commits**, `anorak/` and a name (the file's name when left as it is), and **When a newer run
  starts**: *Cancel the older run* or *Let both run*. They're written in the file's `anorak:` block.
- A rule that can't be used as written is listed at the top, and the pipeline keeps the start rule it had until it's
  fixed; events that can't start a pipeline, such as `pull_request_target`, are listed as left out.
- **On**, at the top, turns the pipeline on or off at once, outside your unsaved changes, for repository admins. A
  pipeline that isn't live yet shows it greyed, *goes on when saved*.

Changes on the page join your unsaved changes like any other edit and go live when you save. In the list, each
pipeline says what starts it in the version you're looking at, or *not started*, or *called by 2* when
other pipelines call it.

![The Starts on page of a pipeline: the Starts in card with a linked repository's On switch, and the Push and Pull request cards with their filters and Only if](../../../assets/pipelines-starts-on.png)

In a shared pipeline repository, a pipeline's events start it in each code repository that
[links](/pipelines/shared/#links) the pipeline repository, and in the pipeline repository itself when it
[runs there](/pipelines/repositories/#run-a-pipeline-in-its-own-repository); see [Starts in](#starts-in). A code
repository that [uses it on its own](/pipelines/shared/#use-a-shared-pipeline) picks its events itself instead.

## Starts in

On a pipeline of a shared pipeline repository, the first card of its Starts on page, **Starts in**, lists each code
repository linking the pipeline repository that you can read, marked *linked*, with what starts it there and its own
**On** switch, which that repository's admins flip for that repository only. Last comes the pipeline repository
itself, **Off** unless the pipeline [runs there](/pipelines/repositories/#run-a-pipeline-in-its-own-repository). A
repository's line also says when the pipeline doesn't start there:

- *Already used by hand here*, when that repository uses the same file on its own: that use keeps its own settings, and
  **Open** goes to it. Its admins get **Switch to linked**, which stops using it by hand (its runs stay) so the pipeline
  starts there as linked.
- *Not started there*, when another pipeline there already posts the same `anorak/` status: set another status name.
  Save, Restore and Apply refuse such a change in the repositories you can read, naming them (see
  [What starts it where](/pipelines/build/#what-starts-it-where)); this line is how the others' admins find out.
- *No start rule here yet*, for a link made a moment ago, or an error saying what kept it from being brought in line;
  Anorak tries again within a few minutes.

With no repository linking it yet, the card says so: a code repository's admins link it under its
**Settings → Pipelines**, or on its **Pipelines** tab.

Opened from a code repository's **Pipelines** tab, a linked pipeline's Starts on page is about that repository: it shows
what starts the pipeline there and the **On** switch, which that repository's admins flip. The events you change are
written to the file, with your own rights in the pipeline repository (see
[Pipelines from linked repositories](/pipelines/#pipelines-from-linked-repositories)).

## In the file

Each pipeline says what starts it in its own file, so the rule is part of your unsaved changes,
goes live with [Save](/pipelines/build/#save-your-changes), and travels with the file. The Starts on page
writes it, and people and agents who edit the file as text write the same words:

```yaml
on:
  push:
    branches: [main]
  pull_request:
    types: [opened, synchronize, reopened, labeled]
    labels: [deploy-preview]   # Anorak's filter
  drive:                       # Anorak's event
    paths: ["specs/**"]
  issue_comment:
    commands: [/deploy]
    if: github.event.sender_can_write                # start only if this holds
    inputs:
      env: ${{ github.event.command.args }}          # fills the setting env
  workflow_call:               # other pipelines may call it; its inputs are its settings
    inputs:
      env:
        default: dev
anorak:
  status: build                # posts anorak/build; the file's name when left out
  cancel-older: true           # a newer run cancels the older one; false when left out
```

- `on:` takes Gitea Actions' events and filters (`push`, `pull_request` with `types`, `branches` and `paths`, `schedule`,
  `release`, `issues`, and so on, `-ignore` lists too). What Actions can't say is written in the same place, with the
  names the REST API and the agents' tools use: `labels` on pull requests and issues, `review_states`, `branches` and
  `paths` on reviews, `package_types`, `package_names` and `package_versions`, `commands` on comments, the `drive` event
  with `paths`, `media_types` and `drive_kinds`, and `workflow_run` with `triggers` (the status names of the pipelines it
  waits for) and `results`. Every event and filter under [Events](#events) can be written. Every event but `schedule`
  also takes `if:` and `inputs:`, see [Conditions and settings from the event](#conditions-and-settings-from-the-event).
- `workflow_dispatch:` is kept as written, inputs and all, but the Starts on page doesn't show it: [▶ Run now](#run-now)
  runs a pipeline whatever its events. Removing a pipeline's last event on the page leaves `workflow_dispatch:` so
  ▶ Run now still runs it. A file with only `workflow_call` is started by nothing: other pipelines call it. A file
  without `on:` starts nothing either.
- An event runs the pipeline with its settings' defaults, or with what its `inputs:` fill in: a setting that is
  required and has no default is a problem unless every event fills it, or only ▶ Run now runs the pipeline, whose
  form asks for it. To run the
  same pipeline twice with different settings, copy it, or call it from a second small pipeline with a workflow node.
- Gitea's own Actions never start these files, so only Anorak reads these words.

When the pipeline repository's production branch moves (a save, or a push by hand), Anorak brings the repository's start rules in
line with the files, and does it again when the **Pipelines** page opens, in case one was missed: a pipeline with events
gets a start rule, one whose file changed gets it updated, and one whose file is gone or starts nothing any more loses it
(its runs stay on **Runs**). A file renamed in one go keeps its start rule, runs and history. A new start rule is on,
except after the merge of a [workflow move](/pipelines/workflows/#move-them-to-anorak-pipelines), which turns its pipelines on with the code
repository's pull request. If a push by hand breaks a start rule (`on:` can't be read, or another pipeline posts the same
status), the pipeline keeps the rule it had.

A pipeline's **On** switch, on its Starts on page, turns its start rule off or on at once (repository admins); there is no
**Remove**, since its file would bring it back. The form of a [shared pipeline](/pipelines/shared/#use-a-shared-pipeline), the
REST API and the agents' tools refuse to change a start rule's events, name, source, settings or cancel older run, or to
delete it, and say where to change it: *this pipeline's start rule is in its file: edit on: in build.yaml* (an agent
is told to edit it on its pipeline branch). Over the API it has `start_rule_file` set and `kind: own`; a shared
pipeline a repository uses is `kind: shared`.

## Events

The events a pipeline can start on, on its Starts on page or a shared pipeline's card, with their filters. In a file,
each is its Actions name in `on:` (see [In the file](#in-the-file)).

### Pushes and pull requests

- **Push**, filtered by **Branches**, **Tags** and **Paths** under **Advanced**
- **Pull request**, with activity types and filters for the target branch and paths. Runs are on the pull request's
  head commit and post their status there, for every type:
  - opened, edited, synchronize (a push to it) and reopened, the defaults being opened, synchronize and reopened
  - closed, when it's closed or merged; `github.event.pull_request.merged` says which
  - labeled and unlabeled, with a **Labels** list that shows while one of them is ticked: the pipeline then runs only
    when one of those labels is added or removed (names, in any case, such as `deploy-preview`; empty means any label).
    Its other activity types ignore the list.
  - assigned, unassigned, milestoned, demilestoned, review_requested and review_request_removed (a request to a team
    runs once)

  Once a pull request is closed, only closed runs: labels, assignees, milestones and review requests on closed or
  merged pull requests start nothing. The payload has Gitea Actions' shape, not GitHub's: a label change's
  `github.event.action` is `label_updated` (`label_cleared` when all were removed at once), never `labeled` or
  `unlabeled`, and there's no single `github.event.label`; the labels are in `github.event.changes.added_labels` and
  `removed_labels`, the whole change in both a labeled and an unlabeled run. Adding a label of an exclusive scope, such as
  `deploy/preview` while `deploy/off` is set, counts as removing the one it replaces.
- **Pull request review**, when a review is submitted, edited or dismissed (a new card starts with submitted),
  filtered by **Review states**: approved, changes requested or commented, all ticked at first. A dismissed review
  keeps the state it had, so *dismissed* with only *approved* ticked runs when an approval is dismissed, by an
  admin or by a push the branch protection dismisses stale approvals for. It runs on the pull request's latest
  commit (for a push's dismissal, that push's commit) and posts `anorak/<name>` there, also for reviews on a closed
  or merged pull request, as Gitea Actions does. A fork's pull request waits for approval as its other runs do,
  unless both the reviewer and the pull request's author may run it. **Branches** (the target branch) and **Paths** are under
  **Advanced**. In `github.event`, `action` is `submitted`, `edited` or `dismissed`, and `review` has Gitea Actions'
  `type` and `content` plus GitHub's `id`, `state` (`dismissed` once dismissed), `body`, `user` (who wrote the
  review; `sender` is who acted), `commit_id`, `submitted_at` and `html_url`

### Branches, tags and releases

- **Branch or tag created**, filtered by **Branches** and **Tags** under **Advanced**, such as `preview/**` to set up
  an environment for each preview branch. It runs on the new branch's or tag's commit and posts `anorak/<name>`
  there. Gitea Actions and GitHub take no filters on this event; here, as for a push, setting only **Branches** means
  new tags don't match, and the reverse. A new branch is also a push, so a pipeline with both **Push** and **Branch
  or tag created** runs twice for it, as a workflow with both does: pick one, or tell them apart with
  `github.event_name`. In `github.event`, `ref` is the full name, such as `refs/heads/preview/x` (as Gitea Actions
  sends it; `github.ref_name` has the short one), with `ref_type`, `sha` and `master_branch`.
- **Branch or tag deleted**, with the same filters, such as `preview/**` to tear that environment down. A deleted
  branch has no commit left, so it runs on the default branch's latest commit and posts **no commit status** (see
  [Statuses](/pipelines/runs/#statuses-and-branch-protection)): find its runs in **Runs**, titled like *Branch preview/x deleted*,
  and in its [Activity](/pipelines/runs/#activity). `github.event.ref` is the deleted ref's full name, with
  `ref_type`.

  Both run for branches and tags made or deleted by a push, in the web UI or over the API, for a renamed branch (its
  old name deleted, its new one created) and a release's tag, and for a pull mirror's sync. Making or deleting a
  branch takes write access, so their runs never wait for approval.
- **Release**, with these activity types, as in Actions:
  - **published**: a release is published, also a draft published or a tag made a release
  - **prereleased** or **released**: a published prerelease or full release; a prerelease made a full release is
    **released** too (and **edited**)
  - **edited**: a published release is edited
  - **deleted**: a published release is deleted

  Drafts start nothing. Each activity is its own event, so publishing a release runs a pipeline with both
  **published** and **released** twice: pick one, or tell them apart with `github.event.action`. A release runs
  on its tag's commit and posts `anorak/<name>` there. Deleting a release keeps its tag, so **deleted** runs
  there too; if the tag is already gone, it runs on the default branch's latest commit with no commit status, as
  for a deleted branch. Making, editing or deleting a release takes write access, so these runs never wait for
  approval.

### Packages and Drive files

- **Package published or deleted**, when a version of a package linked to this repository (in the
  package's **Settings**) is published or deleted (a new card starts with published), such as deploying a new container image to staging. Filter it with
  **Package types** (registry types such as `container`, `npm` or `maven`; the field suggests them), **Package names**
  (such as `acme/**`: `*` stops at `/`) and **Versions** (such as `v1.*` or `!*-rc*`; a container version is its
  tag, and a `+` needs a backslash, `1.0.0\+build`, as in Actions patterns). A package has no commit, so it runs on
  the default branch's latest commit with **no commit status**, as for a deleted branch, titled like *Package
  acme/app v1.2 published*. Only linked packages run it: a version published before the package is linked (an npm
  package's first, which links itself afterwards) starts nothing. One container push runs once, for its tag: the
  untagged per-platform manifests of a multi-platform image start nothing, and pushing a tag again, such as
  `latest`, runs again. Deleting a whole package runs **deleted** once per version; versions a cleanup rule removes
  start nothing.

  A pipeline publishes with its run's token, and that still starts the pipeline: the run counts as started by whoever
  started the publishing run (nobody, for a scheduled one), and the [loop guard](/pipelines/nodes/#the-loop-guard) follows it as that
  run's write. The same goes for a code repository's own Gitea Actions workflow. In an organization, anyone whose
  team may write packages can publish to the organization's packages, also ones linked to a repository they can't
  write: their runs wait for approval in **Runs**. Actions' `on: registry_package` takes only `types`; the type, name and version filters are Anorak's
  `package_types`, `package_names` and `package_versions`. In `github.event`, `action` is `published` (Gitea Actions sends `created`) or `deleted`,
  `package` has `type`, `name`, `version` and `html_url`, and `repository` is the linked repository.
- **Drive files changed**, when files in this repository's [Drive](/drive/) are uploaded, changed (a new
  version, also a restored one), moved or renamed, or deleted (a new card starts with uploaded and changed), such
  as indexing new specs or checking uploaded PDFs. **Files** picks Drive files, agent artifacts or both. **Paths**
  filters by Drive path (such as `specs/**` or `**.pdf`: `*` stops at `/`; an artifact's path is its path in its
  task), and a move matches by its old or its new path. **Media types** filters by the type the Drive detected,
  such as `application/pdf` or `image/*`.

  Changes collect until the Drive has been quiet for 30 seconds (or 5 minutes after the first one, for a Drive that
  never goes quiet), then each pipeline runs once with every file it matches: uploading a folder of 50 files is one
  run. A file that changed several times in that time is listed once: uploaded and then changed is **uploaded**,
  uploaded and then deleted is nothing, and several moves are one move. It runs on the default branch's latest
  commit with **no commit status**, as for a deleted branch, titled like *Drive: specs/a.md uploaded* or *Drive: 12
  files changed*. Writing a file's content again unchanged, changes to a person's own Drive, and the wiki
  conversion (`gitea admin docs convert-wikis`) start nothing; outside sources aren't Drive files. Changes still
  waiting when the server restarts run after it's back; a server that stops while it starts the runs loses that
  batch rather than running it twice. With **Cancel older runs**, a newer batch cancels its run still
  working on an older one.

  Actions has no Drive event, so Anorak defines one: a file run directly sees `github.event_name` as `drive`, and
  `github.event` has `files`,
  each with `path`, `old_path` (moved), `activity` (`uploaded`, `changed`, `moved` or `deleted`), `kind` (`doc` or
  `artifact`), `task` (an artifact's task number), `media_type`, `size` and `revision` (the version number), plus
  `total` (how many files), `truncated` (only the first 1000 are listed), `repository` and `sender` (who made the
  last change). Read them with `${{ toJSON(github.event.files) }}`. A file whose
  settings are `workflow_dispatch` inputs keeps these fields too, but sees `github.event_name` as `workflow_dispatch`, as
  for every event; one with `on: workflow_call` and `inputs:` sees `drive`. Agents publish artifacts as the person they work for, so these runs start at once; an artifact
  a pipeline's [agent node](/pipelines/nodes/#agent-nodes) publishes counts as that run's write for the
  [loop guard](/pipelines/nodes/#the-loop-guard). In a file it's `on: drive:` with `types`, `paths`, `media_types` and `drive_kinds`; a workflow moved from the code
  can't hold it, since Actions has no Drive event.

### Issues and comments

- **Issue activity**, when an issue is opened, edited (its title or description), closed, reopened, assigned or
  unassigned, labeled or unlabeled, or given or cleared of a milestone (a new card starts with opened), such as
  asking an agent to triage new issues or to start work on one labeled `ready`. Pull requests are issues too, but
  they start **Pull request** instead, as in Actions. **Labels** works as for a pull request: shown while
  labeled or unlabeled is ticked, it narrows those two to the labels listed. Labels and assignees an issue is opened
  with run labeled and assigned after opened. Closed issues still run every activity. An issue has no commit, so it
  runs on the default branch's latest commit with **no commit status**, as for a deleted branch, titled with the
  issue's title.

  Anyone who can read the repository can open an issue, so a run caused by someone who can't write the code
  waits for approval: approve it in **Runs**. A writer's runs start at once, also on an outsider's issue, so a
  writer adding a label is how to start a pipeline on someone else's issue. A pipeline that opens or labels issues
  with its run's token counts as whoever started that run, as for packages, and the [loop guard](/pipelines/nodes/#the-loop-guard)
  follows it. **Cancel older runs** doesn't apply: one issue's run never cancels another's.

  `github.event` has Gitea Actions' shape: `action`, `number`, `issue`, `repository` and `sender` (who acted); a
  label change's `action` is `label_updated` (`label_cleared` when all were removed at once), with the labels in
  `changes.added_labels` and `removed_labels`, as for a pull request. Anorak adds two fields Gitea Actions leaves
  out: an edit's `changes.title.from` or `changes.body.from` (as GitHub sends them), and the `commit_id` of a commit
  whose message closed the issue. `on: issues` copies its activity types
  (all of them when it has no `types`, as Actions runs them); the **Labels** filter is Anorak's `labels`.
- **Comment**, when someone comments on an issue or pull request (a new card starts with created; edited and
  deleted can be ticked too), such as typing `/deploy staging` or `/run e2e` on a pull request. **Commands** lists
  what the pipeline answers, one per line: each is matched against the comment's first line, where `*` matches any
  text, and also against its first word alone. So `/deploy` answers `/deploy` and `/deploy staging`, `/deploy *`
  needs something after it, and `/run e2e` answers only `/run e2e`. Matching is case-sensitive, and an empty list
  answers every comment, as Actions' `on: issue_comment` does. Only plain comments count: a comment on a line of
  code and a review's summary don't. Comments on closed issues and pull requests run too.

  `/review` is the command of Anorak's [pull request reviewer](/ai-workspace/pull-request-reviews/#ask-for-a-fresh-review),
  not a pipeline's: it asks for a fresh review where reviews are on. A pipeline whose **Commands** list `/review`
  still runs as well. A pipeline named `review` posts its own `anorak/review` status, never the reviewer's
  `anorak-review` check.

  A comment on a pull request runs on the pull request's latest commit and posts its `anorak/<name>`
  status there, as a **Pull request** run does, so `/run e2e` tests that pull request's code and shows
  its result in the pull request's checks. **Cancel older runs** cancels its older runs for the same pull
  request. A comment on an issue has no commit, so it runs on the default branch's latest commit with **no commit
  status**, and one issue's run never cancels another's.

  A run caused by someone who can't write the code waits for approval in **Runs**; a writer's runs start at once.
  On a pull request from a fork, the run also waits, as that pull request's own runs do, until its author can run
  pipelines here, so a writer's `/run e2e` on a newcomer's fork waits for one approval; a fork's runs get no secrets
  and a read-only token. A pipeline that comments with its run's token counts as whoever started that run, and the
  [loop guard](/pipelines/nodes/#the-loop-guard) follows comments its nodes write.

  `github.event` has Gitea Actions' shape: `action` (`created`, `edited` or `deleted`), `issue` (with
  `issue.pull_request` set on a pull request), `comment`, `repository`, `sender`, `is_pull`, and an edit's
  `changes.body.from`. Anorak adds `command`: `name` is the first line's first word and `args` the rest of that
  line, so `/deploy staging` gives `${{ github.event.command.args }}` = `staging`. `on: issue_comment` copies its
  activity types (all three when it has no `types`); **Commands** is Anorak's `commands`.

### Other pipelines, webhooks, by hand and on a schedule

- **Pipeline run finished**, when a run of another pipeline finishes, so a deploy can wait for a build to pass, or an
  app's tests for a library's release run. **Pipelines** lists the ones it waits for, one per line: a pipeline of
  this repository by its status name, such as `build`, or one of another repository you can read as `owner/repo/name`,
  such as `acme/lib/release` (the list suggests your organization's). **Results** picks how the finished run must
  have ended: success (ticked on a new card), failure or cancelled. Runs started with ▶ Run now and re-runs count; a
  debug run (started over the API on another version) doesn't. Renaming a pipeline it waits for, or its repository, stops it until you pick the pipeline again.

  For a pipeline of this repository it runs on the finished run's commit and branch and posts its
  `anorak/<name>` status there, so a deploy after a pull request's build shows in that pull request's
  checks; if the finished run had no commit status of its own (such as an issue's), neither does this one. For a
  pipeline of another repository it runs on this repository's default branch's latest commit with **no commit
  status**. Someone who can no longer read that other repository can't save it while it names it, and
  once whoever saved it last can't read it, its runs stop starting this one.

  It runs as whoever started the finished run (nobody for a schedule's), so their runs wait for approval in
  **Runs** when they can't write this repository's code. A run that came from a fork's pull request passes that on:
  its chained runs get no secrets and a read-only token. The [loop guard](/pipelines/nodes/#the-loop-guard) counts each finished run
  as a step, so `build` → `deploy` → `build` stops at the second `build`.

  `github.event` has Actions' `workflow_run` shape: `action` is `completed`, `workflow_run` is the finished run's
  Actions run (its `id` is what `actions/download-artifact` takes as `run-id`) with `conclusion` the result,
  `head_sha` and `head_branch` its commit and branch, `workflow` names its pipeline (`name`) and pipeline file
  (`path`), and `repository` is this repository. Anorak adds `trigger_run`: its `id`, `trigger`, `repository`,
  `result`, `commit`, `ref`, `event` and `url` (its page in **Runs**). In a file it's `on: workflow_run:` with `triggers` (the status names it waits for) and `results`.
- **Webhook**, when something outside Anorak calls the pipeline's own secret URL, such as an Uptime Kuma or Home
  Assistant notification, a script or another CI. The URL is on the pipeline's page (its Starts on page, or a shared pipeline's **This repo** tab), for repository admins:
  **Create URL** makes it and shows it once, with **Copy**; a shared pipeline saved with this event shows it right away. Afterwards the card shows only its last four characters; **Regenerate**
  (asks first) makes a new URL and the old one stops working at once. Removing the event deletes the URL. The URL is the only
  credential, so keep it as you would a password: anyone who has it can start the pipeline. Anorak keeps only a hash
  of it and leaves it out of its logs; a reverse proxy in front of Anorak may still log it.

  A call is a `POST` to the URL, with an empty body or one JSON value of at most 64 KiB:

  ```sh
  curl -X POST https://anorak.example.com/api/anorak/webhooks/<token> \
    -H 'Content-Type: application/json' -d '{"ref": "release/1.2", "inputs": {"env": "prod"}}'
  ```

  In Uptime Kuma, add a **Webhook** notification with the URL; in Home Assistant, a `rest_command` with
  `method: post`. Any JSON works. Anorak reads three fields of an object when they're there:
  - `ref` picks the branch, `release/1.2` or `refs/heads/release/1.2`. Without it the run is on the default
    branch. Another branch must match the card's **Branches** (patterns, `!` excludes); with none, only the default
    branch runs.
  - `inputs` sets the pipeline's settings for this run, over its saved values and those the event's own
    [`inputs:`](#conditions-and-settings-from-the-event) fill, checked as **▶ Run** checks them.
  - `event_type` names the call. With **Event types** set, only calls naming one of them run.

  It runs on that branch's latest commit with **no commit status**. Nobody starts it, as for a schedule: it never
  waits for approval, and its agent, prompt and tool nodes run as the person their `when-no-starter` names. Each
  call is its own run: a newer call never cancels an earlier one's.

  The answer is JSON: `202` with `run_id` for a started run; `200` with `"started": false` when **Event types**
  or the event's condition leaves the call out; `400` for a body that isn't JSON, `413` past 64 KiB, `422` for a bad `ref`, `inputs` or
  `event_type` (with `errors`), `404` for a URL no pipeline has, `409` when the pipeline is off or the
  repository can't run pipelines, and `429` (with `Retry-After`) past the limits: 10 calls a minute with unknown
  URLs from one address (behind a reverse proxy, set `REVERSE_PROXY_TRUSTED_PROXIES` so Anorak sees the caller's),
  and 30 calls a minute per pipeline. The limits are kept in the server's memory, so a restart starts them over.

  `github.event` has Actions' `repository_dispatch` shape: `action` is the call's `event_type` (`webhook`
  without one), `branch` the branch it runs on, and `client_payload` the body's `client_payload` when it has
  `event_type`, as GitHub's dispatch API takes them, else the whole body (an Anorak addition), and `repository` is
  this repository. Anorak adds `webhook`: the `ref` and `inputs` the call set. A file that declares params gets
  them as `inputs.*`, as on a manual run, and keeps these fields. In a pipeline file it is `on: repository_dispatch:` with `types:` (the
  event types) and `branches:`.
- **Schedule**, which runs on the default branch's latest commit on a cron (see [scheduled runs](#scheduled-runs))

### Before publishing

Only a pipeline file has it: `on: before_publishing:`, with no filters and no `if:` or `inputs:`. Nothing else starts
it: Publish does, for each branch and tag about to go to GitHub, when the repository's
[Before each push](/git-hosts/#before-each-push) picks the pipeline. **New pipeline** offers it as **Before publishing
to GitHub**, and the Publish dialog's **Make one** opens that dialog with it picked.

It runs on the commit about to go out, with **no commit status**. Nobody starts it, as for a schedule: it never waits
for approval to start, and its agent, prompt and tool nodes run as the person their `when-no-starter` names. The push
goes when the run succeeds.

`github.event` has `ref` (such as `refs/heads/main`), `ref_name`, `commit`, `object` (an annotated tag's own object,
else the commit), `commit_count` (new commits beyond what GitHub has), `host` (`github`), `owner` and `name` (the
repository on GitHub), `attempt` (this check's id) and `tags`: on the first push of the default branch, the tags
going with it, each with `name`, `object` and `commit`. A file that declares params gets them as `inputs.*` and keeps
these fields.

### Patterns and events copied from the file

Patterns are globs, such as `release/**`, and `!` excludes, such as `!docs/**`. An empty list means all, with the
exceptions Gitea Actions has too: for a push, setting only **Branches** means tag pushes don't match, setting only
**Tags** means branch pushes don't match, and **Paths** never filters tag pushes. On a new
[shared pipeline use](/pipelines/shared/#use-a-shared-pipeline) the events are copied from the file's
`on:` once; check them, then save. A `pull_request_review` without `types` copies all three
activity types, a `release` without `types` all five, a `registry_package` without `types` both, `issues`
without `types` all ten, and `issue_comment` without `types` all three, as Actions runs them on all of them. `on: repository_dispatch` is copied with its `types`; whatever called GitHub's dispatch API needs the pipeline's URL, from **Create URL**. `on: drive` and `on: workflow_run` are copied with Anorak's
filters; a workflow [moved from the code](/pipelines/workflows/#move-them-to-anorak-pipelines) can't bring either, since Actions
waits for workflows by their `name:` and Anorak for pipelines.

## Conditions and settings from the event

An event can look at what happened before it starts anything, and hand parts of it to the pipeline, so one pipeline
serves many cases: `/deploy staging` and `/deploy production` run the same file with another `environment`. In a
pipeline file both go under the event:

```yaml
on:
  issue_comment:
    commands: [/deploy]
    if: github.event.sender_can_write && github.event.is_pull
    inputs:
      environment: ${{ github.event.command.args }}
  registry_package:
    package_types: [container]
    if: "!contains(github.event.package.version, '-rc')"
    inputs:
      environment: staging
      version: ${{ github.event.package.version }}
  workflow_call:
    inputs:
      environment:
        required: true
      version:
        default: latest
```

- **`if:`** is one condition, as a job's `if:`, with or without `${{ }}`. When it's false the event starts nothing:
  no run, no status and no line in **Runs** or its Activity, as for a comment that isn't one of its commands. A
  status branch protection requires then stays pending, so don't put a condition on a pipeline whose status is
  required, or let another event post it.
- **`inputs:`** fill the pipeline's settings, each with text, `${{ }}` parts of the event, or both. They go over the
  setting's default (or a shared pipeline's saved value). When the result is empty, such as a `/deploy` with nothing
  after it, the setting keeps that value. A value the setting doesn't take, such as `/deploy prdo` for a choice, gives
  a failed run that says so.
- Both read the event and nothing else: `github.event`, `github.event_name`, `github.ref`, `github.ref_name`,
  `github.sha`, `github.actor` and `github.repository`. Secrets, variables, `env` and other jobs aren't known yet.
  [Events](#events) lists each event's fields.
- Anorak adds two fields to every event, for these and for the pipeline's own jobs: `github.event.sender_can_write`,
  whether whoever caused the event can write the repository's code, and `github.event.sender_is_admin`, whether they
  manage the repository. Both are false when nobody did, as for a webhook.

On the Starts on page, and in an event's card on a shared pipeline's page, each event has both as a form:

- **Only if** has a row per condition, and all must be true: what to look at (who did it, the command, a title, a
  label), how to compare it, and with what. **+ condition** adds one. A condition the rows can't show, such as one with
  `||`, stays as text in one field.
- **Settings for this event** lists the pipeline's settings, each with a choice: its usual value, a part of the event
  such as **Words after the command**, **A fixed value…** or **Write it yourself…**, which takes `${{ }}` text. A line
  under them says when the picked text can come from anyone.

![The Comment card: a /deploy command, two Only if rows, who did it can write the code and on a pull request is yes, and the setting environment filled with the words after the command](../../../assets/pipelines-event-conditions.png)

A condition only holds runs back. Runs of people who can't write the code still wait for approval, and a fork's still
get no secrets, whatever it says.

**Text from outside.** Anyone who can comment or open an issue writes the text of a comment, a title or a command. As a
setting it's plain text, never an expression, but a step that pastes `${{ inputs.environment }}` into a `run:` script
runs it as part of the script. Pass it through `env:` and read `"$ENVIRONMENT"`, or give the setting `type: choice`, or
a condition on `github.event.sender_can_write`.

A [shared pipeline](/pipelines/shared/#use-a-shared-pipeline)'s events can have both too: they're copied from its file
with the events, you change them on its page, and the REST API and the agents' tools set them as `if` (one condition) and `inputs` (each
`name=value`). A schedule has neither, since it has no event to read, and neither has a workflow in the code: Actions
doesn't know them.

## Scheduled runs

A pipeline that starts on **Schedule** runs on the default branch's latest commit at the times its cron
expressions name, and posts its `anorak/<name>` status there, as a push would.

- Cron expressions have five fields, such as `0 3 * * 1` for Mondays at 03:00, or a shortcut such as `@daily` or
  `@every 6h`. They are in UTC unless one starts with `CRON_TZ=`, such as `CRON_TZ=Europe/Berlin 0 3 * * *`.
- Scheduled runs stay at least 5 minutes apart; saving it or turning it on counts its next time from then. Saving
  refuses entries that together would run more often in the coming week, and a cron that never runs.
- Nobody starts a scheduled run, so its agent, prompt and tool nodes run as
  [the node's `when-no-starter:` person](/pipelines/nodes/#who-an-agent-node-runs-as). The pipeline file sees `github.event_name` as
  `schedule` and the cron expression as `github.event.schedule`, as in Gitea Actions; with `workflow_dispatch` inputs
  `github.event_name` is `workflow_dispatch`, as for a push.
- A run that's still going when the next time comes makes that time pass without a run.
- Times missed while the server was down, or while the pipeline was off, don't pile up: after a restart an overdue
  pipeline runs once, and a re-enabled one waits for its next time.
- An archived repository, or one with Actions turned off, skips its scheduled runs.

## Run now

Every pipeline with a start rule has **▶ Run ▾** for everyone who can write to the code repository, whatever starts it:

- **▶ Run now** opens a form that picks the **Code ref** (a branch or tag of the code repository) and the settings for
  this run only, and runs the pipeline's live version: production for a pipeline from a linked repository, the
  version or tag this repository runs for a shared one. The menu names it: *The live version (8)*, or *Version 5* or
  *Tag v1.2* for a shared one kept to a version. It posts the pipeline's `anorak/<name>` status on the commit,
  as any other run of it does. There's no version to pick: to run changes that aren't live yet,
  [try them](/pipelines/build/#try-first).
- **▶ Try my unsaved changes** shows while you have changes, and runs them once with
  [Try first](/pipelines/build/#try-first), posting no status (**▶ Try my draft** on an agent's draft).
- The menu ends with *Run one node: open it and use Test this node*: running a single node stays on the node
  ([Test a node](/pipelines/build/#test-a-node)).

There's no **Run by hand** event to add any more; a `workflow_dispatch` already in a pipeline file stays as written.
Workflows in the code are unchanged: their **▶ Run** needs `workflow_dispatch`, as on GitHub (see
[workflows](/pipelines/workflows/)).

A pipeline file nothing starts on its own (no `on:`, or only `workflow_call` for one other pipelines call) still gets a
start rule with only **▶ Run now**, in its own repository and in each repository linking it: its Starts on page says
so, and the list says *Only ▶ Run now* (or *called by 2* when other pipelines call it).

Pipelines that are off can be run too. [Testing a node](/pipelines/build/#test-a-node) takes the same right, but runs only that
node, with what a run gave it, and posts no status.

Over the [REST API](/pipelines/runs/#over-the-rest-api) and from agents, the same right runs any pipeline, with or
without `workflow_dispatch`. There a run may also pick another version than the one the pipeline uses: such a *debug
run* posts `anorak/<name> (debug)`, so it never stands in for the pipeline's real status. Agents run their own changes
by [trying their draft](/pipelines/build/#try-first) instead.

A [draft run](/pipelines/build/#try-first) is neither: it runs unsaved changes or a draft, not production, and posts no status
at all, not even a debug one. It isn't one of the pipeline's runs: no last run,
no dots, no history, and real runs never cancel it, nor it them.
