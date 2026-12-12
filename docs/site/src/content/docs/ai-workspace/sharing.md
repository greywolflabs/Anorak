---
title: Sharing and memory
description: Who else can read and drive a task, your memory notes, the REST API, and agents working on pipelines and runner templates.
---

Who else sees and works on a task, what the owner's agents remember across tasks, and what agents do beyond the
task's own repository: its pipelines and the instance's runner templates.

## Other people on a task

Everyone who can read the repository's code can read a task's conversation. Signed-in people who can read the code
can add a comment (**Add a comment**): comments are for people, and the agent never sees them.

When more than one person runs agents on a repository, another of them can **Take over** a task while no turn runs:
they become its driver, and its next turns use their own sign-in to the engine. Since the old driver's agents are
theirs, the task goes on with the model it ran on, with no instructions, at the engine's own effort (or, when the new
driver isn't signed in to that engine there or the host doesn't have it, the default model of an engine they are signed
in to), and its reviewers become the first 8 of the new driver's Reviewers. They can pick one of their own agents
from then on. The answers the old driver gave to tool requests don't carry over.

## Who can see a task

- Everyone who can read the repository's code can read its tasks, as the note under the prompt box says:
  "Anyone who can see this repo's code can see this task". On a public repository that includes visitors who aren't signed in.
- Conversations are stored in a hidden Git repository beside the code, `<owner>/<name>.agents.git`, which code readers
  can fetch from but a normal clone never touches.
