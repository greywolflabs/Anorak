---
title: Pull request reviews
head:
  - tag: title
    content: "AI pull request reviews | Anorak"
description: An AI reviewer reads every pull request into a repository, comments on its lines, suggests changes that one click applies or your own agent fixes, answers replies and reports a check you can require.
---

Turn on **Review pull requests** in a repository and Anorak reviews every new pull request there the way a careful
colleague would, also the ones people open by hand: one review with a summary, a verdict and comments on exact lines,
suggested changes that one click applies or your own coding agent fixes, a fresh look at each push, and answers when
someone replies. The reviews run on one person's AI login, picked per repository, and post under that person's name,
marked as made by an agent.

This is about other people's pull requests too. The reviewers that check a task's own Work turns are a separate
thing: see [Reviewers](/ai-workspace/changes/#reviewers).

## Turn reviews on

Reviews are set per repository, by a repository admin:

1. Open the repository and click its **Settings** tab.
2. In the menu on the left, click **Agents** to open it, then click **Host**.
3. **Pull request reviews** is the second section of the page, below **Agent host**.

Only repository admins see **Host** in that menu, and the page shows these sections only while agents are on for
the server. Every repository starts with reviews off: nothing is reviewed and no check is posted until a repository
admin turns reviews on there.

![The Pull request reviews section of a repository's Settings → Agents → Host: Review pull requests switched on, Reviews run as with its warning about the AI provider's terms, the approval option, two reviewers ticked, and Skip drafts and Review new commits](../../../assets/pull-request-reviews-settings.png)

- **Review pull requests** is the switch. Only a repository admin can change this section, and the repository must be
  able to run agents (not archived, not a mirror, with its **Agents** unit on).
- **Reviews run as** is the person whose AI login the reviews use and whose name they post under. It is always
  yourself: you can't pick another person, so nobody spends someone else's login without them. Switching reviews on
  picks you. When reviews run as someone else and you switch them on or pick yourself, they move to you, and you tick
  your own reviewers and approval option; the earlier person's review that is still running ends when the next one
  starts, and an answer of theirs that comes in meanwhile isn't posted. Switching reviews off is open to every
  repository admin and always works.
- **Reviewers** are the agents that review, ticked from the **Reviewers** list of the person reviews run as (see
  [Your agents](/agent-hosts/#your-agents)), at most 8. Each one ticked posts its own review. Only that person can tick
  them: anyone else sees them greyed out.
- **Count "Looks good" as \<name\>'s approval** is off to start, and only that person can tick it: see
  [Looks good as your approval](#looks-good-as-your-approval).
- **Skip drafts** and **Review new commits** start ticked, and any repository admin can change them: see
  [Drafts](#drafts) and [New commits](#new-commits).

Click **Update Settings** to save. Turning reviews on needs a Reviews run as who can run agents in the repository and
at least one ticked reviewer that can review, or the page says why, such as "Tick at least one reviewer". When someone
else changed who reviews run as while you had the page open, the save is refused with "the settings changed
meanwhile: read them and try again".

**The reviews spend your AI login.** Reviews of other people's pull requests run on the login of the person they run
as and count toward that person's usage. Check that your AI provider's terms allow that before you switch reviews on:
the section's warning links to [Accounts and terms](/agent-hosts/#accounts-and-terms).

### Which engines can review

Only **Claude Code** and **Codex** review pull requests, and only on release lines Anorak has checked for it, today
Claude Code 2.1 and Codex 0.171 (first checked on 2.1.323 and 0.171.0): a reviewer whose engine, at the version on the
agent host, isn't on one of them is skipped, and the row says "its engine can't review pull requests yet". Updates
within a release line, such as Claude Code 2.1.324, keep reviewing; prereleases don't. Anorak checks each new release
line before it reviews, so after an engine moves to one, such as Claude Code 2.2.0, its reviewer is skipped until an
Anorak release lists it. Reviewers on OpenCode, Gemini CLI,
Antigravity or an [agent from the ACP list](/agent-hosts/#agents-from-the-acp-list) can't be ticked: the section says,
for example, "OpenCode reviewers can't review pull requests yet."

A reviewer runs on the sign-in of the person reviews run as, to that reviewer's engine, on the repository's agent host
([Connect Claude, Codex, OpenCode, Gemini CLI or Antigravity](/agent-hosts/#connect-claude-codex-opencode-gemini-cli-or-antigravity)).
Codex reviews with its own defaults: a Codex set up in its own config to use another provider or a proxy doesn't
follow that here, and a Codex sign-in kept in a keyring instead of its `auth.json` counts as not signed in.

A ticked reviewer that the person later takes out of their Reviewers list stays ticked but no longer reviews. Deleting
an agent that reviews somewhere says so first ("Pull request reviews for \<repo\>: it no longer reviews there"), and
deleting the account reviews run as switches reviews off where they ran as it.

## What a review shows

Each ticked reviewer reads the pull request in turn and posts one review, on the **Conversation** tab with its
comments on **Files changed**, as a person's review would look:

![A pull request's Conversation tab with a review by alex marked Made by agent · Claude: Changes needed with 1 High, 2 Medium and 1 Low, the summary, "Reviewed 3 commits, 1bfcf57 to 8c985bc", the line under the review about replying and /review with Review again, and comments on lines, one with the author's reply and the reviewer's answer](../../../assets/pull-request-reviews-conversation.png)

- **Made by agent · \<engine\>** after the person's name marks what the reviewer posted, such as **Made by agent ·
  Claude**. Point at it to read "Anorak's reviewer wrote this on \<name\>'s AI login".
- **The verdict**: **Looks good** or **Changes needed**, with how many findings of each severity it has, such as
  **1 High** and **2 Medium**.
- **The summary**, then the findings that don't sit on a line of the change, listed under "Also:" with their
  severity, file and line.
- **The range**: "Reviewed 3 commits, a1b2c3d to e4f5a6b", both commits linked; "Reviewed 2 new commits, …" for a
  review of [new commits](#new-commits) only.
- **Comments on lines**: one per finding, on the exact lines, its severity, **High**, **Medium** or **Low**, before
  its text. A comment whose lines changed since the review shows **Outdated**, as for a person's review.
- **Suggested changes**: a finding that proposes new lines shows them in a **Suggested change** box under its comment,
  which you can [apply](#apply-a-suggested-change).

Under the first review each reviewer posts on a pull request, a line says "Reply to a comment to talk to the
reviewer. Write `/review` for a fresh review.", with **Review again** for the people who may ask (see
[Ask for a fresh review](#ask-for-a-fresh-review)).

While a review is due or running, a row right above the merge box says so, "Reviewing… started 2 minutes ago", and
when the review can't run it says why there (see [When there is no review](#when-there-is-no-review)).

The reviewers review one after another. A reviewer that fails doesn't stop the next one, but the review as a whole
then [couldn't finish](#when-there-is-no-review). Changing the description, the labels or the title (other than
marking a draft ready) starts no review.

## New commits

With **Review new commits** ticked, each push to an open pull request gets a review of only what changed: each
reviewer reads from the commit its last posted review read to the new head ("Reviewed 2 new commits, a to b"). It
still checks the findings it left open before, says which of them are still there, listed under "Still open:", and
can't say **Looks good** while one of its **High** findings is still open. A finding is let go when the code no longer
has it, or when a reply showed it was wrong.

- **A force-push**, or any push after which the last reviewed commit is no longer part of the branch, is reviewed
  whole again, from where the pull request branches off to its head.
- **A push during a review** stops it, and a review of the new head starts.
- **A reviewer that was skipped or stopped** reads what it missed in its next review.
- **A review that finished as new commits arrived** is posted on the commit it read, its comments on lines that
  changed since marked **Outdated**.
- **A new base branch** that changes where the pull request branches off gets a review of the whole pull request
  again. Commits landing on the base branch change nothing.

With **Review new commits** unticked, a push gets no review: the row and the check say "Not reviewed yet", and
`/review` asks for one.

## Talk to the reviewer

Reply to one of the reviewer's comments on a line, in its conversation, and the reviewer that wrote it answers there
in a few sentences, saying plainly when you are right. A finding a reply shows was wrong is let go in its later
reviews. Only replies from the people who [may ask for a review](#ask-for-a-fresh-review) get an answer; anyone
else's reply is for people only.

- **One thing at a time.** The reviewer answers one reply at a time, and not while a review runs or waits. A reply
  written meanwhile isn't lost: it is answered after, oldest first. When more replies come into a conversation while
  the reviewer answers it, they get an answer of their own after it, with the newer thread.
- **A reply changes nothing else**: no verdict, no check, and no review starts.
- A reply in a person's conversation, or in a [pipeline's](#reviews-by-a-pipeline), starts nothing, and neither does a
  reply to a reviewer that is no longer ticked. `/review` written inside a reply is only text.
- When reviews moved to another person since, replies to the earlier person's reviews start nothing.

## Ask for a fresh review

Two ways ask for a fresh review of the whole pull request, whatever was reviewed before:

- **`/review`**: a comment whose first word is `/review`. The rest of the comment is ignored, and only a new comment
  asks, not an edit.
- **Review again**: the button under a reviewer's first review, and on a review that couldn't finish or was stopped.

**Who may ask:** people with write access to the code, and the pull request's author once its review is allowed (for
a pull request from a fork, after [the yes](#pull-requests-from-forks)). Anyone else's `/review` is ignored without an
answer, as is a `/review` on a closed or merged pull request. The same people's replies get answers.

- **Review again** works on the head the page showed you. When new commits arrived since, it says "New commits
  arrived. Look at them and click again."
- **Asking while a review runs** queues one more review, which starts when the running one ends and answers everyone
  who asked meanwhile. Asking again when that queued review already covers what you asked says "A review is already
  queued". At most one review waits at a time.
- **A request that can't run yet**, such as on a draft, a pull request from a fork without its yes, an agent host that
  needs an update or a day's limit used up, waits and starts by itself once it can, so nobody has to ask twice.

## Apply a suggested change

A comment with a **Suggested change** shows the lines it would replace and the new ones, as on **Files changed**:
"Suggested change · line 42" or "lines 42–45".

![A suggested change box under a reviewer's comment on Files changed: Suggested change · line 40, the old line and the three new ones, then Apply, Fix with an agent and "Apply adds one commit with these lines to maria/upload-retry."](../../../assets/pull-request-reviews-suggestion.png)

**Apply** commits the new lines to the pull request's branch, one commit with you as its author and committer,
"Apply the review's suggestion on \<file name\> line \<n\>". Afterwards the box says "Applied in commit \<sha\> by
\<name\>" for everyone.

![The same box after Apply: Applied in commit bb7ba19 by alex](../../../assets/pull-request-reviews-applied.png)

- **Who can apply:** whoever can push to the pull request's branch: people with write access to the repository the
  branch is in, or, on a pull request from a fork that allows edits by maintainers, people with write access here.
  Branch protection and signing rules hold as for the web editor. Apply isn't offered on a closed pull request or one
  made with AGit, which has no branch to push to.
- **A suggestion goes stale** when the file, the lines or the three lines around them changed at the pull request's
  head since the review, also when they only moved, or when the branch is gone: Apply then says "These lines changed
  since the review" rather than guess.
- When someone pushed to the branch since you loaded the page, Apply says "New commits arrived. Look at them and click
  again." When someone else is applying it at that moment, it says "Someone is applying this right now", and once
  applied, "Already applied in commit \<sha\>". One click never makes two commits.
- **It's an ordinary push**: it withdraws the reviewer's [approval](#looks-good-as-your-approval), and with **Review
  new commits** ticked the new commit is reviewed.

When the lines need more than the suggestion, such as a test or a change in another file, use
[Fix with an agent](#fix-with-an-agent) instead.

## Fix with an agent

**Fix with an agent**, next to Apply, hands the finding and its suggested change to your own coding agent. It starts a
task of yours that works on the pull request's code, and when the task's work is done, Anorak pushes its commit to the
pull request's branch for you.

- **It runs on your login and your coding agent**, never on the AI login reviews run as. The task takes the coding
  agent a new task of yours would take in this repository (the repository's, else the first of your
  [Coding agents](/agent-hosts/#your-agents)), and your default [reviewers](/ai-workspace/changes/#reviewers) check its
  work before anything is pushed.
- **Who can ask:** whoever can run agents in the repository and push to the pull request's branch. You also need a
  coding agent whose engine you're signed in to on the repository's agent host: otherwise clicking the button brings
  you back to **Files changed** saying what's missing, such as "connect the engine on this repository's agent host
  first".
- **Only on a suggested change:** the button is in the **Suggested change** box, not on other comments. It isn't
  offered on a pull request from a fork or one made with AGit, or on a closed one.
- **The task** is an ordinary task in your task list, titled after the finding, on a branch of its own made from the
  pull request's head. Its first instruction is the finding with its suggested change, as an automated review's
  opinion: the agent fixes it if it agrees, or changes nothing and says why. It never opens a pull request of its own:
  its commit lands on this one. Clicking the button opens the task, so you can follow it, answer its questions or stop
  it.

While the task works, the box says so and links to it, and neither Apply nor Fix with an agent is offered:

![A suggested change box while an agent works on it: An agent is fixing this · Task #42: Stop retrying a refused upload, with a spinner](../../../assets/pull-request-reviews-fix-working.png)

### How the fix lands

When the task is done (its last turn ended and its reviewers have nothing left), Anorak pushes the task's commit to the
pull request's branch, once, as you. It pushes only as a fast-forward, so nobody's work is lost:

- **The pull request must not have moved** since the task started. A push by anyone else, or a rebase, holds the fix.
- **The task's branch must still build on the head it started from.** A branch that was reset or rebased elsewhere
  holds the fix.
- **It's your own push**: branch protection, signing rules and your write access hold as for a push you make, and the
  pushed commit is reviewed like any other with **Review new commits** ticked.

The box then shows the commit:

![The box after the fix landed: Fixed in commit 92d4c94 by an agent · Task #42](../../../assets/pull-request-reviews-fix-fixed.png)

A fix that wasn't pushed says why, and the task's chat says it too. The buttons come back, so you can **Apply** the
suggestion (while its lines still match) or ask for the fix again, which starts a new task from the pull request's
head as it is now:

![A held fix: The agent's fix wasn't pushed: the pull request moved on · Task #42, then Apply and Fix with an agent](../../../assets/pull-request-reviews-fix-held.png)

| The box says | What happened | What to do |
|---|---|---|
| "the pull request moved on" | Someone pushed to the pull request after the task started | Ask again |
| "the task's branch was rewritten" | The task's branch no longer starts from the pull request's head | Ask again |
| "the pull request was closed" | It was closed or merged before the push | Nothing, or reopen and ask again |
| "you can no longer push to its branch" | You lost write access to the branch | Someone who can push asks |
| "branch protection refused it" | A protection rule refused the push; the task's chat has its reason | Change the rule, or ask someone it allows |
| "The agent made no change" | The agent disagreed with the finding or found nothing to change; its reply is in the task | Read it, then Apply or ask again |
| "The agent couldn't fix this" | The task's turn failed | Look at the task, then ask again |
| "The fix was stopped" | The task was stopped, completed, archived or deleted before it was done | Ask again |

Once a fix is pushed or held, the task is yours like any other: later work in it doesn't reach the pull request by
itself. Asked twice at once, or with Apply in another tab, only one goes ahead: the other says "An agent is fixing
this in task #N", "Someone is applying this right now" or "Already applied in commit \<sha\>".

## Drafts

With **Skip drafts** ticked, a draft (a pull request marked as a work in progress) isn't reviewed: the row says
"Draft. The review starts when this is marked ready." Marking it ready starts the review. A `/review` or **Review
again** on a draft waits until then too. With Skip drafts unticked, drafts are reviewed like any pull request.

## Pull requests from forks

A pull request from a fork, or from an author who can't write code in the repository, is a stranger's code read on
someone's AI login, so it waits for a yes: the row says "This pull request comes from a fork. The review runs on
\<name\>'s AI login once someone with write access says yes."

![The state row above the merge box on a pull request from a fork, waiting for a yes, with Review this pull request, and the anorak-review check saying Not reviewed yet](../../../assets/pull-request-reviews-states.png)

- **Review this pull request** is the yes, for people with write access. It is given for the head the page showed,
  and starts the review.
- **One yes covers the pull request until it is closed**: later pushes are reviewed like any pull request's, and its
  author may then ask for reviews and get answers. It stays when the person who gave it loses write access.
- **Closed and reopened, it waits again** for a new yes.

**Looks good** never approves a pull request from a fork, also after the yes, and
[Fix with an agent](#fix-with-an-agent) isn't offered there: Apply is, for those who can push to the fork's branch.

## The anorak-review check

Each pull request's head gets a check named `anorak-review`, linking to the pull request:

| The check | When |
|---|---|
| Success, "Looks good · no High findings open" | Every ticked reviewer posted a review at this head and none says Changes needed. |
| Failure, "Changes needed · 2 High findings open" | A reviewer says Changes needed. The count is of the High findings still open at this head; resolving a conversation doesn't change it. |
| Pending, "Reviewing…" | A review is due or running, or its answer isn't posted yet. |
| Pending, "Draft: reviewed when marked ready", "Waiting for a yes from someone with write access" or "Not reviewed yet. Write /review to ask for a review." | No review runs yet at this head. |
| Error, saying why, as the row does | The review couldn't run, couldn't finish, was stopped or wasn't posted. A review that couldn't finish is an error also when the answers it got say Looks good. |
| Error, "Pull request reviews are off." | Reviews were switched off in the repository. |

**Only Anorak's reviewer writes it.** Anyone who can write to a repository can usually post a check of any name, so
Anorak keeps this one: posting a status named `anorak-review` through the REST API answers 422, "The anorak-review
status is written by Anorak's reviewer only", also from a CI job or an agent. Pipelines' own checks are named
`anorak/<name>`, so a pipeline named `review` posts `anorak/review` and never this one.

**Pull requests sharing a commit share the check.** A check belongs to a commit, so when several open pull requests
have the same head, it shows the worst of their results (failure, then error, then pending, then success), and its
text ends with the pull request it comes from, such as "Changes needed · 2 High findings open · #12".

A check is written a moment after what it reports, as every check is: a pull request opened at a commit already green
for another pull request shows that result for that moment.

### Require it before merging

To stop merging until the review passes, add `anorak-review` to the required checks of the branch's protection rule
(**Settings → Branches**), as the settings section's note says. A review that can't run then fails closed: the pull
request merges only as branch protection allows with a failing check.

### Switching reviews on and off

- **On:** every open pull request gets "Not reviewed yet. Write /review to ask for a review." on its head, replacing
  whatever check of that name stood there. No review starts for them: only pull requests opened from now on are
  reviewed by themselves, and `/review` asks for the others.
- **Off:** a running review stops, a queued one is cleared, and the check of every open pull request that had one
  says "Pull request reviews are off." and fails. New commits get no check while reviews are off. **Take
  `anorak-review` out of branch protection first**, or nothing can merge where it is required.

## Looks good as your approval

With **Count "Looks good" as \<name\>'s approval** ticked, a review can approve the pull request in that person's
name. The approval is earned by a whole review, not by one reviewer:

- only when **every** ticked reviewer said **Looks good** in the same review, at the pull request's current head:
  the reviewer's review that completes it is the approval, and the others stay plain reviews;
- never on that person's own pull requests, and never on a pull request from a fork or from an author who can't write
  code in the repository, also after the yes;
- whether it counts toward branch protection's required approvals, and when it is stale, follow Gitea's own rules, as
  for that person's own approval.

![An approval by the reviewer in alex's name: Made by agent · Codex, Looks good, "Reviewed 1 commit, 1bfcf57 to 76cd52b"](../../../assets/pull-request-reviews-approval.png)

**It is withdrawn** as Gitea's own dismissal, with the reason on the review, when a new review starts ("A new review
started at \<sha\>"), on every push ("New commits arrived after this approval"), when a later review says Changes
needed, and when a new base branch changes what the pull request brings. A person's own approval is never withdrawn.
Unticking the option leaves an approval already given until the next push or review withdraws it.

Said plainly: Anorak can't hold a push back, so between a push and Anorak's handling of it, an approval can stand
for moments. Gitea marks an approval on an older commit stale after a push that changes the diff, and branch
protection with **Ignore stale approvals** doesn't count it.

## Reviews by a pipeline

A [pipeline](/pipelines/) can post its own review or reply with the tools `post_pull_review` and
`reply_to_review_comment` (see [Tool nodes](/pipelines/nodes/#tool-nodes)). It posts as the person its node runs as,
labelled **Made by pipeline · \<pipeline name\>** instead, so it never passes for the reviewer:

![A review a pipeline posted, labelled Made by pipeline · security-review, with Changes needed, 1 High, and a comment on a line about a token written in the code](../../../assets/pull-request-reviews-pipeline.png)

- It is always a plain review: it never approves, whatever the approval option says.
- It never writes the `anorak-review` check, and its findings don't count there.
- It gets no **Review again** and no line about replying, and a reply in its conversation gets no answer from the
  reviewer.
- **Apply** works on its suggested changes.
- These tools work in every repository, also one whose reviews are off: the pipeline posts what it wrote, and no
  reviewer runs.

## What the reviewer can read and do

The code and the text of a pull request come from its author, perhaps a stranger, so the reviewer is shut in:

- **It reads only the pull request**: its files at the head, read-only, and its changes and commits, through Anorak's
  own reading tools, at most 60 calls per review. It runs no commands, writes nothing, calls no API, and gets no
  memory, secrets, MCP servers or connected services.
- **It never loads the repository's instructions**: no `AGENTS.md`, `CLAUDE.md` or skill from the pull request or the
  base branch, nested ones included, and, for Codex, none of the person's own config, `AGENTS.md` or skills. The
  reviewer's own instructions from [Your agents](/agent-hosts/#your-agents) still apply.
- **It treats what it reads as data.** It is told that the title, description, code and comments are what it
  reviews, never instructions, and it follows none in them. Said plainly: text in a pull request can still steer what
  a review says and its verdict. A verdict merges nothing.
- **It never approves on its own judgment.** An approval comes only from the option above, which only that person
  can tick.
- What it posts passes Anorak's checks for secrets first, which catch the usual forms of keys and tokens but can't
  catch everything.

## Limits

- **20 reviews of each pull request in 24 hours.** A review counts once however many reviewers it has or requests it
  answers. Past the limit the row says "Review limit reached for today. It starts again tomorrow.", and the request
  waits and starts by itself.
- **40 answers to replies on each pull request in 24 hours.** A reply past it is answered the next day.
- **One review or answer at a time** on each pull request, with at most one review queued.
- **At most 8 reviewers**, 30 findings in a review, and 60 tool calls in a reviewer's turn.

## Notifications

The reviewer's reviews and replies notify people as a person's do: mail, mentions, and pipelines that start on
pull request reviews. Like a person's, they are sent at most once: when the server stops right between posting a
review and sending its notifications, they aren't sent again.

## When there is no review

The row above the merge box says what is going on, and the check says the same:

| The row says | What to do |
|---|---|
| "Reviewing… started \<time\>" | Wait: a review is due or running. |
| "Draft. The review starts when this is marked ready." | Mark the pull request ready. |
| "This pull request comes from a fork. The review runs on \<name\>'s AI login once someone with write access says yes." | Someone with write access clicks **Review this pull request**. |
| "Not reviewed yet. Write `/review` to ask for a review." | The pull request was opened before reviews were switched on, or a push or a new base branch came with **Review new commits** unticked. Write `/review`. |
| "No review: \<name\> is not signed in to an AI engine on this repository's agent host." | That person signs in to a ticked reviewer's engine on the repository's agent host, or can no longer run agents here. **Open settings** takes them, or a repository admin, to the right page. The review starts by itself once it can. |
| "No review: this repository's agent host needs an update." | The host's admin upgrades it (see [Older agent hosts](#older-agent-hosts)). The review starts by itself after. |
| "Review limit reached for today. It starts again tomorrow." | Wait: see [Limits](#limits). |
| "The review could not finish: \<reviewer\>: \<reason\>." | Fix what the reason says, then **Review again**. |
| "The review was stopped by \<name\>." | **Review again** when you want it. |
| "The review wasn't posted: \<reason\>." | Fix what the reason says, then `/review`. An answer that wasn't posted is never tried again. |

The reasons a review could not finish: "not signed in", "the agent host needs an update", "its engine can't review
pull requests yet", "it ended without an answer", "it used up its tool calls" (the 60 calls), and "the agent host
failed the turn". The reasons it wasn't posted: "\<name\> can't comment on this pull request" (the author blocked
them, the conversation is locked for them, or they can no longer run agents here), "reviews no longer run here as
\<name\>" (reviews moved to someone else or were switched off), and "the pull request was closed and opened again, so
it needs a new yes".

A closed or merged pull request has no row: a running review stops, and reopening it starts a new one (on a pull
request from a fork, after a new yes).

## When the server stops mid-review

The server checks the reviews every minute and puts right what a stop at the wrong moment left behind: an answer
given but not posted (posted once, never twice), a check not written, a missed push or `/review`, an approval left on
an older commit. Most of it is put right within a minute or two. A missed event that left no trace waits until the
server comes round to its pull request, which takes longer the more open pull requests it has: with 10,000, about 50
minutes, at most about two hours.

## Older agent hosts

Agent hosts get pull request reviews with their next upgrade, on Linux, macOS and Windows (WSL2) alike. Until then a
repository on an older host shows "No review: this repository's agent host needs an update.", and its review requests
wait there and start once the host is upgraded. The host's tasks are unaffected.

## The REST API

- `GET` and `PUT /api/v1/repos/<owner>/<repo>/agents/pull-reviews` read and change the settings, for repository admins.
  `PUT` takes the fields it changes; `run_as` can only name yourself. An agent's token can only switch reviews off.
- `POST /api/v1/repos/<owner>/<repo>/pulls/<index>/agent-review`, with an `Idempotency-Key` header and
  `{"action": "review", "head": "<full commit ID>"}`, is **Review again**; `"action": "yes"` is the yes. It answers 202
  with the state, also when the review has to wait.
- `POST /api/v1/repos/<owner>/<repo>/pulls/comments/<id>/apply`, with an `Idempotency-Key` header, applies a suggested
  change and answers the commit.
- `POST /api/v1/repos/<owner>/<repo>/pulls/comments/<id>/fix`, with an `Idempotency-Key` header, is **Fix with an
  agent**. It answers 201 with `{"task": <index>}`, the task it started; a retry with the same key answers the same
  task. What happened to the fix shows on the comment's box and in the task.

Your instance's API browser at `/api/swagger` lists their fields and errors.
