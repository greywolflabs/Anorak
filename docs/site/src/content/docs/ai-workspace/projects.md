---
title: Projects
head:
  - tag: title
    content: "Projects: AI chats and files without code | Anorak"
description: Make a project from just a name, for general questions, planning or anything that needs no code, and find it on Home.
---

Not everything you ask an agent is about code. A **project** is a place for chats and files with no code pages to set
up: trip plans, notes about your home network, questions that only need your connected services. You give it a name,
and a moment later you can ask an agent something in it.

## Your first project

The first time you open Home, Anorak makes you one project, **General questions**, with a purple speech bubble, so you
can ask an agent something before you make anything. While you have nothing else to start in, it's picked in the prompt
box. If you have repositories already, the box starts where it did and the project waits under **Projects**. Its
`README.md` says what a project is and links here.

It's an ordinary project: rename it, give it another colour or icon, share it, [give it code](#when-a-project-needs-code)
or delete it. Anorak makes it only once, so it doesn't come back once deleted or renamed. If you already had a project
called General questions, that one counts and you get no second. It counts toward your repository limit; a full limit
means none, until you may make repositories again. Your administrator can switch it off for everyone
([The starter project](/install-and-upgrade/#the-starter-project)).

## Make a project

1. On Home, click **+ New project** in the task list, under **Projects**. The **+** in the top bar of every page and
   the list of repositories in Home's prompt box have **New project** too.
2. Type a name, up to 100 characters. It can be in any language and hold spaces and signs. The line under it says
   the project is private and what its address will be, and tells you when you already have a project of that name.
3. Pick a colour and an icon if you like. Until you do, it's a grey speech bubble.
4. Click **Create project** or press `Enter`.

![The New project popup: the name Home lab plans, the line Private and its address under it, eight colours with teal picked, thirteen icons with the speech bubble picked, the Create project button, and links to a new repository or an import for people who have code already](../../../assets/new-project.png)

On Home the project is in the list at once and picked in the prompt box with the cursor in it, so you can type your
first question straight away. From any other page, Home opens with it picked.

Have code already? The popup's last line leads to **New repository** and **Import** instead.

## Where it shows

- **In the task list**, projects have a group of their own above **Repositories**, each by its name alone. Click one
  to open it: its latest chats, then its **Files**, **Drive**, **Memory** and **Terminal**. **+** after them
  [picks the links, the colour and the icon](/ai-workspace/#set-up-a-repository), as on a repository. The projects
  with chats that need you come first, then by latest change; they can't be
  dragged, but the links under one [can](/ai-workspace/#put-the-list-in-your-order).
- **In the prompt box**, projects are listed first, before your repositories. A project has no issues to link and takes
  no other repositories along, so those two buttons make way while one is picked, and the branch chip makes way for the
  chip that says [where the chat works](#where-a-chat-works).
- **In the task list and in search**, its chats show the project's name where a repository's task shows the repository.

## The project's page

Opening a project shows its own page, never code pages: its icon and name, **Project · private**, **New task here**
(Home with the project picked) and four tabs, **Files**, **Drive**, **Memory** and, for its admins, **Settings**.

![The project Home lab plans opened: its teal icon and name, the label Project · private, the New task here button, the tabs Files, Drive, Memory and Settings, and Files listing a plans folder, drive-report.csv, rack-power.md and README.md under the line Last saved now by "Plan the NAS upgrade", with the task list on the left](../../../assets/project-page.png)

**Files** lists what is in the project, each with when it last changed, and its top line says who saved last. Click a
folder to open it in place, or a file to read it: a Markdown file shows formatted, with **Source** for its text and
**Raw** for the file itself. Nothing here uploads or edits; ask in a chat instead. The page follows new changes by
itself.

In a chat's **Files** tab, **Open in the project's files** opens the files the tab shows on this page: for a chat with
its own branch, "The files of *its title*, not in the project yet", with **Back to the project**. An address with `?at=` and a commit shows the files as they were then, with
**Back to now**. A code address, such as one an agent wrote in a chat, opens the same file and state on **Files**.

**History**, on the right of that line, lists every change to the project, newest first: which chat added or saved it, or
who made it and their message, the files it touched, and when. Click a change to see the files right after it, or a file's
name to read it then. A file's own **History** lists the changes to that file alone.

![The History of the project Home lab plans: a row where the chat "Plan the NAS upgrade" added 2 files, drive-report.csv and plans/nas-upgrade-plan.md, then two rows by alex, write rack-power.md and Initial commit, each with its files and when, with the task list on the left](../../../assets/project-history.png)

**Compare**, beside a chat's files and on its **Own branch** card, shows what the chat changed beside the project's lines,
with **Back to the chat**.

**Settings** renames the project under **Project name**; its address stays the same.

## Where a chat works

Each new chat in a project works one of two ways. Pick it in the prompt box's chip before you start the chat:

- **Same files** (where a project starts): the chat works in the project's files, together with your other chats.
  When a Work turn ends, what the agent changed is saved to the project, as one commit of yours, and your other chats
  start their next turn from it.
- **Own branch**: the chat gets its own copy to try things in. Nothing reaches the project until you
  [add it](#add-a-chats-work-to-the-project).

Anorak remembers your last pick for each project, so the chip starts on it next time. The chat keeps its way of working
for its whole life, and its heading says which it is.

Projects work the same in the [phone app](/phone-app/): the New project box, the chip's choices and the project's four
tabs all fit a phone's screen, and a notification names the project, not its address.

### What a Same files chat shows

- **In the chat**, after a turn that changed files: "Saved 2 files to the project". Click it to see which files, and
  whether each was added, changed or deleted.
- **Beside the chat**, the **Saved** card: "Saved to the project" with how many files, when, which Work turn and a
  link to the project's **History**, or "Nothing saved yet." before the first save.
- **Changes** shows what the latest save changed, and **Files** shows the project's files with this chat's latest
  changes marked. Files a chat added, on either kind of chat, have a **new** tag.

A turn's work that can't go in says so in the chat and on the card, in words: "Not saved: the project changed the same
lines in nas-upgrade-plan.md", for example, when another chat or person changed those lines meanwhile. Reply
**Merge them** (the reply box offers it) and the agent brings both together, then saves. For any other reason the
work stays in the chat's own folder, and the chat's next Work turn saves it with its own. Nothing is lost either way.

A Same files chat has no reviewers: its work is in the project as soon as the turn ends. Pick **Own branch** to look at
work before it goes in.

## Add a chat's work to the project

A chat on its **Own branch** works in its own copy of the files, on a branch of its own, so an agent can try things
without touching the project. There are no pull requests: you bring the work in with one click.

The **Own branch** card beside the chat says where the work stands:

- **Not in the project yet**, with how many files changed. **Compare** shows what's different. Click **Add to the
  project** and the files are in it, as one commit of yours. Or leave it and keep trying things.
- **In the project**, with a link to what came in. Ask for more, and the new work waits for you to add it again.
- **Nothing to add yet**, while the task has made no changes the project doesn't have.

![The Own branch card beside a chat: Not in the project yet, 3 files, last change 4 minutes ago, a Compare link and the Add to the project button](../../../assets/own-branch-card.png)

Only the person driving the task can add its work, and only once the agent has stopped working; the greyed button says
which it is. Other people's changes to the project are kept: the work lands on top of them.

When the task and the project changed the same lines, nothing is added yet and the card asks which to keep:

- **Let the agent merge them**: the agent reads both and combines them in the task's branch. Then click **Add to the
  project** again.
- **Keep this chat's lines** or **Keep the project's lines**: the work is added right away with that side's lines.

Either way, everything else that changed stays, from both sides.

![The Own branch card on a clash: The project changed the same lines, nas-upgrade-plan.md, and the buttons Let the agent merge them, Keep this chat's lines and Keep the project's lines](../../../assets/own-branch-clash.png)

Completing or deleting a task whose work isn't in the project tells you first. What is already in the project stays.

## When a project needs code

When the plan turns into an app, the project can become a code repository with one click. Open its **Settings**: the
**Code** card says what happens, and **Add code to this project** asks once, then does it.

![The Code card in a project's Settings: This project has no code pages, four lines on what the button does (Code, Issues, Pull Requests and Pipelines show up; an own-branch task opens a pull request; your files, chats, Drive and memory stay where they are; it moves to Repositories in the sidebar) and the Add code to this project button](../../../assets/project-add-code.png)

- **Nothing is copied.** The files, every chat, the Drive and the memory are the same ones, at the same addresses. You
  land on the repository's **Code** page, showing the same files.
- **The usual pages come on:** Code, Issues, Pull Requests and Pipelines, and whatever else a new repository has on
  your Anorak. Parts your administrator switched off for everyone stay off.
- **On Home** it moves under **Repositories** with its address, such as `alex/home-lab-plans`, keeping its colour and
  icon, and the prompt box shows the branch to start from instead of Same files or Own branch. Open pages follow
  without a reload. The name you gave the project becomes the repository's description, unless it has one.
- **Own-branch chats** become ordinary tasks: their work that isn't in the project yet opens a pull request, as in any
  repository.
- **Same files chats** keep their history and still answer questions, but new work in them needs a new task, which
  gets its own branch. While one is working, the button waits until its turn ends. The confirmation names any of them
  whose last turn left work that isn't saved; that work stays in the chat's folder and waits on the Saved work page
  once the chat is completed.

There is no button back. Only the project's admins see the card. To switch single pages off again later, use the
repository's Settings, as for any repository.

## Who can see it

A project is private: only you see it and its chats until you add someone to it, and the line under the prompt box says
which it is. "Only you can see this task" turns into "Anyone who can see this project can see this task" once
another person can open it. Under a chat's reply box, "Saved with this project · only you can open it" turns into
"Saved with this project · visible to anyone who can open it" the same way. Site administrators can always open it, as with any private repository.

## What it is underneath

A project is an ordinary private repository of yours that Anorak makes for you, with a short `README.md` as its first
file. That's why everything a repository's agents have works in it: Drive, Memory, the Terminal and connected services.
It needs an [agent host](/agent-hosts/) like a repository does, and it counts as one of your
repositories if your account has a limit.

Its address comes from its name, in small letters with dashes: *Home lab plans* becomes `<you>/home-lab-plans`. When
that address is taken, the next one gets a number. A name with none of the letters a to z and no digits gets the
address `project`; the name itself stays as you typed it.

Through the [REST API](https://docs.gitea.com/28/development/api-usage/), `POST /api/v1/user/agents/projects` with a
`name` makes one, and a repository's answer says whether it is a `project`. `POST
/api/v1/repos/{owner}/{repo}/agents/tasks/{index}/add` with the branch's `head` adds a task's work, and `on_clash`
(`chat` or `project`) says whose lines to keep where both changed them. Send the `base` a clash answered along with it,
so your pick counts for that clash only, not for what the project changed since. `PATCH
/api/v1/repos/{owner}/{repo}/agents/project` with a `name` renames a project (its address stays), and `GET
/api/v1/repos/{owner}/{repo}/agents/project/history` lists its changes, newest first, with who made each; `path` narrows it
to one file, `at` starts from an older commit, `chat` reads a chat's own branch. `GET` and `PUT
/api/v1/repos/{owner}/{repo}/agents/project/pick` read and set how your next chat there works, `same_files` or
`own_branch`. A new task's `workspace_mode` picks it for that task and becomes your pick; a task without one works on
its own branch and leaves your pick as it was. `POST /api/v1/repos/{owner}/{repo}/agents/project/code` makes a
project a code repository, for its admins, and answers with the repository; it waits while a Same files chat works.
Afterwards a Same files chat keeps its history and still answers in Plan, but new work in it (a Work message, an
approved plan, a resumed Work turn) needs a new task.
