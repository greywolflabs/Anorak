---
title: Agent hosts and connections
description: Where agents run, signing Claude and Codex in with your own account, your agents and repository defaults, and adding or removing agent hosts.
---

Agents don't run inside the Anorak server. They run on an **agent host**, a machine running `anorak agent-runner`,
with Claude Code or Codex signed in with your own account. Your terminal runs there too.

## The built-in host

The install sets up an agent host next to the server, the built-in host. It runs as the account that installed
Anorak, the same way the server does, and uses that account's own Claude Code and Codex. It runs agents only for the
instance's owner.

Every repository uses the built-in host unless a repository admin picks another host, or none, under the
repository's **Settings → Agents**.

On an install for several people, the same list also offers **Each person's own container**: each person's tasks and
terminals then run in their own agent host on the server, signed in with their own Claude or Codex account. Someone
who has none yet is told to set it up in **Settings → AI → Agents**. Taking over a task moves its next turns into the
new driver's container, starting from the task's branch; anything the previous driver hadn't pushed stays in theirs.
Picking a host again ends it.

## Connect Claude or Codex

Each person signs in with their own account, on each host that runs their agents:

1. Open **Settings → AI → Agents**. It lists the agent hosts that run agents for you, with the engines each one has.
2. Click **Connect** next to Claude or Codex.
3. A terminal opens on the page and runs that tool's own sign-in. Click **Open the sign-in page** above it and sign
   in. Codex shows a one-time code to enter there (**Copy** copies it); Claude may give you a code to paste back into
   the terminal.

   ![The sign-in terminal for Claude on the built-in host, with the sign-in link above it](../../assets/sign-in-terminal.png)

4. When the sign-in ends, the page shows **Connected**, with the kind of sign-in (**Subscription** or **API key**),
   the plan, and when the host last checked.

**Reconnect** signs in again, for example with another account. **Disconnect** signs you out on that host; your
agents there can't use that engine until you connect again.

You can also sign in from the [terminal](/terminal/) by running `claude` or `codex` once. The host checks
every person's sign-ins every two minutes, so it notices within that time.

The tool keeps its sign-in on the host, as it would on your own computer. On the built-in host that's your
account's home folder: `~/.claude` for Claude Code and `~/.codex` for Codex. If your login shell sets
`CLAUDE_CONFIG_DIR` or `CODEX_HOME`, the install script records where they point when it runs, and your agents use
that; after changing them, run `install.sh` again. On another host, the sign-ins are in the home folder of the OS user
that host runs your agents as. Anorak's server never gets your tokens. It keeps only whether you're connected, the
kind of sign-in, the plan's name, and when it was checked.

## Connect MCP servers

