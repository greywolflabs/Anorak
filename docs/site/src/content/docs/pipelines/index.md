---
title: Pipelines
head:
  - tag: title
    content: "CI/CD pipelines with AI agents | Anorak"
description: "The three kinds of pipelines in Anorak (traditional, Anorak pipelines and shared pipeline repositories), how they differ, and the Pipelines tab."
---

Every repository's CI lives in its **Pipelines** tab. A repository can run three kinds of pipelines, side by side, and
they differ in where their files are kept:

- **[Traditional pipelines](/pipelines/workflows/)** are Gitea Actions workflow files in the code itself, in
  `.gitea/workflows/` or `.github/workflows/`, as in Gitea or GitHub. They change with the code, through commits and
  pull requests.
- **[Anorak pipelines](/pipelines/anorak/)** are kept apart from the code, in a pipeline repository the code
  repository links. You build them on a canvas, try your changes and save them live, with every
  version kept. They can have agents, approvals and tools as steps.
- **[Shared pipeline repositories](/pipelines/repositories/)** hold pipelines that several repositories run. You make one
  like any repository, build its pipelines the same way as Anorak pipelines, and each code repository that
  [uses one](/pipelines/shared/) decides what starts it there.

|  | Traditional pipelines | Anorak pipelines | Shared pipeline repositories |
|---|---|---|---|
| Files kept in | The code: `.gitea/workflows/` or `.github/workflows/` | A pipeline repository the repository links, such as `<repository>-pipelines` | A pipeline repository you make |
| Runs for | Its own repository | Its own repository | Every repository that uses it, and itself when you say so |
| Started by | The file's `on:`, on the repository's own events | The file's `on:`, set on its **Starts on** card | Each repository that uses it picks its events |
| Changes go live | With a commit to the code, usually a pull request | **▶ Try first**, **Save**, **Undo** | The same, and each repository picks how new versions reach it |
| Agent, prompt, approval and tool steps | No | Yes | Yes |
| Commit status | One per job, as Gitea Actions posts them | One per run, `anorak/<name>`, when the event has a commit | One per run in each repository, `anorak/<name>`, when the event has a commit |
| History | The code's git history | Versions you can view, export and restore | Versions you can view, export and restore |

Which to use:

- **Anorak pipelines** for a repository's own CI. Changing CI never needs a change to the code, nothing has to be set
  up, and agents can work in a pipeline.
