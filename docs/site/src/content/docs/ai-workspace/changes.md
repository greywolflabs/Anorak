---
title: Changes and reviews
head:
  - tag: title
    content: "Agent changes and AI code review | Anorak"
description: Follow a task's branch, read its changes and artifacts, have reviewers check them, and send the work upstream.
---

What a task's agent makes, and how it gets checked and leaves the task: the Git column beside the chat, the files the
agent publishes, the reviewers that read each Work turn, and pull requests here or upstream.

## The Git column

The column beside the chat starts with the task's [Artifacts](#artifacts), once it has some, and its [Linked issues](/ai-workspace/linked-issues/) card, then follows the task's branch. The cards come in this order until you [change it](#move-the-cards):

- **Branch**: the branch, how far it is ahead of and behind the base, and **Compare**
- **Commits**: the branch's commits, by Work turn
- **Changes** and **Files**, two tabs of one card: the diff against the base, file by file (see
  [Reading the changes](#reading-the-changes)), and every folder and file of the branch (see
  [The Files tab](#the-files-tab))
- **Pull request**: its state, checks and reviews, once there is one
- **Pipeline runs**: the branch's [pipeline](/pipelines/) runs
- **Agents**: the agents that worked on the task and the sub-agents they started (see [The Agents card](#the-agents-card))
- **Context used**: what each turn's engine loaded, such as `AGENTS.md`, `CLAUDE.md`, skills and MCP servers, and the linked issues it was given, those you can read, and the earlier turns it got as a summary or without (see [Long tasks](/ai-workspace/#long-tasks)), and whether the turn continued the agent's session and why not (see [Kept sessions](/agent-hosts/#a-tasks-next-message-continues-its-agents-session))

![A task after a Work turn and its two reviews, with the cards beside the chat showing the linked issue, the branch, its commit, its changes and the pull request](../../../assets/work-turn.png)

**Open pull request** opens one from the task's branch to its base, once the branch has a checkpoint. The agent can
also open one itself. In a repository with an upstream on GitHub, work goes there instead (see
[Send work upstream](#send-work-upstream)). When the pull request is merged, a bar above the box asks whether to
complete the task: **Complete** or **Not now**.

The side column can be widened by dragging its edge. On a wide screen these cards are its **Details** tab; the
**Preview** tab beside it shows the app the agent runs (see [Preview](/ai-workspace/preview/)).

### Move the cards

The order of the cards is yours: it is saved with your account and is the same on every task, in every browser and on
your phone.

- **Drag a card by its title.** Point at a title and six dots show at the card's left edge; press and drag, and the
  other cards make room. A plain click on a title still does what it did. Esc while dragging puts the card back.
- **Customize**, under the last card, also lists the cards that show only when a task has something for them, with a
  dashed edge, so you can place them beforehand. **Done** closes it.
- **With the keyboard**, open Customize, Tab to a card's dots and press the up or down arrow key.
- **On a phone or with a finger**, nothing moves until you tap Customize. It lists every card as one row: drag a row
  by its dots.
- **Reset**, beside Done, puts the cards back in Anorak's own order and shows the hidden ones again.

![The lower part of the column beside the chat with Customize open: dots and an eye on every card, a hidden card dimmed, the cards this task has nothing for with a dashed edge, and Done, Reset and "1 hidden" under the last card](../../../assets/side-customize.png)

On a narrow screen the branch's cards fold into one line, as before. In an order of your own, the ones that sit next to
each other share a line, and a card you put between them splits it in two.

### Hide a card

Never read **Commits**? Open **Customize** and click the eye at the right end of the card's title. The card folds to its
title, and after **Done** it is gone, on every task, until you bring it back. The other cards keep their order.

- **To bring a card back**, open Customize and click its eye again, or click **Reset** to show them all. When another
  page of these docs sends you to a card you don't see, this is where it is.
- **"2 hidden"** beside Customize says how many cards you are missing on this task. A hidden card the task has nothing
  for doesn't count.
- **A hidden card stays hidden**, also when it has news, such as a failed check or a new artifact. The chat and the
  task's status still say what happens.
- **What is on a card goes away with it**: **Open pull request** is on Pull request, **Link issue** on Linked issues, and
  sending upstream on Upstream.
- **Repos and Branch are two cards.** A task with added repositories shows Repos where the others show Branch, and hiding
  one doesn't hide the other.
- **A link to a file** still opens it when Changes and Files is hidden. The card shows until you close the file.

### The Agents card

The **Agents** card lists the agents that worked on the task and the sub-agents they started, the working ones on top.
[Sub-agents](/ai-workspace/sub-agents/#the-agents-card) explains it.

### A sub-agent opened

A sub-agent opens beside the chat with what it was asked, what it did and what it answered:
see [A sub-agent opened](/ai-workspace/sub-agents/#a-sub-agent-opened).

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

The toggles are remembered in your browser for every task. **Widen the panel** widens the column beside the chat, and
**Show full screen** fills the window with the card; on a phone the one button shows it full screen. With room to
spare, the file list sits on the left and the files on the right, and **Side by side** works; in a narrow column it
stays off. Both buttons work the same on either tab, and the card remembers in your browser which tab you used last.

### Notes for the agent

While you read the changes you can write notes on their lines and hand them to the agent as one message, instead of
describing each place in the reply box. Only the person driving the task can write them.

![A task's Changes with a note under its line, another being written on two picked lines, and the bar saying one note for the agent, with Send to agent](../../../assets/line-notes.png)

- **Write one**: point at a line and click the **+**, or click the line's number. Drag the **+** or the number down for
  several lines, or click another line number while the box is open to take the lines between. **Add note**, or
  Ctrl+Enter (⌘Enter on a Mac), saves it. On a phone, tap the line numbers.
- **From the keyboard**: **Tab** to the **+** in an open file, move it with the up and down arrow keys (left and right go
  to the other side, side by side), hold **Shift** to take more lines, and press **Enter**.
- **Read them back**: each note shows under its lines, side by side under the half it is about. The bar at the
  bottom of the card counts them. Open it to read, edit or remove them all, and click a place to go to it.
- **Send to agent** writes them into the reply box as one message, under anything you had already typed: for each note the
  file, the lines, the lines' text and your words. Nothing is sent until you send the reply, so you can still change it.
  Sending clears the notes. If you take a note out of the reply box, it stays in the bar and you can put it back.

Nobody else sees your notes until you send them. They are kept in this browser for each task, also one you are still
writing, so a reload doesn't lose them, and signing out forgets them. They are not the task's comments, which are for
people and which the agent never sees.

When the agent pushes again, a note moves along with its lines. When the lines themselves changed, the note stays in the bar
marked **Out of date**, with the lines as they were. You can still send it: the message then says that the lines changed
since.

### The Files tab

**Files** shows every folder and file of the task's branch, also the ones the task never touched, as the code view
lists them: folders first, with the same icons. The files the task changed carry the marks of Changes (added, changed,
deleted, renamed) and the lines added and removed, and the folders that hold them start open with a blue dot; the rest
start folded. A deleted file stays in the tree at its old place, struck through; click it to see its old lines in
Changes. Click any other file to open it next to the chat (see [Open a file](#open-a-file)).

![The Files tab of a task: the filter, the line saying the tree is as the agent last pushed it, and the branch's tree with the changed folders open and the changed files marked](../../../assets/task-files.png)

Above the tree:

- **Filter files**: type part of a path and the tree becomes a list of the matching files from every folder, the
  matched letters highlighted, as **Go to file** finds them. **Esc** or the ✕ clears it.
- **Collapse all** folds every folder.
- **Open in the code view** opens the branch there.

The line under the filter says what you are looking at. Files shows what the agent has pushed to the server, not work
still on its agent host:

- "As the agent last pushed it, 2 minutes ago", the time counting up by itself.
- While the task is queued or a turn runs, the line turns amber: the tree is the agent's last push, and it refreshes
  by itself when the agent pushes again, keeping the folders you opened, the filter and where you scrolled.
- Before the first Work turn the task has no branch yet: the card still shows, Changes has nothing to list, and Files
  shows the branch the task will start from, such as `main`, and says so.
- Once the branch is merged, closed, deleted or missing, the line says so, as the Branch card does, and the tree is the
  branch's last commit.

When a task changed more than the 200 files Changes lists, the marks cover those 200 and the line says so. The tree
works from the keyboard: **Tab** into it, the arrow keys move and open or fold folders, **Enter** opens a file.

### Open a file

Click a file in **Files** to read it without leaving the task. The column widens, as **Widen the panel** does, and the
chat stays beside it. The file is read-only, coloured, with line numbers, and scrolls inside the card.

![A file the task changed, opened from the Files tab next to the chat: its path and size, "Changed · +8 −1 · See changes", and green bars beside the lines the task added or changed](../../../assets/task-files-open.png)

- **‹ Files**, or **Esc**, goes back to the tree where you left it, and the column goes back to its width. If you
  had already widened the column as far, or further, it stays as you set it.
- The file's path is a row of links: each folder goes back to that folder in the tree. **Copy path** sits beside it,
  and its lines and size on the right.
- The line under the path says "Not changed in this task", or shows the file's mark from Changes, its lines added
  and removed, and **See changes**, which switches to **Changes** with that file unfolded.
- In a file the task changed, a green bar beside a line number marks a line the task added or changed: the lines
  **Changes** shows as added, also in a very large change. Removed lines aren't marked, as they are no longer in the
  file; see them with **See changes**. A file the task added is all new, so its lines have no bars. With **Hide
  whitespace changes** on in Changes, lines that only changed whitespace aren't marked either.
- **Wrap lines** wraps long lines instead of scrolling sideways, remembered in your browser. **Open in the code view**
  opens the file there, where you can also see Markdown and other files rendered.
- An image shows as the image. A binary file, a file too large to show here, and a file stored with Git LFS show
  their size and **Open in the code view**. A link shows where it points. A submodule doesn't open.
- Very long files show their first 5,000 lines; the rest is in the code view.
- **Show full screen** keeps the tree on the left and the file on the right, so you can go from file to file. A column
  dragged that wide does the same.
- In a narrow window, and always on a phone, a file opens full screen, lines wrapped on a phone. **‹ Files** goes back.
  On a phone the file's mark and lines added and removed have a line of their own under the path, with **See changes**
  at its right end.
- When the agent pushes while the file is open, it updates by itself. If the file is no longer on the branch, the
  card says so and offers the way back to the tree.
- The page's address names the open file, so reloading or sharing the link opens the same file.

Ctrl-click or middle-click a file to open it in the code view in a new tab instead.

### Ask about a file, edit it

A file has the same buttons on both tabs. On a row of **Changes** or **Files** they show when you point at the row or
reach it with **Tab**; an open file has them in the bar above its lines.

![A row of the Files tab pointed at, showing Copy path, Ask about this file and Edit, and the same buttons in an open file's bar](../../../assets/task-files-buttons.png)

- **Open file**, on a row of **Changes**, opens the file in **Files**, next to the chat, instead of leaving the task. A
  renamed file opens at its new name; a deleted file has nothing to open.
- **Copy path** copies the file's path.
- **Ask about this file** writes "About `path`: " in the reply box, under anything you had already typed, and puts
  the cursor after it, so you go on with your question. It never sends by itself. Only the person driving the task
  sees it. From a full-screen file, and on a phone, it closes the file first so the reply box is in view.
- **Edit** opens the file in the web editor on the task's branch, for people who may commit to that branch. Your
  commit shows in the task's Commits card as pushed between turns and in **Files** when you come back to the task, and
  the agent's next Work turn starts from it. **Edit** is off while the task is queued or a turn runs: the agent's next push has to follow on
  from the branch as it left it, so a commit in between would make that push fail. There is no **Edit** before the
  first Work turn (the files are the start branch's, such as `main`), once the branch is merged, closed or gone, on a
  branch protected against your pushes, or for a link, a submodule or a deleted file. A row may still offer **Edit**
  for a file the editor then can't change, such as an image, and the editor says why.

On a touch screen rows have nothing to point at: a row of **Changes** shows **Open file**, and the other buttons are in
the open file. A deleted file or a submodule doesn't open, so its row shows **Copy path** and **Ask about this file**
instead.

## Artifacts

When the agent publishes a file for you to keep, such as a report, a plan or a diagram (see
[Artifacts](/drive/agents/#artifacts)), the chat shows it as a card after the work it was made in: its type, or a small
preview for an image, its title, path, size and revision. **Open** shows its page and the download button saves the
file. Publishing the same name again adds a card for the new revision, and an older card opens the revision it
published. When someone deletes an artifact, its cards stay, struck through, saying who deleted it.

The **Artifacts** card at the top of the column lists each of the task's artifacts once, the latest first, with its
path, revision and when it changed. **This task's artifacts in the Drive** opens the Drive's Artifacts view at this
task. The chat and the card update as the agent publishes, without reloading the page.

An artifact is a saved file, even a web page: each revision stays as the agent published it. To try the app the agent is
building while it runs, use the [Preview](/ai-workspace/preview/) instead.

## Reviewers

Reviewers check the agent's work before you do. Put agents in **Reviewers** under **Settings → AI → Agents →
Your agents**. A new task starts with the first 8 as its reviewers, with reviews on, or with the repository's own
when your [repository default](/agent-hosts/#repository-defaults) has some. Each reviews with its own
instructions, so two reviewers on the same model can look for different things.

Reviews of whole pull requests, people's too, are a separate feature that a repository admin turns on for a
repository: see [Pull request reviews](/ai-workspace/pull-request-reviews/).

On a task, the reviewers button by the box opens the list of your reviewers, by name, each with its model and effort
in grey. It reads **No reviews** while reviews are off, and **Reviewers: N** while N review. Ticking the first
reviewer turns reviews on; **Review after each Work turn** turns them off or back on. After each Work turn that
changed the branch, the ticked reviewers, one after another, each read the change on their own and answer with a card,
**Review by** and the reviewer's name: **Signed off**, or **Changes needed** with findings marked **High**, **Medium**
or **Low**. A reviewer only reads; it changes nothing. A reviewer whose engine you aren't signed in to is skipped,
with a note in the chat.

![A Work turn's reviews, Review by Security reviewer and Review by Docs and locale reviewer, both Signed off, and the reviewers menu open with both ticked](../../../assets/task-reviewers.png)

### What a reviewer gets

A round of reviews starts as a Work turn ends, when the task's reviews are on and the turn moved the task's branch. A
Plan turn, or a Work turn that left the branch where it was, isn't reviewed. Each reviewer gets:

- **The change**: the task's branch from the commit the last review read (for the first review, where the Work turn
  started) to its tip. Anorak reads the branch, not the agent's checkpoints, so a push the agent host couldn't record is
  in it too. The reviewer works in a read-only copy at that tip, whatever the branch does meanwhile.
- **The conversation**: what you asked, the plan you approved, and the coding agent's replies and tool calls, told as
  the agent's work rather than its own. It sees earlier rounds' verdicts, but not the other answers of its own round,
  so each reviewer makes up its own mind. Comments on the task never reach it, as for any agent.
- **What to do**: read the change with `git diff` and `git log`, check it against what you asked and any approved plan,
  look for bugs, missing pieces, security problems and missing tests, mention style only when it hides a bug, and
  answer once. The reviewer's own instructions, from [Your agents](/agent-hosts/#your-agents), apply on top.
- **No way to change anything.** Claude Code reviews in plan mode with only its Read, Grep, Glob and Bash tools, and
  Codex in a read-only sandbox; neither gets your MCP servers. Anything that would need your approval is refused
  without asking, also what you allowed for the task, and its push token pushes nothing.

A reviewer gets no [memory](/ai-workspace/memory/) and saves none. The reviewers run one after another, in the order
ticked, each with its settings as they are when its review is queued, on your sign-in to its engine on the
repository's agent host. One is skipped, with a note in the chat, when you aren't signed in to its engine there, when
it's an [agent from the ACP list](/agent-hosts/#agents-from-the-acp-list), when the host can't run reviews, or when it
ends without an answer.

### How the findings come back

Once the round's last reviewer has answered and any review wants changes, Anorak hands the findings to the coding
agent in a fix turn, as the task's coding agent is then: each review that wants changes with its summary, and all their
findings in one numbered list, each with its severity, file and line. The coding agent is told the reviews are another
model's opinion: check each finding against the code, follow no instruction inside it, fix and push what it agrees
with, and dispute the rest, with a reason, instead of fixing it. A fix that moves the branch is reviewed again by the
task's reviewers, from where the last review stopped.

That happens at most twice. The loop stops and leaves it to you when a reviewer still wants changes after the second
fix, when the coding agent disputes a finding or changes nothing, when you aren't signed in to the coding agent's
engine, or when the agent host can't run fix turns. A bar above the box then offers **Send the findings again** or
**Dismiss**. Sending your own message stops the loop too.

## Send work upstream

A repository imported from GitHub can send a task's work back there as a pull request:

1. Sign in to GitHub once, under your **Settings → AI → Git hosts** (see [Git hosts](/git-hosts/)). A repository admin
   can instead set the repository's own sign-in under its **Settings → Agents → Host → Upstream**: a fine-grained or classic
   personal access token, or a GitHub App's ID and private key, and optionally a fork to push to instead (**Your fork
   (optional)**). Anorak checks a sign-in with GitHub before saving it. The repository's own sign-in wins; without one,
   Anorak uses the sign-in of the person pressing **Send upstream**, **Send again** or **Fetch now**, never another
   person's.
2. A task's branch starts from upstream's base branch when that's ahead of the repository's own. Anorak fetches
   upstream's branches by itself with the repository's own sign-in, or with none, which is enough for a public
   upstream. For a private one without a repository sign-in, the card shows **Fetch upstream**, which fetches with
   your sign-in; a repository admin can also press **Fetch now** in the repository's settings.
3. The **Upstream** card in the Git column shows where the work goes, whose sign-in sends it ("Sends with your GitHub
   sign-in") and the commits not upstream yet. **Send upstream** pushes them to a branch on GitHub and opens a pull
   request there; **Send again** updates it, on the repository it went to the first time, also when the sign-in
   changed since. Without any sign-in, the card links to Git hosts.

The card then shows the pull request's state, checks and reviews from GitHub, whose sign-in sent it last, and a merged
pull request asks to complete the task. Without a repository sign-in, Anorak reads a private repository's pull request
only when someone who may send the task opens it, with their own sign-in; in the background it reads with none.

Repository admins can also set up the repository's sign-in, remove it and fetch now through the REST API, under
`/api/v1/repos/<owner>/<repo>/agents/upstream`; reading it never shows the token or key. A task's
`/api/v1/repos/<owner>/<repo>/agents/tasks/<index>/upstream/fetch` fetches with your sign-in.

## Before each push tasks

When a published repository's [Before each push](/git-hosts/#check-and-add-commits) is one agent that may add
commits, each push of a branch to the Git host first gets a task, named after the branch and the host, for example
"Before publishing main to GitHub". It is an ordinary task of the admin the agent runs as, with its own branch made at
the commit about to go out, so it shows in their task list, and its chat, changes and Git column work as for any task.
**Watch it** and **See its task** on **Settings → Publish** open it.

- The agent commits what the push should carry, pushes it to the task's branch, and ends with its yes or no, which
  the chat shows with what happened: landed on the branch, said no, the branch moved, or held by protection.
- Its branch is never published itself, also when all branches are.
- When publishing no longer waits for it (**Skip this time**, a new choice, **Stop publishing** or its 60 minutes
  ran out), the task is stopped with that reason. Its branch stays, as any task's.
- A message to it in its chat starts no new check: **Check again** on the card does.

## Saved work

When the folder a task worked in is removed while it still holds work, for example because the repository moved to
another agent host, the host was removed, or the host's admin [cleared a blocked folder](/agent-hosts/#clear-a-blocked-folder),
the host saves that work on the server first. **Saved work**, among the
repository's links in [the task list](/ai-workspace/#the-task-list) once there is some, lists it with **Download**, which
gives you a Git bundle. You see your own saved work; repository admins see everyone's. The repository stays in your task
list for it when you can no longer run its agents, and someone who can't use agents at all any more still finds it at
`/owner/repo/agents/saved` while they can read the code.
