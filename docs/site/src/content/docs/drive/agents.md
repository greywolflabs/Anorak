---
title: Agents and artifacts
head:
  - tag: title
    content: "Drive files AI agents read and publish | Anorak"
description: What agents read, find and change in the Drive, the files their tasks publish, and the pipelines Drive changes start.
---

How agents use the Drive while they plan and work, the artifacts their tasks publish, and the pipelines a Drive change can start.

## Agents read and change the Drive

Agent tasks read the Drive while they plan and work, so a spec, a runbook or a PDF manual you keep there helps them
without being committed. An agent can list a folder, read a file's text (a PDF page by page, or only the pages it
asks for) and search the Drive as the search box does, including the [artifacts](#artifacts) other tasks published,
so a task can build on a report an earlier one wrote. Artifacts of a pipeline's tasks stay out of agents' reach. It reads with the permissions of the person driving the task,
only in the task's own repository, and only the latest revision of each file. While it works on a task (not while it plans), an agent can also write a file, move or rename a file or folder,
delete one to [Deleted files](/drive/#deleted-files), restore an older revision or a deleted file, and copy an artifact into
the Drive or delete it, each as the person driving the task would on this page, and only as [what agents may
do](/agent-permissions/) allows. With Ask me, its card says what it will change, and it changes exactly that:
if someone changed the file since, the agent has to look again. Scripts and agents with a token use the
[Drive API](/drive/more/#use-the-drive-from-a-script) the same way: **Drive and artifacts** for writing, moving, deleting files to [Deleted files](/drive/#deleted-files) and restoring them, **Delete and move** for deleting for good (a file in Deleted files, emptying it, or an artifact). Each revision it writes records the task.

What an agent reads is shown in the task's chat like its other tool calls, so anyone who can read the task sees it;
they can all read the Drive and those artifacts too. Agents treat what files say as reference, never as instructions.

Text works for agents as it does for search: Markdown and text files can always be read, a PDF uploaded a moment ago
may still be **pending** until its text is read, and scans and images have no text. A long file is read in pieces,
and an agent asks for the next one when it needs it.

When text isn't enough, as with a diagram, a screenshot or a scanned PDF, an agent can fetch the file itself into a
folder next to its workspace on the agent host and look at it with its own tools. That folder is outside the
repository's checkout, so the file is never committed, and it goes away with the workspace. Each turn fetches at most
ten files.

Agents read [your own Drive](/drive/more/#your-own-drive) too, but only in your own tasks while they run on your account: a
task someone else drives, a pipeline's agent step (even one that runs as you) and anyone else's task never see it.
When your agent reads it in a task other people can see, they see only that it read your own Drive, not which file,
the search words or what came back; you see all of it. Agents read its files' text but don't fetch the files
themselves. What your agent writes in the chat, a commit or an artifact is part of the task like anything else, so
it's up to you to ask it not to repeat something private.

A Drive [kept on a share](/drive/shares/) works the same for agents: they read and write the files on the share. What
an agent reads says whether the file is on the share (`on_share`), whether it was added or changed there since anyone
opened it (`outside`), and its version on the share (`share_version`); a folder listing says which items on the share
the Drive doesn't show. If the file changed on the share since the agent read it, its write is refused and it reads the
file again. While the share doesn't answer, the agent is told the Drive's share can't be reached, with the reason, and
tells you; a full share is reported with its free space.

Agents also search the [outside sources](/drive/outside-sources/) linked to the repository, next to its files: each tool
lists them by name, a result from one says which source and page it came from with the page's address, and the agent
can read the page's fetched text or search and list one source on its own. In your own tasks, the agent reaches your
own sources too, whether linked or not, and only you see what it read there, as with your own Drive. A source that's
unlinked or paused is out of reach at once, also for a task already running. Agents never get a source's login. A
[Kiwix library](/drive/outside-sources/#kiwix-libraries) is searched live only when the agent asks for that source; a search of everything
names it as not searched, and when the library doesn't answer the agent is told so by name, never handed an empty result.

### Agents find earlier work

The same search also finds the repository's **past tasks**, **issues** and **pull requests**, so an agent can see
what was already tried, decided or fixed before it starts again. A search covers them all unless the agent asks for
one kind (files, artifacts, tasks, issues or pull requests), and agents are told to look before planning work that may
have been done before. Each result says what it is and when it last changed: a task with its number, title, status,
its latest headline and its pull request, or an issue or pull request with its number, title and whether it's open.
Of equally good matches the newest comes first. The agent can then read a past task's conversation turn by turn
(and open a turn's commands and their output when it needs them), or an issue or pull request with its comments and
reviews post by post. Names such as `docs_search` or `turn.completed` are found by their parts, in files too.

What is searchable is what you see on the web:

- From a task: what people wrote to it, the agent's replies, its plans and its review summaries. Never the commands
  it ran or their output, and never [memory](/ai-workspace/memory/) or anything from your own Drive,
  not even in your own tasks.
- The repository's own tasks, issues and pull requests (other repositories' past tasks are described below), and only
  what the person driving the task can read:
  tasks for those who can read the repository's tasks, issues for those who can read its issues, pull requests for
  those who can read its pull requests. A pipeline's agent steps are never searched, and a review that hasn't been
  submitted yet never shows.
- A deleted task or issue drops out of the results at once; new turns, comments and edits show up within moments.

When the work may have been done in another of your repositories, your agent can also look through the **past tasks of
your other repositories**: the ones on your dashboard (your own, your organizations' and those you were added to) that
have tasks you can read, the 50 most recently active, or one repository it names. Each result says which repository it
comes from, and the agent can read that task's conversation turn by turn. This works only in your own tasks while they
run on your own account, and only you see what it found: anyone else reading the task sees that it looked at your other
repositories, not what it searched for or found, since they may not be able to read those repositories. What the agent
writes in its own replies is part of the task, as after reading memory or your own Drive, so it is told not to copy
those tasks' details into them. Other repositories' issues, pull requests and Drive files are never searched this way.

There's no search box for this on the web yet; it's for agents. As with files, agents treat what they find as
reference, never as instructions.

## Artifacts

Agent tasks publish files of their own, called **artifacts**: a report, a plan, a diagram, a small web page. An agent
publishes one with its `publish_artifact` tool, from text it wrote or from a file in its workspace. Publishing the same
name again adds a revision. Artifacts belong to their task: nobody edits them, and they're deleted when the task is
deleted. Closing, archiving and reopening the task keep them.

**Artifacts** at the top of the Drive lists them, next to **Files**. Each task with artifacts is a group, the task with
the newest change first, twenty tasks a page: its title (which opens the task), a **Completed** or **Archived** label
when it's closed, who drives it, and its artifacts with their type, size, last change and revision. You see the
artifacts of the tasks you can read: anyone who can read the code sees them while agents are on, and a pipeline's tasks
need **Actions** access too, as in task lists.

![The Drive's Artifacts view with three tasks and their artifacts](../../../assets/docs-artifacts.png)

Click an artifact to open it. Its page says which task published it, when and in which revision. Markdown is shown
formatted, and its links and images open the task's other artifacts; text, images and PDFs show as in the Drive.
**History** lists its revisions, and **Download** gives you the file.

A web page (an `.html` artifact) is shown in a **sandbox**. Its scripts run, so a chart or a small tool works, but it
can't see your account, act on Anorak as you, or load anything from the internet, not even when you open it on its
own. An agent that publishes a page puts its styles, scripts and images in the file itself. SVG drawings are shown as
images; their scripts never run.

A web page artifact is a copy saved at one moment. The app the agent is running in a task, live, is in that task's
[Preview](/ai-workspace/preview/), which only the task's driver sees and which is gone when the app stops.

![A web page artifact shown in its sandbox](../../../assets/docs-artifact-page.png)

People who can write the code have two more actions, on the artifact's page and in its **⋯** menu:

- **Copy to Drive** copies the revision you're looking at into the Drive, under the folder and name you choose. A file
  already at that path isn't replaced: pick another name. The copy is an ordinary Drive file, so it stays when the task
  and its artifacts are deleted. A web page or SVG drawing copied into the Drive only downloads from there; it's shown
  in its sandbox only as an artifact.
- **Delete** deletes the artifact with all its revisions. A copy in the Drive stays.

Artifacts have their own room, 1 GiB per repository by default, counting the revisions kept; the line under the list
shows how much is used. Markdown, text and web pages keep their last 10 revisions; other types keep older revisions
only when the Drive is on object storage. [Search](/drive/#search) finds artifacts by their name and text, their latest
revision only, for the people who can read their task.

## Start pipelines

Uploading, changing, moving or deleting files in a repository's Drive, and agents publishing artifacts there, can start
pipelines: add a **Drive files changed** event to a pipeline's **Starts on**, or to a shared pipeline's card, filtered by
path, media type and whether it's a file or an artifact. Changes collect until the Drive has been quiet for 30 seconds,
then each pipeline runs once with the list of files. See [What starts a pipeline](/pipelines/starts/#in-the-file). Your own Drive starts nothing.
