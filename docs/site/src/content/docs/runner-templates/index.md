---
title: Runner templates
head:
  - tag: title
    content: "Runner templates for Actions runners | Anorak"
description: Describe the instance's Actions runners as files in the fleet's hidden repository, a template per kind of runner and a count for each.
---

The instance's **fleet** is the set of Actions runners Anorak keeps for it, described by files in a
[private repository Anorak keeps for it](#where-the-fleet-is-kept):

- a **runner template** per kind of runner: the labels its runners take, the job image they run steps in, their CPU
  and memory, and which repositories' jobs they take
- **fleet.yaml**: how many runners of each template, such as 5 Go, 2 Maven, 4 Python and 1 deploy runner

Anorak runs the fleet's runners as [runner containers](/install-and-upgrade/#containers-for-actions-runners)
on this machine, and keeps them as the applied fleet says. A template either names a job image with `from`, or has a
recipe (`packages`, `run` or a `containerfile`) that Anorak [builds](/runner-templates/files/#image-builds) into an image for it. A template
that takes only some repositories' jobs can keep [caches](/runner-templates/files/#caches) between them.

This page sets the fleet up and runs it. [Template files](/runner-templates/files/) describes the files and the
rules its runners follow.

## Add runners

The quickest way to runners: **Site Administration → Actions → Runners → Add runners** opens a form, and Deploy starts
them. Nothing to set up first.

Add runners needs systemd, which runs the runner containers with rootless Podman: Linux and Windows (WSL2) have it. On
macOS, or on a machine systemd doesn't run (WSL without systemd, or Anorak in a container), the button is greyed out
and says why, and so is the Fleet page's. Register runners on another machine instead, as [Runners](/pipelines/runs/#runners) describes.

1. **Kind**: **Ubuntu** takes `ubuntu-latest` and `ubuntu-24.04` jobs on Gitea's Ubuntu 24.04 runner image, **Ubuntu
   22.04** takes `ubuntu-22.04` jobs, and **Custom image** runs the image you name with the labels you give it. Once the
   fleet has templates, the form lists them first, with **+ New kind** after them; picking one changes it.
2. **Labels** are what a workflow's `runs-on` matches. **How many** goes from 0 to 32; 0 stops that kind's runners.
3. **CPUs each** and **Memory each** are each runner's limits, 2 CPUs and 3G to start with.
4. **Each runner**: **Stays up** (long-lived) starts jobs fast and keeps downloaded images, but its jobs can't run
   `docker build`. **Fresh for each job** (per-job) is clean every time and its jobs can use Docker, but it downloads
   its image for each job. See [Docker in jobs](/runner-templates/files/#docker-in-jobs).
5. **This machine** shows the fleet's peak CPUs and memory after the deploy against this machine's.
6. Click **Deploy**.

The first deploy makes the fleet's [hidden repository](#where-the-fleet-is-kept) and keeps the settings there. Every deploy is a commit by you on its default branch,
applied at once, so each change has a history you can look at and undo. The dialog ticks off each step and counts the
runners as they become ready; they show on the Runners page with a `fleet: <template>` label. The first start downloads
the image, which can take a few minutes, and closing the dialog doesn't stop it.

- **Runners in the way.** A label belongs to one place only. When a runner container outside the fleet already takes
  one of the labels, the form says so and removes it as part of the deploy (untick to keep it, which stops the
  deploy). One running a job ends that job when it goes. It's removed only once the deploy applies; until then it keeps
  running. Any other runner with one of the labels stops the deploy: change its labels or delete it first. The form
  also names the labels it took that the new runners don't, whose jobs wait until another runner takes them.
- **A protected default branch.** When the fleet repository's default branch takes no direct commit, Deploy opens a
  pull request instead, and a site administrator's merge applies it.
- **Changes waiting for Apply.** When `runners/` on the default branch has changes nobody applied yet, the form says so
  and Deploy waits: apply or undo them on the Fleet page first, so a deploy never applies changes nobody looked at.
- **What the form doesn't show.** Templates with image recipes, job rules, secrets or caches show their count only in
  the form; edit the rest on the Fleet page's [Edit tab](#edit-the-fleet).

The other runners pages show site administrators a link to the form instead. The same deploy is
`POST /api/v1/admin/actions/fleet/deploy`, described under [Apply the fleet](#apply-the-fleet).

![The Add runners form on the Runners page: Ubuntu, labels ubuntu-latest and ubuntu-24.04, 3 runners of 2 CPUs and 3G that stay up, this machine's capacity after the deploy, a runner container in the way that the deploy removes, and the note about the repository the first deploy makes](../../../assets/admin-add-runners.png)

<a id="pick-the-fleet-repository"></a>

## Where the fleet is kept

Anorak keeps the fleet's files in a repository it makes itself, the first time a site administrator deploys with
[Add runners](#add-runners) or saves a draft on the [Edit tab](#edit-the-fleet). Until then, **Site Administration → Actions →
Fleet** says there is no fleet yet and offers both. Nothing to pick or set up.

- **Its name** is `fleet-` and six letters and digits, such as `alex/fleet-3f9a1c`, so it never takes a name you use.
- **It belongs to** the site administrator who made it, and it's private: its owner and site administrators can open
  it. Its page says it's the instance's fleet, with a link to the Fleet page.
- **It's hidden** from every repository list, search and count, like a repository's own pipeline store, so it never
  counts against a repository limit. The site administration's repository list tags it `fleet repository`.
- **It stays the fleet's.** While it is, it can't be made public, archived, transferred or made a pipeline repository.
  A rename keeps it.
- **Changes** reach it as [drafts](#drafts-and-promote) from the Edit tab and agent tasks, and as deploys and agent
  proposals. A site administrator can also
  clone it with **Clone** on the Fleet page's repository bar (or `repository.clone_url` and `ssh_url` in
  `GET /api/v1/admin/actions/fleet`) and push to its default branch, which then waits for **Apply**.

Before this, a site administrator picked a pipeline repository for the fleet. The first start after the upgrade moves
it into a hidden repository by itself, without changing a running runner:

- A private repository of a site administrator that holds only `runners/`, a README and dotfiles, and that nothing
  else uses, becomes the hidden repository: it stops being a pipeline repository and is renamed `fleet-` and six
  letters and digits. Its old address redirects.
- Anything else (an organization's repository, one with pipelines, a linked or public one) stays as it is, and its
  `runners/` folder is copied into a new hidden repository: the applied version first, then the changes nobody
  applied yet as a second commit, which waits for **Apply**. Runners keep their images. The old repository keeps its
  copy of `runners/`, which no longer does anything, so delete that folder when you like.

The Fleet page's Status tab says which happened, once, until you dismiss it. When a move can't finish, the old
repository stays the fleet's, the Status tab says why, and the next start tries again.

The bar at the top of both tabs names the fleet repository with a lock, tags it **hidden from lists**, shows the
production version (each commit on its default branch is one), and has **Clone**: its HTTPS and SSH addresses with
Copy, and a link to open it as a repository.

The **Status** tab checks `runners/` on the repository's default branch and keeps checking while it's open: every
3 seconds while something moves (an image builds, a runner starts or leaves, a job runs), else every 12 seconds, and it
pauses while the browser tab is hidden. A push, a merge or a runner that becomes ready shows up without a reload. What
you ticked and the rows you opened stay as they are, unless the default branch moves on. The tab shows:

- **Applied**: the commit the runners follow, who applied it and when. Once the default branch moves on, this becomes
  **Pending changes**: how far it is ahead of the applied commit, with a link to compare them, and what an apply would
  change in each template (its count, or which fields change and whether its runners may be replaced). Problems in the
  files are listed here as `file:line field: message`.
- **Image builds**: each image of the last approval, built, building or failed. A failed build's log opens under it.
- **Runners**: each applied template with its labels, image, resources, lifetime and job rules. Open one to see its
  runners: their state (busy with a job, ready, starting, leaving), act_runner version, the applied commit they came
  from, their current job and since when.
- **Capacity**: the fleet's peak CPUs and memory against this machine, with the runner containers outside the fleet
  outside it, and whether the machine enforces the templates' limits.

![The Fleet page's Status tab: the bar names the hidden alex/fleet-3f9a1c with a lock, hidden from lists, production version 5 and Clone; master is 3 commits ahead of the applied commit, deploy's secrets change, go goes from 3 to 5 runners, maven is new and python is removed; Apply with its two confirmations, one ticked; the applied templates with their runners; and the capacity bars over this machine's](../../../assets/admin-fleet.png)

When you have a draft of the fleet, the Status tab says so under the bar: when it was saved, how many files it changes,
and **Open your draft**. Agent tasks' drafts with changes are listed under it, each opening on the Edit tab.

On the admin **Runners** list, each fleet runner has a `fleet: <template>` label that links to the Fleet page.

When the fleet repository is deleted, the instance has no fleet repository any more, and the Fleet page says so: the
next deploy or saved draft makes a new one. An applied fleet keeps running: nothing changes until the next apply. To stop the fleet, set every count in
`fleet.yaml` to 0 and apply that.

## Apply the fleet

A site administrator's merge of a pull request into the fleet repository's default branch applies by itself, and so does
[Promote](#drafts-and-promote). Anything
else waits for a site administrator's **Apply** on the Fleet page: a push, a merge by someone else, an auto-merge.
Apply applies the commit the page shows. When the branch moves on, the page shows the new commit's changes and asks
for its confirmations again.

A fleet with image recipes is approved first: its images are built in the background, and the fleet is applied once
they are. The Fleet page shows each image as building, built or failed, with the end of a failed build's log. A newer
commit on the default branch, or a newer approval, makes an approval that is still building stale: its build stops and
it's skipped. The newer commit needs its own merge or Apply.

Applies take turns, and each one is in the audit log with who applied which commit and what they confirmed. An apply
is refused when:

- a file has problems, or a template uses something that can't be applied yet
- an image fails to build, or packages are turned off on the instance (built images are kept there)
- a repository in a template's `repos` doesn't exist
- a runner outside the fleet carries one of its labels. The message names the runner and where it is registered:
  change its labels or delete it, then apply again

Two things need a confirmation before an apply, and a merge that needs one waits for Apply, with the reason on the
page:

- **Limits aren't enforced.** The machine doesn't hand containers the cpu and memory controllers, so a runner can take
  more than its template allows.
- **Over capacity.** At its peak the fleet takes more CPUs or memory than the machine has. The peak counts the new
  fleet's runners, the runners on their way out, and the runner containers outside the fleet.

A confirmation holds for the commit it was given for only. The Fleet page shows the applied commit and, for each
template, how many runners it wants and how many are ready, starting and leaving.

Site administrators can apply through the API, with a token that has the admin scope.
`GET /api/v1/admin/actions/fleet` answers the fleet's status: the default branch's head against the applied fleet,
with the changes an apply would make, the applied templates with their runners, versions and current jobs, the last
apply that didn't apply, and the machine's capacity. `POST /api/v1/admin/actions/fleet/apply` applies the head, with
the `commit` you checked and `confirm_limits` or `confirm_capacity` for the confirmations. It is checked and audited
like the Apply button. A refused apply answers 422 with the reason, the confirmations it needs in `needs`, or
`already_applied` when the runners already follow that commit.

`POST /api/v1/admin/actions/fleet/deploy` deploys the runners of one template in one call: it writes the template and
its count in `runners/` as one commit by you on the fleet repository's default branch and applies that commit. With no
fleet repository, it first makes the [hidden one](#where-the-fleet-is-kept). Send the fleet repository's `repo_id`
and `head` as `GET /api/v1/admin/actions/fleet` answers them (0 and empty when there is none), then either `template`,
one the fleet has, or the new template's `labels`, `from`, `cpu`, `memory`, `lifetime` and optionally `name` (else
named after its first label), and `count`. `remove` lists runner containers outside the fleet that carry one of the
labels, to remove once the commit applies. With `check`, it answers what a deploy would do and writes nothing:
`problems`, `refusals`, the runners in the way in `clashes`, the confirmations it `needs`, the `capacity` after it, and
`protected` when the default branch takes no direct commit, in which case a deploy opens a pull request instead
(`pull_url`) and applies nothing until a site administrator merges it. A deploy that can't run answers 422 with the
same fields; a `head` that moved answers 409. A deploy refuses while the default branch has changes to `runners/`
that aren't applied yet, so it never applies changes nobody looked at: apply or undo them first.

## Drafts and Promote

Each site administrator has their own draft of the fleet, kept apart from production, the fleet repository's default
branch, as with pipelines. Saving changes into a draft runs nothing and applies nothing, even when a file has problems.
**Promote** makes the draft production and applies it, in one step: it merges the draft as you, with your note, and
applies the merged commit with what you confirmed. An agent task's draft of the fleet is promoted the same way, by any
site administrator. Promote takes only changes to `runners/`: a draft that also changes other files, such as one
written with Git, is refused with their names.

- **Production moved on.** When production took changes after your draft left it, Promote asks you to update the draft
  first. Files you both changed in ways that don't combine need a choice: yours or production's.
- **Confirmations.** Promote shows the changed files, what applying them on this machine needs confirmed, and which
  secrets a changed restricted template hands to which repositories' jobs. Nothing merges until the confirmations are
  given.
- **Approvals.** When the fleet repository's default branch asks for approvals, Promote asks the people you pick and
  waits. It merges by itself once approved, and that merge waits for **Apply** like any other.
- **No runner containers here.** On a machine without runner containers, production still takes the change and its
  apply waits for a machine that has them.
- **Versions.** Every change to production is a version, with its note, who made it and who approved it. **Restore**
  puts `runners/` back as it was in a version, everything in it included, as a promote of its own. Files outside
  `runners/` stay as they are. [History](#history) lists them.

### History

**History**, on the Fleet page's repository bar and on the Edit tab's bar when you have no draft, opens
**Site Administration → Actions → Fleet → History**: every version of production, newest first, 30 a page, numbered
from the oldest. They are the commits on the fleet repository's default branch, following first parents, so a change
someone pushed with Git is a version too. Each row has the version's note, who made it and when, and:

- **production** on the version production is now
- **reviewed by** who approved its pull request, besides the person who merged it
- **drafted by** the agent and the task's driver, for an agent task's draft someone promoted
- **pushed with git** for a commit with no pull request behind it. Anorak's own commits, such as the one Add runners
  writes, aren't marked. It is a hint, not a record of how the commit arrived: who made it shows either way

**Restore** opens the Promote dialog with what putting that version's `runners/` back changes, and the confirmations
applying it here needs. Going back is a new version, so nothing is lost and you can restore the newer one later. A
version that had no `runners/` folder has no Restore. When production asks for approvals, the restore waits for the
people you picked; History says so, with **Open review** and **Take back**, and offers no other Restore until it is
merged or taken back. **Clone** gives the fleet repository's addresses, as on the Status tab.

![The Fleet page's History: version 8 in production, by alex with the note "Set go to 5 runners, add the maven template"; version 7 reviewed by sam; version 6 drafted by Claude for alex; version 5 pushed with git by sam; each older version with a fleet has Restore, and Clone sits beside Status and Edit](../../../assets/admin-fleet-history.png)

Through the API, with a token that has the admin scope:

- `GET /api/v1/admin/actions/fleet/draft` reads your draft, or an agent task's with `branch`: its head, production's
  head, the files it changes, the files with the blob each save starts from, its pull request while it waits for
  approvals, and the agent tasks' drafts. `PUT` saves `files` (`path`, `op` of `create`, `update` or `delete`,
  `content`, `blob`) at the `head` you read, or with an empty `head` starts your draft from production. `DELETE` with
  `head` throws the draft away. `POST .../draft/update` with `head` brings production's changes in, with `choices`
  (`mine` or `production` per file) for the clashes.
- `GET /api/v1/admin/actions/fleet/promote` answers what Promote would do: the files, the confirmations it needs, the
  version production becomes and who can approve. `POST` promotes with the `head` and `base` it answered, `note`,
  `confirm_limits`, `confirm_capacity`, and `reviewers` or `teams` when approvals are needed. The answer has the new
  version and how its apply stands (`applied`, `building`, `waiting`, `refused` or `skipped`), or `waiting` with the pull
  request.
- `GET /api/v1/admin/actions/fleet/versions` lists the versions, newest first, by `page` and optionally `file`.
  `GET /api/v1/admin/actions/fleet/restore?commit=<version's commit>` answers what a Restore would do, and `POST` with
  `commit` and `base` restores it.

A draft or head that changed since you read it answers 409 with `stale`, a production that moved on 409 with `behind`,
and missing confirmations 422 with `needs`.

## Try a template

Before you merge a change to a template, a site administrator can try it on one job: Anorak builds the template as it
is on a branch of the fleet repository, starts one runner from it, and that runner takes the job you picked and nothing
else. Nothing reaches the fleet: the image is kept as a file for that runner only, never in the packages registry, and
both go when the trial ends. The base images are looked up when you start the trial, and the build uses exactly those.

What a trial's job gets, and doesn't:

- **No secrets.** A secret the job names reads as an empty string, as for a secret that doesn't exist. `GITHUB_TOKEN`
  and `GITEA_TOKEN` are there, but they only read the job's own repository: `git clone` and `git fetch`, LFS downloads
  and `GET` requests under `/api/v1/repos/<owner>/<repo>/`. Anything else, a push, an API write, another repository,
  packages, answers as if no one were signed in. The run's variables and its own artifacts work as usual.
- **Docker** in the job, as on a [per-job runner](/runner-templates/files/#docker-in-jobs), and any container options.
- **No caches**, whatever the template's `cache` says.
- **One job, for at most an hour**, the image build included. The runner is removed when the job ends, when the hour is
  up, when someone stops the trial, or when the site administrator who started it no longer is one.

The job is one whose `runs-on` labels are all the template's, from any repository: a waiting job is taken as it is,
and a job that finished in the last 7 days, in a run that finished, is re-run for the trial, as the person who starts
it. The jobs that need it run again too, on their usual runners. While the trial runs, no other runner takes its job,
and the job's page says why: "Reserved for a trial of runner template go, started by alex." A job that waited for a
trial that ended without taking it goes back to its usual runners; a job re-run for it is cancelled. If Anorak stops
while it starts a trial on a finished job, the trial ends as `failed` when Anorak is back; the job's re-run, if it
started, runs on its usual runners.

At most 4 trials run at once. The last 10 that ended stay listed, with how they ended: the job's result (`success`,
`failure`, `cancelled`), `timedout`, `stopped` or `failed`, why, and the end of the build's log when the image didn't
build.

Trials need [runner containers](/install-and-upgrade/#containers-for-actions-runners) on this machine, so they
run on Linux and Windows (WSL2), not on macOS.

### On the Fleet page

1. Open **Site Administration → Actions → Fleet**. The **Trials** box on the Status tab lists the active trials, then
   the last 10 that ended.
2. Click **Try a template**. Pick the **Branch**, newest first, with the commit it's at; the default branch isn't
   offered. Pick the **Template**: the ones changed on that branch come first and say so.
3. Pick the **Job**. Waiting jobs come first, then finished ones, which say that they will be re-run. A job whose
   workflow names a secret or asks for write permissions says what it may need, such as
   `may need secrets.MAVEN_REPO_TOKEN`.
4. Click **Start trial**. When the branch moved since the list was read, or the trial can't start, the dialog says why
   and reads the branch again: check the list and start again.

The trial's row shows the template, the branch and commit, its job, its state (building image, starting, waiting for
its job, running), the time it has left and who started it, without reloading the page. **Stop** ends an active one.
A trial that ended shows how, when, the requests its job made that a trial refuses ("refused: POST …"), what it may
have needed, and the end of the build's log when its image didn't build. Active trials count in **Capacity** as
outside the fleet; they don't hold up an apply.

On the Edit tab, a saved draft's **Try template** opens the same dialog on the draft, with its first
changed template filled in.

![The Fleet page's Trials box: a maven trial running and a go trial building its image, each with Stop, then a python trial that succeeded and a deploy trial that failed, with the request it was refused and the secret it may have needed](../../../assets/admin-fleet-trials.png)

### Through the API

With a token that has the admin scope:

1. `GET /api/v1/admin/actions/fleet/trials/jobs?branch=<branch>&template=<template>` lists the jobs the template on
   that branch could take, at most 50, waiting ones first, each with `rerun` when it would be re-run and `hints`: what
   it may need that a trial doesn't give, such as `may need secrets.NPM_TOKEN`. `commit` is the branch head the list
   was read at.
2. `POST /api/v1/admin/actions/fleet/trials` with `branch`, that `commit`, `template` and `job_id` starts a trial. A
   branch that moved since, a template with problems, a job whose labels aren't all the template's, a running job, or a
   fifth trial answers 422 with the reason.
3. `GET /api/v1/admin/actions/fleet/trials` lists the trials: `phase` (`building`, `creating`, `loading`, `ready`,
   `running`, `deleting`, `ended`), then `outcome` and `message`, the job's `hints`, and in `refused` the requests its
   token made that a trial refuses, such as `PUT /api/v1/repos/alex/webapp/contents/x`.
4. `POST /api/v1/admin/actions/fleet/trials/<id>/stop` stops one: its job is cancelled and its runner removed.

Starting and stopping a trial are recorded in the audit log.

## Edit the fleet

The **Edit** tab changes the fleet's files without a clone. It opens `runners/` as the fleet repository's default
branch has it:

- **Templates and counts**: a card for each template with its runners, which `−` and `+` change, 0 to 32 each and 64
  in all.
- **Add template** asks for the new template's name, then opens its form. A pipeline's warning that no runner has a
  label opens it on a new template for that label: see [Pipelines → Runners](/pipelines/runs/#runners).
- Click a card to open its form: labels, the image (`from`, packages and run lines), resources, lifetime, and the job
  rules (repositories, refs, events, secrets). Caches show read-only. A template built from a `containerfile` shows
  its Containerfile as a link: change it in the repository. Each field shows its problems under it. Anything the form
  can't edit, and the caches, can be edited on the template's **YAML** tab.
- **Delete** removes a template's file and its count. A template with a build context folder can't be deleted here:
  delete the folder and the file in the repository.

The editor changes the files' text and keeps their comments and order. Your edits are kept in the browser tab until
you save or discard them. When a file changed since your edits started, Save says so: discard the edits and make them
again. When an edit can't be saved, its error shows next to it and the rest of that file waits: **Retry** sends it
again, **Discard this edit** drops it, and Save waits until one of them is done. Renaming a template isn't offered:
add one with the new name and delete the old one.

### Your draft

The Edit tab opens on [your draft](#drafts-and-promote) when you have one, and on production when you don't. Once a
draft exists, a switch next to the tabs moves between **Production**, **Your draft** and each agent task's draft
of the fleet. Production then shows read-only, with **Open your draft**; an agent task's draft is read-only for
everyone but the task's driver.

- **Save draft** saves your edits into your draft, the first time starting it from production. Nothing runs or
  applies.
- A saved draft's bar says when it was saved and how many files it changes, with **Try template**
  (a [trial](#try-a-template) of the draft), **Discard draft** and **Promote to production**.
- When production took changes after your draft left it, the bar says so and **Update draft** brings them in. Files
  you both changed in ways that don't combine need a choice: yours or production's.
- **Promote to production** opens one dialog: a note, the diff of each changed file, what applying it here needs
  confirmed (such as going over this machine's capacity), the secrets it hands to jobs, and the version production
  becomes. **Promote and apply** merges and applies in one step, and the Status tab shows the result. On a machine
  without runner containers it's **Promote**: production takes the change, and its apply waits. When the fleet
  repository asks for approvals, it's **Ask to promote**, and the bar shows the review until it merges.
- On production, the bar shows the version in production, when it was promoted and by whom.

![The Fleet page's Edit tab under the same bar: cards for deploy, go, python and a new maven template, go set from 3 to 5 runners, the maven template's form open with its image, resources and job rules, and the draft bar with 2 unsaved changes and Save draft](../../../assets/admin-fleet-editor.png)

A task's agent can list the templates and write changes into the task's own draft of the fleet, which a site
administrator promotes from its card in the chat or from here: see [Runner templates from a
task](/ai-workspace/sharing/#runner-templates-from-a-task).

## Runners

Each runner is a container in your account's Podman, with its own Docker inside. Its labels point at
the template's image, like `go:docker://golang:1.27`, or at its built image by digest, like
`go:docker://fleet.anorak.invalid/go@sha256:…`. The template's `cpu` and `memory` are its limits.

- **per-job:** a runner takes one job. When the job ends, its container, Docker and registration are removed and a
  fresh runner starts. Every job starts with an empty Docker: a `from` image is pulled each time, and a built image is
  loaded from Anorak before the runner takes its job. Jobs can use the runner's Docker, for `docker build` or
  `docker run`.
- **long-lived:** a runner stays up and keeps its images. When its template changes, it takes no new jobs and is
  replaced once its job ends. The replacement starts beside it. Jobs get no Docker and only some container options:
  see [Docker in jobs](/runner-templates/files/#docker-in-jobs).

A runner with a built image takes no job until the image is in its Docker. Its Docker never pulls an image it already
has, and a built image's name never resolves, so a job never runs on another image than the one built.

When a template asks for fewer runners, idle ones go at once and busy ones after their job. Anorak checks the runners
every 30 seconds and whenever a job ends. It starts a stopped long-lived runner again and replaces a stopped per-job
one; a runner deleted on the Runners page is replaced too. After a restart of Anorak, it finishes whatever it was doing.

The job image needs what the steps use: a shell, and Node for JavaScript actions such as `actions/checkout`.

## Problems

Each problem names its file, line and field, such as:

```
runners/templates/go.yaml:3: image.from: must be an image reference like golang:1.27
runners/fleet.yaml:2: rust: no template runners/templates/rust.yaml
```

In `runners/`, `runners/templates/` and a template's own folder, links and submodules are refused, and in a
`containerfile` template's whole folder. A `.yml` file in
`runners/` or `runners/templates/` is refused too, so `go.yml` and `go.yaml` can't both exist. Other folders under
`runners/` aren't read.
