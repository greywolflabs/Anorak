---
title: Nodes
head:
  - tag: title
    content: "Pipeline nodes: agent, prompt, approval and tool | Anorak"
description: Agent, prompt, approval and tool nodes, who an agent node runs as, what happens when one fails, and your own nodes.
---

The nodes a pipeline can use besides jobs: agents, prompts, approvals, tools and nodes of your own.

## Agents and pipelines

A task's agent can read what starts the repository's pipelines and the shared pipelines it uses. In a Work turn whose
driver is a repository admin, it can also use a shared pipeline, change one or stop using it, turn a pipeline on or off.
When the driver can change the code, it can run any pipeline, as ▶ Run now does. While the
driver's **Pipelines and Actions** is set to **Ask me** (the default), each of these waits for them to approve a card
that says exactly what will change or run; with **Do it** it goes ahead, and with **Never** the agent doesn't (see
[What agents may do](/agent-permissions/)). A run on another published version is a debug run, which posts its own status; to run their changes, agents
[try their own draft](/pipelines/build/#try-first), as you, after you approve a card.

An agent in a code repository can also write pipelines in a pipeline repository it
[links](/pipelines/shared/#links) (the one you can change, or the one you name; with none linked, it asks you to make or
link one), on [a branch of its own](/pipelines/build/#an-agents-draft) there. When it's ready, the chat shows the
change's card, and you open, try and **Apply** it there. Once it's live, the chat offers **It's live: carry on**.
[Pipelines from a code repository](/ai-workspace/sharing/#pipelines-from-a-code-repository) walks through it.

When a job fails, an agent reading the run sees the job's `runs-on` labels and, as a hint from its log, the commands
that weren't found, and it can propose adding them to a runner template: see [Runner templates from a
task](/ai-workspace/sharing/#runner-templates-from-a-task).

### Agent nodes

An agent node is a job with `runs-on: anorak` and one step, `uses: anorak/agent@v1`. Anorak runs it itself, as a task
in the code repository on the run's commit, and passes what the agent returns to later jobs as the node's outputs:

```yaml
review:
  needs: test
  runs-on: anorak
  steps:
    - uses: anorak/agent@v1
      with:
        engine: claude
        prompt: |
          Review the change at ${{ github.sha }}. Coverage is ${{ needs.test.outputs.coverage }}%.
        tools: read_pipeline_run
        outputs: |
          verdict: text
          notes: text
        fail-if: outputs.verdict == 'fail'
```

- `engine` is `claude`, `codex`, `opencode`, `gemini` or `antigravity`; `model` and `effort` are optional, as on an agent, and a node gets no instructions.
- `model-server` runs the model on that [model server](/agent-hosts/#model-servers) of the agent host instead of the engine's sign-in (Claude, Codex or OpenCode only); `model-server-source` is `own` (the default) or `admin`, for the host admin's server.
  Without `model-server`, the person the node [runs as](#who-an-agent-node-runs-as) must be signed in to that engine on the code repository's agent host.
- `prompt` says what to do. Its `${{ }}` values, such as `github.sha` or what earlier jobs returned, are filled in
  before the agent reads it, and Anorak adds a line asking the agent to return its outputs when it's done.
- After the prompt, Anorak adds the run the node is part of, as it was when the node started, so a prompt like
  "did the run pass, and who started it?" works without `${{ }}` values: the code repository, the pipeline, who
  started the run, its event, ref, commit and title, and each job with its status. A failed job comes with the last
  lines of its log when the node's person may read Actions. A run too big for the prompt leaves out the log lines,
  then the jobs, and when even that doesn't fit, the node gets no run at all. A workflow file's run that no pipeline started needs the node's person to read Actions. The node's
  own job shows as running. A
  [node test](/pipelines/build/#test-a-node) sees the run it was pinned from. An agent node that lists `read_pipeline_run` can read
  the run again later by its `id`.
- `outputs` lists what the agent must return, up to 20; none gives you a summary. One `name: type` per line:
  - `text`: any text
  - `number`: a number, such as `82.5`
  - `boolean`: `true` or `false`
  - `list`: a list of texts, such as `["api/user.go", "api/repo.go"]`

  The agent returns them all at once, at most 64 KiB together. The node fails when it returns something else, more,
  or less. Later jobs read them as `needs.<job>.outputs.<name>`: a text as it is, the others as JSON.

  With no `outputs`, the agent returns `summary`, a `text` of a few sentences on what it did, and the **Returns** card
  shows it greyed out. Listing your own values replaces it.
- `fail-if` fails the node on what it returned, such as `outputs.verdict == 'fail'` or `outputs.coverage < 80`; there
  the outputs keep their types, so a boolean is compared with `true` or `false` without quotes (`outputs.passed ==
  false`): `'false'` is text and never equals a boolean. Later jobs still see the outputs, so one with
  `if: failure()` can act on them.
- `explain: true` (**Say why when it fails** on the **Returns** card) also asks for `reason`, a sentence or two on why
  the agent answered as it did. It's one more `text` output, counted in the 20; when `outputs` already lists `reason`,
  that one is used, and it must be `text`. When the node fails, its log prints `Why:` and the reason under the line
  saying why it failed. Later jobs read it as `needs.<job>.outputs.reason`, such as one with `if: failure()` that
  comments it on the pull request, except when it looks like one of the run's secrets: then, like any output, it's
  dropped (and masked in the log).
- `tools` are the Anorak tools it may use, besides reading the code:
  - `list_pipelines`: what starts the code repository's pipelines: its linked pipelines' start rules and the shared
    pipelines it uses
  - `read_pipeline`: one pipeline, with what starts it, its settings and latest changes
  - `list_pipeline_runs`: a pipeline's latest runs
  - `read_pipeline_run`: one run, with its jobs and, when the person it runs as can read the repository's Actions,
    the last lines of a failed job's log
  - the [tool nodes'](#tool-nodes) tools, with the same fields and results: the reads `read_issue`,
    `read_pull_request` and `read_diff`, and the writes `comment_on_pull_request`, `post_pull_review`,
    `reply_to_review_comment`, `comment_on_issue`, `merge_pull_request`, `add_label`, `open_issue`,
    `open_pull_request` and `push`. See [Tools in an agent node](#tools-in-an-agent-node).
  - [MCP tools](/pipelines/mcp-tools/) of the pipeline repository's servers, each named as `server.tool`, such as
    `slack.post_message`. List them one by one: `slack.*` doesn't work.
- `max-turns` (default 30, at most 200) is how many tool calls the agent may make. Each read of a file, listing,
  search and Anorak tool counts as one; returning its outputs doesn't. The call past it fails the node.
- `timeout` (default `20m`) is how long the node may take, as a duration such as `90s`, `45m` or `1h30m`, from when
  it starts. When it passes, Anorak stops the agent and fails the node, also when Anorak restarted meanwhile.
- `secrets` isn't supported yet: a node that lists any fails.

The agent works in a copy of the code repository at the run's commit, the one Actions checks out; for a pull
request's run, that's the pull request's head, from a fork too. It can read, list and search those files, but not
`.git` or anything outside the copy. Besides that it has only the `tools` the node lists, so it runs no commands,
reaches no web page, other repository or API but the MCP tools it lists, gets no secrets, memory or other tasks, and
changes no file. It writes
only through the write tools its node lists. Claude Code, Codex, OpenCode, Gemini CLI and Antigravity get the same tools, with their own turned off.

#### Tools in an agent node

The tool nodes' tools work the same in an agent node, but the agent picks the values: which issue, what comment, which
branch and commit. Each call acts on the run's code repository only, as the person the node runs as, with the same
checks as when they do it in the browser, made right before it. The agent gives numbers, `true`/`false` and lists as
JSON; a label name can't hold a comma. A `number` left out on a pull request tool means the run's own pull request.

- A call the person may not make, or one with a wrong field, comes back to the agent as the tool's error, such as
  `alex can't merge pull request #12: …`, and the node goes on. To fail the node then, have the agent say so in an
  output and use `fail-if`.
- A write runs once per call: when Anorak or the agent host can't answer, the host tries the same call again and
  Anorak answers what it already did. If the agent host restarts during the node, and the agent then makes the same
  write with the same fields again, Anorak answers the earlier call instead of writing twice. Calling a write again
  with the same fields in one go writes again.
- Writes are covered by the [loop guard](#the-loop-guard), as a tool node's.
- Whatever the agent reads can steer what it writes: an issue's or pull request's text, a diff, a comment, even from
  people who can't write to the repository. It can't reach past the listed tools, the code repository or what the
  person may do there, but within that it can be talked into a comment, a label or a merge. List only the writes the
  node needs, and keep `merge_pull_request` and `push` for nodes whose prompt and inputs you trust.
- An MCP tool works the same way: the agent picks its arguments, Anorak calls it from the server as the node's person,
  and the server's own error comes back as the tool's error. See [MCP tools in an agent node](/pipelines/mcp-tools/#mcp-tools-in-an-agent-node).
- An agent node that lists `post_pull_review` or `reply_to_review_comment` needs an agent host of this version or
  newer, which reports `ext:node-tool-set`: on an older host the run says
  `<repo>'s agent host can't offer the node's tools: update the agent host`. A tool node calls them on the server and
  needs no agent host.

The node's log says who it runs as and links to its task. On the node's page, **Last run** has a **Transcript** tab
beside **Log** for people who can read the code repository's Actions: each tool the agent called, what it said, and
what it returned (the latest 200 steps), with **Open the task** for all of it.

The node's task is listed with the repository's other tasks with a **pipeline** label, for people who can read the
repository's Actions, but not on Home. While the node runs, its page says "Only the run drives this task: cancel the run
to stop it": nobody can send it a message, stop, rename or delete it. Once the node is done, the task shows as
**Completed**, stays out of **Needs you**, and its driver (or a repository admin) can **Delete** it. A node still running
when Anorak restarts carries on afterwards.

### Prompt nodes

A prompt node is a job with `runs-on: anorak` and one step, `uses: anorak/prompt@v1`. It asks a model to classify,
summarise or decide something, and passes the answer on as the node's outputs. It has no copy of the code and no
tools, so the model works only from what the prompt and its run give it:

```yaml
summarize:
  needs: test
  runs-on: anorak
  steps:
    - uses: anorak/prompt@v1
      with:
        engine: claude
        model: claude-opus-5-5
        effort: low
        prompt: |
          Summarize these test results in five bullets for a pull request's description:
          ${{ needs.test.outputs.report }}
        outputs: |
          body: text
```

- `engine`, `model`, `effort`, `prompt`, `outputs` and `fail-if` work as on an [agent node](#agent-nodes), and the node
  [runs as](#who-an-agent-node-runs-as) the same person, who must be signed in to the engine on the code repository's
  agent host.
- `timeout` (default `5m`, at most `15m`) is how long it may take, as a duration such as `90s` or `10m`. It counts
  from when the node reserves its task, so it covers waiting for the task to start as well as the model's answer.
  When it passes, Anorak stops the session and fails the node.
- It takes no `tools`, `max-turns` or `secrets`: a prompt node that sets one fails.
- `chat` (default `false`; **Show as a chat task** on the card) lists the node's task among the code repository's tasks,
  in the task list, **All tasks** and search. Without it, the task is still made, but only its run leads to it: the
  log's link and the node page's **Transcript**. Its page has **Delete** once the run is done with it, as any node
  task's. Either way it never shows under **Needs you**, on Home or in the number beside the **Ai** mark in the top bar: the run reads its answer.
  A task you pin from its page stays in your pinned tasks.
- The model gets the prompt, with its `${{ }}` values filled in and the run it's part of, as on an
  [agent node](#agent-nodes), and one tool, which returns the outputs. Claude Code
  and Codex run through their command line on the person's subscription with their own tools, web search, MCP servers,
  hooks and memory turned off, start in an empty folder the agent host makes for the node, and keep no session
  afterwards. That's the engines' lockdown, not a wall around the process: like any of the person's agent turns, it
  runs as their account on the agent host.
- It's one short session, but not always one reply: returning the outputs is a tool call the model makes, and when the
  agent host restarts before the outputs are in, the session starts over.
- Values filled into the prompt, such as an issue's title or a diff, can steer the answer, so treat its outputs like
  any other text from the run.

Like an agent node's, its log says who it runs as and links to its task, and the node page's **Transcript** shows what
the model said and returned. `explain: true` works as on an [agent node](#agent-nodes):

```yaml
check:
  needs: build
  runs-on: anorak
  steps:
    - uses: anorak/prompt@v1
      with:
        engine: claude
        prompt: "Did the build pass? It ended with: ${{ needs.build.result }}"
        outputs: "passed: boolean"
        fail-if: outputs.passed == false
        explain: true
```

### Who an agent node runs as

Agent, prompt and tool nodes act as a person, with that person's access, and agent and prompt nodes with their own
sign-in to the engine:

1. A run that waited for approval, such as a pull request from a fork, runs as the writer who approved it.
2. Otherwise it runs as the person who started the run: the pusher, the pull request's author, or whoever clicked **Run**.
3. A run nobody started, such as a scheduled one or a [Before publishing](/pipelines/starts/#before-publishing) one,
   runs as the person the node's `when-no-starter:` names, and only with their **Run as OK**. Without one, the node
   fails and says why. A Before publishing run never runs as the admin who picked the pipeline or whoever's push
   started the publish.

`when-no-starter:` names one person by username; an expression isn't allowed there. That person gives their OK on
the node's page (click its card on the **Pipelines** tab): the **Runs as** card has **Run as me when no person starts
it** for people who can write to the pipeline repository, and lists who has given an OK, each with **Remove**.
Over the REST API, `GET /api/v1/repos/<owner>/<pipeline repo>/pipelines/run-as?ref_type=&ref=&file=&node=` lists the
OKs on that branch (or the tags), `POST .../pipelines/run-as` with `ref_type`, `ref`, `commit` (the commit you read,
refused once the ref moved), `file` and `node` gives yours, and `DELETE .../pipelines/run-as/<user>?...` removes one,
with the same checks as the page. An agent gives or removes an OK only as your
[People and access](/agent-permissions/) choice allows: by default it asks you on a card first.

An OK covers the whole pipeline repository at the commit on the page, since a node can run, read or be called with
anything in it: the jobs it needs, their scripts and actions, `nodes/` files, the files that call it, even the
commit's message. Values set
outside the pipeline repository, such as a shared pipeline's params, Actions variables and the code repository, aren't part of it,
and neither is anything the pipeline fetches while it runs, such as the pipeline repository's other branches or a web page.
An OK is also for the branch you gave it on, usually the one that runs for real, such as `main`. Only pushes to that
branch touch it: when you push to it yourself, or merge a pull request into it, your OK moves to the new commit; when
anyone else pushes or merges a commit into it, every OK on that branch is removed and has to be given again. Pushes to
any other branch, such as your own work in progress, an agent task's branch or someone's pull request branch, leave it
alone. You can give OKs on two branches, say `main` and `develop`, and each follows its own branch. Deleting a branch
removes the OKs given on it; renaming it keeps them. An OK given on a tag works the same way among tags: a new tag you
push moves it, anyone else's tag removes it, and branch pushes don't touch it. The OK of someone who can no longer read
the repository is removed too.

A run checks the pipeline repository at its own CI commit, so a branch or tag that later points at another commit doesn't
carry the OK along. Either way, a node runs as you only with a pipeline repository you OKed or pushed yourself.

When you **Test** a node, it runs as you, never with someone else's OK, even when its `when-no-starter:` names someone
else: a test can run changes you haven't saved, which nobody OKed.

At run time, for an agent or prompt node, the person must still be able to run agents in the code repository, and its agent host
must have an account for them with the node's engine signed in. A tool node needs no engine: the person must only be
able to sign in, and its tool checks what they may do. Otherwise the node fails with **Connect your agents** and what's
missing. An agent host too old for agent or prompt nodes fails it with **update the agent host**.

The task page's **Pipeline runs** card shows the runs for the task's branch. See
[The Git column](/ai-workspace/changes/#the-git-column).

The same reads, changes and manual runs are in the REST API; your instance's API browser is at `/api/swagger`.

### When an agent node fails

A failed node says why in its log. Prompt nodes fail the same ways, except for the lines about turns and the copy of
the code:

| The log says | Why |
|---|---|
| `The node's agent failed: it used up its 30 turns (max-turns)` | It made more tool calls than `max-turns`. Raise it, or ask for less. |
| `The node ran out of time and was stopped` | `timeout` passed while the agent worked. It also ends with `before its task started` or `before its agent answered`. |
| `The node's agent returned no outputs` | The agent stopped without returning its outputs. |
| `The node's agent returned outputs that don't match its outputs: give every declared output, and only those` | An output was missing, or one the node doesn't declare was added. With the right number of outputs, the line ends instead with `the output "verdict" is missing` (another name took its place), `the output "coverage" must be a number` (another type) or `the outputs are over 64 KiB`. |
| `fail-if is true: outputs.verdict == 'fail'` | `fail-if` held. Later jobs still get the outputs. |
| `fail-if: …` | `fail-if` didn't give `true` or `false`, with the reason. |
| `Why: …` | With `explain: true`, under the line saying why the node failed: the agent's own reason for its answer. |
| `explain returns reason as text: make your reason output text, or rename it` | `explain: true` beside a `reason` output of another type. |
| `chat must be true or false` | A prompt node's `chat`, or `explain`, isn't `true` or `false`. |
| `No person started this run, and the node has no when-no-starter` | Nobody to run as: see [who an agent node runs as](#who-an-agent-node-runs-as). The same goes for `<user> hasn't given this node their Run as OK` and `<user>'s Run as OK is for another version of this node`. |
| `Connect your agents: …` | The code repository has no agent host, the host has no account for the person the node runs as, or they aren't signed in to the engine there. |
| `<repo>'s agent host can't run agent nodes: update the agent host` | The agent host is too old for agent nodes. |
| `<repo>'s agent host can't run prompt nodes: update the agent host` | The agent host is too old for prompt nodes. |
| `<repo>'s agent host can't offer MCP tools to agent nodes: update the agent host` | The node lists an MCP tool, and the agent host is too old for that. |
| `<repo>'s agent host can't offer the node's tools: update the agent host` | The node lists `post_pull_review` or `reply_to_review_comment`, and the agent host is too old for them. |
| `slack has no tool post_message` | When the node started, the MCP server didn't list a tool the node lists. A server Anorak couldn't reach or read says so the same way, as in a [tool node](/pipelines/mcp-tools/). The agent didn't start. |
| `The node's agent failed: its agent host can't run this node safely: update the agent host` | The agent host runs a Codex version Anorak hasn't checked for agent nodes, or Codex couldn't turn one of its features off. |
| `The node's agent failed: the engine's free models don't run pipeline nodes: …` | The node ran on [OpenCode's free models](/agent-hosts/#what-opencode-may-do), which answer only requests with OpenCode's own tools, and a node has only Anorak's. Give it a `model` of a provider its person signed in to, or a `model-server`. |
| `The node's agent failed: workspace_failed` | The agent host couldn't make the copy of the code, as when the run's commit is no longer in the repository after a force-push. |
| `The node's task couldn't start: …` | The task was refused, such as for an `effort` the engine doesn't offer there. |
| `secrets: agent nodes can't read secrets yet` | The node lists `secrets`. |
| `tools isn't an input of anorak/prompt@v1: …` | A prompt node sets `tools`, `max-turns` or `secrets`, which only agent nodes take. |
| `timeout must be a duration like 5m, at most 15m` | A prompt node's `timeout` isn't a duration, or is over 15 minutes. |

An output that looks like it holds one of the run's secrets is dropped, with `output "notes" dropped: it may hold a
secret` in the log, and the node's outputs aren't printed there.

### Approval nodes

An approval node waits for a person to approve before the jobs that need it run. It's a job with `runs-on: anorak`
and one step, `uses: anorak/approval@v1`:

```yaml
approve:
  needs: review
  runs-on: anorak
  steps:
    - uses: anorak/approval@v1
      with:
        approvers: alex, acme/release-team
        timeout: 24h
        message: Deploy ${{ github.sha }} to production?
deploy:
  needs: approve
  uses: ./pipelines/deploy.yaml
```

- `approvers` (required) names who may approve, separated by commas: a username, or a team as `org/team`. Write
  them out; an expression isn't allowed, so a run's params or earlier jobs can't pick who approves.
- `timeout` (default `24h`, at most `720h`) is how long it waits, from when the node starts.
- `then` says what happens when no one decides in time: `fail` (the default) fails the node and so the run; `skip`
  skips the node, so the jobs that need it are skipped too and the run can still succeed.
- `message` is shown on the approval card, with its `${{ }}` values filled in.
- `starter-may-approve` (default `true`): set it to `false` when someone other than the person who started the run must
  approve. Then neither the person who started it nor the writer who let an outsider's pull request run may approve.

While it waits, the trace shows the node amber, **waiting for approval**. The approval job's page (the Actions run
page in the code repository), and the node's page under **Pipelines** (under **Last run**), show the card: the
message, who can approve, when it gives up, a comment box, and **Approve** and **Reject**. Each approver who can decide
now also finds it in Home's [Overview](/getting-started/#overview), under **Waiting for your approval**: the repository,
the node, the message and the time left, linking to the card, and while Overview is closed a line above Home's prompt
box says it waits for them. An open Home shows a new or decided approval the next time it refreshes. Someone who
can't use agents lands on the dashboard instead of Home, so the email below or the run itself is how they find it.

When mail is set up on your Anorak, each approver who can decide also gets one email when the node starts waiting:
the node, the message, when it gives up, and a link to the card. Approvers get it even if their Actions email is set to
failed runs only, since someone has to act. To stop these mails, set **Settings › Notifications › Actions** to
**Disabled**, which also stops the run emails. If Anorak restarts before everyone was mailed, it mails the rest when
the node picks up again, so now and then someone may get the same mail twice.

Who can approve is worked out when the node starts waiting: each person named, and each member of a named team then,
who can write the code repository's code and Actions. Someone added to the team later can't approve this run.
Clicking **Approve** or **Reject** checks again that you're still one of them, still in the team that named you, and
can still write there. Only a person decides, signed in at the browser: a token can't, so an agent can't either. If
nobody named can approve when the node starts, it fails at once and its log says why, such as `no user alex` or
`sam: no code and Actions write in acme/app`.

Later jobs read what was decided:

| Outcome | The node | `needs.approve.outputs` |
|---|---|---|
| Approved | succeeds | `decision: approved`, `approved_by: <who>`, `comment` |
| Rejected | fails | `decision: rejected`, `approved_by: <who rejected>`, `comment` |
| No decision, `then: fail` | fails | `decision: timeout` |
| No decision, `then: skip` | is skipped | none: Actions passes no outputs for a skipped job, so read `needs.approve.result == 'skipped'` |

A job with `if: always()` or `if: failure()` after the node still runs and can act on these. A node waiting when
Anorak restarts keeps waiting, and a decision made meanwhile counts. Cancelling the run ends the wait.

### Tool nodes

A tool node calls one Anorak tool, with no agent: a job with `runs-on: anorak` and one step,
`uses: anorak/tool@v1`. `tool` names the tool, and the tool's own fields follow, with `${{ }}` values filled in before
the call. This one comments on the run's pull request when the review failed:

```yaml
comment:
  needs: review
  if: failure()
  runs-on: anorak
  steps:
    - uses: anorak/tool@v1
      with:
        tool: comment_on_pull_request
        body: ${{ needs.review.outputs.notes }}
```

Every tool acts on the run's code repository and nothing else, as the person the node
[runs as](#who-an-agent-node-runs-as), with what that person may do there: the same checks as when they do it in the
browser. On a run nobody started, that's the person who gave the node their Run as OK: the OK covers the
pipeline as written at that CI commit, not the values the run fills in, such as a shared pipeline's params, Actions variables
or what earlier jobs returned or read, and those values can only reach what that person may do in the code
repository. `tool` must be written out, since it decides what the node may do. A `number` left empty on a pull request
tool means the run's own pull request, and fails the node on a run that isn't for one. Later jobs read the tool's
result as `needs.<job>.outputs.<name>`: a text as it is, a number, `true`/`false` or a list as JSON. A field that's
a list takes names separated by commas.

| Tool | Fields (* required) | Outputs | The person needs |
|---|---|---|---|
| `read_issue` | `number`* | `number`, `title`, `body`, `state`, `author`, `labels`, `url` | to read issues |
| `read_pull_request` | `number` | `number`, `title`, `body`, `state` (`open`, `closed` or `merged`), `author`, `head`, `base`, `head_sha`, `draft`, `merged`, `mergeable`, `labels`, `url` | to read pull requests |
| `read_diff` | `number`, `base` | `diff` (the unified diff, cut at 256 KiB), `files` (the paths it changes), `truncated` | to read pull requests and code |
| `read_pipeline_run` | `run_id`* | `id`, `status`, `event`, `ref`, `sha`, `started_by`, `url`, `pipeline`, `message`, `jobs` | to read the repository's pipeline runs |
| `comment_on_pull_request` | `number`, `body`* | `id`, `url` | to read pull requests; to write them when it's locked |
| `post_pull_review` | `number`, `verdict`*, `summary`*, `findings` | `id` (the review's), `url` | to read pull requests; to write them when it's locked |
| `reply_to_review_comment` | `comment_id`*, `body`* | `id`, `url` | to read pull requests; to write them when it's locked |
| `comment_on_issue` | `number`*, `body`* | `id`, `url` | to read issues; to write them when it's locked |
| `merge_pull_request` | `number`, `style`, `message` | `merged`, `sha` (the commit it made) | to merge it, as the **Merge** button: the branch protection's approvals, checks and allowlists hold |
| `add_label` | `number`*, `labels`* | `labels` (all it has now) | to write issues, or pull requests for a pull request |
| `open_issue` | `title`*, `body`, `labels` | `number`, `url` | to read issues; to write them to give labels |
| `open_pull_request` | `head`*, `base`, `title`*, `body`, `draft` | `number`, `url` | to read pull requests and code |
| `push` | `branch`*, `sha`*, `create` | `branch`, `sha`, `previous_sha` | to write code, and to push to the branch when its protection limits who may |

- `read_diff` reads the whole pull request, from where it branches off its base (the merge base) to its head. `base`,
  a commit SHA of the pull request (the merge base, the head or a commit between them, never a branch name), reads
  only the changes after it, such as the commits since a review.
- `post_pull_review` posts a review of the whole pull request, from its merge base to its head now, as a
  [pull request review](/ai-workspace/pull-request-reviews/#reviews-by-a-pipeline) labelled **Made by pipeline ·
  \<pipeline name\>**, the name its Pipelines tab shows. `verdict` is `sign_off` (shown as **Looks good**) or
  `changes_needed` (**Changes needed**). `summary` is its text, at most 16 KiB. `findings` is a JSON array of at most
  30 findings, each with `severity` (`high`, `medium` or `low`) and `text`, and optionally `file` and `line`,
  `end_line` (the last line of a range of at most 50 lines) and `suggestion` (the lines that replace `line` to
  `end_line`, empty to remove them), such as
  `[{"severity": "high", "file": "main.go", "line": 12, "text": "The error is dropped."}]`. A finding on a line the diff shows
  becomes a comment on that line, its `suggestion` a suggested change people can apply; the others are listed in the
  review's text under "Also:". It never approves, never counts toward the `anorak-review` check, and the reviewer doesn't answer replies to
  it.
- `reply_to_review_comment` replies in the conversation of a review comment on a line of a pull request of the code
  repository, as **Reply** does, labelled like `post_pull_review`'s. `comment_id` is that comment's ID; any other
  comment is refused as not there.
- `merge_pull_request` merges the head the node saw when it checked the pull request; if new commits arrive
  meanwhile, nothing is merged and the node fails. `style` is `merge`, `rebase`, `rebase-merge`, `squash` or
  `fast-forward-only` (empty: the repository's default), and must be allowed in its settings. It never deletes the
  branch, and a pull request that's already merged answers `merged: true` with its merge commit.
- `add_label` takes labels the repository or its organization already has, the repository's first when both have
  one by that name, and works on issues and pull requests alike. A label the issue already has changes nothing.
- `open_pull_request` opens one between two branches of the code repository (`base` empty: its default branch), and
  fails when a pull request from `head` into `base` is already open or `head` has nothing `base` doesn't. `draft: true`
  marks it a work in progress, as the title prefix does.
- `push` moves `branch` to `sha`, a commit already in the repository, such as `${{ github.sha }}`, only forward:
  it never forces. `create: true` makes the branch when it doesn't exist. The branch protection's push rules,
  protected files and signed commits hold, as for a `git push`. A branch already at `sha` is left as it is.
- The same tools serve [agent nodes](#tools-in-an-agent-node), where the agent picks the values.
- `tool` can also name an [MCP tool](/pipelines/mcp-tools/), as `server.tool`.

A tool node that writes notes the write before making it, so after a restart, or a retry of the same job, it finds
what it already did instead of doing it twice. When it can't tell, as when a branch it pushed moved again meanwhile,
it fails instead of writing again. Re-running the run is a new write.

#### The loop guard

A pull request or issue a tool node or an agent node's tool opens, its push (also one that makes a new branch, as
**Branch or tag created**), the label it adds, its merge (as closed) or the push of its merge, a package a pipeline
run publishes or an issue it opens or labels with its token, a comment or a review a tool node or a pipeline's token writes, and an artifact an agent node publishes to the Drive, can start pipelines of their own, which can call those nodes again, and so can a run finishing, through a
**Pipeline run finished** event. Anorak follows that chain: a run started by such an event belongs to the run whose
node caused it, or the run that finished. It doesn't start a pipeline file that already ran in that chain, so a
pipeline can't set itself off again, and it starts none more than three steps deep. Such a run shows in the
pipeline's runs as failed, with why:

- `Not started: run #12 caused this event, and pipelines/ship.yaml already ran in that chain (loop guard)`
- `Not started: this event is 4 runs from one a person caused (loop guard: at most 3)`
- `Not started: the loop guard couldn't check what caused this event; push again or re-run it`, when Anorak couldn't
  read its records, such as during a database outage

It posts no commit status, so a required `anorak/<name>` check stays pending: a node's push can't get past
the CI it would have run. Push again yourself, or re-run the run, to run it: a person's push or re-run starts a new
chain. Events that only follow from a node's write, such as an auto-merge that a person scheduled, start a new chain
too.

A webhook call carries no person, so the guard can't tell which run made it, and a pipeline that calls its own URL with
`curl` sets itself off again until the 30-calls-a-minute limit stops it. Send the run's token with the call
(`-H "Authorization: token ${{ github.token }}"`) and the guard follows it as any other step: the call belongs to that
run's chain. A token that isn't a running job's is ignored, not refused.

A failed tool node says why in its log, such as:

| The log says | Why |
|---|---|
| `alex can't merge pull request #12: alex may not merge it` | The person can't merge there. The line ends with the branch protection's reason, or `it's a work in progress`, `it can't be merged now (conflicts, or its check isn't done)` and the like. |
| `pull request #12 is locked, and alex can't write to it` | A locked pull request or issue takes comments only from people who can write it. |
| `alex can't read pull requests in acme/app` | The person can't read what the tool reads. |
| `give number: this run isn't for a pull request` | `number` is empty, and the run has no pull request to default to. |
| `acme/app has no issue #12`, `#12 in acme/app is a pull request, not a issue` | The number names nothing, or the other kind. |
| `body is empty, and comment_on_issue needs it` | A required field came out empty, such as from an output that was dropped. |
| `pull request #12 got new commits after the node checked it; nothing was merged` | Its head moved between the check and the merge. |
| `acme/app has no label named ready` | `add_label` and `open_issue` take only labels that exist. |
| `alex can't label issues in acme/app` | Labels need write access to issues, or to pull requests for a pull request. |
| `pull request #7 is already open from feature into main` | `open_pull_request` opens one pull request per pair of branches. |
| `feature has nothing main doesn't` | `head` has no commits to merge into `base`. |
| `<sha> isn't ahead of main (at <sha>); push never forces` | `sha` isn't a descendant of the branch's commit. |
| `acme/app has no branch next; set create: true to make it` | `push` makes a branch only with `create: true`. |
| `alex can't push to the protected branch main` | The branch protection doesn't let the person push. |
| `alex can't push to main: the push was rejected: …` | The repository refused the push, such as for a protected file or a missing signature. |
| `main moved since an earlier attempt, so the node can't tell whether it pushed; nothing was pushed again` | Anorak restarted mid-push and the branch moved meanwhile. |
| `findings must be a JSON array of findings: …`, `a review needs a summary of at most 16 KiB and at most 30 findings` | `post_pull_review` got `findings` it can't read, or more than it takes. |
| `acme/app has no review comment 345` | `reply_to_review_comment` takes only a comment on a line of a published review, on a pull request of the code repository. |
| `base must be a commit of pull request #12, from its merge base to its head` | `read_diff`'s `base` isn't one of the pull request's commits. |
| `the comment an earlier attempt posted was deleted` | Anorak restarted after the node commented, and the comment was deleted before the node finished. It isn't posted again. |

### Your own nodes

A node file in the pipeline repository's `nodes/` folder is an agent, prompt or tool node with its own inputs, which any
pipeline file there can use. It sits directly in `nodes/`, named like a job, such as `nodes/security-review.yaml`, and
reads like an action's `action.yml`:

```yaml
# nodes/security-review.yaml
name: Security review
description: Reviews a pull request's changes for security problems and fails on one
inputs:
  pr:
    description: The pull request to review
    type: number
    default: ${{ github.event.pull_request.number }}
  fail-on:
    description: The lowest severity that fails the node
    type: choice
    options: [low, medium, high]
    default: high
runs:
  using: anorak/agent@v1
  with:
    engine: claude
    tools: read_pull_request, read_diff
    prompt: |
      Review pull request #${{ inputs.pr }} for security problems.
      Set verdict to fail if you find a problem of ${{ inputs.fail-on }} severity or worse, else pass.
    outputs: |
      verdict: text
      findings: text
    fail-if: outputs.verdict == 'fail'
```

- `name` and `description` are optional; `name` defaults to the file's name.
- Each input has a `type`: `string` (the default), `text`, `number`, `boolean`, `choice` (with `options`, a list or
  `a, b`) or `list` (comma-separated, as in a step). It may be `required: true`, or have a `default`, but not both. A
  default may read `github`, like `${{ github.ref_name }}`.
- `runs.using` is `anorak/agent@v1`, `anorak/prompt@v1` or `anorak/tool@v1`, and `runs.with` holds that node's
  inputs exactly as a step's `with:` does, with the same checks. Approval nodes can't be node files. `runs-as`,
  `when-no-starter` and `secrets` can't be set there.
- Expressions in a node file read only `inputs.<name>`, its own inputs, and `github`. A `fail-if` also reads the
  node's `outputs`. Anything else, such as an earlier job's outputs, comes in through an input.

A pipeline file uses it as the one step of a `runs-on: anorak` job, setting its inputs in `with:`:

```yaml
security:
  needs: build
  runs-on: anorak
  steps:
    - uses: ./nodes/security-review.yaml
      with:
        fail-on: medium
        when-no-starter: alex
```

- `with:` takes the node file's inputs, plus `runs-as` and `when-no-starter`, which work as on the node it runs, since
  a [Run as OK](#who-an-agent-node-runs-as) is given per use. An input the step leaves out takes its default, else it's
  empty. An input set to an empty value stays empty.
- Later jobs read its outputs as `needs.<job>.outputs.<name>`, as the node's.
- The node page of a step that uses it shows an **Inputs** card named after the node file, with **Open
  nodes/security-review.yaml →**: one field per input, its type and description by its name and its default greyed in
  the empty field. Under it, the outputs it returns.
- A run reads the node file at the run's CI commit, fills its inputs in, then checks every value as the editor checks
  a written-out one, such as a `choice` or a `timeout` over its limit, before the node starts.
- A step can pass a secret into an input, as it can put one in a prompt; the run's log hides it. What you pass in, the
  node file can use.
- Changing a node file changes every node that uses it, and since a Run as OK covers the whole pipeline repository, someone
  else's change to a node file removes every OK in it.

A node file's page, at `/{owner}/{pipeline repo}/pipelines/nodes/{name}.yaml`, opens from **Your nodes** or a step's
**Open nodes/{name}.yaml →**. It shows the file's kind (*Agent node file*) and opens on **Visual**, its form, unless the
file isn't YAML, when it opens on **Edit in YAML**. If you can change the pipeline repository's code, every change in the form joins your
unsaved changes like any file, put live with **Save** (on another branch, **Propose changes**), and only the part
you changed is rewritten: comments and the rest of the file stay as written. The form has:

- **Node file**: its **Name** (the `name:` shown as the page's title; empty uses the file's name), the name **+ Add
  node** lists it under, which is the file's name and changes only by renaming the file, and its **Description**. The
  card says what it runs, such as *runs anorak/agent@v1*.
- **Inputs**, which each step that uses the node sets: one block per input with its name, type, default and
  **Required**, its description under them, and for a choice input its **Options**, each removed with **×** or added
  with **+ Option**. A required input has no default, so turning **Required** on removes it; leaving the choice type
  removes the options. Renaming an input also renames every `${{ inputs.<name> }}` in the node's fields, and is
  refused, saying where, when one reads it in a way that can't be rewritten safely, such as a computed key. **⋯**
  deletes an input or opens the YAML. **+ Input** adds one, of type string.
- The kind's own cards, as on a node page: **Agent** or **Prompt** (engine, model, effort and the prompt, with
  **Insert value** offering the node file's inputs and `github` values and the values it can use listed under it; an
  agent's tools and budget, a prompt's timeout) or **Tool** (the Anorak or MCP tool and its fields), then **Returns** and
  **Fail the node if** for agent and prompt nodes. Who it runs as isn't here: each step that uses the node sets it,
  since a Run as OK is per use.

Each field's problems are listed under it. A change that can't be made in the form, for example inside a value written
through a YAML alias, says why on its field and leaves the file as it was. **Edit in YAML** shows the whole node file:
when you leave the field, it's checked and its problems listed under it. When an edit can't be saved, the page says why
and offers **Try again**. Until it saves or you discard your changes, **Visual**, saving, **Rename…** and
**Delete** wait. The **⋯** menu renames or deletes the node file as a pipeline file's does. **Used by** at the side
lists every node using it as `file › node`, with the inputs it sets; clicking one opens that node. A node file has no run of
its own, so **▶ Test this node** is off there: test it from a step that uses it.

A node from a node file fails before it starts, and says why in its log, when:

| The log says | Why |
|---|---|
| `Anorak couldn't read nodes/security-review.yaml at the pipeline repo's commit 1a2b3c4d5e: …` | The file isn't at the run's CI commit, or isn't a regular file under 1 MiB. |
| `nodes/security-review.yaml: runs.with.engine is required (and 1 more)` | The node file has problems; the pipeline file's page lists them too. |
| `with.fail-on "critical" is not one of low, medium, high (nodes/security-review.yaml)` | A step's value doesn't fit the input's type. |
| `with.changes is required by nodes/release-notes.yaml` | A required input came out empty. |
| `nodes/slow.yaml: runs.with.timeout can be at most 15m` | A field filled in from an input doesn't fit the node. |