- Forks and push mirrors leave conversations out.
- A linked issue shows only to those of them who can read the issue too (see [Who links and who sees a link](/ai-workspace/linked-issues/#who-links-and-who-sees-a-link)).

## Memory

Your agents keep short notes across tasks: **About you (USER.md)**, how you like work done; **Notes
(MEMORY.md)**, your setup, conventions and lessons for every repository; and your own note for each repository. Each turn
also gets the [repository's memory](#the-repositorys-memory), which everyone's agents share. Each turn gets the notes as
they were when it started, and agents change them with their memory tool. What holds for one repository only, such as
how its commit messages look, goes in the repository's memory, even when you say it as your own liking; USER.md and
MEMORY.md take what holds everywhere. Your own note for a repository takes only what you ask for yourself alone ("for me
only, …"): agents add to it only when you ask, and the background review never does.

You read and edit USER.md and MEMORY.md under **Settings → AI → Memory**, and your own note for a repository under
**Memory** among the repository's links in [the task list](/ai-workspace/#the-task-list). Entries are separated by a line with only `§`. USER.md and MEMORY.md hold up to 5,000 characters each, and your own
note for a repository up to 1,000, with a gauge showing how full each is. A note that is already fuller than that keeps
what it has and only takes changes that make it shorter.

**Changes** lists the latest changes to each note: who made them (a task, linked, its background review, or you) and
when. Open one to see the entries it added, in green, over the ones it removed, in red. The latest change has
**Undo**; an older one has **Restore the note to here**, which puts the note back as that change left it, after asking.
A restore is itself a change you can undo. **Show older** lists further back.

In a task's chat, an agent's memory step and a background review's memory note have **See the change**, which opens
that change on its Memory page, also when it's older than the list shows. Only you see the link; changes made before it
existed have none. A save to the repository's memory is tagged **Repository memory** and says that everyone's agents in
the repository follow it from their next turn; everyone who reads the task sees what it added or removed. A save to your
own note is tagged **Your own note** and says only your agents see it.

![A task's chat in dark theme: the person asks to always run the e2e tests before pushing, and the agent's memory step is tagged Repository memory, with Added: Run the e2e tests before every push. and Everyone's agents in user2/repo1 follow this from their next turn.](../../../assets/repo-memory-chat.png)

Under **Background review** on the same page, **Review turns in the background** (on by default) looks over a turn of
yours that made at least five tool calls besides memory ones but saved nothing to memory: a short session on the
same agent host and sign-in saves what's worth keeping, when the host runs such reviews. It never holds up the task. You pick its model for Claude Code (Claude Sonnet 5.5
at medium effort by default) and for Codex (`gpt-6-luna` at low).

Everyone the instance lets use agents has memory of their own, wherever their agents run. Your memory is yours alone
(the [repository's memory](#the-repositorys-memory) is the one shared note):
nobody else, the instance's owner included, and no other person's agents read or change it. A task's turn uses the
memory of the person whose agent account runs it, so after someone takes over a task, their turns use their memory.
Where a task shows a change to your own notes, other people see only which note changed.

Your own scripts can read and edit the notes, undo or restore a change and set the background review through the REST
API: `/api/v1/user/agents/memory` for USER.md and MEMORY.md, `/api/v1/repos/<owner>/<repo>/agents/memory` for your own
note for a repository and `/api/v1/repos/<owner>/<repo>/agents/memories` for its shared memory. Your agents can't reach
these routes, not even to read: they use their memory tool.

### The repository's memory

Each repository also has one shared note, **Repository memory**: how everyone's agents work in it, such as its commit
message style, what to run before a push or which runners its CI uses. Everyone with write access edits it under the
repository's **Settings → Agents → Memories**. That is the one settings page people with write access who aren't admins
open, so their settings menu shows only it. It has the same editor, gauge, **Changes**, **Undo** and **Restore the note
to here** as your own notes, and each change names the person who made it.

![The repository's Settings → Agents → Memories page, its menu showing Agents open with Host and Memories: Repository memory (MEMORY.md) with its gauge, the note in a text box, Save, and Changes naming alex](../../../assets/repo-memory-settings.png)

Anyone who can read the code reads it and its **Changes** on the repository's **Memory** page, tagged **Shared**, above
your own note for the repository, tagged **Only you**. People with write access open the settings page from there with **Edit in
settings**.

![The repository's Memory page: Repository memory, tagged Shared, with its entries to read, Edit in settings and its Changes, above Your own note for this repository, tagged Only you, with its text box and Changes](../../../assets/repo-memory.png)

Every task in the repository starts with its memory, whoever drives it, beside the driver's own note for the
repository, and where the two differ the repository's memory wins; a person's own words in the task still come first.
Agents of anyone with write access add repository rules to it, and so does the background review; each change names
the person and task that made it ("Added by sam's task #418"). An agent host lists this once it is updated: until then
the agents on it keep using each person's own note as the repository's note, with its old 5,000 characters. When
Anorak first starts with the repository's memory, it copies the instance owner's own notes for repositories into those
repositories' memories, once, and removes the owner's own copy once every agent host is updated. Anyone with write access can steer everyone's agents through it, as they already can through files
such as AGENTS.md in the code, so it is as trusted as the repository's code, and every entry is checked as your own
notes' are. Turning the repository's Agents unit off stops changes to it, while reading it still works, and deleting the
repository deletes it.

## Over the REST API

Scripts and your own tools can do what the task page does through the REST API under
`/api/v1/repos/<owner>/<repo>/agents/tasks`, with a token that has the repository scope and the same rules as the
page: start a task, send messages, answer cards, stop, complete, archive and delete it, and also:

- pin or unpin it for yourself (`POST …/tasks/<index>/pin` and `/unpin`); reading a task tells you whether you pinned it
- upload a file for your next message (`POST …/tasks/<index>/attachments`, or `POST …/agents/attachments` for a task
  you're about to start) and send its `uuid` with the message
- preview and send its work upstream (`GET` and `POST …/tasks/<index>/upstream`)

[Memory](#memory), [Send work upstream](/ai-workspace/changes/#send-work-upstream) and the [agent settings](/agent-hosts/#repository-defaults)
have routes too. An agent's own token only reads these: changing a task, pinning or sending upstream is for people. Your instance's
API browser at `/api/swagger` lists every route.

## Pipelines from a code repository

Agents working in a code repository know where its pipelines live: its own [pipeline store](/pipelines/anorak/#the-pipeline-store),
and the shared pipeline repositories it uses. In Work mode, an agent asked for a pipeline
writes it in [a draft of its own](/pipelines/build/#an-agents-draft) in the store, which is made the first time an
agent starts a pipeline change if the repository has none yet (or in a shared pipeline repository when you name one).
It never writes into your draft and never pushes to production. What starts each pipeline is in its file, so the
agent changes it there, in its draft, like the rest of the pipeline.

When the draft is ready, the agent checks it the way Promote does and the chat shows its card: the pipeline's name,
*new draft* or *draft*, what starts it, who it runs as, its steps in a row, and three buttons:

- **Open draft** opens it on the **Pipelines** tab, where you can look at the graph and edit it. Your saves go onto
  the agent's draft, and the agent sees them on its branch.
- **▶ Try draft** runs it once on a branch you pick, as you, posting no status.
- **Promote to production** puts it live in one click. When the repository asks for a review first, or you can save
  drafts but not promote, it opens the Promote dialog on the **Pipelines** tab to pick who to ask, and the card then
  says *Waiting for sam's review*.

The agent promotes on its own only when you ask it to, with its own card (under Ask me) that names the commits and
files. It refuses when a review is needed or you can't promote there, and asks you to promote from the card. It can
also try its draft, after a card. Once the draft is live, the card says so, the chat shows *The pipeline draft went
live* and offers **It's live: carry on**, and the agent's next pipeline change starts a new draft from production. The
task's side panel shows a **Pipeline draft** card for it: **Open draft**, how far ahead it is, its checks (none show
when the pipeline repository has no CI) and its pull request once one is opened. On the **Pipelines** tab of a
repository with no pipelines yet, **Ask an agent to write one** opens Home's prompt box on that repository with that
request filled in, ready for you to send.

While it works, the agent can also do what you'd do on the pipeline pages: test one node of its pipeline on its branch
there (given what the node had in an earlier run, as you, with the repository's Actions secrets) and read the result,
test an MCP server's connection, and link a pipeline repository (for repository admins). Each is **Pipelines and
Actions** in [What agents may do](/agent-permissions/), so by default it asks you on a card first, naming the
commit it tests or the repository it links.

## Runner templates from a task

When the instance has a [fleet repository](/runner-templates/#where-the-fleet-is-kept) and you can read it, a
task's agent can work with its runner templates:

- **List them**: each template's labels, image and settings, how many runners it keeps, and the file's text, plus how
  many of the applied fleet's runners are ready, starting, leaving and busy. A site administrator's agent also sees
  each runner's name, version and the job it's running. It can list the task's own draft of the fleet the same way.
- **Draft the fleet** in Work mode, when you can push to the fleet repository: new, changed or removed templates and
  runner counts go into the task's own draft of the fleet, never into production or your own draft. The agent can also
  make a template for a repository you can read, the task's by default, from its `go.mod`, `pom.xml`, Gradle build,
  `pyproject.toml`, `.python-version`, `package.json` or `.nvmrc` and its languages: it runs jobs in the stack's
  official image at the version those files name. When production changed since the draft started, its changes come
  in first; for a file both changed, the agent picks whose version to keep. Nothing runs and nothing is applied.
- **Put the draft up for promotion**: the chat shows the draft's card, with the files it changes, the runner counts,
  **Open draft** (the Fleet page's Edit tab on the task's draft), **▶ Try template** and **Promote to production**.
  Under **Ask me** for Pipelines and Actions, it asks you first on a card naming the files, the count changes and what
  Promote will still need. When you aren't a site administrator, the card names who can promote it instead, and leaves
  out which repositories exist and the machine's capacity: a site administrator checks those at Promote.

![A task's chat: the agent says it added a maven template to the task's fleet draft, and the draft's card below lists runners/fleet.yaml with maven: 2 and the new runners/templates/maven.yaml, with Open draft, Try template and Promote to production](../../../assets/agent-fleet-draft-card.png)

**Promote to production** is one click when nothing needs confirming; otherwise it opens the Promote dialog on the Edit
tab, as [Drafts and Promote](/runner-templates/#drafts-and-promote) describes. The card acts only while the draft is
what it shows: when the agent changes the draft afterwards, it puts it up again on a new card.

The task's draft is the agent's only way to change `runners/`: its token can't push there, and it never promotes,
merges, approves or applies a fleet change. You can also change the draft yourself, or make your own in [the
editor](/runner-templates/#edit-the-fleet).

When a job fails, the agent reading the run sees the job's `runs-on` labels and, as a hint from the end of its log,
the commands its shell couldn't find. It can then add them to the template with those labels in its draft and put it
up for promotion.

## In a pipeline repository

A [pipeline repository](/pipelines/repositories/#make-a-pipeline-repository) holds workflow files that other repositories run, and
can [run some of them itself](/pipelines/repositories/#run-a-pipeline-in-its-own-repository). Its
**Pipelines** pages show a note on how the `on:` of those files works until you dismiss it with **Got it**, and
agents working there are told the same; their pipeline tools there work on the pipelines that run in it. On its AI pages, the repository's box shows a pipeline icon and says it's a
pipeline repository when you point at it.
