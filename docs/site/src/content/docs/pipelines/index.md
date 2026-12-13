---
title: Pipelines
head:
  - tag: title
    content: "CI/CD pipelines with AI agents | Anorak"
description: The three kinds of pipelines in Anorak, traditional pipelines, Anorak pipelines and shared pipeline repositories, how they differ, and the Pipelines tab that holds them all.
---

Every repository's CI lives in its **Pipelines** tab. A repository can run three kinds of pipelines, side by side, and
they differ in where their files are kept:

- **[Traditional pipelines](/pipelines/workflows/)** are Gitea Actions workflow files in the code itself, in
  `.gitea/workflows/` or `.github/workflows/`, as in Gitea or GitHub. They change with the code, through commits and
  pull requests.
- **[Anorak pipelines](/pipelines/anorak/)** are kept apart from the code, in a hidden CI repository that belongs to the
  code repository, its **pipeline store**. You build them on a canvas, save them as a draft, try them and promote them to
  production, with every version kept. They can have agents, approvals and tools as steps.
- **[Shared pipeline repositories](/pipelines/repositories/)** hold pipelines that several repositories run. You make one
  like any repository, build its pipelines the same way as Anorak pipelines, and each code repository that
  [uses one](/pipelines/shared/) decides what starts it there.

|  | Traditional pipelines | Anorak pipelines | Shared pipeline repositories |
|---|---|---|---|
| Files kept in | The code: `.gitea/workflows/` or `.github/workflows/` | The repository's hidden pipeline store, `<repository>-ci` | A pipeline repository you make |
| Runs for | Its own repository | Its own repository | Every repository that uses it, and itself when you say so |
| Started by | The file's `on:`, on the repository's own events | The file's `on:`, set on its **Starts on** card | Each repository that uses it picks its events |
| Changes go live | With a commit to the code, usually a pull request | **Save draft**, **Try draft**, **Promote to production** | The same, and each repository picks how new versions reach it |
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
events without a commit of their own, such as an issue or a webhook call, and tries of a draft post no status, so they can't
stand in for a required check (see [Statuses and branch protection](/pipelines/runs/#statuses-and-branch-protection)).

## The Pipelines tab

Every repository has a **Pipelines** tab, where Gitea has its Actions tab: code repositories and pipeline repositories
alike. Its sub-menu has:

- **Pipelines**. On a code repository it's one list in three parts: **Pipelines**, the repository's
  [Anorak pipelines](/pipelines/anorak/); **Shared**, the pipelines it [uses](/pipelines/shared/) from pipeline
  repositories, each tagged *shared* with where it comes from and what starts it (hidden while there are none); and
  **Workflows in the code**, its [traditional pipelines](/pipelines/workflows/). **+ Use a shared pipeline** under the
  list adds a shared one. On a pipeline repository it lists its own pipeline files.
- **Used by**, on a pipeline repository: the repositories that use its files (see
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
page's file lit (a node's pipeline file or workflow), the form in the middle, and the page's own side on the right: the
node's **Last run**, or your test of it (see [Test a node](/pipelines/build/#test-a-node)), or **Used by**. That side
resizes and hides like the Pipelines page's right side, with its own width and hidden setting, and **Show last run**,
**Show test** or **Show used by** above the form shows it again. A test you start, or **Test connection** on a server's
page, shows the side even when you hid it.

The repository's Actions setting turns the tab on or off. People who can read the code see Pipelines and the pipeline
runs on Runs, and people who can read the repository's Actions see Runs with its workflow runs too, and how each
workflow last ran. Gitea's Actions addresses work as in Gitea: a run's page, workflow badges and status links open with
the Pipelines tab lit, and the Actions run list's address opens Runs with the same filters. Runners, secrets and
variables are under **Settings → Actions**.