- **Traditional pipelines** for workflows a repository already has, such as one imported from GitHub, or for events
  Anorak pipelines don't start on, such as `pull_request_target`. An agent can
  [move them into Anorak pipelines](/pipelines/workflows/#move-them-to-anorak-pipelines) for you.
- **A shared pipeline repository** when several repositories should run the same pipeline, kept and changed in one
  place.

All three run on Gitea Actions runners and are listed together on **Runs** (see [Runs](/pipelines/runs/)). Runs for
events without a commit of their own, such as an issue or a webhook call, and tries of unsaved changes post no status, so they can't
stand in for a required check (see [Statuses and branch protection](/pipelines/runs/#statuses-and-branch-protection)).

## The Pipelines tab

Every repository has a **Pipelines** tab, where Gitea has its Actions tab: code repositories and pipeline repositories
alike. Its sub-menu has:

- **Pipelines**. On a code repository it's one list: a group **From owner/name** for each
  [linked pipeline repository](/pipelines/shared/#links) you can read, with its pipelines (*None yet* while it has
  none); a group for each other pipeline repository it [uses a file of](/pipelines/shared/), with only those files; and
  **Workflows in the code**, its [traditional pipelines](/pipelines/workflows/). Each row is a file, under its file
  name, and says what starts it in this repository. The foot says *Linked:* with the linked repositories and how many
  more you can't read (*Nothing linked* with none), and, for an admin, **Link another** and **Use one file**, which
  uses one pipeline of a repository it doesn't link. On a pipeline repository it lists its own pipeline files.
- **Used by**, on a pipeline repository: the repositories that link it or use its files (see
  [Used by](/pipelines/repositories/#used-by)).
- **Runs**: one list of the repository's runs, newest first (see [Runs](/pipelines/runs/)).
- **History**, once there are Anorak pipelines: production's versions (see
  [History and roll back](/pipelines/build/#history-and-roll-back)).

**Pipelines** is laid out like a task's [AI page](/ai-workspace/#ai-pages): the list of files on the left, the
open file in the middle, and, beside a pipeline file, **Details** on the right. When you can edit the file, the right
side has two tabs, **Add nodes** (see [Build on the canvas](/pipelines/build/#build-on-the-canvas)) and **Details**; your
browser remembers the one you picked. Drag the line between a side and the graph to make that side wider or narrower (or
focus the line and use the arrow keys, Home and End); double-click the line to put it back to its usual width. The button
at the top of a side, pulling its line far past its narrowest, or Enter on the line hides it, and **Show list**, or
**Show nodes** (**Show details** when the side is Details alone) above the graph shows it again. Your browser remembers
the widths and what you hid. The graph always keeps at least 480 pixels: in a window too narrow for both sides beside it,
**Show nodes** or **Show details** opens the right side over the page, and on a phone-sized screen **Show list** does
the same for the list. Escape, a click outside or the side's hide button closes them.

A node's page, a [node file's](/pipelines/nodes/#your-own-nodes) and an
[MCP server's](/pipelines/mcp-tools/#mcp-servers-in-the-builder) keep this layout: the same list on the left, with that
page's file lit (a node's pipeline file or workflow), the form in the middle, and the page's own side on the right: on
a node's page its **Runs after**, **Only if**, job and steps under **Job** or **Node**, next to its **Last run** or your
test of it (see [Test a node](/pipelines/build/#test-a-node)), or **Used by**. That side
resizes and hides like the Pipelines page's right side, with its own width and hidden setting, and **Show job**,
**Show node**, **Show test** or **Show used by** above the form shows it again. A test you start, or **Test connection** on a server's
page, shows the side even when you hid it.

The repository's Actions setting turns the tab on or off. People who can read the code see Pipelines and the pipeline
runs on Runs, and people who can read the repository's Actions see Runs with its workflow runs too, and how each
workflow last ran. Gitea's Actions addresses work as in Gitea: a run's page, workflow badges and status links open with
the Pipelines tab lit, and the Actions run list's address opens Runs with the same filters. Runners, secrets and
variables are under **Settings → Actions**.

### Pipelines from linked repositories

A code repository's pipelines are kept in the pipeline repositories it links, and you build them right on its
**Pipelines** tab (see [Pipeline repositories you link](/pipelines/anorak/#pipeline-repositories-you-link)). Clicking a pipeline under **From owner/name** opens it there, in the same editor, with *Kept in
owner/name* under its name. Saving writes to that pipeline repository with your own rights there, not the code
repository's: when you can't change it and can't [propose a change](/pipelines/build/#who-can-do-what) either, the
pipeline opens read-only and says why, such as *Read-only: changing it takes write access to owner/name.*

**+ New pipeline** makes the new file in a linked repository you can write to; with several, it asks which one first.
**History** shows one linked repository's versions at a time, with a switch to the others when there are several.

![A code repository's Pipelines tab with two linked pipeline repositories: a group for each, the open pipeline kept in the first, and the Linked foot](../../../assets/pipelines-linked-list.png)

With nothing linked, the tab says *Anorak pipelines live in a pipeline repository* and offers an admin three ways
in:

- **Make one** opens New repository with **Pipeline** picked and `<repository>-pipelines` suggested, under the code
  repository's owner (it's offered when you may make repositories there). Once it's made, you come back to the Pipelines tab, which asks you to
  confirm the link (see [Links](/pipelines/shared/#links)).
- **Link one you have** lists the pipeline repositories the code repository may link, each with the same confirmation.
- **Use a single shared pipeline** runs one pipeline from a pipeline repository without linking it (see
  [Use a shared pipeline](/pipelines/shared/#use-a-shared-pipeline)).

Everyone else sees *An admin of this repository links one.* Workflows in the code keep running either way, and when
there are some, **Move them to a pipeline repository** starts
[moving them](/pipelines/workflows/#move-them-to-anorak-pipelines). [Your first pipeline](/pipelines/anorak/#your-first-pipeline) walks through it.
