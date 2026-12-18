---
title: Runs
head:
  - tag: title
    content: "Pipeline runs, commit statuses and runners | Anorak"
description: A repository's pipeline runs, the commit statuses they post, a pipeline's activity, the REST API and the runners.
---

**Pipelines → Runs** lists the repository's runs, newest first: its workflows' runs, tagged *workflow*, and its
pipelines' runs, tagged *pipeline*, one row per pipeline run. Each row shows the title, the run's number, event, branch
or tag and who started it, when it started, and how long it took or whether it's still running or waiting. A pipeline
run that never started its file, such as one whose pipeline repository version doesn't exist, reads *Didn't start*
with why. [Draft runs](/pipelines/build/#try-first) are tagged *draft run*. Rows still going update in place; new runs show when you reload the page.

Filter by file or pipeline, status, and branch or tag, or search by title, commit SHA or who started the run. **Job queue**
at the top right opens the queue of Actions jobs waiting for a runner. A workflow run's **⋯** has **View workflow file**,
and **Cancel** or **Delete** for people who can write Actions.

![Pipelines → Runs of a code repository: workflow and pipeline runs in one list, a running one with Show on graph](../../../assets/runs-tab.png)

On a pipeline repository, Runs lists its `self-` workflows' runs and the runs of its pipeline files, tagged with the code
repository that started them, only from code repositories you can read. **Started from** filters by that repository.

**Show on graph** on a pipeline run opens its pipeline with that run drawn on the graph: a pipeline of a linked repository on Pipelines, a
shared one on [its page](/pipelines/shared/#a-shared-pipelines-page) (see [Show last run](/pipelines/build/#the-list-and-the-graph)).
On a workflow run it opens the workflow on Pipelines with that run drawn (see [Traditional pipelines](/pipelines/workflows/)).

The filter's list names the repository's linked pipelines and the shared ones it uses, *Pipeline · name*, and the run's tag
says *pipeline* where a workflow run's says *workflow*.

A run opens on the **Actions** run page of the file it ran, where its jobs, graph, logs and artifacts are:
a row of Runs, a run in **Activity** and the `anorak/<name>` status all go there. A run
that never started a file opens **Runs** with its status and why it failed, and so does any run for someone who
can't read the repository's Actions.

Its **Summary** draws the run on the same graph as Files, top to bottom. The first card says what started it: **Started
by** with the pipeline's event, or for a workflow run **Starts on** with its event and branch, like *push to main*. Each card gets
its status badge and how long it took, updating live while the run goes. A pipeline run draws its pipeline file's own
nodes, and an approval waiting on someone shows *waiting*: approve it on that job's page. Click a card to open its job's
log; a matrix job is one card. **Open in Pipelines** opens the pipeline with this run drawn, for people who can open the
Pipelines tab. Anyone who can see the run sees its graph, also without read access to the pipeline repository. A run the graph
can't draw, such as one whose file it can't read or understand, shows the plain job graph instead.

![The Actions run page of a pipeline run: the pipeline graph with the run's trace](../../../assets/run-page.png)

On that page the buttons act on the whole pipeline run:

- **Re-run** starts a new run with the same commits and params. A pipeline run re-runs as a whole: neither a single job
  nor only the failed jobs can be re-run on their own.
- **Cancel** ends the run.
- Re-run and Cancel need write access to Actions and to the code (for a debug run, started over the API, repository admin).
- Gitea's Actions API does the same: `rerun` starts a new pipeline run (`rerun-failed-jobs` and a job's `rerun` are
  refused), `cancel` and `force-cancel` end the pipeline run, and `approve` approves it.
- An approval node's approval is also at `/api/v1/repos/<owner>/<repo>/actions/runs/<run>/jobs/<job>/approval`:
  `GET` reads it (who can approve, until when, and whether you may decide), and `POST` with `{"decision": "approve"}`
  or `"reject"`, and a `comment`, decides it as its card does, with the same checks: you must be one of its
  approvers and still able to approve. An agent decides one only as its task's
  [Pipelines and Actions](/agent-permissions/) choice allows (on a card under Ask me), and never one its own
  task's run waits on: a run it started, or one on its branch, its pull request or its branch in a pipeline
  repository.
- Some pull requests from forks wait for approval, by Gitea Actions' rule: when the person who caused the event or
  the pull request's author is restricted, or can't write Actions and has had no pull request merged in the
  repository. **Approve** then shows to people who can write Actions, and approves the run. A fork's jobs get
  no secrets and a read-only token either way. The agent, prompt and tool nodes of an approved pipeline file run as
  the writer who approved it, not as the pull request's author; re-running such a run approves it as the person
  re-running it.

## Statuses and branch protection

Each run posts one commit status, `anorak/<name>`, on the commit it ran for (the name is the pipeline's `status`, its
file's name unless the file says otherwise), from Anorak's built-in user
`gunter`. It's pending while the pipeline file's Actions run is going, then succeeded or failed with it; a cancelled
run shows as failed. It opens the run on its Actions run page.

To require a pipeline before merging, add `anorak/<name>` (or `anorak/*`) as a required status check in a
[protected branch rule](https://docs.gitea.com/28/usage/access-control/protected-branches/).

- When a pipeline's filters leave a commit out, it posts `skipped`, which counts as passing, as long as its status is
  required somewhere. So a pull request it doesn't apply to can still merge.
- A commit whose message or pull request title holds `[skip ci]`, `[ci skip]`, `[no ci]`, `[skip actions]` or
  `[actions skip]` starts nothing and posts nothing, so a required status stays pending.
- Pipeline runs don't post Gitea Actions' one-status-per-job.
- Events without a commit of their own, such as a deleted branch or tag, a deleted release whose tag is gone, a
  package published or deleted, Drive files changed, issue activity, a comment on an issue, another repository's
  pipeline run finishing or a webhook call, run on the default branch's latest commit and post no status at all, not even `skipped` when the pipeline's filters leave
  them out, so their result never stands in for a check on that commit. Don't make such a pipeline a required check;
  follow its runs in **Runs** (and a shared pipeline's in its [Activity](#activity)).
- A pipeline started by **Pipeline run finished** on a run of the same repository posts its status on the finished run's commit, unless that
  run posted none.

## Activity

A [shared pipeline's page](/pipelines/shared/#a-shared-pipelines-page) links its **Activity**, which lists
every change to the use, with who made it and each field before and after, every run
started by hand, and every run no commit status points to (*caused run*, with the event, the ref it was about and the
commit it ran on; for a package, also the package and its version; for Drive files, how many and the first three
paths; for an issue, its number and title; for a comment, its issue and its first line; for a finished pipeline run, its repository, pipeline, number and result; for a webhook call, its event type), such as one for a deleted branch. A new webhook URL shows as *made a new webhook URL*, never the URL itself. A change an agent made names the task it came from. Param values show only to people who may run or
change it. A pipeline's file changes are in its [History](/pipelines/build/#history-and-roll-back) of versions.

## Over the REST API

The REST API under `/api/v1/repos/<owner>/<repo>/pipelines` reads and changes what starts a repository's pipelines (its
linked pipelines' start rules and the shared pipelines it uses), as the token's user, with the same permissions. There
each is called a pipeline and its events its triggers, the words the agents' tools use too. It lists and reads triggers and their runs, creates,
changes and deletes triggers (repository admins), runs one by hand (any of them, as [▶ Run now](/pipelines/starts/#run-now) does, with write access to the code; one on
another version is a debug run), and re-runs,
cancels or approves a run (write access to Actions, and to the code to re-run or cancel). Your instance's API browser
at `/api/swagger` lists every route with its fields. With the [tea](https://gitea.com/gitea/tea) CLI:

```sh
tea api -X POST /repos/org/app/pipelines -d '{"name":"build","source":{"repo":"org/ci","pipelines":"pipelines/build.yaml"}}'
tea api -X POST /repos/org/app/pipelines/runs/12/rerun
```

A trigger created without `triggers` gets the events of its pipeline file's `on:`, as the **New** form fills them.

A pipeline repository's own settings (who puts changes live, Before changes go live, sharing with members) are at
`/pipelines/settings` on it: see [Settings over the REST API](/pipelines/build/#settings-over-the-rest-api).

## Runners

Pipeline files run on Actions runners, like any Gitea Actions workflow, and a runner takes a job when its labels match
the job's `runs-on`. When the install set up containers with rootless Podman, a site administrator clicks **Add
runners** under **Site Administration → Actions → Runners** (see [Add runners](/runner-templates/#add-runners)).
Otherwise, set up a runner as Gitea's [runner docs](https://docs.gitea.com/28/usage/actions/runner/) describe.

A run belongs to the code repository it runs for, also when its pipeline comes from another owner's pipeline
repository, such as an organization's [shared with members' own repositories](/pipelines/repositories/#share-with-members-own-repositories):
it runs on the runners of that code repository, its owner and the instance, never the pipeline repository owner's,
and gets the code repository's and its owner's Actions secrets and variables, never the organization's.

When the instance has a [runner fleet](/runner-templates/), a job's card on the **Pipelines** tab names the
template whose runners take its labels in the applied fleet, in its corner: hover it for the label, and whether the
template takes only the jobs of the repositories it lists. The node page shows it under **Runs on**, linking to the
template's file for people who can read the fleet repository.

When no runner has a job's label, the file's things to check say so. If the applied fleet has a template for the label,
they add that its runners aren't up yet (with a link to the Fleet page for site administrators). Otherwise they add:

- for a site administrator, **Create a runner template for `<label>`**. It opens the Fleet editor's
  [Edit tab](/runner-templates/#edit-the-fleet) on a new template with that label, or, for a job with several
  labels, on the template that has the others, with the label added. Like any edit there, it's saved as a pull request.
  If a template in the fleet repository has the label but isn't in the applied fleet yet, it says so instead and links
  to the Fleet page.
- for everyone else, that a site administrator can add one.

When some runner has each of a job's labels but no single runner has them all, so no runner can take the job, the
things to check say "no runner has all of the labels" and list them, on the **Pipelines** tab and under **Runs on** on
the node page, with the same runner template hint as above for the labels together.

A job that no runner has taken yet says why on its page: no runner is online, none has its labels, the matching ones
are busy, or the instance's [runner templates](/runner-templates/files/#job-rules) with its labels don't take jobs
from this repository, ref, event or fork, or the job is reserved for a
[trial of a runner template](/runner-templates/#try-a-template). The run list shows the same reason on the run.
