---
title: Changelog and roadmap
head:
  - tag: title
    content: "Anorak changelog and roadmap: what's new and what's next"
description: What changed in each Anorak release, newest first, and the features planned next.
---

What's planned for Anorak, then what each release changed, newest first. Every release is on
[GitHub](https://github.com/greywolflabs/Anorak/releases), and [Upgrade](/install-and-upgrade/#upgrade) says how to
move to it.

## Coming next

Each feature in the works or lined up, in no fixed order and with no dates. Plans can change.

### Machines

Turn another Linux VM or container into a machine with one command copied from Anorak, so it runs pipeline jobs,
agents, or both. Machines get their own runner labels, update themselves and show on a Machines page.

### Compare two agents

Start one prompt on two of your agents at once, such as Claude and Codex, from Home's prompt box. They show as one
job with two tries, a compare page puts what each made side by side (what it says it did, the change, the checks and
the reviews), and you keep one while the other is archived. Two plans can be compared the same way.

### Teams

Org settings for which engines, models and MCP servers agents may use, org API keys, usage and limits per person,
team and org, taking over another person's task, and work stopping by itself when someone loses access to a
repository.

### Who uses Anorak

Once a day each server tells anorak.sh it is running: a random ID for the server, its version and its OS, nothing
else, and one switch turns it off. Admins can also choose to send a weekly report of counts only, such as how many
people, repositories and tasks, and which agents, never names or code. A new **Usage** admin page shows exactly what
each sends.

### Voice typing without a speech server

Site admins pick what writes the words out from one menu: a speech model that Anorak downloads and runs on its own
server, the speech server you already run, or a cloud service (OpenAI, Grok or OpenRouter) with your key. With a model
on Anorak's own server there is nothing else to set up and no voice leaves the server, and the models made for live
talk write as you speak, with hardly any wait after you stop.

### After the beta

- **GitHub Copilot CLI** as an engine, once its support for Anorak's way of running agents is ready upstream.
- **Installer packages**: a `.deb` with an apt repository, a Windows installer and a macOS `.pkg`, beside the
  install script.
- **Go / no-go from your phone**, still an idea: give a decision that waits on you with one tap in the
  [phone app](/phone-app/).

## Released

Only the releases published here are listed: a version missing between two of them was a test build, and its
changes are in the next newer release, the one above it.

### 0.3.0-beta.5

2026-12-28

- **More themes.** Three more looks to pick under **Settings → Appearance**, beside Light, Dark and Auto:
  **Terminal** (black with green typewriter letters), **Mono** (black and white, with colour only where it means
  something) and **Ember** (warm grey with orange). The themes show as cards with a small preview of each. Anorak's
  own pages, the logo in the top bar and a phone browser's own bar take the colours of the theme you pick. A site
  admin can set the default theme or limit the list, and a theme file of your own gets a card too
  ([Themes](/themes/)).
- **Code boxes in the prompt boxes.** Type three backticks or press **&lt;/&gt;** in Home's prompt box, a
  repository's AI page box or a task's reply box, and a code box opens right where you type: coloured as you write,
  with its language picked from a list that starts with your repository's own languages. Enter makes a new line inside
  the box instead of sending, and long lines scroll sideways. Paste several lines and one click puts them in a box,
  which is also how code gets into a box on a phone. After sending, the code in your own messages shows in a box with
  a copy button, the way the agent's code does, and links can be clicked; everything else shows exactly as you typed
  it ([Code boxes](/ai-workspace/#code-boxes)).
- **Upgrade from the admin pages.** Anorak checks once a day for a new release, and site admins see it on the admin
  cog, the admin panel and the admin dashboard, with what's new. **Upgrade** asks once (saying how many agent tasks it
  stops), then the server upgrades itself: it downloads and checks the release, backs up, switches and starts again,
  and goes back to the version before by itself if the new one doesn't start. A page follows each step through the
  restart, everyone else sees "Anorak is upgrading" at the top of their pages, and every admin sees how it ended. A
  server the button can't upgrade shows the one command to run instead ([New releases](/install-and-upgrade/#new-releases)).
- **Talk instead of typing.** Click the mic in Home's prompt box or a task's reply box, or press Ctrl+Shift+Space, and
  talk: the words show up in the box as you speak, the last few grey while they may still change, ready to check and
  send. Esc, Enter or the red button stops it, and nothing is sent by itself; in a task it works while the agent works
  too. An admin points Anorak at a speech server once, such as a Whisper server you already run, and tries it with a
  sample or their own voice; your voice goes only there, and nothing is recorded or kept ([Voice
  typing](/ai-workspace/voice-typing/)).
- **Publish to GitHub, GitLab or Bitbucket.** Press **Publish** in a repository and Anorak makes the repository on
  GitHub, GitLab (gitlab.com or your own) or Bitbucket, pushes your code and keeps it up to date: every push to the
  default branch and tags, every branch, or only when you press **Push now**. Sign in to each host once under
  **Settings → AI → Git hosts**. Anorak never overwrites work on the host: when someone merged there, pushing pauses
  until you bring their commits in with one click, and another admin can take over with their own sign-in. Pushes
  to a public repository are checked for keys and passwords first. Before each push, an agent with the model and
  prompt you pick can check what goes out, or check it and add commits such as release notes, which land here and on
  the host together; or one of your pipelines runs first ([Git hosts](/git-hosts/)).
- **Reviews of every pull request.** Switch on **Review pull requests** in a repository's settings and your Claude
  Code or Codex reviewers read every new pull request there, also the ones people open: a summary with a verdict,
  comments on the exact lines, and suggested changes that **Apply** commits in one click or **Fix with an agent** hands
  to your own coding agent, which pushes the fix when the pull request hasn't moved. New commits get a review of only
  what changed, the reviewer answers replies, `/review` asks for a fresh look, a fork's pull request waits for a
  writer's yes, **Looks good** can count as an approval, pipelines can review too, and the `anorak-review` check can
  be required before merging. Reviews run on the AI login of the person who turns them on
  ([Pull request reviews](/ai-workspace/pull-request-reviews/)).
- **Focus on one project or repository.** Pick a project or repository with the funnel beside the task list's search
  box and Anorak shows only its work: the task list and the agents' pull requests and failing pipelines on Home narrow
  to it, and a new task starts there. Shift+click, or a tap on a row's icon on a touch screen, adds another, and Home
  shows a chip for each. One line still says when tasks elsewhere need you, and **Show all** brings everything back.
  It works on a phone too, in the task list's drawer
  ([Focus on a project or repository](/ai-workspace/#focus-on-a-project-or-repository)).
- **See what is left of your AI plans.** A usage button at the bottom of the task list shows a small bar per engine
  of what is left of its tightest limit, turning amber when a plan runs low and red with the wait when it is used up.
  A click opens **Limits**, every window the engines report (such as Claude's weekly limit, its weekly limit for Fable
  or Codex's 5-hour session) with when it resets and a pace mark, and **Tokens**, what your tasks used today, over 7 or 30 days, by day, engine,
  model and task. **All usage** opens the whole picture in settings. When the engine picked in a prompt box has less
  than 10% left, a line under the box says so, with when it is back, and offers another engine you're signed in to;
  a limit of one model, such as Fable's, counts only when that model is picked ([Usage](/ai-workspace/usage/)).
- The task list is beside the other pages too, in a window about 1100 pixels wide or more: a repository's code,
  issues, pull requests, pipelines, Drive and settings, a profile and Explore. Each project and repository in it has a
  **New task** button, and a hidden list leaves a **Tasks** tab on the page's left edge
  ([The task list](/ai-workspace/#the-task-list)).
- The **Ai** mark, the logo's A followed by an i, takes the logo's place in the top bar for everyone with the AI
  button, and opens Home ([AI pages](/ai-workspace/#ai-pages)).
- Site administrators get a cogwheel beside the bell that lists every admin page, with the self check, jobs waiting
  for a runner and system notices ([Site administration](/getting-started/#site-administration)).
- Home's prompt box is wider, so a repository, a branch and an agent fit on one row with **Start task**.
- Codex agents continue a long task's session for up to two hours after its latest request, up from one, before
  starting a new one
  ([A task's next message continues its agent's session](/agent-hosts/#a-tasks-next-message-continues-its-agents-session)).
- A touch on a task's Preview picture on an iPhone no longer closes it.
- `anorak agent-runner clear --wait` no longer waits forever on a folder its host couldn't recover after being stopped
  mid-turn ([Clear a blocked folder](/agent-hosts/#clear-a-blocked-folder)).

### 0.3.0-beta.4

2026-12-26

- **Preview behind any reverse proxy.** A task's Preview shows the app as a live picture from a browser on the agent
  host, next to the app, sent over Anorak's own address like the chat, so it works behind Traefik, Caddy, nginx or any
  other proxy with no ports to open and nothing to set up. Your clicks, scrolling and typing go to the app, Esc twice
  gives the keyboard back, text the app copies lands on your clipboard, its downloads and file pickers come to your
  own computer, and a link that opens a new window shows in the picture. The app's links to `localhost`, a second
  port it calls and live reload work as they do on the agent host. A server with a preview domain can switch to the
  real page, the app running in your own browser with its developer tools. Agent hosts on a Mac don't show the
  picture yet. See
  [The picture and the real page](/ai-workspace/preview/#the-picture-and-the-real-page).
- Claude Code agents no longer load the repository's own `.claude/settings.json` and hooks on a turn that has no MCP
  server allowed, which is most turns.
- People who can read a repository's code but not its pipelines can no longer fetch a pipeline node's task and its
  commits with git, by commit ID, in archives or through the API.
- Anorak has a slogan: *Anorak knows your projects.*

### 0.3.0-beta.3

2026-12-24

- **Home is the prompt box.** Home is now one question, "What should we build in webapp?", and the prompt box in the
  middle of the page, the way other AI chat apps start, with your tasks in the task list on the left. Hover a task
  there for why it waits and the agent's last line; right-click it to stop it or ask its agent to fix failing checks.
  Approvals and sign-ins waiting for you, your agents' pull requests, failing pipelines and agent hosts are in
  **Overview**, a panel you open from a tab on the right edge, and a line above the question tells you when something
  waits for you. See [Home](/getting-started/#2-home).
- **Agents keep their session between messages.** A task's next message continues the agent's own session with
  Claude Code, Codex and OpenCode, instead of starting it again with the conversation so far, so the agent still has
  what it read and did, and a long chat usually costs far less: about two thirds less over 20 messages with Claude Code
  on Sonnet in our measurement, and well under half the new input with Codex and OpenCode. It's on for every agent
  host, people's own containers included, though long tasks on Haiku cost more kept. The line under the message box
  says when a message continued its session and why one started a new one, and a host's admin can turn it off on the
  host's page. See
  [A task's next message continues its agent's session](/agent-hosts/#a-tasks-next-message-continues-its-agents-session).
- **Projects without code.** Make a project from just a name, with a colour and an icon if you like, for general
  questions, planning, or anything that only needs your connected services, with no code pages to set up. Your first
  one, **General questions**, is waiting on Home. Projects have their own group in the task list and come first in
  the prompt box. Each new chat in one works either on the project's **Same files**, saved to the project when a turn
  ends, or on its **Own branch**, which **Add to the project** brings in when you like it. The project's page shows
  its files, their **History** and a chat's changes in **Compare**, and **Add code to this project** turns it into a
  code repository later. It all fits the [phone app](/phone-app/) too. The issue boards are renamed from Projects to
  Boards. See [Projects](/ai-workspace/projects/).
- **See the app the agent is running.** A task's **Preview** tab shows the web app its agent started, or one you
  started in the task's Terminal, live beside the chat, without checking out the branch. Follow it page by page,
  switch between phone and computer width, open it in a tab of its own, and click **Ask about this page** to put a
  picture of it in your reply. It keeps running between turns, only the task's driver can open it, and on a phone it
  opens full screen. See [Preview](/ai-workspace/preview/).
- **Jump to anything with Ctrl+K.** Press Ctrl+K (⌘K on a Mac) on any page, or click **Jump to…** in the top bar, and type a
  few letters to open one of your tasks, a repository or one of its pages. On a task's page the box also acts on that
  task: stop, complete, rename, open its pull request. When nothing has the name you typed, it searches your
  conversations for the words or starts a task with them. See [Jump to a task with
  Ctrl+K](/ai-workspace/#jump-to-a-task-with-ctrlk).
- **A list of every key.** Press `?` on any page to see Anorak's keyboard shortcuts in one place. F2 now also renames the
  task whose page you're on. See [Keyboard shortcuts](/ai-workspace/keyboard-shortcuts/).
- **A terminal on the task.** Click **Terminal** on a task you drive to open a shell in the task's own folder, on its
  branch, in a drawer under the chat, so you can run the tests or look at what the agent changed without leaving the
  task. Drag its top edge to resize it, and **Ctrl+\`** opens and hides it. A yellow line says when the agent is
  working in the same folder, and when the folder can't open the drawer says why. On a phone it opens full screen,
  with the task's name at the top to go back to the chat. See [From a task](/terminal/#from-a-task).
- **Files in a task.** A **Files** tab beside **Changes** shows every folder and file on the task's branch, the
  files the task changed marked and their folders open, with a filter that finds any file. Click a file to read it
  next to the chat, coloured, with green bars beside the lines the task added or changed and **See changes** to see
  them in Changes. **Ask about this file** starts a question to the agent, and **Edit** opens the file in the web
  editor on the task's branch. See [The Files tab](/ai-workspace/changes/#the-files-tab).
- **Side panels in your order.** Drag the task list's sections, repositories and pinned tasks, and the buttons under a
  repository, into the order you want. On a task's page, drag the cards beside the chat and hide the ones you don't use.
  **Customize** at the bottom of each side is for a finger or the arrow keys, and **Reset** there goes back to Anorak's
  layout. Yours is saved with your account, so it's the same on every task, in every browser and on your phone. See
  [Put the list in your order](/ai-workspace/#put-the-list-in-your-order), [Move the
  cards](/ai-workspace/changes/#move-the-cards) and [Hide a card](/ai-workspace/changes/#hide-a-card).
- **See which agents worked on a task.** An **Agents** card beside the chat lists the agents the task runs as and
  every sub-agent Claude Code or Codex started along the way, the ones still working on top. In the chat each
  sub-agent is one row with its steps folded under it, and opening it shows what it was asked, what it did and what it
  answered, next to the chat. An approval says which sub-agent asks, and the task lists say how many sub-agents are
  working. See [Sub-agents](/ai-workspace/sub-agents/).
- **Events with a condition and their own settings.** On a pipeline's Starts on page, each event has **Only if**, such as
  *who did it can write the code*, and **Settings for this event**, which fills the pipeline's settings from what
  happened: the words after a comment's command, a package's version, a Drive file's path. One pipeline then serves
  `/deploy staging` and `/deploy production`. In a pipeline file they are `if:` and `inputs:` under the event. See
  [Conditions and settings from the event](/pipelines/starts/#conditions-and-settings-from-the-event).
- **Gemini CLI on a machine without Node.js.** `install.sh --gemini` brings its own Node.js when your account has none
  at 20 or later, downloaded from nodejs.org and checked against the checksum Anorak pins, so Gemini CLI installs on a
  fresh machine. A Node.js you already have is used as before. See [Gemini CLI](/install-and-upgrade/#gemini-cli).
- Write [notes on the lines](/ai-workspace/changes/#notes-for-the-agent) of a task's Changes and send them to the agent
  as one message. Each message has a copy button, the chat has a **Jump to latest** button, tasks that changed since
  you last opened them are marked unread, and the browser tab's title counts the tasks that need you. A message sent
  while the agent works waits for its turn to end, and what you type in the prompt and reply boxes is kept.
- The pipeline builder fills the window, with Save, Discard and Propose in the Pipelines bar at the top, and a code
  repository's Pipelines list has one row per file. On a [Drive on a share](/drive/shares/), names with accents show
  however the share stores them.

### 0.2.0-beta.18

2026-12-18

- **Tasks across several repositories.** [Add repos](/ai-workspace/repos/) to a task when you start it or later;
  agents can ask to add one. The task opens a pull request in every repo it changes and merges them in order.
- **People's own agent hosts on a multi-user server.** Everyone gets an agent host container of their own, and can
  sign in to it. Admins can drain, re-create, back up and restore those containers, and each release now ships the
  agent host image. A single-user install can [switch to multi-user](/install-and-upgrade/#switch-to-multi-user).
- **Drive on a share.** Keep a Drive's files on a [Samba or NFS share](/drive/shares/), connect a Drive that already
  has files, and switch back to the server. The web, the API, WebDAV and agents all work on it.
- **Pipelines save live.** Changes in the pipeline editor are kept on the server and saved as you go, with undo, a
  check, and a way to try unsaved changes first. One Run menu, which names the version it runs, replaces Debug run and
  the Run by hand event.
- **Linked pipeline repositories.** Link a code repository to [pipeline repositories](/pipelines/repositories/) you
  choose, and their pipelines run for it and show on its Pipelines tab. Pipeline stores become ordinary pipeline
  repositories when you [upgrade](/install-and-upgrade/#pipeline-stores-become-pipeline-repositories).
- A node page edits what the node does in the middle and when it runs on the side, with a side form for a job's steps.
  A code repository's workflow changes save straight to its branch.
- Each engine's tile has its own colour, and agents on a model server are marked. A notification whose task or issue
  is gone says why.

### 0.2.0-beta.16

2026-12-13

- New wording on the homepage and in the docs, and both are easier to find in search engines.

### 0.2.0-beta.14

2026-12-12

- Docs for agent [memory](/ai-workspace/memory/) and for how work reaches the reviewers.

### 0.2.0-beta.13

2026-12-12

- The personal agent host image, and a new recording on the homepage that ends with the merge.

### 0.2.0-beta.11

2026-12-12

- **Install on Windows and macOS.** Anorak installs on [Windows through WSL2](/install-and-upgrade/#install-on-windows-wsl2),
  with runner containers, and on [macOS](/install-and-upgrade/#install-on-macos). `install.sh --uninstall`
  removes it.
- **More engines.** [OpenCode, Gemini CLI and Antigravity](/agent-hosts/) beside Claude and Codex, and agents from
  the [ACP list](/agent-hosts/#agents-from-the-acp-list), added by site admins or by people themselves.
- **Model servers.** Run tasks on the models of a [model server](/agent-hosts/#model-servers) you add, or one the
  host's admin shares. A turn moves to the next agent when its model server stops answering.
- **Push notifications** to phones and browsers for agent tasks, mentions and review requests
  ([phone app](/phone-app/#notifications)).
- **AI on every page.** An AI button in the top bar replaces the repository AI tab. Home's prompt box picks the
  branch, shows suggestions and says why it's missing when every repository is empty.
- **Fleet drafts.** Agents draft changes to the [runner fleet](/runner-templates/) and people promote them, with a
  History page and Restore.
- Agents read and keep the repository's shared [memory](/ai-workspace/memory/). [Agent activity](/ai-workspace/activity/)
  pages count agent hours per repository and for site admins.
- Pipeline run results show on the graph you edit, and your draft runs are listed on Your draft.
- A colour and an icon for each repository. Drive plays MOV and Ogg video, its limits are higher, and site admins can
  override them.

### 0.2.0-beta.5

2026-12-09

- Agent hosts, terminals and engine sign-in on macOS, and a note on why runner containers are off where systemd
  doesn't run.
- The homepage shows a real recording of Anorak at work.

### 0.2.0-beta.4

2026-12-08

- **People's own agent hosts.** On a multi-user server a repository can run its agents in each person's own host,
  and a task runs in the container of the person driving it.
- **Memory for every person**, and search through past tasks' conversations from the task list.
- **Auto pilot on epics** runs an epic's steps one after another and stops when its task is deleted.
- Approvers get an email when an approval node waits. Members' own repositories can use an org pipeline repository
  through team access.
- Shared pipeline updates show in Needs you, and you can try an offered version first.
- One-line install from anorak.sh.

### 0.2.0-beta.3

2026-12-08

- **Epics from plans.** A plan with steps becomes an [epic](/ai-workspace/issues-and-epics/#epics) with an issue for
  each step and a board.
- **Shared pipeline versions.** Pin a [shared pipeline](/pipelines/shared/) to a version, and get offered newer ones.
- Agent and prompt nodes return a summary when their Returns is empty.

### 0.2.0-beta.2

2026-12-08

The first public release. [What's different from Gitea](/differences/) lists everything Anorak adds on top of
Gitea, in short:

- [Tasks](/ai-workspace/) where agents plan and write code on a branch of their own, with reviewers that check their
  work and tool approvals that wait for you.
- [Agent hosts](/agent-hosts/) on your own machines, signed in with your own Claude or Codex account, and a
  [terminal](/terminal/) in the browser.
- [Pipelines](/pipelines/) kept apart from the code, changed on a canvas, with agent, approval and tool steps.
- [Drive](/drive/) for a repository's files, which agents can read.
- [Runner templates](/runner-templates/) for the CI runner fleet, and a [phone app](/phone-app/).
