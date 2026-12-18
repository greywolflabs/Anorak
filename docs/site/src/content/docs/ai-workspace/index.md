---
title: AI workspace and tasks
head:
  - tag: title
    content: "AI agent tasks: plan, code and review | Anorak"
description: Start a task, plan it, then let the agents work together coding and reviewing until you review the pull request.
---

[Home](/getting-started/#2-home) is where you work with agents. You describe what you want, and an agent plans it with
you or does the work on a branch of its own. Each piece of work is a **task**: a conversation you guide, saved with the
repository it works in.

**AI** in the top bar of every page opens Home, with your tasks of every repository; from inside a repository it opens
Home with that repository picked. Repositories have no AI tab: they open on their code.

Out of the box, only the owner starts tasks: the built-in agent host runs only the owner's agents (see
[Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team)). Everyone who can read a repository's code can read its tasks.

## AI pages

A repository's AI pages are a task, its [terminal](/terminal/), its [memory](/ai-workspace/memory/#the-repositorys-memory) with your own note of it, its
[saved work](/ai-workspace/changes/#saved-work) and **All tasks**. When you can run the repository's agents they look
like Home:

- the page has no repository header, so the work gets the whole height of the screen. A purple box names the
  repository: under the title of a task, with its branch, who drives it and its AI, and at the top of the other AI
  pages. Click it to open the repository's code, where its tabs are (Issues, Pull Requests, Releases, Settings, ...)
- the top bar and a task's title, with its buttons and that purple box, stay on screen while the chat scrolls under
  them, as the reply box stays at the bottom, so you never scroll back up a long chat to reach them. On a phone only the
  top bar and the task's name stay
- the list on the left is [your one list](#the-task-list) of tasks and repositories, with this repository open, with
  **New task** (Ctrl+K, or ⌘K on a Mac) and a search box
- drag the line on the right of that list to make it wider or narrower (or focus it and use the arrow keys);
  double-click the line to put it back to its usual width. The hide button beside **New task**, or pulling the line far
  to the left, hides the list, and **Tasks** at the top of the page shows it again. Your browser remembers both

Someone who can read a repository's code but can't run its agents sees these pages under the repository's header, with
a menu of the ones they can open: **Tasks** (the task list), **Saved work** and **Memory**. They reach a task from the
pull request or issue it links, or from that list.

An old link to a repository's AI page (`/owner/repo/agents`) still works: it opens Home with the repository picked when
you can run its agents, carrying over the branch, file, pipeline or issue it named, and the task list otherwise.

## The task list

The list on the left of every AI page, and of Home, is the same everywhere: your tasks of every repository where you can
run agents, then your repositories.

![The task list: two pinned tasks, one of them saying your turn, Needs you counting three with it, one to review and one running, each naming its repository after a small square of its colour, then the repositories, each with its colour and icon (notes still grey), with webapp open on its latest tasks, among them a failed task that no longer needs you, then its links, ending in a +](../../../assets/task-list.png)

- On top are **Pinned** (the ones you [pinned](#pin-a-task), also other people's), **Needs you** with how many (the
  same tasks as Home's **Needs you**: the agent asked you something, wants a plan approved or a tool allowed, its
  review loop stopped for you, or its turn failed in the last three days, and the shared pipeline updates Home asks you
  about; the count includes pinned ones, so it matches Home), **Ready to review** (your tasks with an open pull request to look at, as on Home) and **Running**. Each task says
  under its title which repository it's in and how long ago it changed, in short: **now**, **5m**, **3h**, **2d**,
  **1y**, as on Home; hover over it to see what it waits for.
- **Repositories** lists the ones Home lists, the ones with tasks that need you first, each with how many need you,
  then those where you have saved work or a [memory](/ai-workspace/memory/) note but can no longer run agents
  (archived, agents switched off, or you lost write access). Those show only the links you can still open, such as
  **Code**, **Saved work** and **Memory**, no tasks and no **Terminal**, and can't be picked for a new task.
  Click one to open it: its latest tasks, then links to its **Code**, **Issues**, **Pulls**, **Pipelines**, **Drive**, **Memory** (the shared one and yours), **Saved work** (when there is some) and **Terminal**, whichever it has and you can open (you can [pick other links](#set-up-a-repository)), and
  **All tasks in <repository> →**. The repository of the page you're on is open already (on Home, none is). Anorak remembers which ones
  you opened or closed until you sign out. Under the list are **New repository**, **Import** and **Git dashboard**.
- A task that needs you shows both on top and under its repository, so your next job is always first and a
  repository's own list stays complete. A task that asks you nothing, like a finished chat or a failure older than
  three days, shows only under its repository. The count on a repository counts the same tasks and updates as
  **Needs you**; the count on **AI** in the top bar adds up every repository's.
- The list is always the same, with every repository: on a repository's AI pages that repository is open, with the page
  you're on marked among its links. On Home no task is open; **New task** there is Home's prompt box.
- Typing in the search box filters the listed tasks by title at once, and after a moment also lists **More matches**:
  your other tasks with that word, of every repository.
- From two letters on, **In conversations** under them lists the tasks where those words were said: what people wrote,
  the agent's replies, plans and review summaries, never tool calls or anything kept private. It finds other people's
  tasks too, in the repositories you can read tasks in (the ones Home lists, your 50 most active when there are more),
  and never a pipeline's tasks. Each one shows its repository, whose task it is when it isn't yours, its status, how
  long ago it changed and two lines of the matching message with your words marked and who said them. Yours come first
  among equally good matches; the first four show, **Show N more** adds the rest.
- Clicking one opens the task at that message: earlier turns load until it's on screen, outlined. A find bar over the
  chat says which match it is of how many in that task, **↑** and **↓** (or Enter and Shift+Enter) go to the others, and
  Esc or **✕** closes it. The list keeps your search and its results, so you can try the next one.
- The list updates by itself as tasks change, in any repository.

### Set up a repository

Each repository you open in the list ends its links with a **+** (dashed edge). Click it, or the repository's icon
in the list, to give that repository a colour and an icon and choose which links it shows, for you alone.

![The setup popup of webapp, open under its icon in the task list: Color with eight round swatches, blue picked, and Icon with twelve icons, the rocket picked, above Links with Code, Issues, Pulls, Pipelines, Drive, Memory and Terminal ticked, then Projects, Releases, Packages, Activity and Settings unticked, and Copy links to all and Reset at the bottom](../../../assets/repo-setup.png)

- **Color** offers eight colours and **Icon** twelve icons. A click saves at once and everything on the page that
  shows the repository changes with it: its tile in the list, the small square before its name on each task, in
  search results and in Home's inbox, the repository picker in Home's prompt box, the box naming the repository on its
  AI pages, and the icon beside its name at the top of its own pages (unless the repository has an uploaded picture,
  which stays). The arrow keys move through each part too.
- Until you pick, a repository is grey with the plain repository icon (a pipeline repository, a fork or a mirror keeps
  its own icon at the top of its pages and in its box). Nobody else sees your colours and icons; each person picks
  their own. The colour is always next to the repository's name, never instead of it, and never on a task's status dot.
- Tick or untick a link and the list changes at once; there is no Save button. You can untick all of them.
- Today's links are ticked to start with, so nothing changes until you pick. **Projects**, **Releases**, **Packages**,
  **Activity**, **Wiki** and **Settings** can be added. The order stays the same whatever you tick.
- Only links you can open are offered, and only for parts the repository has: no **Issues** where issues are off,
  **Settings** only if you administer the repository, **Terminal** only where you can run agents.
- Your choice is kept for you and that repository only, on every browser and on your phone.
- **Copy links to all** gives every repository in your list, and every one you get later, the links ticked here; it
  copies links only, never the colour or icon. **Reset** puts this repository back to grey, the plain icon and the
  links Anorak starts with.
- Esc or a click outside closes it. On a phone it works the same inside the slide-out list.

## Start a task

Start a task from Home's prompt box: **AI** in the top bar opens Home, and from inside a repository it opens with that
repository picked. One row under what you type holds, in order: **+** for files, the issue button, the repository, the
branch, the agent, then **Work** / **Plan** and **Start task**. On a phone it wraps onto two rows: **+**, the issue
button, the repository and the branch on the first, the agent, **Work** / **Plan** and **Start task** on the second.

1. Describe the task, or ask your question.
2. Pick the repository. The box starts on the one you came from, else on the repository of your latest task.
3. Pick the agent the task runs as, from your [coding agents](/agent-hosts/#your-agents), grouped by engine.
   It starts on your [default for the repository](/agent-hosts/#repository-defaults), else on your first coding
   agent, as long as you're signed in to its engine on the repository's agent host; otherwise on the first one whose
   engine you are. One whose engine you aren't signed in to is greyed out and can't be picked. **Default for
   <repository>** makes the picked agent your default here, and the task takes your reviewers for the repository too.
   **Manage agents…** opens your agents in settings. To run a model with no instructions instead, pick it on the task
   page once the task has started.
4. Pick the base branch the work starts from, in the branch chip, which lists the repository's branches with a filter
   box. It's the default branch unless you change it; picking another repository puts it back on that one's default.
5. Pick **Work** or **Plan**:
   - **Work** (the default) has the agent change the code on a branch of its own.
   - **Plan** has it read the code, answer and propose a plan, changing nothing.
6. Optionally link issues the task works on, from any repository you can read, at most 10: the issue button by **+**
   searches them, and each one picked shows as a chip whose **Closes** toggle (or **Refs** when off) says whether the
   task's pull request closes it on merge. When you mention an issue such as `#12` in what you write, a **Link #12?** chip
   offers to link it; mentioning one never links it by itself.
7. Press **Start task** or `Enter`. **+** attaches files, when the repository's agent host takes them; you can also
   drop or paste them into the box.

Under the box, a line says who can see the task: "Anyone who can see this repo's code can see this task". Under it,
suggestions for the picked repository offer a start from its newest open issue (**Issue #…**), pull request
(**PR #…**), a failing CI run on its default branch (**CI**) or a question about the repository (**Ask**), each only
when you can read it. Clicking one fills the box in and switches it to Plan; it doesn't send. They change with the
picked repository and make way while the box holds text.

Other pages open Home's box filled in:

- **Ask Anorak** in the code view picks the repository and the branch you're looking at. In a folder or a file it fills
  in "About `path`: " and switches to Plan.
- **Start a task** on an issue links the issue and picks its repository (see [From an issue](#from-an-issue)).
- **Ask an agent to write one**, on the **Pipelines** tab of a repository with no pipelines yet, fills in a request for
  its first pipeline and switches to Plan.
- **New task** in the task list, on a repository's tasks and other AI pages, picks that repository.

With exactly one issue linked, the task is named after that issue when everyone who can read the task can read the issue too. Otherwise the first line of what you wrote becomes the task's title for now. Within seconds, the agent host turns it into a short
title of a few words with a quick call of the task's engine on your subscription (Haiku for a Claude task, `gpt-6-luna` at low effort for a Codex task);
when it can't, the agent names the task by the end of its first turn instead. Older tasks still named after their
first message get such a title once, in the background. A title you typed yourself is never changed, except on an
older task where it was the same as the first line of your message, which can't be told apart. The task opens and the agent starts as soon as the host takes the turn.

![Home with a new repository picked in the prompt box, on its default branch, with suggestions under it](../../../assets/home-repo.png)

### From an issue

An issue's sidebar has an **Agent tasks** section while agents are on, when there's a linked task you can read or you can use agents. It lists the tasks linked to the issue that you can read, newest first: each one's status, title, driver, and its repository when that isn't the issue's. Tasks in repositories you can't read stay hidden. Agents being off in the issue's repository doesn't hide tasks in other repositories.

- **Start a task** opens Home's prompt box with the issue already linked, and the issue's repository picked when you can run agents there and it has code. Otherwise you pick the repository.
- **Link a task** searches open tasks by title in the repositories where you can run agents (ones you own, collaborate on or reach through a team, or any for a site administrator). Yours come first, then the rest. Each list looks at the 200 most recently changed matches, so for an older task, type more of its title. Picking one links the issue to it, set to close on merge. The task page's [**Linked issues**](/ai-workspace/linked-issues/#the-linked-issues-card) card changes or removes the link.

The list updates by itself when you link a task or come back to the page.

## Plan and Work

Each turn of a task runs in Plan or Work mode, which you pick for each message with the switch by the box. You don't
need a plan to start working.

**Plan.** The agent reads the code and answers. When it proposes a plan, the plan shows as a card with **Work on this
plan** and **Edit**, and the task shows **Plan ready**. Reply to change the plan, edit it yourself, or approve it with
**Work on this plan**, which starts a Work turn on it. Planning never edits files.

A plan with more than one step or pull request lists its steps, and approving it makes an epic: an issue per step
and a project board (see [Epics](/ai-workspace/issues-and-epics/#epics)).

![A plan the agent proposed, with Work on this plan and Edit](../../../assets/plan-ready.png)

**Work.** The first Work turn makes the task's branch from the base branch, named after the task, such as
`task/3-add-dark-mode`. The agent edits, runs commands, commits and pushes to that branch; Anorak never commits for
it. Each push the host sees shows in the chat as a checkpoint, with its commit checks.

While a turn runs, its steps fold into a **Worked** line you can open: what it read, edited and ran.

A long task opens on its last 10 turns. **Load earlier turns** at the top of the chat shows 10 more each time, and
keeps your place. A plan waiting for approval or a tool waiting for your answer always shows.

## Answer the agent

Commands that only read run without asking. Claude Code decides which those are. Codex runs each command in its
sandbox, which can read anything your account can but can't change files or reach the network; a command that needs
more asks to run outside it, or the agent does without. Your own MCP servers and connectors stay as your Claude Code or
Codex settings have them. The services you connected in Settings reach the agent as tools of their own, which
Anorak calls as you: see [In your chat tasks](/agent-hosts/#in-your-chat-tasks).

When the agent wants to run a tool that needs your say, the task shows **Needs you** and the chat shows **Anorak wants
to run a tool**, with the command or change:

- **Allow once** runs it this time.
- **Always for this task** runs that same command, or that kind of file change, without asking again in this task.
- **Allow all tools** lets every tool run without asking for the rest of the task.
- **Deny** refuses it, and the agent carries on without it.

If the agent gives up on the tool while the card waits, the card turns into **Cancelled: the agent gave the call up**,
the task goes back to working, and anything the agent asks next comes on a new card.

A change to the repository's pipelines asks with only **Allow once** and **Deny**, whatever you allowed before, while
**Pipelines and Actions** is set to **Ask me** (see [What agents may do](/agent-permissions/)). These answers
last until someone takes the task over.

![The agent asking to run pnpm test, with Allow once, Always for this task, Allow all tools and Deny](../../../assets/approval.png)

To stop being asked in every new task, set **Run commands and edit files in the task's copy** to **Do it** under
**Settings → AI → Agents → What agents may do**, or to **Never** to keep the agent to reading (see
[What agents may do](/agent-permissions/)). It applies to tasks you start or take over from then on. Planning
still never edits files, and pipeline changes follow **Pipelines and Actions**.

### What the agent does through Anorak

What the agent does through Anorak itself, as you, follows the same idea in
[groups](/agent-permissions/). Unless you change them, everyday work (issues, pull
requests and their merges, comments, branches, files, releases) and the Drive go ahead. Pipelines and Actions,
repository and organization settings, people and access, secrets, and deleting, archiving or moving a repository need
your OK, and site administration is never done for you. Agents never touch your sign-in (tokens, keys, email
addresses) or answer their own approvals. When the agent tries something that needs your OK, Anorak stops it and the
agent asks on a card in the task, with **Needs you**. The card says in a sentence what the agent wants to do (such as
"Delete repository tj/old-site"), which group it belongs to, whether it can be undone, and what it touches (for a
repository: its latest commit, commit count and open issues and pull requests), then the agent's reason in its own
words. **Details** shows the exact request. **Allow once** lets that one request go ahead, as you; **Deny** refuses
it; **Change what agents may do** opens your settings. Nothing else you allowed in the task covers these cards. If
what the card showed changes before the agent goes ahead (a push to the repository, a rename), Anorak refuses and the
agent has to ask again. Secret values never show on the card, and a file upload can't be asked about: the agent
leaves the file in the task for you to attach. Change these answers under **Settings → AI → Agents → What agents may
do** ([What agents may do](/agent-permissions/)); each task keeps the answers it started with.

![The agent asking to delete repository alex/old-site, with what it touches, its reason, Allow once and Deny](../../../assets/ask-permission.png)

### Reply or stop the agent

When the agent finishes a turn, the task shows **Your turn**. Reply in the box (**Reply to Anorak**); Enter sends and
Shift+Enter makes a new line. The paperclip attaches files, and you can also drop or paste them into the box. The
agent sees an attached image (up to 5 MiB each, 16 MiB per message) and reads a text file (up to 256 KiB), and it
also gets the file itself, kept beside the task's folder outside the checkout, so it can copy your logo or screenshot
into the repository as it is; files from earlier messages are kept too, up to 64 MiB each. When a file can't be kept,
for example because it didn't download in time, the agent still sees or reads it within those limits but has no copy
to use, and a larger one reaches it by name only: attach it again if the agent says it can't find it. When
the agent suggests replies, they show as buttons above the box: click one, or press its number while the box is
empty, to send it.

You can interrupt the agent at any time. While a turn runs, or waits on your approval, the send button becomes
**Stop**, which ends the turn; the task's head has **Stop** too. Type a message instead and sending it stops the turn, or
the review loop, and your message goes ahead, with the conversation so far. A stopped or failed task has **Resume**,
which runs that turn again, or send a new message.

### Long tasks

Each turn, the agent gets the task's conversation so far. Once a long task's conversation is too big to send whole, the
agent still always gets your first instruction, the latest plan with whether you approved it, and as many of the newest
turns as fit (a single turn too big for that is cut short). The older turns reach it as a summary, written at the start
of the turn by a smaller model of the same engine and reused by later turns until a new one takes it in. The agent is
told it's a model's summary, and it can still read any earlier turn exactly when it needs what was said. The chat shows
a line in the turn that wrote it, such as **Turns 2–14 reached the agent as a summary by claude-sonnet-5-5**: click it
to read the summary. **Context used** lists, for each turn, the earlier turns it got as a summary, linking to that line,
and those it went without, such as **Earlier turns 2–5 left out**, when no summary could be written or it didn't cover
them.

![A long task's fourth turn: the summary of turns 2 and 3 opened in the chat, and Context used listing turn 1 left out and turns 2 to 3 as a summary](../../../assets/long-task.png)

## Pick the agent as you go

The agent picker under the box sets what the task's next turns run as. It lists your coding agents first, by name,
each with its model and effort (see [your agents](/agent-hosts/#your-agents)), then the models of each engine:
a model picked there runs with no instructions at the engine's own effort. There's no separate effort picker: to
change the effort, pick an agent that has it. A turn that's already queued keeps what it was queued with; stop and
resume it to use the new pick. The line under the task's title shows what the latest turn ran on, and the meter by the box how full
its context got.

Each reply in the chat is named by the agent that wrote it, as the agent was named when the reply was posted: a coding
reply by the agent's name, a reviewer's by **Reviewer ·** and its name. An agent you've deleted since keeps its place
on the task, and shows with **(deleted)** after its name in the picker, the reviewers menu, the task list, where each
task's second line names its agent too, and on its replies while it's still the task's agent or one of its reviewers.
Replies from before agents, and those of pipeline nodes, are named by their model.

## Pin a task

Right-click a task in the sidebar, in **All tasks** or on Home (long-press it on a phone) and pick **Pin** to keep it at
the top of the sidebar, under **Pinned**, whatever it's doing, also once it's completed or archived. A pinned task
still shows its status dot there and isn't listed again in the groups below it. When it needs you, it says why in
words, such as **your turn** or **plan**, and **Needs you** counts it. Home and **All tasks** keep
their order and show a pin after its title. Pick **Unpin** to take it off. Pins are yours alone: you can pin any task you
can open, a teammate's too, and nobody else sees your pins.

## Rename a task

Click the task's title on its page to rename it, type the new one, and press Enter or click elsewhere. Esc cancels.
You can also right-click the task in the sidebar, in **All tasks** or on Home (long-press it on a phone) and pick **Rename**, or
select it and press F2. Pressing Enter without changing it keeps a title Anorak gave the task. Only the title changes:
a branch already made and an open pull request keep their names, and Anorak doesn't rename the task again. Only the
driver can rename a task.

## Complete, archive, reopen and delete

- **Complete** marks the task done. It leaves Home and the count of tasks that need you. Its branch, saved work and
  conversation stay, and its folder on the agent host for 7 days. **Reopen** it, or send it a message, to carry on.
- **Archive** puts the task away without saying it got done, for work you're dropping or parking. It works like
  Complete (it leaves Home, keeps everything, and reopens the same way) but shows under **Archived** instead of
  **Completed**, and leaves the sidebar's Recent list and its repositories' lists. You can archive a completed task too.
- **Delete** removes the task and its conversation, once it isn't running. You can also delete its branch, unless an
  open pull request still uses it. Pull requests and saved work stay. To delete a task without opening it, right-click
  it in the sidebar, in **All tasks** or on Home (long-press it on a phone) and pick **Delete**. The same menu has
  **Complete** and **Archive**.

The driver (the person whose task it is) and repository admins can complete, archive, reopen and stop a task.
**All tasks** lists a repository's tasks, **Open**, **Completed** or **Archived**, **All** or **Mine**, with search.
