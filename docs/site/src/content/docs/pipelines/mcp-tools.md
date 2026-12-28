---
title: MCP tools
head:
  - tag: title
    content: "MCP tools in CI pipelines | Anorak"
description: Call tools of MCP servers from tool nodes and agent nodes, and add servers in the pipeline builder.
---

A tool node can call a tool of an MCP server instead of an Anorak tool. Anorak calls it from the server itself, over
MCP's streamable HTTP transport, so agent hosts take no part in it. List each server in the pipeline repository's `mcp/`
folder, one file per server, named after it:

```yaml
# mcp/slack.yaml
url: https://mcp.example.com/slack/mcp
description: Team Slack
headers:
  Authorization: Bearer ${{ secrets.SLACK_BOT_TOKEN }}
```

- The file's name is the server's name: lowercase letters, digits and `-`, such as `slack` or `team-jira`. It sits
  directly in `mcp/` and ends in `.yaml`.
- `url` is the server's MCP endpoint, `https://` or `http://`. It's written out, with no `${{ }}` and no user or
  password in it, so a [Run as OK](/pipelines/nodes/#who-an-agent-node-runs-as), which covers the whole pipeline repository at its commit,
  covers where the calls go. Someone else's change to the file removes every OK, as for any file there.
- `description` is optional.
- `headers` go with every request to the server. A value may use `${{ secrets.NAME }}`, and no other expression. A
  header with a secret needs an `https://` url. `GITHUB_TOKEN` and `GITEA_TOKEN` can't be used, and Anorak sets
  `Host`, `Content-Type`, `Accept`, `Mcp-*` and a few others itself, so a file can't.

The secrets are the node job's own: the ones `${{ secrets.NAME }}` gives that job's `with:`, from the code
repository's and its owner's Actions secrets. Put the server's token there, like any pipeline secret. A run of a pull
request from a fork gets none, and a called pipeline file gets only the secrets its caller passes. A secret the job
doesn't have fails the node. Anorak sends the token to the server only, and hides it in the node's outputs and log,
also when the server sends it back. What the token lets the server do is up to the server, as for a secret given to any
Actions job.

A tool node names an MCP tool as `server.tool`, and the tool's fields follow:

```yaml
notify:
  needs: deploy
  runs-on: anorak
  steps:
    - uses: anorak/tool@v1
      with:
        tool: slack.post_message
        channel: C0123456789
        text: Deployed ${{ github.sha }}
```

- The tool part is the tool's name on the server: letters, digits, `_` and `-`. A tool whose name holds a dot or `__`
  can't be called yet. Server and tool together have at most 49 characters.
- The fields are the tool's own, from the input schema the server lists for it. Anorak reads each value by the type
  the schema gives its field: a string as written, a number, `true` or `false`, a list as texts separated by commas,
  or as JSON when it starts with `[`, and anything else, such as an object or a field of several types, as JSON text,
  like `{"key": "value"}`. A field left empty isn't sent. Then it checks them all against the schema before the call.
  Only the server knows the fields, so the pipeline file's page doesn't check them, nor what later jobs read from the
  node's outputs.
- The server file has to be in the pipeline repository at the same commit; the pipeline file's page says so when it's
  missing or has a problem.
- The node returns `text`, the tool's text answer, its parts separated by blank lines, and each top-level field of the
  tool's structured answer: a text as it is, anything else as JSON. A field whose name doesn't work as an output name
  is skipped, as are images and other parts that aren't text; the log says so.
- It [runs as](/pipelines/nodes/#who-an-agent-node-runs-as) the same person as a node calling an Anorak tool, who must be able to sign in.
- A tool the server doesn't mark read-only (`readOnlyHint`) is a write. Anorak notes a write before calling it and never
  calls it again for that node: when Anorak stops during the call, the node fails afterwards, since the server can't
  tell whether the call ran. Re-running the run is a new call. A read just calls.
- Anorak waits 20 seconds for the server to answer and list its tools, and 2 minutes for the call. An answer can be at
  most 4 MiB, and Anorak follows no redirects.
- The calls follow `ALLOWED_HOST_LIST` and `EGRESS_MODE` in the `[security]` section of `app.ini`, as OpenID sign-in does.
  A server on a public address works by default; one on a private or loopback address, such as on your own network,
  needs an entry there, like `ALLOWED_HOST_LIST = mcp.home.example, private`. With a proxy set in `[proxy]`, the
  calls go through it, and the proxy decides what they can reach.

## Servers that sign each person in

Some servers sign in each person with their own account, through OAuth, instead of taking one token. Such a server's
file says so:

```yaml
# mcp/slack.yaml
url: https://mcp.slack.com/mcp
sign-in: person
oauth:                    # only for a service that wants an app of your own
  client-id: "1234.5678"
  client-secret: ${{ secrets.SLACK_CLIENT_SECRET }}
  scopes: [chat:write]    # optional: else what the server asks for
```

- `sign-in: person` needs an `https://` url without a `#fragment`, can't go with an `Authorization` header (other
  headers stay allowed) and only goes with a url, not a program: a person's sign-in never leaves the Anorak server.
- `oauth` is for services that don't let Anorak register itself, such as Slack or GitHub. `client-id` is the app's
  client ID, written out. `client-secret`, when the app has one, is `${{ secrets.NAME }}` only: an Actions secret of
  the code repository that uses the pipeline repository, or of its owner. `scopes` lists what to ask for.
- Register the app with Anorak's return address for the service's sign-in server, which **Add by address** in Settings
  shows; see [Connect MCP servers](/agent-hosts/#connect-mcp-servers).

People connect these servers under **Settings → AI → Agents → MCP connections**, where the servers of the pipeline
repositories they can read are listed, each with how many nodes use it. A node calling a `sign-in: person` server uses
the connection of the person it [runs as](/pipelines/nodes/#who-an-agent-node-runs-as):

- The writer who approved the run, else the person who started it (a push, **Run**, an approval), lends their own
  connection for that run without anything more, as Anorak's own tools act as that person. A run nobody started uses the
  connection of the person whose [Run as OK](/pipelines/nodes/#who-an-agent-node-runs-as) the node has, so giving your OK lends it: the
  node's **Runs as** card lists the servers it signs in to as each person, with your own state for each (**You:
  connected**, **You: not connected** with **Connect**), and says *Giving your OK lets this node send to slack as you
  when nobody starts the run*. The servers listed are the node's at the page's commit, a node from a node file included.
- The log says whose connection the node used: *Runs as sam · uses sam's slack connection*.
- Anorak finds the connection by its address: the file's `url` and the connection's address match with the scheme and
  host in lower case and the default port left out; the path and query must be the same.
- The person's token goes to the server as `Authorization: Bearer …` and nowhere else; it's hidden in the node's outputs
  and log. Anorak renews it when it runs out. When the server refuses it as the call starts (HTTP 401), Anorak renews
  it once and starts again; a tool call itself is never repeated.
- A person who hasn't connected the server, or whose connection needs reconnecting, fails the node at once:
  *sam hasn't connected slack (https://mcp.slack.com/mcp), which this node uses with each person's own account*, with a
  link to **Settings → AI → Agents** to connect it, then re-run the job. Their Home's [Overview](/getting-started/#overview) lists it under
  **Needs your connection**, grouped by server, with **Connect**, which brings them back to Home, and **Open run**; while
  Overview is closed, a line above Home's prompt box offers **Connect** too. An entry goes when a connection that serves it is made, when they dismiss it with **×**, or when they can no
  longer read the pipeline repository.
- When the file lists `scopes`, the connection must have been granted all of them, else the node fails the same way:
  *… doesn't allow chat:write, so reconnect slack to allow chat:write*. When the file names an app (`client-id`), the
  connection must have been made through that app: *… signed in through another app, so reconnect slack through
  acme/app's app*. A person has one connection per address, so reconnecting through another app replaces the old one;
  Anorak says which before it does.
- An [agent node](#mcp-tools-in-an-agent-node) checks the connection when it starts, before its agent does, and fails
  the same way. When a tool call during its turn finds the connection gone or broken, no write is made, the agent is
  told the node fails, and the node fails with that reason when the turn ends, whatever the agent answers. A retry of
  the turn starts clean.
- [Programs on the agent host](#programs-on-the-agent-host) can't sign in per person, and chat tasks don't use personal
  connections yet.

## Programs on the agent host

Many MCP servers are a program you start, which talks over its standard input and output (stdio), rather than a web
address. A server file can name one instead of a `url`:

```yaml
# mcp/github.yaml
description: GitHub tools
command: npx
args: [-y, "@modelcontextprotocol/server-github@2025.4.8"]
env:
  GITHUB_PERSONAL_ACCESS_TOKEN: ${{ secrets.GH_MCP_TOKEN }}
```

- `command` is the program: a name the agent host finds on its `PATH`, such as `npx`, `uvx` or `docker`, or an
  absolute path. A file has a `url` or a `command`, not both, and `headers` go with a `url` only.
- `args` is a list of the program's arguments. Pin a version, like `pkg@1.2.3`: `npx` and `uvx` download the package
  when the program starts.
- `env` sets variables when the program starts. A value may use `${{ secrets.NAME }}`, from the same Actions secrets as
  headers, and no other expression. `GITHUB_TOKEN` and `GITEA_TOKEN` can't be used. Variables the agent host sets
  itself (`PATH`, `HOME`, `USER`) and ones that make a program load other code before it starts (`LD_*`, `DYLD_*`,
  `NODE_OPTIONS`, `PYTHON*`, `PERL5*`, `RUBYOPT`, `JAVA_TOOL_OPTIONS`, `GIT_*`, `NPM_CONFIG_*` and similar) aren't
  allowed.
- `command`, `args` and `env` are written out, with secrets as their names only, so you can see exactly what would run.

The program starts on the code repository's agent host, in the account of the person the node
[runs as](/pipelines/nodes/#who-an-agent-node-runs-as), and only once that person has allowed it: the **Runs on your agent host** card on
the server's page (see [MCP servers in the builder](#mcp-servers-in-the-builder)) shows the exact program and has
**Allow on my agent host**. Your yes covers the command, the arguments and the variables as written, secret names
included; when anyone changes one of them, it no longer counts and the card asks again. It's yours alone: it never lets
the program run as anyone else. Over the REST API, `GET /api/v1/repos/<owner>/<pipeline repo>/pipelines/mcp-servers/<name>/allowance` reads your
allowance, `PUT` with the `digest` it gave (and the `commit` you read) allows the program, and `DELETE` removes your
allowance. An agent allows one only as your [People and access](/agent-permissions/) choice allows: by default
it asks you on a card first.

A tool node calling one of its tools has the agent host start the program for that call, then stop it, with everything
it started:

- The agent host looks `command` up in the folders its admin config's `path` lists (by default `/usr/local/bin`,
  `/usr/bin` and `/bin`, on macOS with Homebrew's `/opt/homebrew/bin` first), never in your shell's `PATH`. For `npx`, `uvx` and similar, install them on the agent host
  and add their folder to `path` if it isn't there.
- The program runs in an empty folder of its own, removed afterwards, with `HOME`, `USER`, `PATH`, `LANG` (`LC_CTYPE` on
  macOS) and `TMPDIR` from the agent host and the variables `env` sets. Its secrets reach it only in its environment, never on disk or in a
  log, and the node's outputs and log hide them, also when the program prints them.
- The agent host takes one program call at a time, besides its agent turns. When it's offline or busy, the node waits
  for it, up to 5 minutes, and its log says `Waiting for agent host <name>`; a host whose turns fill every slot picks the
  call up within about 30 seconds.
- Anorak gives the program 30 seconds to start, 20 seconds to list its tools and 2 minutes for the call. An answer can
  be at most 4 MiB. When the program fails, the end of its error output goes into the node's log.
- Writes run once, as for a web address: Anorak notes the write before the agent host may call it, and when the agent
  host stops answering during the call, the node fails instead of calling again.
- Agent hosts start programs the same way on Linux, macOS and Windows. On Windows the agent host runs inside WSL2, so
  the program must be installed inside the WSL distribution, not in Windows.

An [agent node](#mcp-tools-in-an-agent-node) listing one of its tools has the agent host start the program twice, both
times in the account of the person the node runs as:

- Before the agent starts, to list the tools the node names, which the agent then gets as described then. This waits
  for an offline or busy agent host as a tool node does.
- In the agent's turn, the first time the agent calls one of the program's tools. The agent host keeps it running for
  the rest of the turn, so later calls use the same program, and stops it, with everything it started, when the turn
  ends. A program that exits during the turn starts again on the next call.
- Each start asks Anorak for the variables, and each call asks Anorak first: both are refused once the person no longer
  allows the program, or may no longer act. A tool the running program no longer lists fails the call, and one it now
  calls a write is treated as one, as is any tool it didn't mark read-only when the node started.
- Writes run once: Anorak notes each write before the agent host calls the tool and stores its answer after. When the
  agent host loses Anorak's answer, the agent's same call again gets the stored answer, or
  `github.create_issue may already have run before Anorak stopped, so it isn't repeated`, never a second write.
- The agent never sees the variables or the program: it calls the tools by name, as `github__search_issues`, the same
  way with every engine.

The [Tool picker](#mcp-tools-in-the-editor) and [Test connection](#mcp-servers-in-the-builder) start the program too, on
the code repository's agent host in your own account, to list its tools. Only people who can change that code
repository's code and its Actions can, since the program gets its Actions secrets, and only once you've allowed the
program as the page reads it: the Tool picker's commit, or for Test connection the form, so a changed command,
argument or variable needs saving and allowing first. An offline agent host fails at once; a busy one gets 30 seconds
to start it.

A node file can wrap an MCP tool, so pipeline files use it like any of [your own nodes](/pipelines/nodes/#your-own-nodes):

```yaml
# nodes/post-to-slack.yaml
name: Post to Slack
description: Posts a message to a Slack channel through the team's Slack MCP server
inputs:
  channel:
    description: The channel's ID, like C0123456789
    type: string
    required: true
  message:
    description: The message, in Slack's Markdown
    type: text
    required: true
runs:
  using: anorak/tool@v1
  with:
    tool: slack.post_message
    channel: ${{ inputs.channel }}
    text: ${{ inputs.message }}
```

```yaml
announce:
  needs: deploy
  runs-on: anorak
  steps:
    - uses: ./nodes/post-to-slack.yaml
      with:
        channel: C0123456789
        message: Deployed ${{ github.sha }} to production
```

A node calling an MCP tool fails, and says why in its log, when:

| The log says | Why |
|---|---|
| `Anorak couldn't read mcp/slack.yaml at the pipeline repo's commit 1a2b3c4d5e: …` | The server file isn't at the run's CI commit. |
| `mcp/slack.yaml: headers.Authorization uses a secret, so url must be https` | The server file has a problem; the pipeline file's page lists it too. |
| `mcp/slack.yaml uses secrets.SLACK_BOT_TOKEN, which this run doesn't have: …` | The secret isn't in the code repository's or its owner's Actions secrets, or the run doesn't get it: a fork's pull request, or a called pipeline file whose caller doesn't pass it. |
| `slack on https://mcp.example.com/slack/mcp: Anorak couldn't reach the server: …` | The server didn't answer, refused the sign-in, redirected, or its address isn't allowed: a private one needs `[security] ALLOWED_HOST_LIST`. |
| `sam hasn't connected slack (https://mcp.slack.com/mcp), which this node uses with each person's own account.` | The server [signs each person in](#servers-that-sign-each-person-in), and the person the node runs as has no connection to it; their Home's Overview lists it under **Needs your connection**. |
| `sam's slack connection (https://mcp.slack.com/mcp) needs reconnecting: …` | The provider stopped accepting the sign-in, or refused it and its renewal. |
| `sam's slack connection (https://mcp.slack.com/mcp) can't serve this node: …, so reconnect slack to allow chat:write` | The connection lacks a scope the file lists, or was made through another app than the file names. |
| `slack has no tool post_message` | The server doesn't list that tool. |
| `slack.post_message: missing property 'channel'` | The fields don't fit the tool's input schema. |
| `slack.post_message: count must be a number` | A value can't be read as its field's type. |
| `slack.post_message failed: channel_not_found` | The tool answered with an error. |
| `slack.post_message: the call failed: the server didn't answer in time` | The call took over 2 minutes or broke off. A write isn't tried again. |
| `slack.post_message may already have run before Anorak stopped, so it isn't repeated` | Anorak stopped during a write. |
| `mcp/github.yaml starts a program on the agent host that <person> hasn't allowed: open mcp/github.yaml (<link>) to allow it` | The person the node runs as hasn't allowed the program as it reads at the run's commit; the link opens its page there. |
| `mcp/github.yaml starts a program on an agent host, and <repo> has none: …` | The code repository has no agent host. |
| `mcp/github.yaml starts a program on the agent host, and <repo>'s agent host <name> can't: update the agent host` | The agent host is too old to start programs. |
| `<repo>'s agent host <name> has no account for <person>, which mcp/github.yaml needs to start its program` | The agent host's config doesn't map the person the node runs as. |
| `Agent host <name> didn't pick up github.search_issues within 5 minutes` | The agent host was offline or busy for 5 minutes. For an agent node listing the tools, the line names `mcp/github.yaml`. |
| `github.search_issues: the program on agent host <name> failed: …` | The program didn't start, isn't on the agent host's `path`, or couldn't list its tools; the end of its error output follows in the log. For an agent node listing the tools, the line names `mcp/github.yaml`. |
| `github.search_issues may already have run before agent host <name> stopped answering, so it isn't repeated` | The agent host stopped answering during a write. |

## MCP servers in the builder

The **MCP servers** list on the **Pipelines** tab adds, edits, renames and deletes server files without writing the YAML
by hand. Anyone who can read the pipeline repository's code sees the list and the server pages; adding and changing them
needs what any change in the builder needs: write access to the pipeline repository's code. Like every builder
change, it joins your unsaved changes, which only you see, and goes live with
[**Save**](/pipelines/build/#save-your-changes) (on another branch, through
[Propose changes](/pipelines/build/#propose-changes)).

- **+ Add server** asks for the server's **Name** (it's saved as `mcp/<name>.yaml`, and tool nodes call its tools as
  `<name>.<tool>`), its **Address** (the `url`), **Signs in with** (the name of the secret that holds its token) and an
  optional **Description**. With a secret, the file gets `Authorization: Bearer ${{ secrets.NAME }}`, which most
  servers take; leave it empty for a server that needs no sign-in. **Add** writes the file into your unsaved changes and
  opens its page. The file is checked as the reference above says, so an `http://` address with a secret, or
  `GITHUB_TOKEN`, is refused there.
- The secret's value never goes into the file, only its name. On a code repository's tab it's one of that repository's
  or its owner's Actions secrets. People who can change both that repository's code and its Actions get those secrets'
  names as suggestions in **Signs in with** and in a header's **Then the secret**, each with where it comes from
  (*acme/app* or *acme (org)*); never their values. Anyone else, and everyone while the repository is archived, types
  the name. On the pipeline repository's own tab, which
  belongs to no code repository, there are no suggestions: type the name of a secret that every code repository running
  these pipelines has, in its own or its owner's Actions secrets.
- A server's page, at `/{owner}/{pipeline repo}/pipelines/mcp/{name}.yaml`, opens on **Form**: **Server**, with
  **Web address** or **Program on the agent host** at its top, then its **Address** and **Description**, and **Headers**, one row per header with its **Name**, its **Text** and **Then the
  secret** that ends it, such as `Bearer` then `SLACK_BOT_TOKEN`. **×** removes a header and **+ Add header** adds one.
  A header the row can't show, such as one with two secrets, is shown greyed with a link to the YAML, which keeps it as
  written. For a [program](#programs-on-the-agent-host), **Server** has **Command**, **Arguments** (one per line) and
  **Description**, and **Environment** takes the place of **Headers**, with the same rows. An argument a line can't
  show (an empty one, one that starts or ends with a space, or one with a line break) makes **Arguments** read-only,
  with a link to the YAML. Switching to the other kind
  changes the file once you fill in its address or command, dropping the keys only the old kind has.
  Each change rewrites only its part of the file, comments and the rest kept, and a change that would make the
  file invalid is refused on its field and leaves the file as it was. **YAML** shows the whole file; a file that has a
  problem opens there, with the problem above it.
- **Runs on your agent host**, in the side of a program's page under **Used by**, is your own
  [allowance](#programs-on-the-agent-host) of the program as the pipeline repository has it at the page's commit, not
  your unsaved changes. Not allowed yet, it shows the program, its arguments and its variables as they would run (an
  argument with a space, a quote or nothing in it is shown in quotes, so you can tell where each one ends), with
  **Allow on my agent host**. Allowed, it says when, with **Remove**. When the program has changed since you allowed it,
  it highlights what's new (the command and arguments compared place by place, the variables by name and value) and
  what was dropped, and asks you to **Allow the new version**. Anyone who can read the pipeline repository can
  allow a program for their own account.
- **Signs in with**, under a web address, is **An Actions secret**, the secret's name for the `Authorization: Bearer`
  header, or **Each person's own connection**, which writes `sign-in: person` and removes the `Authorization` header
  (see [servers that sign each person in](#servers-that-sign-each-person-in)). With each person's own connection,
  **Client ID** (for a service that wants an app of your own) and **Client secret from** (the name of the Actions secret
  holding the app's secret) write `oauth:`; an empty client ID removes it. Once the address answers, the page shows the
  return address to register the app with.
- **Used by** at the top of the side lists every node naming the server's tools, as `file › node` (or the node file)
  with the tools it names; clicking one opens it.
- **Test connection** asks the server for its tool list (`tools/list`) with the form as it is now, unsaved changes
  included, and shows *Connected to mcp.example.com · 12 tools* with its first tools marked **write** or **read only**,
  as tool nodes treat them, or the server's error. For a [program](#programs-on-the-agent-host) it starts the program
  on the code repository's agent host, in your account, only as you allowed it, and shows
  *Connected to npx on agent host laptop · 12 tools*. It signs in with the code repository's and its owner's Actions
  secrets, as [the editor's tool list](#mcp-tools-in-the-editor) does, so it sends their values to the address in the
  form: only people who can change both that code repository's code and its Actions can use it, only on a code
  repository's tab, and not while it's archived. Elsewhere the button is off and says why. A test never calls a tool, saves nothing, and neither
  reads nor fills the editor's 5-minute list. It reaches only what [tool nodes](/pipelines/mcp-tools/) may: a private or local
  address needs `ALLOWED_HOST_LIST` in `[security]`, redirects aren't followed, and a server that doesn't answer in 20
  seconds fails.
  `POST /api/v1/repos/<owner>/<code repo>/pipelines/mcp-test` does the same over the REST API, with the same checks:
  `ci_repo` (a pipeline repository the code repository links or uses a pipeline from; the first one by default), `file`, and `content` for
  an unsaved form, or `ref_type` and `ref` to test the file as a branch or tag of the pipeline repository has it.
  Secrets the server sends back are hidden. A server that signs in each person uses your own connection instead and
  says *Connected as you · 14 tools*, or offers **Connect** when you haven't connected it.
- **⋯** has **Rename…** and **Delete**. Renaming the server moves its file and changes every tool node's `tool:`, agent
  node's `tools` and the `tools` of your own agent nodes (and the inputs that fill them) from `old.<tool>` to
  `new.<tool>`, in the same pull request. Deleting it is refused while a node names its tools (*notify.yaml uses it
  (node notify): remove that node first*). A pipeline or node file too large to read, or one that can't be read but
  mentions the server, refuses both, since it may name it. So does a `tools` written as a YAML list, which Actions
  doesn't take: write it comma-separated first.

## MCP tools in the editor

On a code repository's **Pipelines** tab, a tool node's **Tool** list has a group for each server in `mcp/`, such as
**MCP · slack**, with the tools the server lists, by their title or name: **MCP · slack › post message**. Picking one
writes `tool: slack.post_message`, and its fields come from the tool's input schema: a text box for a string, a number,
**true** or **false**, a list to pick from for a string with fixed values, texts separated by commas (or a JSON list)
for a list, and JSON text for anything else. Required fields are marked `*`, and the field's description is its hint.
Values are written to `with:` as the node reads them; keys the tool doesn't list stay as they are. Under the list, the
tool's description and what it returns: `text` and the fields of its structured answer when the server describes them,
or a note that its outputs depend on its answer. An agent node's **+ Tool** offers the same tools, one at a time, as
`slack.post_message`.

- Anorak asks the servers for their tools (`tools/list`, never a call) only when the **Tool** list or **+ Tool** opens.
  A page that opens on a node already naming an MCP tool asks only that tool's server, for its fields. The headers
  carry the code repository's and its owner's Actions secrets, the same ones a job of a run there gets, but never
  `GITHUB_TOKEN`.
- So only people who can change the code repository's Actions see the tools: they can use those secrets in a workflow
  already. Others, and the pipeline repository's own **Pipelines** tab, which belongs to no code repository, show the tool by
  its name, its fields as plain keys, and a note saying why.
- Anorak keeps each server's list for 5 minutes, per code repository and server file, so a new tool on the server shows
  up after that. Secrets the server sends back are hidden before the list is kept or shown.
- A [program server](#programs-on-the-agent-host) is started on the code repository's agent host, in your account, to
  list its tools: only for people who can change both the code repository's code and its Actions, and only once you've
  allowed the program as the commit has it. Its list is kept for 5 minutes for you alone, and whether you may still
  start it is checked again each time.
- A server Anorak can't reach, or whose file has a problem, shows its error in the list instead of its tools, with the
  same reasons as for a [tool node](/pipelines/mcp-tools/); the rest of the page works as usual.
- A server that [signs in each person](#servers-that-sign-each-person-in) lists its tools with your own connection,
  kept for you alone. Until you connect it, the **Tool** field says *slack signs in with each person's own account, and
  you haven't connected it* with **Connect slack**, which brings you back to the editor, and **+ Tool** offers
  **Connect slack** in its group.

## MCP tools in an agent node

An [agent node](/pipelines/nodes/#agent-nodes) lists MCP tools in its `tools`, one by one, as `server.tool`:

```yaml
triage:
  runs-on: anorak
  steps:
    - uses: anorak/agent@v1
      with:
        engine: claude
        prompt: Read the failed run and post a short summary to the team channel C0123456789.
        tools: read_pipeline_run, slack.post_message
        outputs: |
          summary: text
```

- When the node starts, before its agent does, Anorak asks each listed server for its tools once and keeps what it
  says of the listed ones: the description, the input schema and whether the tool is read-only. The agent gets them
  as that, under names like `slack__post_message`, until the node ends, also after Anorak or the agent host restarts. A
  change on the server while the node runs isn't seen. A server Anorak can't reach, or a listed tool it doesn't have,
  fails the node before its agent starts, with the same lines as a [tool node](/pipelines/mcp-tools/).
- The agent gives the arguments as JSON, and Anorak checks them against the input schema before each call. It calls
  the tool from the server, as the node's person, with the node job's secrets in the headers: the agent and the agent
  host never see the token. Each call opens its own session, and has 25 seconds for it all. A
  [program server](#programs-on-the-agent-host)'s tools are called by the agent host instead, which starts the program
  for the turn, each call having 2 minutes.
- The tool's text answer and its structured answer, as JSON, come back to the agent, with the secrets hidden. A call
  that fails, or a tool that answers with an error, comes back as the tool's error, and the node goes on.
- A tool the server doesn't mark read-only is a write, which runs once per call, as an Anorak tool's: the agent host
  tries the same call again when it can't reach Anorak, and Anorak answers what it already did. When Anorak or the
  agent host stopped during a write, and the agent makes the same call again, Anorak never calls the tool again: it
  answers `slack.post_message may already have run before Anorak stopped, so it isn't repeated`.
- What the agent reads can steer what it writes, through MCP tools too: an MCP server's answers count as what others
  say, like an issue's text. List only the writes the node needs.
