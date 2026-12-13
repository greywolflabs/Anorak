---
title: Sharing
head:
  - tag: title
    content: "Share AI agent tasks with other people | Anorak"
description: Who else can read and drive a task, the REST API, and agents working on pipelines and runner templates.
---

Who else sees and works on a task, and what agents do beyond the task's own repository: its pipelines and the
instance's runner templates. What agents remember across tasks is in [Memory](/ai-workspace/memory/).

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

Each person's agents keep short notes across tasks, and each repository has one shared note that everyone's agents in
it follow. Your notes are yours alone: after someone takes over your task, its turns use their memory, and where a
task shows a change to your notes, other people see only which note changed. See [Memory](/ai-workspace/memory/).

## Over the REST API

Scripts and your own tools can do what the task page does through the REST API under
`/api/v1/repos/<owner>/<repo>/agents/tasks`, with a token that has the repository scope and the same rules as the
page: start a task, send messages, answer cards, stop, complete, archive and delete it, and also:

- pin or unpin it for yourself (`POST …/tasks/<index>/pin` and `/unpin`); reading a task tells you whether you pinned it
- upload a file for your next message (`POST …/tasks/<index>/attachments`, or `POST …/agents/attachments` for a task
  you're about to start) and send its `uuid` with the message
- preview and send its work upstream (`GET` and `POST …/tasks/<index>/upstream`)

[Memory](/ai-workspace/memory/#see-what-changed), [Send work upstream](/ai-workspace/changes/#send-work-upstream) and the [agent settings](/agent-hosts/#repository-defaults)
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
