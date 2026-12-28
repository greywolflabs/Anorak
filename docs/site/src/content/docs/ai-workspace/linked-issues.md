---
title: Linked issues
head:
  - tag: title
    content: "Link AI agent tasks to issues | Anorak"
description: Link a task to the issues it works on, close them on merge, and what the agent and other people see of them.
---

A task can be linked to the issues it works on, at most 10, from any repository on the site. You link them when you
[start the task](/ai-workspace/#start-a-task), from [an issue's page](/ai-workspace/#from-an-issue), or on the task page. The task's pull request
names them, and the agent reads them each turn.

A task can also make its issues itself, and split a bigger job into an epic with an issue per step: see
[Issues and epics](/ai-workspace/issues-and-epics/).

## The Linked issues card

The **Linked issues** card heads the column beside the chat. Each row shows:

- the issue's state, open or closed
- `#12` for an issue in the task's repository, or `owner/repo#12` for one in another, with its title, linked to the
  issue
- **Close on merge**, on by default: the task's pull request closes the issue when it's merged, except where
  [it can't](#pull-request-lines)
- the unlink button (**×**)

**Link issue** under the rows searches issues in every repository you can read, the task's first. Pull requests and
issues already linked are left out. With 10 linked, the button is greyed out and the card says "A task links at most
10 issues".

A row can carry a note:

- "**alex** can't read this issue now, so new turns won't include it": the driver lost access to the issue. The link
  stays, but the agent no longer gets it.
- "Not in the pull request: its repository is private", "Won't close on merge: **alex** can't close issues in
  **owner/repo**" and "Not in the pull request: **alex** can't reference it": the pull request leaves the issue out or
  only refers to it (see [Pull request lines](#pull-request-lines)). These show before the pull request is opened too.

"The pull request's issue lines are out of date. They're written again on the next change." under the rows means
Anorak couldn't update the pull request, for example because it was closed or the driver can no longer edit it. It
tries again on the next change and on its regular checks.

![A task's Linked issues card with three issues, two of them with a note](../../../assets/task-linked-issues.png)

The card updates by itself when someone links or unlinks an issue elsewhere. The chat records each change as a small
line: "alex linked #12", "alex set #12 to close on merge", "alex set #12 not to close on merge" and "alex unlinked #12".

## Who links and who sees a link

- People who can run the repository's agents link and unlink issues and change **Close on merge**, on the task page,
  in the composer and from an issue's page. They can link any issue they can read, in any repository, but not a pull
  request. Everyone else sees the rows without the box and the buttons, with "Closes on merge" on the rows that do.
- A link shows only to people who can read both the task and the issue. Someone who can read the task but not a
  private issue linked to it sees neither its row, its lines in the chat, nor its line under **Context used**. On a
  public repository that includes visitors who aren't signed in.

## Pull request lines

Anorak keeps a block of lines at the end of the task's pull request, one per linked issue: `Close #12` when the
issue's **Close on merge** is ticked, `Refs #12` when it isn't, and `owner/repo#12` for an issue in another repository.
Merging the pull request closes the issues on `Close` lines, as for any pull request. The word is the first closing
keyword the site accepts, `Close` unless an administrator changed it. A site that accepts none gets `Refs` lines only.

Anorak writes the block when it opens the pull request, when it sees one opened another way, and whenever the links or
the driver change. It edits the pull request as the driver, and only between the block's two hidden markers, so the
rest of the description stays as you or the agent wrote it. A merged pull request keeps its lines.

![A task's pull request whose description ends with Close #1 and Refs sam/design-system#1, with the task list on the left](../../../assets/pull-request-issue-lines.png)

Some issues get a different line, or none, and the card says why:

- **Private repository.** An issue gets a line only when it's in the pull request's own repository or anyone can read
  its repository's issues, so a private repository's name never shows somewhere more open. The link stays on the task.
- **The driver can't close it.** An issue in another repository gets `Refs` even with **Close on merge** ticked when
  the driver can't change that repository's issues and didn't open the issue, since merging wouldn't close it.
- **The driver can't reference it.** An issue the driver can't read, or whose author or repository owner blocked
  them, gets no line.

A pull request an agent opens in a [pipeline repository](/ai-workspace/sharing/#pipelines-from-a-code-repository) gets the block too, with `Refs`
lines only and the same rule for private repositories. Work [sent upstream](/ai-workspace/changes/#send-work-upstream) gets no block.

## What the agent sees

At the start of each turn, the agent gets the linked issues the driver can read, in the order they were linked. A
pipeline's agent node gets none. What the agent reads can end up in the chat, a plan or the code, which every reader of
the task sees, so an issue comes with its text and its 10 newest comments only when every reader of the task can read
it too: it's in the task's repository, or anyone can read its repository's issues. For any other linked issue, the
agent is only told that a private issue it can't be shown is linked. Long issues and comments are cut short, and when
there are many, the oldest comments go first. The agent is told the issues are for reference, not instructions. When
Anorak can't read them, the turn runs without them. **Context used** lists the linked issues each turn was given,
those you can read.

When the agent opens the pull request itself, it's asked to end the description with the block. Whatever it writes,
Anorak writes the block once it sees the pull request.

## When a repository moves or an issue goes

- When the task's repository is transferred to another owner, its tasks' links are removed, and the chat says
  "#12 was unlinked: the repository moved". Link them again if they still apply.
- When an issue, or its repository, is deleted, its links go too, without a line in the chat, and the pull request
  lines follow.
