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

The **Ai** mark at the left of the top bar, the Anorak logo's A followed by an i, opens Home from every page, with
your tasks of every repository; from inside a repository it opens Home with that repository picked. While tasks need
you, the number beside the mark shows how many, and so does the browser tab's title,
like `(2) Home - Anorak`, also while Anorak waits in a background tab. Repositories have no AI tab: they open on their code.

Out of the box, only the owner starts tasks: the built-in agent host runs only the owner's agents (see
[Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team)). Everyone who can read a repository's code can read its tasks.

## AI pages

A repository's AI pages are a task, its [terminal](/terminal/), its [memory](/ai-workspace/memory/#the-repositorys-memory) with your own note of it, its
[saved work](/ai-workspace/changes/#saved-work) and **All tasks**. When you can run the repository's agents they look
like Home:

- the page has no repository header, so the work gets the whole height of the screen. A purple box names the
  repository: under the title of a task, with its branch, who drives it and its AI, and at the top of the other AI
  pages. Click it to open the repository's code, where its tabs are (Issues, Pull Requests, Releases, Settings, ...)
- the page fills the window and doesn't scroll itself: the task list, the page beside it, and on a task the chat and
  its side panel each scroll by themselves (on a Mac only that part springs at its end). The top bar, a task's title
  with its buttons and that purple box, and the reply box at the bottom never move, so you never scroll back up a long
  chat to reach them. On a phone the whole page scrolls, and only the top bar and the task's name stay
- on a task you drive, the first of those buttons, **Terminal** (or Ctrl+\`, also on a Mac), opens a shell in the task's
  own folder in a drawer along the bottom of the task, under the chat and the reply box; on a phone it opens it full
  screen, with the task's name at the top to come back (see [From a task](/terminal/#from-a-task))
- the list on the left is [your one list](#the-task-list) of tasks and repositories, with this repository open, with
  **New task** and a search box
- drag the line on the right of that list to make it wider or narrower (or focus it and use the arrow keys);
  double-click the line to put it back to its usual width. The hide button beside **New task**, or pulling the line far
  to the left, hides the list. A **Tasks** tab stays on the page's left edge, with the number of tasks that need you
  (the one beside the **Ai** mark); click it to show the list again. Your browser remembers both

Someone who can read a repository's code but can't run its agents sees these pages under the repository's header, with
a menu of the ones they can open: **Tasks** (the task list), **Saved work** and **Memory**. They reach a task from the
pull request or issue it links, or from that list.

An old link to a repository's AI page (`/owner/repo/agents`) still works: it opens Home with the repository picked when
you can run its agents, carrying over the branch, file, pipeline or issue it named, and the task list otherwise.

## The task list

The list on the left of every AI page, and of Home, is the same everywhere: your tasks of every repository where you can
run agents, then your [projects](/ai-workspace/projects/) and your repositories.

The same list is beside the other pages too: a repository's code, issues, pull requests, pipelines, Drive and
settings, a profile, Explore. So your tasks are one click away wherever you work, and a click on one opens the task.

- The repository you are in is open in the list, with the button of the page you are on lit, and **New task** at the
  top starts in it. That needs a repository you can run agents in; in any other the list just stays as it is.
- Hide the list on one page and it is hidden on all of them, with its **Tasks** tab on the left edge; show it again
  and it is back everywhere. Its width is shared the same way.
- It is not beside site administration, your own settings or an organization's settings, so those pages keep their
  full width. In a narrow window (under about 1100 pixels wide) and on a phone, only the AI pages have the list, so
  the page keeps the room it needs. The pipeline builder has panels of its own, so the list is beside it only in a
  window about 1400 pixels wide or more.
- At its bottom, left of **Customize**, the [usage button](/ai-workspace/usage/) shows how much is left of your Claude
  and Codex plans, and turns amber or red when one runs low or out. That line stays at the bottom of the list, in view
  while you scroll a long list.

![A repository's Code page with the task list on its left: New task and Search tasks, Needs you with three tasks, Running, Projects, and under Repositories alex/webapp open with its tasks and its buttons, Code lit; the repository's own tabs fold into the three dots beside Settings](../../../assets/task-list-beside.png)

![The task list, each section's title with an arrow before it: two pinned tasks, a finished one with a grey tick and one saying your turn and unread, with a bold title and a small dot, Needs you counting three with it, one to review, and Running folded down to its title with a 2 beside it, each naming its repository after a small square of its colour, then the projects by name, Home lab plans open in a box of its own on its two tasks and its Files, Drive, Memory and Terminal, with + New project under them, then the repositories, with the words automatic order beside their title, each with its colour and icon (notes still grey), docs-site closed with a dot for the unread task inside, and webapp open in its box on its latest tasks, among them the unread one, a failed task that no longer needs you and a finished one with its tick, then its links, ending in a +, and the usage button and Customize at the bottom](../../../assets/task-list.png)

- On top are **Pinned** (the ones you [pinned](#pin-a-task), also other people's), **Needs you** with how many (the
  tasks the number beside the **Ai** mark in the top bar counts: the agent asked you something, wants a plan approved or a tool allowed, its
  review loop stopped for you, its turn failed in the last three days, or it holds a
  [message of yours](#send-a-message-while-it-works) that wasn't sent, and the shared pipeline updates waiting for
  you; the count includes pinned ones, so it matches the number beside the **Ai** mark), **Ready to review** (your tasks with an open pull request to look at) and **Running**. Each task says
  under its title which repository it's in and how long ago it changed, in short: **now**, **5m**, **3h**, **2d**,
  **1y**; hover over it to see what it waits for and the agent's last line. A task whose
  [sub-agents](/ai-workspace/sub-agents/#in-the-task-lists) are working says how many, such as **2 sub-agents**.
- The mark before a task says where it stands: amber when it waits for you, blue while it runs, red when it failed, a
  grey tick once it's finished, and a grey dot when it was stopped or archived, or is a pull request to look at. Only
  the tasks that want something have a colour. In the [Terminal, Mono and Ember themes](/themes/) the marks differ by
  shape too: a running task has a ring in the theme's colour and a failed one a red cross.
- **Projects** lists your [projects](/ai-workspace/projects/), each by its name, with **+ New project** under them. A
  project opens like a repository, with its chats and its **Files**, **Drive**, **Memory** and **Terminal**.
- **Repositories** lists the ones Home lists, each with how many of its tasks need you. Until you
  [drag one](#put-the-list-in-your-order) they are in the automatic order: the ones with tasks that need you first, then
  the ones with a running task, then by latest change. After them come those where you have saved work or a [memory](/ai-workspace/memory/) note but can no longer run agents
  (archived, agents switched off, or you lost write access). Those show only the links you can still open, such as
  **Code**, **Saved work** and **Memory**, no tasks and no **Terminal**, and can't be picked for a new task.
  Click one to open it, in a box of its own so you see where it ends: its latest tasks, then links to its **Code**, **Issues**, **Pulls**, **Pipelines**, **Drive**, **Memory** (the shared one and yours), **Saved work** (when there is some) and **Terminal**, whichever it has and you can open (you can [pick other links](#set-up-a-repository)), and
  **All tasks in <repository> →**. The repository of the page you're on is open already (on Home, none is). Anorak remembers which ones
  you opened or closed until you sign out. Under the list are **New repository**, **Import** and **Git dashboard**.
- Point at a project or repository in the list and a **New task** button shows on its row (on a touch screen it is
  always there): it opens Home with that one picked in the prompt box, ready for you to type. Rows where you can't
  start a task, such as an empty repository, have none.
- Right-click a project or repository (long-press it on a phone) for its menu: **Focus on this**
  [shows only its work](#focus-on-a-project-or-repository), and **Set up buttons…** opens
  [its setup](#set-up-a-repository).
- Click a section's title, such as **Pinned**, **Needs you**, **Ready to review**, **Running**, **Projects** or
  **Repositories**, to fold it down to its title, and click it again to open it; the arrow before the title points
  right while it's folded. A folded **Needs you** still shows how many, and a folded **Pinned**, **Ready to review** or
  **Running** says how many tasks it holds. A search shows its results in folded sections too. Anorak remembers which
  ones you folded until you sign out.
- A task with something new you haven't seen has its title in bold and a small dot after it, in every group and
  under its repository: the agent finished a turn, failed, asked you something or proposed a plan, a
  review came back or stopped, someone else commented, wrote in it, opened or merged its pull request or stopped it, or
  Anorak stopped it because its agent host or your access went away. What you do yourself never marks it. Opening the
  task clears the mark at once on every device you're signed in on, and while its page is open nothing new marks it.
  A closed repository with such a task shows the dot after its name, so you know to open it. The mark is not a count:
  **Needs you** and the number beside the **Ai** mark stay the same.
- A task that needs you shows both on top and under its repository, so your next job is always first and a
  repository's own list stays complete. A task that asks you nothing, like a finished chat or a failure older than
  three days, shows only under its repository. The count on a repository counts the same tasks and updates as
  **Needs you**; the number beside the **Ai** mark in the top bar adds up every repository's.
- The list is the same on every page, with every repository, unless you [focus on one](#focus-on-a-project-or-repository):
  on a repository's AI pages that repository is open, with the page you're on marked among its links. On Home no task
  is open; **New task** there is Home's prompt box.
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
  Esc or **✕** closes it. The list keeps your search and its results, so you can try the next one, and going back in
  the browser shows them too.
- The list updates by itself as tasks change, in any repository.

### Focus on a project or repository

Working on one thing for a while? Focus on it, and the task list and Home show only its work.

![The focus list open under the funnel button beside Search tasks: a search box, All projects and repositories, then Projects and Repositories each with its own colour and icon, the focused repository ticked with a gear on its row, amber numbers beside the ones with tasks that need you, and the last line "Click picks one · Shift+click adds another"](../../../assets/focus-list.png)

- Click the funnel button beside **Search tasks**. Its list holds **All projects and repositories**, then the projects
  and repositories the task list lists, each with its colour and icon, and an amber number when tasks there need you.
  Type to find one by name.
- Click one to focus on it. The task list keeps only its tasks, in every section, with its own group open on up to 50
  of them, and the rows on top no longer name the repository. A section left with nothing isn't shown, except
  **Projects**, which keeps **+ New project**. The button wears its icon and colour.
- **Shift+click** another to add it to the focus, or one already in to take it out; the list stays open for a third.
  On a touch screen, tap a row's icon instead. Every one in the focus has its tick, and the button wears the first
  one's icon with **+1** (**+2**, and so on). The task list keeps the tasks of all of them, each group open on its
  latest tasks, and the rows on top name their repository again.
- **N need you elsewhere · Show all** under the search box says when tasks or pipeline updates in other projects and
  repositories need you. The number beside the **Ai** mark in the top bar keeps counting everything.
- Home follows: a chip above the question names the focus (one chip for each), the prompt box starts on it (with
  several, on the one whose task you worked on last), and Overview's **Agent pull requests** and **Failing pipelines**
  show only its own. What waits for your approval, sign-ins and **Agent hosts**
  stay whole.
- The gear on a row in the list opens [its setup](#set-up-a-repository), as its icon in the task list does.
- Without opening the list: right-click a project or repository in the task list and pick **Focus on this**. On one
  that is focused already the menu says **End the focus on …** instead, or **Take … out of the focus** when
  others are focused with it.
- **All projects and repositories** in the list and **Show all** end the focus. The **×** on a chip on Home takes that
  one out, and taking out the last one ends the focus. Opening a
  task or another AI page of a repository outside the focus ends it too, and so does Home opened for another
  repository. Search's **More matches** still looks everywhere.
- The focus is kept in this browser until you sign out: its tabs share it, another device has its own.
- On a phone the list opens across the task list without the keyboard, every row with its gear; tap its search box
  to type, and the list then ends above the keyboard ([the phone app](/phone-app/#get-around)).

### Put the list in your order

Work in the same few repositories every day? Drag them to the top. Review all day? Put **Ready to review** first. Press on
a thing that moves, drag it where you want it and let go.

- **A section** moves by its title, with everything in it: **Pinned**, **Needs you**, **Ready to review**, **Running**,
  **Projects** and **Repositories**. It still shows only when it has something. **New repository**, **Import** and
  **Git dashboard** stay at the bottom.
- **A pinned task** moves up and down inside **Pinned**. A plain click still opens it, and its menu is as before.
- **A repository** moves by its line. An open one takes its tasks and links along. A plain click still opens or closes
  it, and its icon still opens [its setup](#set-up-a-repository).
- **A link under a repository** (Code, Issues, Terminal…) moves among that repository's links, or that project's.
  It has no dots: drag the link itself. A plain click still opens its page, and the **+** stays last. More in
  [Set up a repository](#set-up-a-repository).

Tasks under **Needs you**, **Ready to review** and **Running** don't move: Anorak sorts them by what needs you, and an order
made by hand would be wrong as soon as one of them changes. Projects keep the automatic order inside their section.

- **"automatic order"** beside **Repositories** turns into **"your order"** once you drag one. From then on the list
  stays as you put it, however busy a repository gets. How many of its tasks need you still shows on its line, and
  **Needs you** on top still lists them.
- **A repository that is new to the list** shows up on top, above the ones you placed.
- **It's saved with your account**: the same on every AI page, in every browser and on your phone. Another page you
  have open shows it when its list next updates.
- **Customize**, at the bottom of the list, shows the dots on everything that moves and draws an edge around each link.
  It also lists the sections that are empty right now, with a dashed edge, so you can place them before they have
  something. **Done** closes it, and
  **Reset**, after asking, puts the sections back in Anorak's order, your pinned tasks back to the latest pinned first
  and your repositories back in the automatic order. It leaves the links as they are; each repository's **+** has a
  Reset of its own.
- **With the keyboard**, open Customize, Tab to the dots of a section, a pinned task or a repository and press the up or
  down arrow key. For a link, Tab to it and press the left or right arrow key; Enter still opens its page.
- **On a phone or with a finger**, nothing moves until you tap Customize. Drag a thing by its dots, or a
  link by itself; everywhere else a finger still scrolls the list, a tap opens a task or a link's page, and a long
  press opens a task's menu.
- **Esc** while you drag puts the thing back.
- **While you search**, nothing moves, since the list shows results. Clear the search box to move things again.

The order changes nothing else: which repositories are listed and the repository picker stay as they are.

### Set up a repository

Each repository you open in the list ends its links with a **+**. Click it, or the repository's icon
in the list, or right-click the repository and pick **Set up buttons…**, to give that repository a colour and an icon
and choose which links it shows, for you alone.

![The setup popup of webapp, open under its icon in the task list: Color with eight round swatches, blue picked, and Icon with thirteen icons, the rocket picked, above Links with Code, Issues, Pulls, Pipelines, Drive, Memory and Terminal ticked, then Boards, Releases, Packages, Activity and Settings unticked, and Copy links to all and Reset at the bottom](../../../assets/repo-setup.png)

- **Color** offers eight colours and **Icon** thirteen icons. A click saves at once and everything on the page that
  shows the repository changes with it: its tile in the list, the small square before its name on each task, in
  search results, the repository picker in Home's prompt box, the box naming the repository on its
  AI pages, and the icon beside its name at the top of its own pages (unless the repository has an uploaded picture,
  which stays). The arrow keys move through each part too.
- Until you pick, a repository is grey with the plain repository icon (a pipeline repository, a fork or a mirror keeps
  its own icon at the top of its pages and in its box), and a [project](/ai-workspace/projects/) grey with a speech
  bubble. Nobody else sees your colours and icons; each person picks
  their own. The colour is always next to the repository's name, never instead of it, and never on a task's status mark.
- Tick or untick a link and the list changes at once; there is no Save button. You can untick all of them.
- Today's links are ticked to start with, so nothing changes until you pick. **Boards**, **Releases**, **Packages**,
  **Activity**, **Wiki** and **Settings** can be added. A link you tick is added at the end, before the **+**,
  and the others keep their order.
- **Drag the links into your order** in the list itself
  ([Put the list in your order](#put-the-list-in-your-order)). The order belongs to this repository, like the ticks, and
  [the jump box](#jump-to-a-task-with-ctrlk) lists its links the same way. This popup always lists them in Anorak's order.
- Only links you can open are offered, and only for parts the repository has: no **Issues** where issues are off,
  **Settings** only if you administer the repository, **Terminal** only where you can run agents.
- A project offers only its own parts: **Files**, **Drive**, **Memory**, **Saved work**, **Terminal** and **Settings**.
- Your choice is kept for you and that repository only, on every browser and on your phone.
- **Copy links to all** gives every repository in your list, and every one you get later, the links ticked here,
  in their order; it copies links only, never the colour or icon. **Reset** puts this repository back to grey, the plain
  icon and the links Anorak starts with, in Anorak's order.
- Esc or a click outside closes it. On a phone it works the same inside the slide-out list.

## Jump to a task with Ctrl+K

The **jump box** gets you to one of your tasks, or to a repository's pages, from any page, with the keyboard. Press Ctrl+K (⌘K on a Mac), or click
**Jump to…** in the top bar, beside the agents pill. It opens over the page with the cursor in its text box.

![The jump box open over Home: New task picked on top, then Needs you with three of your tasks, each with its status dot, repository, how long ago and what it waits for, then Recent with your latest tasks](../../../assets/jump-box.png)

- With nothing typed, it shows **New task** first and already picked, so Ctrl+K then Enter starts a new task: on Home
  the cursor goes to the prompt box, and on any other page Home opens with the cursor in its prompt box (with the
  page's repository picked when you can start tasks in it).
- Under it, **Needs you** with how many (the number beside the **Ai** mark in the top bar) shows up to five of the tasks that wait
  for you, and **All N that need you** opens Home when there are more. **Recent** shows your five latest changed tasks
  that aren't archived.
- Type a few letters and it lists your tasks whose title holds them, in any case, with the letters marked: those that
  wait for you first, then the latest changed, up to eight. Completed and archived tasks are found too and say so.
  **New task** stays on top when its own name holds the letters, and a repository whose name matches comes before your
  tasks ([below](#jump-to-a-repository)).
- From two letters on, the list ends in **Search conversations for** your words, one press of **↑** away: for when you
  remember what was said, not what the task is called. When nothing matches, it is already picked
  ([below](#when-nothing-matches)).
- Each task shows the same mark as in the task list, its repository, how long ago it changed and its state in a word:
  what it waits for,
  **PR #N** when its pull request is ready to review, or its status. A pinned task shows the pin.
- **↑** and **↓** move (and wrap around), Enter opens the picked row, Ctrl+Enter (⌘Enter on a Mac) opens it in a new
  tab. Enter right after typing waits a moment for the list to catch up with your words, then opens its first row. Esc, a click outside the box or Ctrl+K again closes it and puts the cursor back where it was. The mouse works
  too, and a middle click opens a row in a new tab.
- **Keyboard shortcuts** at the right end of its bottom line lists every key Anorak has. Typing "keys" leads there too, and so
  does `?` on any page while the cursor isn't in a text box. The same list is on [its own page](/ai-workspace/keyboard-shortcuts/).
- It lists only your own tasks in repositories where you can run agents, the same ones the task list shows.
- Ctrl+K opens the box from any text box too, such as Home's prompt box, a task's reply box or a search box. The
  editors that use Ctrl+K themselves keep it: the code editor, the wiki's Markdown editor when you switch to it (it
  adds a link) and the terminal. In Firefox, Ctrl+K is also the browser's "go to the search bar"; inside Anorak the jump box takes it, and
  Ctrl+E or Ctrl+L still reach Firefox's bar.
- **Jump to…** shows its key in the top bar, or only its magnifier when the window is narrow. On a phone there is no
  button: the **Tasks** list has **New task**, the search and every task.

### Jump to a repository

Type a few letters of a repository's name and the best match opens up above your tasks.

![The jump box with "weba" typed: alex/webapp opened up with its blue rocket icon, the letters weba marked and "1 needs you" on the right, then New task in webapp picked, its links Code, Issues, Pulls, Pipelines, Drive, Memory and Terminal, and All tasks in webapp](../../../assets/jump-box-repository.png)

- Its header shows the repository's colour and icon, its name with the letters marked and, when some of its tasks wait
  for you, how many (the number beside it in the task list).
- **New task in <name>** comes first and is picked where you can start tasks in it: Enter opens Home with the cursor
  in the prompt box and that repository picked. Where you can't, the row isn't there and its first link is picked.
- Then its links, the ones [you picked for it in the task list](#set-up-a-repository), in the same order; a repository
  you never set up shows the links Anorak starts with, less those it doesn't have or you can't open. Last comes
  **All tasks in <name>**, its task page.
- More words go straight to one row: "weba iss" leaves **Issues**, picked, and "weba new" leaves **New task in webapp**.
- Up to four more repositories that match follow, one row each with how many of their tasks need you; Enter opens the
  repository. To open another one up, type more of its name, or its owner: "alex/web" works too.
- The best match is the one whose name is exactly what you typed, then one whose name starts with it, then one whose
  owner starts with it, then one whose name or owner holds it. Among equals, repositories you have tasks in come first,
  then the most recently updated.
- It finds every repository you can open, the same ones Explore finds for you, archived ones and mirrors included.

### Act on the task you have open

Open the jump box on a task's page and, right under **New task**, **This task** lists what you can do with that task now.

![The jump box open over a task's page: New task picked on top, then This task with the task's title beside it and its actions Stop, Complete, Archive, Pin, Rename with its F2 key, Open pull request, and Switch to Plan with "the reply box is on Work", then Needs you and Recent](../../../assets/jump-box-task.png)

- **Take over**, **Stop**, **Resume**, **Complete**, **Reopen**, **Archive**, **Pin** or **Unpin**, **Rename**,
  **Open pull request**, **Switch to Plan** or **Switch to Work** (which one your next message is sent as), and
  **Delete…**. Only what the task lets you do right now is there: a finished task has **Reopen** where a running one
  has **Stop** and **Complete**.
- Each does what its button on the page does. **Take over**, **Complete** and **Delete…** still ask first; the others
  happen at once.
- **New task** stays first and picked, so Ctrl+K then Enter never stops or archives the task you're on.
- Type to narrow them: "arch" leaves **Archive**, "plan" leaves **Switch to Plan**.
- **Open pull request** is there whenever the task's branch is ready for one, also while its card is
  hidden or folded away.
- The open task isn't listed again under **Needs you** or **Recent**. The number beside **Needs you** still counts it.
- While one action is running, the group is gone until it's done.

### When nothing matches

When no task, repository or action has the name you typed, the box offers two ways on.

![The jump box with "kubernetes ingress" typed: the line "No task, repository or action has that name.", then Search conversations for "kubernetes ingress" picked, and New task: "kubernetes ingress" under it](../../../assets/jump-box-no-match.png)

- **Search conversations for** your words comes first and is picked. Enter puts them in **Search tasks**, the search of
  [the task list](#the-task-list), and **In conversations** fills in with the tasks where they were said. On a page with
  the task list, which on a computer is nearly every page, that happens right there, and the list opens if it was
  hidden. From a page without it, such as your settings, or an issue on a phone or in a narrow window, Home opens with
  the search already done.
- **New task:** with your words puts them in Home's prompt box, with the cursor after them, ready to send or add to. If
  the box already holds text, they go on a new line under it. From a page of a repository you can start tasks in, that
  repository is picked. Nothing is sent until you send it.
- The search takes two letters at least, and up to 256 bytes (about 256 English letters). With less or more, only
  **New task:** is offered.
- Your words never go in a page's address, so they don't end up in your browser's history or a copied link. If your browser
  is set to keep nothing for the site, they can't be carried to another page: the box then stays open with them and
  says so.

## Start a task

Start a task from Home's prompt box: the **Ai** mark in the top bar opens Home, and from inside a repository it opens with that
repository picked. One row under what you type holds, in order: **+** for files, the issue button, **</>** for
[code](#code-boxes), the repository, the branch, the agent, then **Work** / **Plan** and **Start task**. On a phone it wraps onto two rows: **+**, the issue
button, the repository and the branch on the first, the agent, **Work** / **Plan** and **Start task** on the second.
In a project the first row holds the **Same files** / **Own branch** chip in the branch's place, and its choices open
from the bottom of the screen.

The box keeps what you type in this browser, so a reload or a visit elsewhere doesn't lose it, until you start the
task or empty the box; attached files aren't kept. When a link opens the box filled in, such as **Ask Anorak** or
**Start a task** on an issue, it shows that text and keeps yours for your next visit. What the boxes keep is yours:
another account signed in on the same browser doesn't see it, and it's forgotten once the browser shows Anorak signed
out.

1. Describe the task, or ask your question.
2. Pick the repository, or a [project](/ai-workspace/projects/): they are listed first, and **New project** at the
   end of the list makes one. The box starts on the one you came from, else on the repository of your latest task, else on the first in the
   list; your [General questions](/ai-workspace/projects/#your-first-project) only when there's nothing else.
3. Pick the agent the task runs as, from your [coding agents](/agent-hosts/#your-agents), grouped by engine.
   It starts on your [default for the repository](/agent-hosts/#repository-defaults), else on your first coding
   agent, as long as you're signed in to its engine on the repository's agent host; otherwise on the first one whose
   engine you are. One whose engine you aren't signed in to is greyed out and can't be picked. **Default for
   <repository>** makes the picked agent your default here, and the task takes your reviewers for the repository too.
   **Manage agents…** opens your agents in settings. To run a model with no instructions instead, pick it on the task
   page once the task has started.
4. Pick the base branch the work starts from, in the branch chip, which lists the repository's branches with a filter
   box. It's the default branch unless you change it; picking another repository puts it back on that one's default.
   In a project, the chip there picks **Same files** or **Own branch** instead, as
   [Where a chat works](/ai-workspace/projects/#where-a-chat-works) explains.
5. Pick **Work** or **Plan**:
   - **Work** (the default) has the agent change the code on a branch of its own.
   - **Plan** has it read the code, answer and propose a plan, changing nothing.
6. Optionally link issues the task works on, from any repository you can read, at most 10: the issue button by **+**
   searches them, and each one picked shows as a chip whose **Closes** toggle (or **Refs** when off) says whether the
   task's pull request closes it on merge. When you mention an issue such as `#12` in what you write, a **Link #12?** chip
   offers to link it; mentioning one never links it by itself.
7. Press **Start task** or `Enter`. **+** attaches files, when the repository's agent host takes them; you can also
   drop or paste them into the box.

Under the box, a line says who can see the task: "Anyone who can see this repo's code can see this task", or, for a project nobody else can open,
"Only you can see this task". Under it,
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

### Code boxes

Code you put in the prompt box, on Home or on a repository's AI page, or in a task's reply box, sits in a box of its
own, so it keeps its lines and spaces and the agent gets it as code. The text stays plain Markdown: a box is a fenced
block, <code>```go</code>, the code, <code>```</code>, and the agent gets exactly that.

- **Open one** with the **</>** button (after the issue button on Home, after the paperclip in a task's reply box), or
  type <code>```</code> at the start of a line and press `Enter`. A word after the backticks, such as
  <code>```go</code>, names the language; the box shows it at the top, or **Plain text** without one. With lines
  selected, **</>** puts them in a box.
- **Paste** two or more lines of text outside a box (empty lines at either end don't count) and an offer shows under the
  text: **Pasted 3 lines · Make it a code box · ×**. One click puts the pasted lines in a box, as **Plain text**, and
  the cursor goes under it. Words you had typed before or after them on the same line stay outside the box, and so do
  empty lines at the start or end of what you pasted. `Tab` goes from the text to the offer; **×**, `Esc`, any other key
  or any other change takes it away and leaves the text as pasted. There is no offer for a paste inside a box, a single
  line, text that brings its own <code>```</code> fence (it shows as a box already) or files, which are attached as
  before.
- **Inside a box** `Enter` makes a new line and keeps the indent, and `Tab` and `Shift+Tab` indent. Long lines don't
  wrap: the box scrolls sideways. `Ctrl+Enter` sends from inside a box too; in a task's reply box while the agent works
  it stops the agent and sends at once, as it does outside a box.
- **Leave it** with `↓` on its last line, `↑` on its first, or by typing <code>```</code> on an empty last line. There is
  always a line under a box to click into.
- **Pick its language** with the language name at the box's top left: a menu lists the repository's own languages
  first (in a reply box, the task's repository), up to three, biggest first, then the common ones, each with the icon
  the file lists use. Type to search every other language. **Plain text** takes the word off. Picking writes the word
  after the backticks, so the box is coloured as your message will be in the chat. The menu only has languages the
  chat can colour; for any other, type its word after the backticks. Arrow keys move, `Enter` picks and never sends,
  `Esc` goes back to the code. On a phone the menu is a sheet from the bottom.
- **×** at the box's top right makes it plain text again and keeps what you typed; so does **</>** while the cursor is
  in the box. `Backspace` in an empty box removes it.
- `Esc` and then `Tab` takes the cursor to the box's language, where `Enter` opens the menu, and `Tab` again goes on to
  the next button. Outside a box it goes straight to the next button.

A task's reply box has code boxes in a comment too. A queued message you take back with its pencil comes back with its
boxes, and a suggested reply's number key works while the box is empty.

![Home's prompt box with a Go code box in it, its language and the hint at the top, and the task's words above and below it](../../../assets/home-code-box.png)

![A code box's language menu open under its language: a search field, the repository's languages, then the common ones, each with its file icon](../../../assets/home-code-box-menu.png)

![A task's reply box after three lines of Go were pasted under a typed line: under the text, Pasted 3 lines, the Make it a code box button and ×](../../../assets/code-box-paste.png)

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
and a board (see [Epics](/ai-workspace/issues-and-epics/#epics)).

![A plan the agent proposed, with Work on this plan and Edit](../../../assets/plan-ready.png)

**Work.** The first Work turn makes the task's branch from the base branch, named after the task, such as
`task/3-add-dark-mode`. The agent edits, runs commands, commits and pushes to that branch; Anorak never commits for
it. Each push the host sees shows in the chat as a checkpoint, with its commit checks.

While a turn runs, its steps fold into a **Worked** line you can open: what it read, edited and ran.

An agent can start sub-agents during a turn, helpers that read, search and check for it. In the **Worked** line each
is one row, folded to start, with its name, its state and its latest step, and the line under the chat says how many
are running. [Sub-agents](/ai-workspace/sub-agents/) covers them end to end: their rows, the Agents card, opening one,
and their approvals.

A long task opens on its last 10 turns. **Load earlier turns** at the top of the chat shows 10 more each time, and
keeps your place. A plan waiting for approval or a tool waiting for your answer always shows.

The chat follows new activity while you are at its end. Scroll up to read, and a round **Jump to latest** button with
an arrow shows above the reply box; it gets a dot when the agent writes more, and one click takes you back to the end,
where the chat follows again.

Your own messages and comments show exactly as you typed them, with two exceptions: code between three backticks
(<code>```</code>) gets a box with colours and a copy button, as in the agent's replies, and `inline code` looks like
code; web addresses, `#123` and `@name` can be clicked. Bold, lists, headings and anything else Markdown would format
keep their stars, dashes and `#`, as typed. A message shows this way as soon as it is sent, for you and for anyone
watching the task. A very long message stays plain text. The copy button by your name still copies the message
exactly as you typed it.

To copy a message, an agent's reply or a plan, point at it (or tab to it) and click the copy button by its name. It
copies the text as written, in Markdown, and a plan's steps with it. On a touch screen the button always shows. A reply
gets its button once it has finished.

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
last until someone takes the task over, and count for the agent's sub-agents too. A card a sub-agent asked for names
it (see [When a sub-agent asks](/ai-workspace/sub-agents/#when-a-sub-agent-asks)).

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

The box keeps what you type for each task in this browser, so a reload or opening another task and coming back
doesn't lose it, until you send it, post it as a comment or empty the box. Attached files aren't kept.

#### Send a message while it works

You don't have to wait for the agent to finish. Press Enter while a turn runs and your message is **Queued**: it waits
above the box, and Anorak sends it when the turn ends, or when the review loop ends if one runs. It is kept on the
server, so you can close the page. Only you see it, and other tasks can run meanwhile.

![A queued message above the reply box: "Queued · sent after this turn" with a pencil and a cross, the text, Work and an attached logo.png, and Stop and send now; the empty box under it says Add to your queued message and its button is Stop](../../../assets/task-queued.png)

- What you queue next is added to the waiting message, so the agent gets all of it at once, with the attached files.
  **Work** or **Plan** is what you picked last.
- **Edit** puts it back in the box, and **Remove** throws it away.
- **Stop and send now** (`Ctrl+Enter`, or `⌘Enter` on a Mac) doesn't wait: it ends the turn or the review loop, and your
  message goes ahead with the conversation so far.

When the turn ends with something for you to decide, your message is held instead, marked **Not sent yet** with the
reason: the agent asked you something or wants your OK, a plan is ready, the review loop stopped for you, or the turn
failed or was stopped. The task then counts under **Needs you**. **Send now** sends it, **Edit** and **Drop** work as
above, or answer the agent first and your message goes after that turn. The new driver of a task somebody
[takes over](/ai-workspace/sharing/) doesn't get your waiting message; it is dropped.

#### Stop it

While the box is empty and a turn runs, or waits on your approval, the send button is **Stop**, which ends the turn;
the task's head has **Stop** too. A stopped or failed task has **Resume**, which runs that turn again, or send a new
message.

### Long tasks

With Claude Code, Codex and OpenCode, a task's next message usually [continues the agent's own
session](/agent-hosts/#a-tasks-next-message-continues-its-agents-session), so the agent still has what it read and did.
Otherwise, and with the other engines, each turn's agent gets the task's conversation so far. Once a long task's
conversation is too big to send whole, the agent still always gets your first instruction, the latest plan with whether
you approved it, and as many of the newest turns as fit (a single turn too big for that is cut short). The older turns
reach it as a summary, written at the start of the turn by a smaller model of the same engine and reused by later turns
until a new one takes it in. The agent is told it's a model's summary, and it can still read any earlier turn exactly
when it needs what was said. The chat shows a line in the turn that wrote it, such as **Turns 2–14 reached the agent as
a summary by claude-sonnet-5-5**: click it to read the summary. **Context used** lists, for each turn, the earlier turns
it got as a summary, linking to that line, and those it went without, such as **Earlier turns 2–5 left out**, when no
summary could be written or it didn't cover them.

![A long task's fourth turn: the summary of turns 2 and 3 opened in the chat, and Context used listing turn 1 left out and turns 2 to 3 as a summary](../../../assets/long-task.png)

A session can also run long within a turn, or over the messages of a continued session. When Claude Code or Codex
shortens it by itself, as its context nears what the model can hold, it replaces what came before with a summary and
goes on, and the meter by the box drops. The line under the box then says **Shortened its session** after the meter, and
**Context used** lists it under **This task** with the size it was shortened at, such as **at 967k tokens**.

## See the app it runs

On a wide screen the side of the task page has two tabs: **Details**, with the task's
[cards](/ai-workspace/changes/#the-git-column), and **Preview**, which shows the web app the agent runs in the task,
live beside the chat. Ask the agent to start the app, or start it yourself in the Terminal, then try it there at phone
or computer width and send the agent a picture of what you see. Only the task's driver opens it. See
[Preview](/ai-workspace/preview/).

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

Right-click a task in the sidebar or in **All tasks** (long-press it on a phone) and pick **Pin** to keep it at
the top of the sidebar, under **Pinned**, whatever it's doing, also once it's completed or archived. A pinned task
still shows its mark there and isn't listed again in the groups below it. When it needs you, it says why in
words, such as **your turn** or **plan**, and **Needs you** counts it. **All tasks** keeps
its order and shows a pin after its title. Pick **Unpin** to take it off. Pins are yours alone: you can pin any task you
can open, a teammate's too, and nobody else sees your pins.

A newly pinned task goes on top of **Pinned**. Drag your pinned tasks into the order you want
([Put the list in your order](#put-the-list-in-your-order)). A task you unpin and pin again counts as newly pinned, so it
goes on top too.

## Rename a task

Click the task's title on its page to rename it, or press F2 there while the cursor isn't in a text box. Type the new
one, and press Enter or click elsewhere. Esc cancels.
You can also right-click the task in the sidebar or in **All tasks** (long-press it on a phone) and pick **Rename**, or
select it and press F2 ([every key](/ai-workspace/keyboard-shortcuts/)). Pressing Enter without changing it keeps a title Anorak gave the task. Only the title changes:
a branch already made and an open pull request keep their names, and Anorak doesn't rename the task again. Only the
driver can rename a task.

## Complete, archive, reopen and delete

- **Complete** marks the task done. It leaves **Needs you**, **Running** and the count of tasks that need you. Its branch, saved work and
  conversation stay, and its folder on the agent host for 7 days. **Reopen** it, or send it a message, to carry on.
- **Archive** puts the task away without saying it got done, for work you're dropping or parking. It works like
  Complete (it leaves those groups, keeps everything, and reopens the same way) but shows under **Archived** instead of
  **Completed**, and leaves the sidebar's Recent list and its repositories' lists. You can archive a completed task too.
- **Delete** removes the task and its conversation, once it isn't running. You can also delete its branch, unless an
  open pull request still uses it. Pull requests and saved work stay. To delete a task without opening it, right-click
  it in the sidebar or in **All tasks** (long-press it on a phone) and pick **Delete**. The same menu has
  **Complete** and **Archive**.

The task list's menu also has **Stop** while the task is queued or running, and **Ask agent to fix** when CI failed on
its pull request, which sends the agent "CI failed on pull request #12. Please fix it." A shared pipeline update under
**Needs you** has **Not now** in its menu, which takes it off the list.

The driver (the person whose task it is) and repository admins can complete, archive, reopen and stop a task.
**All tasks** lists a repository's tasks, **Open**, **Completed** or **Archived**, **All** or **Mine**, with search.
