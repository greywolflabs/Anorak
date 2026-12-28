---
title: Issues and epics
head:
  - tag: title
    content: "AI agents for issues and epics | Anorak"
description: "Issues a task makes for itself or an agent creates, epics with a step issue per part and a board, and auto pilot, which runs an epic to the end."
---

Anorak keeps the issue tracker up to date with what agents do. When the agent first changes a file, its task opens an
issue for the work. A bigger job becomes an **epic**: an issue with a checklist, one issue per step, and a board
whose cards move by themselves. With **auto pilot** on, the epic runs to the end by itself, one step at a time.

The issues Anorak makes are [linked](/ai-workspace/linked-issues/) to their tasks like any other, with the same card,
rules and pull request lines.

## Create issues for tasks

A repository admin turns this on or off under the repository's **Settings → Agents → Host → Issues**, with **Create issues for
tasks**. It's on by default.

![Settings → Agents → Host: Agent host, Pull request reviews, Where agents work, then Issues with Create issues for tasks switched on, and Previews, with the task list on the left](../../../assets/repo-settings-auto-issues.png)

Turned off, tasks make no issue of their own and no epics. Epics already made keep their board, checklist and auto
pilot, and the agent can still [create an issue](#issues-the-agent-creates) when someone asks it to. A repository whose
issues are turned off, or that uses an external issue tracker, gets no issues from agents at all: the setting shows as
off and says why.

## The task's own issue

When the agent first changes a file in a Work turn, Anorak opens an issue for the task. It's titled as the task, and its
text is your first message, followed by a link to the task. While the task still has the title Anorak gave it, the
issue is renamed once when the task gets its proper title, unless someone already edited the issue's title. The issue
is linked to the task with **Close on merge**, so merging the task's pull request closes it.

The chat says "Anorak made #4 for this task". A change the agent later undoes still made the issue; close it if you
don't need it.

No issue is made when:

- the task already has a linked issue (link one when you start the task and Anorak uses that instead)
- the task is a chat or a plan that never changed a file, or a pipeline's agent node
- the task made its issue already, also when you unlinked it since
- the repository's setting is off, or its issues are turned off

### Who it's from

Every issue Anorak makes is posted as the task's driver, the person who started the task or took it over, never as a
bot. Notifications, mentions and the issue's history read as theirs. Anorak checks first that they could post it by
hand. When they can't, there's no issue, and the task's **Linked issues** card says why: "No issue was made for this
task: **alex** can't read this repository's issues", "... can't sign in" or "... the repository's owner blocked
**alex**".

### Made by agent

An issue Anorak made shows a **Made by agent** badge beside its poster, linking to the task when you can read it, and
the issue list shows a small robot icon on its row. The badge stays however the issue is edited later. When the task
is deleted, the badge stays and links to nothing.

## Issues the agent creates

In a Work turn, the agent can create issues itself, when you ask it to ("file an issue for the flaky test") or for a
follow-up it found. It creates them as the driver, in the task's repository or a pipeline repository the task links,
and each one is linked to the task:

- An issue the task's pull request should close is linked with **Close on merge**, and the chat says "The agent created
  #7, which closes on merge".
- A follow-up for later stays open on merge: "The agent created #8 as a follow-up, which stays open on merge".

It can add labels when the driver may label issues. A task creates at most 20 issues this way and links at most 10
issues in all. The agent does this without asking you, since the issue is visible, yours and easy to close. This
works whatever **Create issues for tasks** is set to.

## Epics

When the agent's plan has more than one step or pull request, it splits the job into steps, 2 to 20, each with a short
title and what it does. Approving the plan turns the job into an epic.

### Steps in the plan

The plan card says "This will be an epic with 3 steps" and lists the steps under the plan. Approving makes the epic:
an issue with a checklist, one issue per step and a board. This task does step 1, and each later step gets its
own task.

![A plan card that says This will be an epic with 3 steps, with the three steps listed](../../../assets/plan-epic-steps.png)

Splitting is the agent's call, and yours to check. **Edit** on the plan shows each step's title and text to change, a
button to remove a step and **Add step**. **Make it one issue** drops all the steps, so the job stays a single issue,
and **Split into steps** adds them to a plan that has none. The agent can also split the job in a Work turn without a
plan: the epic is made as that turn ends.

### What approving makes

- **The epic issue.** If the task has a linked issue in its own repository that closes on merge and that its driver may
  edit, that issue becomes the epic. Otherwise the task's own issue does, or a new one, written as the task's issue
  would be. The epic no longer closes on merge: it closes when every step is done.
- **A step issue per step**, titled as the step, with the step's text and "Step 2 of #1" at the end. Step 1 is the
  task's own, linked with **Close on merge**. The others wait, each with **Start a task** on its page.
- **The checklist.** The epic's text ends with one line per step, ticked when the step's issue is closed. Anorak
  writes only its own block, so whatever else you write in the epic stays. An edit inside the block is replaced on the
  next change.
- **The board**, named as the epic, with the columns **To do**, **In progress** and **Done**, holding the epic
  and every step. It belongs to the repository's owner, so it can hold issues of more than one repository. When the
  driver can't make boards for the owner, as when you work on someone else's personal repository, the board is made
  in the repository instead; a repository with boards turned off gets no board, and the epic works with its checklist
  alone.

The chat says "Anorak made #1 an epic with 3 steps, each an issue; this task does step 1". A task that is already a
step of an epic never makes another epic, and neither does one whose everyday work is set to **Never** under
[What agents may do](/agent-permissions/#the-kinds-of-work).

### The Epic section

The epic issue's sidebar has an **Epic** section: how many steps are done ("1 of 3 done"), each step with **Done**,
**In progress** or **To do**, the board, [auto pilot](#auto-pilot) and the buttons you may use. A step's
sidebar says "Step 2 of #1".

![An epic issue with its checklist, the Made by agent badge and the Epic section in the sidebar, with the task list on the left](../../../assets/epic-issue.png)

The section can carry a note:

- "The board is in the repository: the driver can't make boards for its owner." **Move the board to alex** shows to
  anyone who may make boards for the owner: it makes the owner's board with the same columns and cards, and deletes
  the one in the repository when Anorak made it and it holds nothing else.
- "No board: the repository's boards are off." or "The board was deleted.": the epic carries on with its checklist.
- "The checklist is out of date: Anorak couldn't edit this issue.": the driver can no longer edit the epic. Anorak
  tries again on the next change.
- "Steps not made: #5, #6 ...": the driver lost access while the steps were being made, or the task went. Use
  [Make it single](#make-it-single) to undo the epic, or carry on without those steps.

### Cards follow the task

Nobody needs to move the cards. Each step's card sits where its state puts it, and the checklist follows:

| The step | Column | Checklist |
|---|---|---|
| Its issue is closed: its pull request merged, or someone closed it | Done | ticked |
| A task linked to it with **Close on merge** isn't completed: it's working, waiting on you, idle, stopped or failed | In progress | not ticked |
| No such task, or each one was deleted or completed without closing the issue | To do | not ticked |

Making the board adds the usual board lines to the issues' timelines, but the moves after that add none. A card you
move by hand stays put until the step's state changes again, and a card you take off the board stays off.

![The epic's board with step 1 in Done, step 2 and the epic in In progress and step 3 in To do](../../../assets/epic-board.png)

When every step's issue is closed, the epic closes with the comment "All steps done", its board is closed, and the
epic's card moves to Done. Reopening a step reopens neither; once every step is closed again, the epic closes again. An
epic with steps that were never made doesn't close by itself.

### Make it single

When the agent split a job it shouldn't have, **Make it single** in the Epic section, or on the task's
[epic card](#the-epic-card-on-the-task-page), turns the epic back into one issue. It shows to the task's driver and to
repository admins, until a step other than step 1 has a task or a step's issue is closed.

- Each step issue nobody else touched (no comment, reaction, reference, edit or task but Anorak's) is deleted. One
  someone touched is closed instead, with "Not needed: #1 is a single issue again".
- The board is deleted when Anorak made it and it holds only the epic's issues. Otherwise the epic's issues come off
  it, and the board stays.
- The checklist leaves the epic's text, and the epic is the task's one issue again, closing on merge.

Auto pilot goes off with it. The chat says "alex made #1 a single issue again". The task can split its job again
later.

## Start the next step

**Start a task** on a step issue opens the composer with that step linked, set to close on merge, as for any issue
(see [From an issue](/ai-workspace/#from-an-issue)). That task is a step task:

- At the start of each turn, the agent gets the epic: its text and every step with its state, and is told to work on
  its own step only, since the other steps belong to other tasks. As for [linked issues](/ai-workspace/linked-issues/#what-the-agent-sees),
  it gets the epic's text only when everyone who can read the task may read the epic too.
- It makes no issue of its own and never another epic.
- Its step's card moves to **In progress** while it works, and to **Done** when its pull request merges.

You can start each step yourself, in any order, or let auto pilot do it.

## Auto pilot

Auto pilot runs an epic to the end by itself, one step at a time: it starts the step's task, opens its pull request,
merges it once its checks are green, then starts the next step. It's off until someone switches it on.

### Switch it on

**Turn on** in the Epic section, or on the task's [epic card](#the-epic-card-on-the-task-page), switches it on. You
need to be able to:

- run agents in the epic's repository,
- run your Coding agent there, on an engine connected to the repository's agent host, and
- merge into the repository's default branch, as its branch protection allows. Admins get no bypass.

Auto pilot then acts as you, the **pilot**: its tasks are yours, and it opens and merges pull requests as you. The Epic
section shows "Auto pilot: On, as alex". Someone else who may switch it on sees **Pilot it yourself**, which makes them
the pilot. Auto pilot isn't offered on a closed epic, nor in a repository whose pull requests go
[upstream](/ai-workspace/changes/#send-work-upstream).

### What it does

1. It picks the **current step**: the lowest-numbered step whose issue is open. A step you closed by hand counts as
   done.
2. If a task already works on that step, auto pilot follows it. Otherwise it starts one as the pilot, with their
   Coding agent and Reviewers, in Work mode so no plan waits for approval, linked to the step with **Close on merge**.
3. When its task finishes a Work turn with changes and its reviews are done, auto pilot opens the pull request. A step
   task someone started opens its pull request as usual, and auto pilot waits for it.
4. It schedules the pull request to merge when its checks succeed, as the pilot, with the repository's default merge
   style. The pull request's timeline shows "scheduled to merge" by the pilot. Required approvals, required checks and
   protected files all still apply. A pull request with no checks counts as green. A new turn on the task takes the
   schedule off until the task is idle again.
5. The merge closes the step's issue, its card moves to **Done**, and auto pilot starts the next step.

Every switch and stop is a comment on the epic, such as "Auto pilot on: each step's pull request merges once its checks
are green, as @alex, and then the next step starts." Auto pilot never approves a plan, answers a question or an
approval, takes over a task, or skips anything a person would be held to.

### When it stops

Auto pilot switches itself off when something needs a person. It takes off the merge it scheduled, and says why in a
comment on the epic ("Auto pilot stopped at step 2 (#3): its checks failed."), in the step task's chat, and in the Epic
section ("Stopped at step 2: checks failed"). Fix what it names, then **Turn on** again: it carries on from the
current step.

| The Epic section says | What happened |
|---|---|
| checks failed | A check the merge needs failed on the step's pull request. |
| the merge was blocked | The checks are green, but the pull request can't merge: a conflict, missing approvals, or the pilot may not merge there. The comment gives the reason. A pull request someone closed without merging stops it too. |
| the step's task failed | The step's task failed, its reviews stalled, or auto pilot couldn't start a task for the step. Auto pilot's own task also counts when someone stopped it, or completed it while its step was still open. |
| the step's task needs you | Auto pilot's task waits on a person, for example to allow a tool. |
| the step's plan waits for approval | Auto pilot's task proposed a plan. |
| the step's task asked a question | Auto pilot's task ended a turn with nothing to merge, usually a question for you. |
| the pilot lost access | The pilot can no longer do what switching it on needed. |
| the step's task was deleted | Someone deleted the task auto pilot followed. |
| the repository moved | The repository was transferred to another owner. |
| every step is done | The epic is finished. |
| switched off | Someone switched it off, or closed the epic while steps were still open. |

A step task someone else drives is theirs: auto pilot stops for it only when it fails or its reviews stall, and
otherwise waits for its pull request. A step task in another repository is followed too, so auto pilot never starts a
second one, but it can't merge there: it waits until that step's issue closes.

### Switch it off

**Turn off** in the Epic section or on the epic card. Anyone who can run agents in the repository, the pilot and
repository admins can. It takes off the merge auto pilot scheduled; a merge that has already begun finishes, but no next
step starts.

## The epic card on the task page

The task page shows an **Epic** card above **Linked issues** when the task made an epic or works on one of its steps,
for anyone who can read the epic. It shows the epic, which step this task is ("Step 2 of 3 · 1 done"), a bar with one
segment per step coloured by its state, each a link to the step with this task's step outlined, the board and
auto pilot with its last stop. The buttons are those of the Epic section that you may use: **Turn on**, **Pilot it
yourself**, **Turn off** and **Make it single**. The card updates by itself as steps move and auto pilot acts.

![A step task's Epic card: step 2 of 3, the step bar, the board and auto pilot stopped at step 2](../../../assets/task-epic-card.png)

## When something goes

- **A task is deleted.** The issues, epics and boards it made stay, since people use them; their **Made by agent**
  badge links to nothing. A step it worked on goes back to **To do**, and auto pilot stops if it followed that task.
- **A step issue is deleted.** The checklist drops its line. If it was the last open step, the epic closes.
- **An epic issue is deleted.** Its steps stay as plain issues, and its board stays. Auto pilot goes with it.
- **The board, or one of its columns, is deleted.** The epic carries on with its checklist, and the Epic section says
  the board was deleted.
- **The repository is transferred.** The issues move with it, and the epic with them. A board owned by the old owner
  stays there, without the epic's cards; a board in the repository moves with it. The tasks' links are removed, as
  [Linked issues](/ai-workspace/linked-issues/#when-a-repository-moves-or-an-issue-goes) says, so open steps go back to
  **To do**, and auto pilot stops.
