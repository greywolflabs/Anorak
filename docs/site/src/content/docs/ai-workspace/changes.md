---
title: Changes and reviews
description: Follow a task's branch, read its changes and artifacts, have reviewers check them, and send the work upstream.
---

What a task's agent makes, and how it gets checked and leaves the task: the Git column beside the chat, the files the
agent publishes, the reviewers that read each Work turn, and pull requests here or upstream.

## The Git column

The column beside the chat starts with the task's [Artifacts](#artifacts), once it has some, and its [Linked issues](/ai-workspace/linked-issues/) card, then follows the task's branch:

- **Branch**: the branch, how far it is ahead of and behind the base, and **Compare**
- **Commits**: the branch's commits, by Work turn
- **Changes**: the diff against the base, file by file (see [Reading the changes](#reading-the-changes))
- **Pull request**: its state, checks and reviews, once there is one
- **Pipeline runs**: the branch's [pipeline](/pipelines/) runs
- **Context used**: what each turn's engine loaded, such as `AGENTS.md`, `CLAUDE.md`, skills and MCP servers, and the linked issues it was given, those you can read, and the earlier turns it got as a summary or without (see [Long tasks](/ai-workspace/#long-tasks))

![A task after a Work turn and its two reviews, with the Git column showing the branch, its commit and its changes](../../../assets/work-turn.png)

**Open pull request** opens one from the task's branch to its base, once the branch has a checkpoint. The agent can
also open one itself. In a repository with an upstream on GitHub, work goes there instead (see
[Send work upstream](#send-work-upstream)). When the pull request is merged, a bar above the box asks whether to
complete the task: **Complete** or **Not now**.

The side column can be widened by dragging its edge.

### Reading the changes

The **Changes** card lists the changed files folded, so the whole list fits. Click a file to unfold its changes under
it, and again to fold it; any number can be open, and the open file's name stays at the top while you scroll through
it. A change to a single file opens it at once. A deleted file shows how many lines it had, with **Show them**.

The code is coloured and the words that changed inside a line are marked. Where unchanged lines are hidden between
changes, the arrows show more of them.

The toolbar, left to right:

- the lines added and removed, and how many files changed
- **Open all files** or **Fold all files**
- **One column** or **Side by side**, the old file on the left and the new one on the right
- **Wrap lines** instead of scrolling sideways
- **Hide whitespace changes**, such as indentation
- **Show files as folders** instead of one list
- **Open full diff**, the repository's compare page

The toggles are remembered in your browser for every task. **Expand** widens the column beside the chat, and **Show
changes full screen** fills the window with them; on a phone the one button shows them full screen. With room to spare,
the file list sits on the left and the files on the right, and **Side by side** works; in a narrow column it stays off.

## Artifacts

When the agent publishes a file for you to keep, such as a report, a plan or a diagram (see
[Artifacts](/drive/agents/#artifacts)), the chat shows it as a card after the work it was made in: its type, or a small
preview for an image, its title, path, size and revision. **Open** shows its page and the download button saves the
file. Publishing the same name again adds a card for the new revision, and an older card opens the revision it
published. When someone deletes an artifact, its cards stay, struck through, saying who deleted it.

The **Artifacts** card at the top of the column lists each of the task's artifacts once, the latest first, with its
path, revision and when it changed. **This task's artifacts in the Drive** opens the Drive's Artifacts view at this
task. The chat and the card update as the agent publishes, without reloading the page.

## Reviewers

Reviewers check the agent's work before you do. Put agents in **Reviewers** under **Settings → AI → Agents →
Your agents**. A new task starts with the first 8 as its reviewers, with reviews on, or with the repository's own
when your [repository default](/agent-hosts/#repository-defaults) has some. Each reviews with its own
instructions, so two reviewers on the same model can look for different things.

On a task, the reviewers button by the box opens the list of your reviewers, by name, each with its model and effort
in grey. It reads **No reviews** while reviews are off, and **Reviewers: N** while N review. Ticking the first
reviewer turns reviews on; **Review after each Work turn** turns them off or back on. After each Work turn that
changed the branch, the ticked reviewers, one after another, each read the change on their own and answer with a card,
**Review by** and the reviewer's name: **Signed off**, or **Changes needed** with findings marked **High**, **Medium**
or **Low**. A reviewer only reads; it changes nothing. A reviewer whose engine you aren't signed in to is skipped,
with a note in the chat.

![A Work turn's reviews, Review by Security reviewer and Review by Docs and locale reviewer, both Signed off, and the reviewers menu open with both ticked](../../../assets/task-reviewers.png)

When a review wants changes, its findings go back to the coding agent as a fix turn, and the reviewers check the fix.
That happens at most twice. The loop stops and leaves it to you when a reviewer still wants changes after the second
fix, when the coding agent disputes a finding or changes nothing, when you aren't signed in to the coding agent's
engine, or when the agent host can't run fix turns. A bar above the box then offers **Send the findings again** or
**Dismiss**. Sending your own message stops the loop too.

## Send work upstream

A repository imported from GitHub can send a task's work back there as a pull request:

1. A repository admin signs Anorak in to GitHub under the repository's **Settings → Agents → Upstream**, with a
   fine-grained or classic personal access token, or a GitHub App's ID and private key, and optionally a fork to
   push to instead (**Your fork (optional)**). Anorak checks the sign-in with GitHub before saving it. **Fetch now**
   fetches upstream's branches.
2. A task's branch starts from upstream's base branch when that's ahead of the repository's own.
3. The **Upstream** card in the Git column shows where the work goes and the commits not upstream yet. **Send
   upstream** pushes them to a branch on GitHub and opens a pull request there; **Send again** updates it.

The card then shows the pull request's state, checks and reviews from GitHub, and a merged pull request asks to
complete the task.

Repository admins can also set up the sign-in, remove it and fetch now through the REST API, under
`/api/v1/repos/<owner>/<repo>/agents/upstream`; reading it never shows the token or key.

## Saved work

When the folder a task worked in is removed while it still holds work, for example because the repository moved to
another agent host, the host was removed, or the host's admin [cleared a blocked folder](/agent-hosts/#clear-a-blocked-folder),
the host saves that work on the server first. **Saved work**, among the
repository's links in [the task list](/ai-workspace/#the-task-list) once there is some, lists it with **Download**, which
gives you a Git bundle. You see your own saved work; repository admins see everyone's. The repository stays in your task
list for it when you can no longer run its agents, and someone who can't use agents at all any more still finds it at
`/owner/repo/agents/saved` while they can read the code.