Some MCP servers, such as Slack's, Linear's or GitHub's, sign each person in with their own account, so what a call
does comes from that person. **Settings → AI → Agents → MCP connections** keeps those sign-ins, which pipeline nodes and
[your chat tasks](#in-your-chat-tasks) use:

- **Your connections**, each with its address, when you connected and last used it, and **Connected** or **Needs
  reconnecting**, when the service stopped accepting the sign-in (you signed out there, it expired, or the service's
  app changed). **Reconnect** signs in again.
- **In your pipeline repos**: the servers whose [server file](/pipelines/mcp-tools/) says `sign-in: person`,
  in the `mcp/` folder of the pipeline repositories you can read, on their default branch, that you haven't connected
  yet, each with how many nodes there use it (*used by ?* when a file couldn't be checked). When there are many, the
  first 50 show; type in **Filter servers** to find others.
- **Add by address**, for a server no pipeline repository lists: its address, and a name for your list if you like.

**Connect** sends you to the service's own sign-in page. Sign in and allow Anorak; the service sends you back to the
page you came from, and the server shows **Connected**. Anorak finds the server's sign-in from its address, as the MCP
authorization spec describes, and most services let Anorak register itself, so the address is all you need.

Some services, such as Slack or GitHub, want an app of your own. Either the server file names one (its `oauth:`), or
you add yours under **Advanced** in **Add by address**: the app's client ID and client secret from the service's app
page. Register the app with the return address the dialog shows once it has found the server's sign-in. It looks like
`https://anorak.example.com/user/settings/agents/mcp/callback/slack.com-3f9a1c0b2d4e`: one address per sign-in
server, so a sign-in for one service can never come back as another's. When the server file names an app, its client
secret is an Actions secret of a code repository that uses the pipeline repository, and connecting through it needs
code write access to that code repository, which **In your pipeline repos** shows the server with ("for
acme/app's pipelines"). Without that access, connect through an app of your own. Anorak reads that secret each time it
signs you in or renews the sign-in, and never copies it: when the secret is deleted or changed, or you lose that access,
the connection needs reconnecting.

You have one connection per server address. Pipelines find your connection by its address, not its name. Connecting
again through another app replaces that connection, and Anorak asks first, naming the app it replaces.

Pipeline nodes that run as you use your connection when they call a server that signs in each person: when you start or
approve the run, or when nobody starts it and the node has your Run as OK. A node whose person hasn't connected the
server, or whose connection needs reconnecting, fails at once and shows up on that person's Home under **Needs your
connection**, with **Connect**. See [servers that sign each person in](/pipelines/mcp-tools/#servers-that-sign-each-person-in).

### In your chat tasks

Your own agent tasks use your connections too, as you. Each connection has a **Use in chat tasks** switch, on to
start: while it's on, the agent in every task you drive sees that service's tools, named like
`my_slack__post_message`, and Anorak makes each call for it with your sign-in. Switch it off for a service only your
pipelines need, or one with so many tools it crowds the agent's list (a task offers at most 128 tools of connected
services; a service that would go over is left out, and the agent can tell you so).

- Looking things up (any tool the service marks read-only) runs without asking. A planning turn only looks things up.
- Sending, posting or changing something follows **Your connected services** in
  [What agents may do](/agent-permissions/), which starts at **Ask me**: a card shows the tool, and the call
  runs once you allow it. Anorak sends each such call once, even if the agent host drops out halfway; if it can't tell
  whether an interrupted call went through, it doesn't send it again and says so.
- What your services were asked and what they answered is yours alone: anyone else who can read the task sees
  **Used their slack: post_message** and nothing more, as with your own Drive. The agent's own replies are still part
  of the task, as always.
- When a connection needs reconnecting, is switched off, or isn't yours (someone took the task over), the call comes
  back with what's wrong and a link to Settings; nothing goes to your Home. Reconnect, then ask again.
- A connection you add while a task is open shows up from the agent's next turn with Claude Code, and in your next task
  with Codex, which fixes its tools when a task starts.

Agent hosts need nothing new on Linux, macOS or Windows: they get the tools with their next upgrade, and never reach
the services themselves.

What Anorak keeps: the sign-in's tokens, the app it went through and the scopes the service granted, in Anorak's
database, locked with the `SECRET_KEY` of `app.ini` as Actions secrets are, and an app secret you typed under
**Advanced** the same way. Anorak renews the sign-in when it runs out, if the service gave a way to renew it. The
tokens never leave the Anorak server: agents and agent hosts don't see them. If `SECRET_KEY` changes, Anorak can't
read them any more and the connections need reconnecting.

**Disconnect** signs you out at the service too, when the service lets Anorak do that, then forgets the sign-in.
When an account is deleted or disabled (or its sign-in prohibited), its connections are deleted.

## Your agents

An agent is an engine, a model and an effort with your own instructions. **Your agents** on the same page starts with
your two lists, side by side. An agent can be in either list or both:

- **Coding agents**: up to 16, offered when you start a task and in its agent picker. The first is your default.
- **Reviewers**: up to 16. A new task takes the first 8 as its reviewers. When a task's reviews are on, they check
  each Work turn that changes the task's branch (see [reviewers](/ai-workspace/changes/#reviewers)).

**+ Add** under a list offers your agents first, then every model of each engine you're signed in to on a host that
still accepts that sign-in. A model becomes a new agent named after it, marked **New** until you save. The arrows move
an agent up or down, and **✕** takes it out of the list.

Under **Agent details**, every agent you have shows as a chip with where it's used: **Default**, **Coding**,
**Reviewer**, or **In no list** (it stays until you delete it). Click a chip, or an agent in a list, to edit it below:

- **Name**, unique among your agents.
- **Engine**, **Model** and **Effort**, picked from what your agent hosts offer, so a model shows up once a host has it.
- **Instructions**, up to 8,000 characters. They're added after Anorak's own rules for each turn; the repository's
  AGENTS.md and your memory still apply. Anyone who can read a task can see the instructions of the agents it runs
  as, as they see your messages.

The editor also says which lists the agent is in. **Duplicate** copies an agent, for example to give a second reviewer
on the same model its own instructions, such as one that looks only at security.

Until you add your own, each engine you're signed in to, on a host that still accepts that sign-in, gives you one
agent named after it ("Claude", "Codex"), with its default model and no instructions, in **Coding agents**; deleting
all your agents brings these back.

![Your agents: the Coding agents and Reviewers lists, with a newly added reviewer open under Agent details](../../assets/settings-your-agents.png)

**Save** saves your edits, new agents and lists together, and says beside it what will change, such as "1 new agent,
Reviewers changed". If something can't be saved, nothing is, and the agent it's about opens with the reason.

A task runs as the agent you pick, and each turn takes a copy of it when it's queued, so a change you make applies
from the next turn, never to one that's waiting or running. Deleting an agent doesn't stop its open tasks: they keep
the copy they have.

**Delete** asks first and lists where the agent is used and what happens: the next agent in a list moves up, or
becomes your default; the repository defaults that use it; and how many open tasks keep their copy, shown as
"<name> (deleted)". Past messages keep the name they were posted with.

## Repository defaults

Under **Repository defaults** on the same page, you can give a repository its own agents for the tasks you start
there. These are yours only: nobody else's tasks change, and you don't need to be a repository admin, only someone who
can start tasks there. Each row shows the repository, its coding agent and its reviewers; click it to change them:

- **Coding agent**: **Your default** follows your Coding agents list, or pick any of your agents.
- **Reviewers**: **Your reviewers** (the first 8 of your Reviewers list), or **Only these here** with up to 8 of your
  agents ticked.

**+ Add repository** finds a repository you can start tasks in, **Remove** takes its row out, and **Save** saves the
card. The agent chip's **Default for <repository>** tick, on Home and in the AI workspace, adds or changes a row too.
Scripts can do the same through the REST API: `GET /api/v1/user/agents/repos` lists your rows, and `PUT` or `DELETE`
`/api/v1/user/agents/repos/<owner>/<repo>` changes or removes one.

![Repository defaults, with alex/webapp open: Go backend as its coding agent and two of the agents ticked as its only reviewers](../../assets/settings-repository-defaults.png)

A new task takes the agent you pick in the composer, else the repository's coding agent, else your first coding agent.
When you aren't signed in to the repository's coding agent's engine on its agent host, or the host doesn't have that
engine, the task starts on your first coding agent whose engine you are signed in to there, and so does a task started
through the API without an agent. Its reviewers are the repository's own, else your Reviewers.

Deleting an agent never breaks a repository default. A deleted coding agent falls back to your default, and the row
says so until you pick its coding agent again. A deleted reviewer leaves the repository's list, and a list left empty
goes back to your Reviewers, with a note on the row until you pick its reviewers again.

## A repository's agent host and folders

A repository admin sets these under the repository's **Settings → Agents**:

- **Agent host**: the host that runs the agents of everyone who can write to this repository, from the instance's
  hosts, the organization's and the repository's own. **None** turns agents off there. Whether each host is online
  shows next to it.
- **Where agents work**:
  - **A worktree per task** (the default): each task works in a folder of its own, which it keeps between turns.
  - **One project folder**: all of a person's tasks in the repository share one folder, one task at a time, so
    caches and build output carry over between tasks.

  A change applies to new tasks. Planning always reads the code in a copy of its own. Admins can read and set it
  through the REST API too, `/api/v1/repos/<owner>/<repo>/agents/workspace`.
- **Issues**: **Create issues for tasks**, whether tasks open an issue for their work and split bigger jobs into
  epics (see [Issues and epics](/ai-workspace/issues-and-epics/#create-issues-for-tasks)).

![Where agents work, in a repository's Agents settings](../../assets/repo-settings-workspace.png)

When a host is offline, the page says so, and agent turns wait in the queue until it's back.

## Add another agent host

You can run agents on another Linux machine, for example one with more CPU. Setting one up is a job for whoever runs
that machine, as root:

1. **Get the binary.** Download `anorak-<version>-linux-amd64` (or `-arm64`) of the release your server runs, check
   it against that release's `SHA256SUMS`, and install it as `/usr/local/bin/anorak`: the agent host is part of it.
   Install tmux 3.2 or later for terminals, and Claude Code or Codex.
2. **Make an OS user for each person** the host runs agents for, with no group but its own, and a folder
   `<root>/<user>` that it owns, mode 0700, under a root folder of your choice such as `/srv/anorak-sandboxes`.
3. **Write the sandbox config** at `/etc/anorak/agent-runner-sandbox.json`. Root must own it and its folder, and
   nobody else may write them. It maps each person's Anorak user ID (the ID column of **Site Administration → User
   Accounts**) to their OS user, and names the root folder and the programs:

   ```json
   {"users": {"2": "anorak-alex"}, "root": "/srv/anorak-sandboxes", "engines": {"claude": "/usr/local/bin/claude"}, "path": "/usr/local/bin:/usr/bin:/bin", "tmux": "/usr/bin/tmux"}
   ```

4. **Let the host start the sandbox as each person**, with a sudo rule for the account the host runs as (here
   `anorak-runner`):

   ```
   anorak-runner ALL=(anorak-alex) NOPASSWD: /usr/local/bin/anorak agent-runner sandbox *
   ```

5. **Register it.** In Anorak, pick where it belongs, which decides which repositories may use it:
   - **Site Administration → Agents**, for any repository on the instance
   - an organization's **Settings → Agent hosts**, for that organization's repositories
   - a repository's **Settings → Agents**, for that repository only

   Click **Create registration token**. The page shows the command, `anorak agent-runner register --url … --token …`,
   with a token that works once and for one hour. Run it as the host's account, in the folder the host will run from:
   it writes the host's credentials to `.anorak-runner.json` there.

   ![The instance's agent hosts, and Register an agent host with its Create registration token button](../../assets/admin-agent-hosts.png)

6. **Run it** with `anorak agent-runner run`, as the host's account, from the same folder. Keep it running as a
   systemd service, as the built-in host's `anorak-agent-host.service` does.
7. Pick the new host for your repositories under their **Settings → Agents**.

The host shows **Online** once it reports in, and the people its config maps under **People**. The
[agents spec](https://github.com/greywolflabs/Anorak/blob/main/docs/anorak/agents.md#the-sandbox) describes the
rest of the sandbox config.

## Remove an agent host

Click **Remove** next to it. The host stops taking work and stops the turns it was running. It then saves its people's
unfinished work on the server, where each person finds it under **Saved work** in the repository's AI tab, removes
what it holds, and goes. Queued turns wait for the repository's next host.

While a host is retiring, its page shows how far it has got. **Forget this host** deletes it at once instead: work it
hasn't saved yet is lost, and whatever is left on the machine is for its admin to clean up.

## Who uses agents

Two switches decide who runs agents at all:

- **Site Administration → Agents → Turn on agents** turns agents on or off for the whole instance.
- **Who uses agents** there is **Only the instance's owner** (what the install sets) or **Anyone who can write to a
  repository**.

The second setting decides who may use agents, but it doesn't give anyone a host: the built-in host only ever runs the
owner's agents. Someone else also needs a host whose sandbox config runs agents for them.

Each repository also has an **Agents** unit, on by default, which a repository admin can turn off under
**Settings → Repository**.

## Accounts and terms

Agents use the Claude and ChatGPT accounts of the people who run them, so each person needs their own subscription,
or an API key. Running your own agents with your own account is what a personal plan is for; the rules below are about
letting other people use one person's login, and about offering Claude Code to others:

- Anthropic's [legal and compliance page](https://code.claude.com/docs/en/legal-and-compliance) says that running
  Claude Code in your products or services, such as hosted sandboxes, needs its Commercial Terms, with each user
  signing in with their own API key or plan, and that third-party developers may not route requests through Free,
  Pro, Max or Ultra plans on their users' behalf.
- OpenAI's [terms of use](https://openai.com/policies/terms-of-use/) say: "You may not share your account credentials
  or make your account available to anyone else."
