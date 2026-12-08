---
title: What starts a pipeline
description: The Starts on page, start rules in the pipeline file, every event and its filters, and scheduled, manual and debug runs.
---


A pipeline says what starts it in its own file, like a Jenkins job (see [In the file](#in-the-file)), so what starts
it is part of your draft and goes live with Promote. The first card of its graph is **Starts on**, with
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
- **On**, at the top, turns the pipeline on or off at once, outside your draft, for repository admins. A pipeline that
  isn't in production yet shows it greyed, *goes on when promoted*.

Changes on the page join your draft like any other edit and go live when you promote. In the list, each pipeline says
what starts it in the version you're looking at, your draft or production, or *not started*, or *called by 2* when
other pipelines call it.

![The Starts on page of a pipeline: Push and Pull request cards, + Add an event, the status and newer-run row, and the On switch](../../../assets/pipelines-starts-on.png)

A shared pipeline that other repositories use gets its events from each of them instead (see
[Use a shared pipeline](/pipelines/repositories/#use-a-shared-pipeline)), unless it
[runs in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository) too.

## In the file

Each pipeline of a repository's store says what starts it in its own file, so the rule is part of your draft, goes
live with [Promote](/pipelines/build/#promote-to-production), and travels with the file. The Starts on page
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
  waits for) and `results`. Every event and filter under [Events](#events) can be written.
- `workflow_dispatch:` means it can be run by hand. A file with only `workflow_call` is started by nothing: other
  pipelines call it. A file without `on:` starts nothing either.
- The pipeline runs with its settings' defaults: a setting that is required and has no default is a problem. To run the
  same pipeline twice with different settings, copy it, or call it from a second small pipeline with a workflow node.
- Gitea's own Actions never start these files, so only Anorak reads these words.

When the store's production branch moves (a promote, or a push by hand), Anorak brings the repository's start rules in
line with the files, and does it again when the **Pipelines** page opens, in case one was missed: a pipeline with events
gets a start rule, one whose file changed gets it updated, and one whose file is gone or starts nothing any more loses it
(its runs stay on **Runs**). A file renamed in one go keeps its start rule, runs and history. A new start rule is on,
except after the merge of a [workflow move](/pipelines/#move-existing-workflows), which turns its pipelines on with the code
repository's pull request. If a push by hand breaks a start rule (`on:` can't be read, or another pipeline posts the same
status), the pipeline keeps the rule it had. A pipeline file that a trigger made before start rules lived in files (see
[Coming from a pipeline repo and triggers](/pipelines/#coming-from-a-pipeline-repo-and-triggers)) still runs
from that trigger, and gets no start rule of its own until that trigger is gone.

To move triggers made before start rules lived in files into them, a site administrator runs `anorak admin pipelines
convert-triggers` once, with the server running: it prints what it would do, and with `--write` (and `--repo owner/name`
to limit it, `--as username` for the commits' author) writes each trigger into its file, one commit per store, and makes
it the file's start rule. A trigger it can't write that way keeps running as it is, and is listed with why: it runs a tag
or another branch, its settings differ from the file's defaults, or another trigger already holds that file. It also
lists files whose `on:` will start them for the first time.

A pipeline's **On** switch, on its Starts on page, turns its start rule off or on at once (repository admins); there is no
**Remove**, since its file would bring it back. The form of a [shared pipeline](/pipelines/repositories/#use-a-shared-pipeline), the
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
  last change). Read them with `${{ toJSON(github.event.files) }}`. A file with params runs as `workflow_dispatch`
  and loses them, as for every event: give such a file `on: workflow_call` with `inputs:`, whose jobs keep
  `github.event`. Agents publish artifacts as the person they work for, so these runs start at once; an artifact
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
  have ended: success (ticked on a new card), failure or cancelled. Runs started by hand and re-runs count; a
  debug run doesn't. Renaming a pipeline it waits for, or its repository, stops it until you pick the pipeline again.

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
  Assistant notification, a script or another CI. The URL is on the pipeline's page (its Starts on page, or a shared pipeline's page), for repository admins:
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
  - `inputs` sets the pipeline's settings for this run, over its saved values, checked as **▶ Run** checks them.
  - `event_type` names the call. With **Event types** set, only calls naming one of them run.

  It runs on that branch's latest commit with **no commit status**. Nobody starts it, as for a schedule: it never
  waits for approval, and its agent, prompt and tool nodes run as the person their `when-no-starter` names. Each
  call is its own run: a newer call never cancels an earlier one's.

  The answer is JSON: `202` with `run_id` for a started run; `200` with `"started": false` when **Event types**
  leaves the call out; `400` for a body that isn't JSON, `413` past 64 KiB, `422` for a bad `ref`, `inputs` or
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
- **Run by hand**, which lets anyone with write access run it by hand (see [manual runs](#manual-and-debug-runs))
- **Schedule**, which runs on the default branch's latest commit on a cron (see [scheduled runs](#scheduled-runs))

### Patterns and events copied from the file

Patterns are globs, such as `release/**`, and `!` excludes, such as `!docs/**`. An empty list means all, with the
exceptions Gitea Actions has too: for a push, setting only **Branches** means tag pushes don't match, setting only
**Tags** means branch pushes don't match, and **Paths** never filters tag pushes. On a new
[shared pipeline use](/pipelines/repositories/#use-a-shared-pipeline) the events are copied from the file's
`on:` once; check them, then save. A `pull_request_review` without `types` copies all three
activity types, a `release` without `types` all five, a `registry_package` without `types` both, `issues`
without `types` all ten, and `issue_comment` without `types` all three, as Actions runs them on all of them. `on: repository_dispatch` is copied with its `types`; whatever called GitHub's dispatch API needs the pipeline's URL, from **Create URL**. `on: drive` and `on: workflow_run` are copied with Anorak's
filters; a workflow [moved from the code](/pipelines/#move-existing-workflows) can't bring either, since Actions
waits for workflows by their `name:` and Anorak for pipelines.

## Scheduled runs

A pipeline that starts on **Schedule** runs on the default branch's latest commit at the times its cron
expressions name, and posts its `anorak/<name>` status there, as a push would.

- Cron expressions have five fields, such as `0 3 * * 1` for Mondays at 03:00, or a shortcut such as `@daily` or
  `@every 6h`. They are in UTC unless one starts with `CRON_TZ=`, such as `CRON_TZ=Europe/Berlin 0 3 * * *`.
- Scheduled runs stay at least 5 minutes apart; saving it or turning it on counts its next time from then. Saving
  refuses entries that together would run more often in the coming week, and a cron that never runs.
- Nobody starts a scheduled run, so its agent, prompt and tool nodes run as
  [the node's `when-no-starter:` person](/pipelines/nodes/#who-an-agent-node-runs-as). The pipeline file sees `github.event_name` as
  `schedule` and the cron expression as `github.event.schedule`, as in Gitea Actions, unless it has params: then it runs
  as `workflow_dispatch`, as it does for a push.
- A run that's still going when the next time comes makes that time pass without a run.
- Times missed while the server was down, or while the pipeline was off, don't pile up: after a restart an overdue
  pipeline runs once, and a re-enabled one waits for its next time.
- An archived repository, or one with Actions turned off, skips its scheduled runs.

## Manual and debug runs

A pipeline with the **Run by hand** event has **▶ Run** for everyone who can write to the code repository. The form
picks the **Code ref** (a branch or tag of the code repository), the **Version** of the pipeline and params for this
run only. One of the repository's own pipelines runs production, so the form shows it without a choice and links
[Try draft](/pipelines/build/#try-a-draft) for your changes. A shared pipeline lists the version this
repository runs first, then production and the other versions that changed it, newest first, and for a pipeline on
tags its tags, newest first.

A pipeline without it has **Debug run** for repository admins only, so pipelines can be tried without letting every
writer start them. A debug run posts `anorak/<name> (debug)`, so it never stands in for the pipeline's real
status. So does a manual run on another version than the one it uses. Agents start neither: they
[try their draft](/pipelines/build/#try-a-draft) instead, which posts no status.

Pipelines that are off can be run by hand too. [Testing a node](/pipelines/build/#test-a-node) takes the same right, but runs only that
node, with what a run gave it, and posts no status.

A [draft run](/pipelines/build/#try-a-draft) is neither: it runs a saved draft, not production, needs no Run by hand
event and no admin, and posts no status at all, not even a debug one. It isn't one of the pipeline's runs: no last run,
no dots, no history, and real runs never cancel it, nor it them.
