---
title: Agent hosts and connections
head:
  - tag: title
    content: "Agent hosts for Claude Code, Codex and Gemini CLI | Anorak"
description: "Where agents run: sign in Claude, Codex, OpenCode, Gemini CLI and Antigravity with your own account or model server, set defaults, add or remove hosts."
---

Agents don't run inside the Anorak server. They run on an **agent host**, a machine running `anorak agent-runner`,
with Claude Code, Codex, OpenCode, Gemini CLI or Antigravity signed in with your own account. Your terminal runs there
too.

## The built-in host

The install sets up an agent host next to the server, the built-in host. It runs as the account that installed
Anorak, the same way the server does, and uses that account's own Claude Code, Codex, OpenCode, Gemini CLI and Antigravity, those the install set up. It runs agents only for the
instance's owner. To run agents for other people, see [Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team).

Every repository uses the built-in host unless a repository admin picks another host, or none, under the
repository's **Settings → Agents → Host**.

On a multi-user install, the same list also offers **Each person's own container**: each person's tasks and
terminals then run in their own agent host on the server, signed in with their own account. Someone
who has none yet is told to set it up in **Settings → AI → Agents**. Taking over a task moves its next turns into the
new driver's container, starting from the task's branch; anything the previous driver hadn't pushed stays in theirs.
Picking a host again ends it.

### Your agent host on a multi-user install

On a multi-user install, every person's agents run in a container of their own on the server,
which keeps their sign-ins and work and keeps running while they are away:

1. Open **Settings → AI → Agents** and click **Sign in to Claude** or **Sign in to Codex** under **Your agent host**.
2. The card shows how far it is: making your container, installing Claude Code and Codex, connecting to Anorak. The
   first time takes about 5 minutes: making the container alone takes about 3, as the server copies the agent host
   image for you, and the install depends on your download speed. After that it takes seconds, except for the
   container's 3 minutes after each upgrade of Anorak. While someone else's container is being made, yours waits for
   it. You can leave the page; it carries on.
3. Once it's ready, the sign-in terminal for the one you clicked opens by itself (also when you come back later). Sign
   in as below.

If the server has no free place for another person, the card says so: ask a site administrator to make room. If your
container doesn't start, Anorak keeps trying every 10 seconds, and **Try again** asks at once; a site administrator can
see why in **Site Administration → Agents**, which lists every person's agent host with its state, image and disk.

## Preview on an agent host

A task's [Preview](/ai-workspace/preview/) shows an app that runs on the task's agent host. The built-in host and each
person's container on a multi-user install run apps from the install on, and an upgrade turns it on for theirs too:
the install writes `"previews": true` into their sandbox config. [Another host](#add-another-agent-host) runs apps only
once its config says so too; until then a task there says **The agent host this task works on can't run apps yet**.

- **Where apps run**: as the driver's account, in the task's folder, like the driver's own terminal, so they use the
  machine's CPU, memory and disk as anything run there does (on a multi-user install, inside the person's container
  and its limits). The app listens on whatever port it picks on the host's own `localhost`. Nothing on the host needs
  opening: the host reaches Anorak, as it does for terminals, and only ever connects to a port a process of that app
  holds, never one of Anorak's own.
- **How many**: one per task, four running per person across all hosts, and 16 on a host at once, counting apps
  started in terminals. Set another cap for a host with `"preview_max_apps"` (1 to 64) in its sandbox config.
- **When they stop**: when the driver or the agent stops them, the task is completed or archived, nobody looked for
  two hours (`PREVIEW_IDLE` on the server, see [Preview](/install-and-upgrade/#preview)), someone takes the task over,
  a turn moves the folder or it's saved or removed, or the host itself stops or restarts. An app started in a terminal
  only loses its Preview then: it keeps running in the terminal until it's stopped there.
- **Linux, macOS and Windows (WSL2)** run apps the same. A host finds an app's ports in `/proc` on Linux and WSL2, and
  with `lsof` on macOS. Showing them as a picture needs the preview browser, which macOS doesn't have yet.

To keep apps off a whole server, a site admin switches Preview off (see [Preview](/install-and-upgrade/#preview)); a
repository's admins can switch it off for their repository under **Settings → Agents → Host**.

### The preview browser

The Preview shows an app as a live picture from a browser on its agent host, next to the app: a headless Chrome that
Anorak pins and checks, one for each open picture. Each runs in a box of its own, as the driver's account, with no
network but the app's own ports and what the host reaches outside (never Anorak's ports or another app's), so nothing
on the host needs opening for it either.

- **Who gets it**: the install and each upgrade put it on the built-in host and in people's containers on a
  multi-user install, so their Preview shows pictures with nothing to do. On [another host](#add-another-agent-host),
  run `sudo anorak agent-runner preview-browser-setup` after each update of the host, then restart it. Without root,
  add `--dir` with a folder of the host's account and put that folder in its sandbox config as `"preview_browser"`.
- **What it needs**: Linux or Windows (WSL2) on x86-64 or ARM64, bubblewrap, unprivileged user namespaces and the
  libraries Chrome loads. The install script installs them with apt where it can; on another host, the card below
  names what's missing and the command that installs it. As root, the setup also gives the box a copy
  of bubblewrap of its own that only the host's accounts can run (the `anorak-preview` group), with an AppArmor profile
  for that copy on Ubuntu 24.04, and keeps the copy in step with the system's bubblewrap on each apt upgrade.
- **Memory**: about 200 MB for each open picture of a small app, more for an app whose pages are heavy, as in any
  browser. Each account also keeps one spare browser ready, so the next picture opens at once, until 10 minutes after
  its last picture closed. A host shows at most 8 pictures at once, and a person at most 4; set another cap for the
  host with `"preview_max_pictures"` (1 to 64) in its sandbox config.
- **A host that can't run it**, such as a Mac (not supported yet), a system that refuses user namespaces, or one
  missing a library: its page shows a **Preview browser** card that says why and how to fix it, the hosts list marks
  it **No preview picture**, and a task there says **This agent host can't show the app yet**, with who sets it up. Its
  apps still run. On a server with a [preview domain](/install-and-upgrade/#a-preview-domain), the driver can show the
  real page instead.

The host checks the browser each time it starts, so after fixing what the card says, restart the host.

## Connect Claude, Codex, OpenCode, Gemini CLI or Antigravity

Each person signs in with their own account, on each host that runs their agents:

1. Open **Settings → AI → Agents**. It lists the agent hosts that run agents for you, with the engines each one has
   and your [model servers](#model-servers) on each.
2. Click **Connect** next to the engine.
3. A terminal opens on the page and runs that tool's own sign-in. Click **Open the sign-in page** above it and sign
   in. Codex shows a one-time code to enter there (**Copy** copies it); Claude may give you a code to paste back into
   the terminal. OpenCode asks in the terminal which provider to use, then for its API key or its own sign-in.
   Gemini CLI shows a link and asks for the code that page gives you: paste it into the terminal, and once Gemini CLI
   has started, type `/quit`. Antigravity does the same, and its terminal ends by itself once you're signed in.

   ![The sign-in terminal for Claude on the built-in host, with the sign-in link above it](../../assets/sign-in-terminal.png)

4. When the sign-in ends, the page shows **Connected**, with the kind of sign-in (**Subscription** or **API key**),
   the plan, and when the host last checked.

Antigravity doesn't need installing first. On a host that takes [agents from the ACP list](#on-each-host) and has no
Antigravity of its own, it shows **Not installed on this host yet: Connect installs it**. **Connect** then has the host
download Antigravity 1.5.27, check it and install it, which takes a minute or two, and opens the sign-in when that's
done. On a host shared by several people, it's installed once for everyone there, and each person still signs in with
their own account. A host whose processor can't run it, or with no Antigravity build for its kind of machine (an
Intel Mac, or Linux with musl), says so instead. If the install fails, **Connect** tries again.

A few minutes after you connect, the model pickers list the models the engine offers you. For OpenCode that's the
models of the providers you signed in to it with, each named after its provider and model and with its own
efforts. The host asks again every six hours and whenever the tool is updated.

**Reconnect** signs in again, for example with another account. **Disconnect** signs you out on that host; your
agents there can't use that engine until you connect again.

If an engine shows **Not installed on this host**, the host can't start its program; if it says its version is too old,
the program is older than the oldest version Anorak was checked with (you can still disconnect it). Anorak was checked with OpenCode 2.5.x, Gemini CLI
0.73.x and Antigravity 1.5.27 exactly; a later release than those runs build turns only, and its planning, review and
pipeline turns, effort and picking up a turn after a restart wait until Anorak is checked with it. Gemini CLI offers no
effort at all. If Gemini CLI says
it needs Anorak's settings, the host's admin hasn't run `anorak agent-runner gemini-setup` there yet (see
[What Gemini CLI may do](#what-gemini-cli-may-do)). If Antigravity says the host's processor can't run it, the machine
lacks a processor feature Antigravity needs (see [What Antigravity may do](#what-antigravity-may-do)). Either way your
agents can't use it there, and tasks for it wait,
until the host's admin installs, updates or sets it up. The page shows the change within two minutes.

If the host can't tell whether you're signed in, the engine's line says **The last sign-in check failed**, followed
by the first line the tool printed about it, for example "Antigravity says: the server is busy". Your sign-in stays as
it was, and the host checks again every two minutes. **Signed in, but can't be used** means the tool signed you in,
but won't run for that account. Antigravity says this for a Google account that isn't eligible yet, for example
because its age isn't verified. Fix it with the account's provider, or click **Reconnect** and sign in with another
account. Anorak keeps only that one line, with e-mail addresses, what looks like a token, key or account name, and
paths outside your home folder hidden, and only you see it.

An [agent from the ACP list](#agents-from-the-acp-list) shows **From the ACP list** next to its version. You connect
it the same way, through the sign-in command your site admin set. Its row shows **Signed in** once it opens a session for you: the host checks that every ten minutes, and
right after its sign-in terminal ends. It shows **Not installed on this host** while the host is still installing it,
when its download failed (the host tries again) or when there's no download of it for that kind of machine, and **Not
available here** when its download or its installed files didn't match what was pinned: your admin sees why under Site
Administration → Agents. It runs Work turns only: Plan is greyed out in the task box, the agent editor lists it under
**From the ACP list** with its effort **Not available**, and pipeline nodes can't run on it. Anorak knows no sign-out
command for it: **Reconnect** runs its sign-in again, to switch to another account or provider.

You can also sign in from the [terminal](/terminal/) by running `claude`, `codex`, `opencode auth login` or `agy acp --login` once. The host checks
every person's sign-ins every two minutes, so it notices within that time.

The tool keeps its sign-in on the host, as it would on your own computer. On the built-in host that's your
account's home folder: `~/.claude` for Claude Code, `~/.codex` for Codex, `~/.local/share/opencode` for OpenCode and
`~/.gemini` for Gemini CLI and `~/.gemini/antigravity-cli` for Antigravity. If your login shell sets
`CLAUDE_CONFIG_DIR`, `CODEX_HOME` or `GEMINI_CLI_HOME`, the install script records where they point when it runs, and your agents use
that; after changing them, run `install.sh` again. On another host, the sign-ins are in the home folder of the OS user
that host runs your agents as, which goes when the host removes your sandbox. Every engine works this way: it signs
in through its own program and keeps its login, settings and history in that home folder, never one the host's own
account has. Anorak's server never gets your tokens. It keeps only whether you're connected, the
kind of sign-in, the plan's name, and when it was checked.

### What OpenCode may do

Anorak gives OpenCode its own settings on top of yours, so it works like the other engines:

- It reads and searches files without asking, but asks before it reads a `.env` file (`.env.example` files it reads
  without asking), and asks before it edits a file, runs a command or uses the web. You
  answer in the task, as you do for Claude and Codex.
- A planning or review turn only reads; a pipeline node uses only Anorak's tools.
- A repository's own OpenCode settings (`opencode.json`, its `.opencode` folder, plugins and MCP servers) are ignored,
  as they could run before you're asked. Its `AGENTS.md` (or `CLAUDE.md`) still reaches OpenCode.
- Its own plugins, MCP servers and "Always allow" answers don't apply in Anorak, and nothing in your own OpenCode
  settings can loosen these rules.
- Its Claude Agent provider is off: use Anorak's Claude engine instead.
- Once you're signed in to OpenCode, its free models are on the list too, as in OpenCode itself. They need no account
  of their own: OpenCode limits them per internet address, so everyone on the same agent host shares that limit, and
  some use what you send to improve the model ([OpenCode's Zen page](https://opencode.ai/docs/zen/) says which). For
  your own limit and terms, pick a model of a provider you signed in to. An agent on a model server never uses them.
  They don't run [pipeline nodes](/pipelines/nodes/): they answer only requests that carry OpenCode's own tools, and a
  node gets only Anorak's. Give a node a model of a provider you signed in to, or a model server.

### What Gemini CLI may do

Gemini CLI is for **Gemini Code Assist Standard or Enterprise** and **Code Assist for GitHub**, signed in with your
Google account. Personal Google accounts, free or with Google AI Pro or Ultra, use
[Antigravity](#what-antigravity-may-do) instead.

Anorak runs Gemini CLI with settings of its own, so it works like the other engines:

- It reads and searches files without asking, and runs commands Gemini CLI itself counts as read-only, such as `ls` or
  `cat` in the repository, without asking too. It asks before it edits or writes a file, runs any other command or uses
  the web. You answer in the task, as you do for Claude and Codex.
- A planning or review turn only reads, apart from Gemini CLI's own plan file; a pipeline node uses only Anorak's tools.
- A repository's own Gemini CLI hooks, MCP servers, tool discovery command and extensions are off. A repository with a
  `.gemini/.env` file, which could change how Gemini CLI runs, isn't run at all: its turns
  [fail, naming the file](#when-an-agent-doesnt-start), until the file goes. Its
  `GEMINI.md` and `AGENTS.md` still reach Gemini CLI.
- "Always allow" and YOLO mode are off, and nothing in your own Gemini CLI settings can loosen these rules.
- **Disconnect** removes Gemini CLI's sign-in files from the host, as its own sign-out does.

The host needs Anorak's settings for Gemini CLI: its admin runs `anorak agent-runner gemini-setup` once, as root. It
writes `/etc/gemini-cli/settings.json` (on macOS `/Library/Application Support/GeminiCli/settings.json`), which
applies to every Gemini CLI on that machine, including the account's own use of it outside Anorak.

### What Antigravity may do

Antigravity (Google's Antigravity CLI, `agy`) is for **everyone with a personal Google account**: free, Google AI Pro
or Google AI Ultra. Gemini Code Assist organisations use [Gemini CLI](#what-gemini-cli-may-do).

Anorak runs Antigravity with settings of its own for each turn, so it works like the other engines:

- It reads files in the repository and searches Google without asking. It asks before it runs any command (even `ls`),
  edits or writes a file, reads a file outside the repository, or uses an MCP server other than Anorak's. You answer
  in the task, as you do for Claude and Codex. Antigravity offers no "Always allow".
- A planning or review turn only reads files, by their path; a pipeline node uses only Anorak's tools.
- A repository with Antigravity hooks, plugins or MCP servers of its own (`.agents/hooks.json`, `.agents/plugins`,
  `.agents/plugins.json`, `.agents/mcp_config.json`, or the same under `.agent/`) isn't run at all: Antigravity would
  run them before anyone is asked, and has no way to turn them off. Its turns
  [fail, naming the file](#when-an-agent-doesnt-start), until the file goes; pick another agent for that repository meanwhile. A repository's own Antigravity settings are ignored. Its
  `GEMINI.md`, `AGENTS.md`, rules and skills still reach Antigravity.
- Your own Antigravity settings can't loosen these rules. If your own Antigravity MCP servers include one named
  `anorak`, rename it: its name is taken by Anorak's tools.
- Antigravity's own updates are off, also in the host's terminal: a newer one comes with the Anorak upgrade that was
  checked with it. When the install script put it in place (`--antigravity`), running the script again puts back the
  checked release if it moved; when the host installed it on **Connect**, the host checks its files before every
  start and installs it again on the next **Connect** if they changed. A newer version than the one Anorak was checked with
  (1.5.27) runs build turns, and its planning, review and pipeline turns, effort and picking up a turn after a restart wait until Anorak is checked with it.

Antigravity needs a processor with PCLMUL. Most do, but a virtual machine whose CPU type doesn't pass it on (for
example QEMU's default on Proxmox) can't run it: the host then shows that its processor can't run Antigravity, and
the machine's admin changes the VM's CPU type, for example to `host`.

## Agents from the ACP list

The [ACP list](https://agentclientprotocol.com) is the official list of coding agents that speak the Agent Client
Protocol, the language Anorak already uses for OpenCode, Gemini CLI and Antigravity: goose, Qwen Code, Mistral Vibe
and many more. A site admin can allow agents from it, and agent hosts then run them like any other engine, in each
person's own private space on the host, with the same approval questions.

### Allow one

1. Open **Site Administration → Agents**. The box **Agents from the ACP list** shows the agents allowed so far.
   Site admins also find **Add from the ACP list** under **Settings → AI → Agents**, next to their engines.
2. Click **Add from the ACP list** and pick an agent. Anorak's own engines show as **Built in** and can't be added a
   second time: their **Connect** opens their row in **Settings → AI → Agents** (and their sign-in, when only one of
   your hosts runs them), or says that none of your hosts runs them yet.
3. Read who makes it, its license, the version (Anorak pins it: hosts install this one and only this one), where its
   files come from and their checksum, a fingerprint that tells whether a host got the right file. When the list gives
   no checksum for a download, paste one from its makers' release page: it's pinned and checked the same way, but it's
   only as good as the page you copy it from. A kind of machine left without a checksum doesn't get the agent. An agent
   that comes as an npm or Python (PyPI) package has no checksum on the list: the check works out every package it
   needs, its own and everything it pulls in, and writes down each one's checksum from npm or PyPI; Anorak also checks
   the agent's own package against the registry. Hosts install exactly that set and never run a package's own install
   steps, so an agent whose packages run one, or can't all be pinned, can't be added.
4. Click **Check on** a host. The check runs as you, so it needs a host that takes agents from the list (see below)
   and has an account for you: the host downloads the agent, compares the checksum, starts it and asks it to answer in
   ACP, then removes it again.
5. Type **How people sign in**: the agent's own sign-in command, such as `goose configure`. When the agent names one
   in its answer, it's filled in. People run it on the sign-in terminal, as for Claude and Codex. It's needed: the
   agent's program isn't on the Terminal's path, so its row's **Connect** is how people sign in.
6. Set **Starts in**: the session mode every turn starts in. Pick the one that asks before the agent acts (goose's
   `approve`, for example), so people get an approval card; the check lists the agent's modes when it shows them before
   a sign-in, else type the one its docs give. Left empty, the agent keeps its own default, and some act without asking.
7. Tick that the agent's terms let each person use their own account through Anorak, and click **Allow**.

What Anorak hasn't checked for an agent from the list is greyed out wherever people pick it: planning, reviews,
pipeline agent nodes, reasoning effort and carrying on after a host restart. They run Work turns, with a model of
their choice, Anorak's tools and approval questions. Anorak passes on every approval question the agent asks, but it
can't make an agent it hasn't checked ask before everything it does: that's what **Starts in** is for. The box shows the
mode under the agent, and **Update** keeps it.

### On each host

A host takes agents from the list only when whoever set it up says so in its settings file: the built-in host does
from the install, and [another host](#add-another-agent-host) needs `"acp_agents": true`. For npm and PyPI agents
Anorak brings its own Node.js (26 LTS) and uv, pinned and checked the same way, so the host needs neither; there's no
Node.js for Linux with musl (like Alpine), so npm agents don't run there. A host installs an agent as
soon as an admin allows it, checks the download against its checksum, and checks every installed file again before
each start, so an agent that changed its own files is stopped. It never updates one by itself. Such a host also
installs Antigravity, the same way, the first time someone connects it there, unless its settings file already names an
Antigravity program.

The box shows, for each agent, how many hosts have it installed. **Hosts** opens its state on each host:
**Installed**, **Not installed** (still downloading, the download failed and the host tries again, or the list has no
file for that kind of machine), **Blocked** (the download or the installed files didn't match: nothing ran; **Try
again** has every host download it afresh) or **Doesn't take agents from the list**.

When the list shows a newer version, the box says so, and **Update** checks it on a host and pins it once the check
passes; until then nothing changes. **Edit** changes its sign-in command and **Starts in**: every host installs it
again, since its install keeps what it signs in with. **Remove** takes the agent away: hosts delete its files once no
task runs it.

## Model servers

A **model server** is a program that runs AI models on a machine you own, like Ollama on a PC at home. Instead of (or
as well as) signing in, you can give Anorak a model server's address on an agent host. Claude, Codex and OpenCode can
then use that server's own models.

### Add one

1. In **Settings → AI → Agents**, under **Model servers on** your host, click **Add a model server**.
2. Type its **Address**, starting with `http://` or `https://`, like `http://192.168.1.20:11434`. Leave out `/v1`:
   Anorak adds what each engine needs. Give it a **Name** if you like (it's shown in your lists; without one it's named
   after the address), and an **API key** only if the server asks for one.
3. Click **Check**, or **Save**, which checks first. When it answers, Anorak ticks the engines it found work with it
   under **Which agents use it**; untick one to keep it off this server.
4. Click **Save**. The server's row then shows how many models it lists, which engines use it and when it last
   answered, and the engines it serves show **Connected**, even without a sign-in. An engine connected only through a
   server says so (**Model server · home-ollama · not signed in**) and offers **Sign in too**.

Your agents can then run on its models (see [Run your agents on a server](#run-your-agents-on-a-server)). A server is
yours: you can have up to 8 on each host, and nobody else on the host sees or uses them. **Edit** opens the same form (leave the
key empty to keep the one you gave); **Remove** asks first.

The address is seen **from the agent host**, not from your browser:

- `localhost` (or `127.0.0.1`) is the agent host itself, not your computer.
- Addresses on your home network work, like `192.168.x.x` or `10.x.x.x`, as do names the host can look up.
- `169.254.x.x` (where cloud machines keep their metadata), `0.0.0.0` and multicast addresses are refused.
- `http://` sends your prompts and the key unencrypted: fine inside your home network, use `https://` across the
  internet. An `https://` server needs a certificate the agent host trusts.

### The check

The check runs on the agent host, as you, from the same private space your agents use, so "it answers" means your
agents can reach it too. It asks the server for its list of models (`GET /v1/models`), then sends each kind of
connection the engines speak a one-word request: Anthropic's (`/v1/messages`) for Claude, OpenAI's Responses
(`/v1/responses`) for Codex and OpenAI's chat (`/v1/chat/completions`) for OpenCode. An engine is ticked only when its
own kind answered. A model that has to load first may take up to a minute and a half.

What the check can say:

| Result | What it means | What to try |
| --- | --- | --- |
| **Answered** | It listed its models; the ticked engines worked. | Nothing. An engine it couldn't tick is named, with the kind of connection it needs. |
| **No answer** | Nothing answered at that address from the host. | Is the server on, and is that its address? Ollama listens only on its own machine until started with `OLLAMA_HOST=0.0.0.0`. A firewall may block the port. |
| **Key refused** | The server answered but said the API key is wrong. | Type the key again; the old one stays until you save. |
| **That isn't a web server** | Something answered, but not over HTTP. | Check the port, and whether the server wants `https://`. |
| **The server sent the check elsewhere** | It answered with a redirect, which the check never follows. | Use the address it redirects to. |
| **The certificate wasn't accepted** | The host doesn't trust the `https://` certificate, or it's for another name. | Use `http://` at home, or a certificate the host trusts. |
| **That doesn't look like a model server** | It answered, but not with a list of models. | Check the address and port. |
| **That address isn't allowed** | The address, or one its name points to, is one of the refused ones above. | Use the server's own address. |

**Save anyway** keeps a server that doesn't answer right now, like a PC that sleeps: its row shows **Doesn't answer**
until it does. Anorak checks each server again every few minutes, and when you open the page, by asking for its model
list only (never making a model generate).

### Which engines

| Engine | What the server must offer | Servers that do |
| --- | --- | --- |
| Claude | Anthropic's Messages API | Ollama 0.14 or later, LM Studio, llama.cpp, vLLM |
| Codex | OpenAI's Responses API | Ollama, LM Studio, vLLM |
| OpenCode | OpenAI's chat API | Ollama, LM Studio, llama.cpp, vLLM, most others |

Gemini CLI, Antigravity and Copilot can't use a model server in Anorak yet.

### Run your agents on a server

Every model picker lists a server's own models under the server's name, below the engine's own models (which are under
**<engine> sign-in**): **Your agents** and **+ Add** in Settings, a task's agent picker, and the **Model** of a pipeline's
agent or prompt node. Your own servers are marked **Yours**. A server that didn't answer its last check keeps its models
in the list, greyed out with **Doesn't answer · checked** and when, and they can't be picked until it answers again.

![Your agents with model servers: an agent's Model picker lists the Claude sign-in's models, then home-ollama's, then workshop-gpu's, greyed out while it doesn't answer](../../assets/settings-agents-model-server.png)

- An agent on a server's model takes no effort: the server runs the model as it is set up there.
- The agent names the server, not its address: it runs on whichever agent host the task runs on that has a server of
  yours with that name, and can't run on a host without one.
- An agent on a model server has a small green dot on its engine's letter, in your agent lists and pickers, so you can
  tell it from the same engine's signed-in agents.
- The composer's agent chip shows the agent with its model and server, like **Local coder** *qwen3-coder:30b ·
  home-ollama*, and each reply in the chat is marked **Claude · qwen3-coder:30b · home-ollama**, so you can see it came
  from your own model.
- In a pipeline, an agent or prompt node takes `model-server: home-ollama` beside its `engine` and `model`
  (`model-server-source: own` is the default).
- Turns on a server run side by side, as many as the agent host has slots for: the server queues the requests itself.
  (A sign-in of OpenCode, Gemini CLI, Antigravity or an agent from the ACP list runs one turn at a time per person; Claude and Codex run side by side.)
- Anorak's background work for a turn uses the engine's sign-in, not your server: a long conversation's summary is left
  out on a server turn (the oldest messages are cut instead), the memory review after a turn runs only if you're also
  signed in to that engine on the host, and task titles come from the first line of your instruction when you aren't.

### When a server can't run a turn

When you start a task, send a message, approve a plan or resume, and the agent's server isn't set up on the task's
agent host or didn't answer its last check, the turn runs on your **next Coding agent** that can run there now instead,
and the chat says so: "home-ollama isn't answering, so this turn runs on your next agent, Claude · Sonnet 5.5." The
task then runs as that agent until you pick another.

- The next agent is the first one after it in your **Coding agents** list (from the top when the agent isn't in the
  list) that is signed in or on a server that answers, and isn't on the same server.
- When none can run, the turn stays on the agent: for a server that isn't set up there it waits, and Home says
  **Paused: its model server for Claude isn't set up on the agent host** until you add it; for one that didn't answer
  it runs anyway, in case the server is back.
- A new task on an agent whose server isn't set up on the repository's host, with no other agent to run on, is refused
  with a link to Settings.

When a server stops answering in the middle of a planning or working turn, that turn moves to your next Coding agent
the same way, at once, and the chat shows **home-ollama stopped answering.** This turn moved to your next agent, Claude ·
Sonnet 5.5. A card that was waiting for your answer closes; the next agent asks again if it needs to.

- What the turn did so far stays: its messages and tool calls in the chat, and its changes in the task's folder. The
  next agent starts its own session, reads the conversation, sees those changes and carries on with the same
  instruction.
- Each agent gets one try: if the next agent's server stops answering too, the turn moves on down the list, never back
  to an agent it already tried. Every turn you start (a message, a plan approval or **Resume**) gives each agent a try
  again.
- When no other agent can run, the turn fails with "home-ollama stopped answering, and none of your other agents can
  run here now", and **Resume** runs it again on the same agent.
- Review and fix turns don't move: they fail ("home-ollama stopped answering") and **Resume** runs them again.

### Setting up the server

- **Ollama**: by default it listens only on its own machine. Start it with `OLLAMA_HOST=0.0.0.0 ollama serve` (or set
  `OLLAMA_HOST=0.0.0.0` in its service settings), then pull a model, like `ollama pull qwen3-coder:30b`. Address:
  `http://<that machine>:11434`.
- **LM Studio**: in its Developer tab, start the server and turn on **Serve on Local Network**. Address:
  `http://<that machine>:1234`.
- **llama.cpp**: `llama-server -m model.gguf --host 0.0.0.0 --port 8080`. Address: `http://<that machine>:8080`.
- **vLLM**: `vllm serve <model> --host 0.0.0.0 --api-key <a key you make up>`, and give Anorak the same key. Address:
  `http://<that machine>:8000`.

A server reachable from the internet should always ask for a key.

### What reaches what

- **The agent host calls the server, as you**, from your private space there; the Anorak server never connects to
  it. Your agents run on it the same way.
- **The key** is kept locked (encrypted) on the Anorak server and never shown again, not even to you. It goes only to
  the agent host, for the checks and turns that use your server, and reaches the engine in its environment, never in a
  file Anorak writes or in the repository. Your own agents run as you, so they could read it.
- **The server sees everything a turn sends it**: your instructions, the code the agent reads and the commands'
  output.
- **The address rules protect the check only.** The check looks the name up once, refuses it if any of its addresses
  is a refused one, and connects only to those addresses, so a name that changes its answer can't point it anywhere
  else. Your agents themselves can reach any address from your private space.
- **Claude** runs on a server with its own settings folder, `~/.claude-model-servers`, which no sign-in writes to, so
  Claude Code finds no Claude subscription sign-in to send to the server. This was checked with Claude Code 2.1.332 and
  made-up sign-in files; the check with a real sign-in is still to run. Your `~/.claude/settings.json` doesn't apply on
  those turns. **Codex** uses a provider of its own that needs no OpenAI sign-in, and **OpenCode** a provider entry
  of its own.

### Small models

Small models can struggle with big tasks. A model that fits on a home PC may lose track of long plans, many files or
careful tool use. Try it on a small task first, and keep a bigger model in your agents as a fallback.

### Your host admin's server

Whoever manages an agent host can give everyone on it one model server, with no setup on their part: a site admin for
the instance's hosts (**Site Administration → Agents**, then the host), an organization's owners for its hosts and a
repository's admins for its host (the host's page under **Settings**). A person's own host has none.

![The host page's Model server for everyone on this host card: the server's row, used by 3 of 4 people, with Edit and Remove, and the warning about its key](../../assets/admin-agent-host-model-server.png)

- **Setting it up.** On the host's page, **Model server for everyone on this host** has **Add a model server**, the
  same form as in Settings (address, optional key, check, which agents). The check runs on the host as the host's own
  account, not as any one person. A host has one such server. Its row then says how many of the host's people use it
  (**used by 3 of 4 people**). **Edit** opens the form again; **Remove** asks first and says how many people's agents
  lose its models: those agents move to each person's next agent on their next turn.
- **The key.** The card says it plainly: the API key goes to everyone's agents on this host, and an agent runs as the
  person who started it, so a person's agent could read it. Use a key meant for sharing, or a server that needs none.
- **What everyone sees.** In **Settings → AI → Agents**, it's under **Model servers on** the host after your own,
  marked **From your admin**, "set up by the host's admin for everyone on" the host, with a **Use for my agents**
  switch, on until you turn it off. While it's on, its models are in your pickers under its name, marked **From your
  admin**, after your own servers, and the engines it serves count as Connected. Your own server and the admin's may
  share a name: each agent names which one it uses, and never runs on the other.

  ![Settings → AI → Agents with the admin's server under the host's model servers: From your admin, and the Use for my agents switch](../../assets/settings-agents-admin-model-server.png)

- **Turning it off** takes its models out of your pickers, keeps your agents on it from running there (they move to
  your next agent), and keeps its key out of your turns.
- **What reaches what.** The admin's server sees the prompts of everyone who left it on: their instructions, the code
  their agents read and the commands' output. Turns call it from the host as each person, as their own servers are; the
  key is kept locked like yours and goes to the host only for its checks and for the turns of people who left it on.
  As the check runs as the host's own account, a firewall that treats people differently may let the check through
  while someone's agent can't reach the server; their turn then moves to their next agent.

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
server, or whose connection needs reconnecting, fails at once and shows up in that person's Home
[Overview](/getting-started/#overview) under **Needs your connection**, with **Connect**. See [servers that sign each person in](/pipelines/mcp-tools/#servers-that-sign-each-person-in).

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
  each Work turn that changes the task's branch (see [reviewers](/ai-workspace/changes/#reviewers)). An agent on an
  [agent from the ACP list](#agents-from-the-acp-list) can't review: **+ Add** doesn't offer it here, and one already
  in the list shows **Can't review** and is skipped, with the reason in the task, until you take it out.

Your reviewers can also review other people's pull requests: when you turn on
[pull request reviews](/ai-workspace/pull-request-reviews/) in a repository you admin, the reviewers you tick there
review every new pull request, on your login.

**+ Add** under a list offers your agents first, then every model of each engine you're signed in to on a host that
still accepts that sign-in, then each of your [model servers](#model-servers)' models while it answers. A model becomes
a new agent named after it, marked **New** until you save. The arrows move
an agent up or down, and **✕** takes it out of the list.

Under **Agent details**, every agent you have shows as a chip with where it's used: **Default**, **Coding**,
**Reviewer**, or **In no list** (it stays until you delete it). Click a chip, or an agent in a list, to edit it below:

- **Name**, unique among your agents.
- **Engine**, **Model** and **Effort**, picked from what your agent hosts offer, so a model shows up once a host has it.
  **Model** lists the engine's own models, then each of your model servers' models under the server's name; a server's
  model takes no effort.
- **Instructions**, up to 8,000 characters. They're added after Anorak's own rules for each turn; the repository's
  AGENTS.md and your memory still apply. Anyone who can read a task can see the instructions of the agents it runs
  as, as they see your messages.

The editor also says which lists the agent is in. **Duplicate** copies an agent, for example to give a second reviewer
on the same model its own instructions, such as one that looks only at security.

Until you add your own, each engine you're signed in to, on a host that still accepts that sign-in, gives you one
agent named after it ("Claude", "Codex"), with its default model and no instructions, in **Coding agents**; an engine
you reach only through a model server gives you one on that server's first model, named after the model. Deleting all
your agents brings these back.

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
When you aren't signed in to the repository's coding agent's engine on its agent host (or its model server there
doesn't answer), or the host doesn't have that engine, the task starts on your first coding agent that can run there,
and so does a task started through the API without an agent. Its reviewers are the repository's own, else your Reviewers.

Deleting an agent never breaks a repository default. A deleted coding agent falls back to your default, and the row
says so until you pick its coding agent again. A deleted reviewer leaves the repository's list, and a list left empty
goes back to your Reviewers, with a note on the row until you pick its reviewers again.

## A repository's agent host and folders

A repository admin sets these under the repository's **Settings → Agents → Host** (**Agents** opens in the menu on the
left, and only repository admins see **Host** there):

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

Agent hosts get [pull request reviews](/ai-workspace/pull-request-reviews/) (`ext:pull-reviews`) with their next
upgrade, on Linux, macOS and Windows (WSL2) alike. Until then a pull request in a repository on an older host shows
"No review: this repository's agent host needs an update.", and its review requests wait and start once the host is
upgraded. The host's tasks keep working as before.

### Tasks that change several repositories

Tasks that change several repositories aren't turned on yet. When they are, they need the task's agent host at the
server's own version or newer: Home names that version when a host is too old. The host keeps each extra repository
in a folder inside the task's, `.anorak-repos/<owner>/<name>`, and needs **A worktree per task**: a task in **One
project folder** mode can't change other repositories.

Work an agent left unsaved in one of those folders stays with that repository: before the host removes the folder, it
keeps the work in that repository's own copy on the host, and it reaches the server with that repository's saved work,
never with the task's own repository. If a folder can't be kept, the host leaves it and the task's folder for its admin
(`recovery_required`, naming the repository).

## Add another agent host

You can run agents on another Linux machine, for example one with more CPU. These steps are for Linux: on macOS and
Windows (WSL2), the install sets up the built-in agent host. Setting one up is a job for whoever runs that machine, as
root:

1. **Get the binary.** Download `anorak-<version>-linux-amd64` (or `-arm64`) of the release your server runs, check
   it against that release's `SHA256SUMS`, and install it as `/usr/local/bin/anorak`: the agent host is part of it.
   Install tmux 3.2 or later for terminals, and Claude Code, Codex, OpenCode, Gemini CLI or Antigravity.
2. **Make an OS user for each person** the host runs agents for, with no group but its own, and a folder
   `<root>/<user>` that it owns, mode 0700, under a root folder of your choice such as `/srv/anorak-sandboxes`.
3. **Write the sandbox config** at `/etc/anorak/agent-runner-sandbox.json`. Root must own it and its folder, and
   nobody else may write them. It maps each person's Anorak user ID (the ID column of **Site Administration → User
   Accounts**) to their OS user, and names the root folder and the programs:

   ```json
   {"users": {"2": "anorak-alex"}, "root": "/srv/anorak-sandboxes", "engines": {"claude": "/usr/local/bin/claude"}, "path": "/usr/local/bin:/usr/bin:/bin", "tmux": "/usr/bin/tmux", "previews": true}
   ```

   `engines` names each engine's program by the engine: `claude`, `codex`, `opencode`, `gemini` or `antigravity`. OpenCode must be 2.5.0 or
   later; its installer puts it in the home of the user that runs it, so install it somewhere every person can run,
   for example `curl -fsSL https://opencode.ai/v2/install | HOME=/opt/opencode bash -s -- --version 2.5.0 --no-modify-path`
   gives `/opt/opencode/.opencode/bin/opencode`. Gemini CLI must be 0.73.0 or later and needs Node.js 20 or later on `path`: the
   machine's own, or Anorak's, which `anorak agent-runner node-setup --dir /opt/anorak-node` downloads, checks and
   keeps in `/opt/anorak-node/current/bin`. For
   example `npm install -g --prefix /opt/gemini @google/gemini-cli@0.73.0` gives `/opt/gemini/bin/gemini`; then run
   `anorak agent-runner gemini-setup` as root, which writes Anorak's settings for every Gemini CLI on the machine.
   Antigravity must be 1.5.27 or later: download `agy_cli_linux_x64.tar.gz` (or `_arm64`) of its
   [release 1.5.27](https://github.com/google-antigravity/antigravity-cli/releases/tag/1.5.27), check it against the
   SHA-512 below, and install the `antigravity` file it holds as, for example, `/opt/antigravity/agy`: x64
   `10e4b681c388e020d56f25e07c1838d5dee2a23a57b2cd36bc354c02a58d212b6cbc3b0b7e713c8acd697ac1e74317abbd60aeebb6351ae21c3a158c7ecef8be`,
   arm64 `a3fd0c0844122e9c49471dca97064a34767291243466465be87ade0a258c2f3f36b206b3d0b3c4d281464a8541f56f8675c179952bb258b75d018b95e4d2bf23`.
   Or leave `antigravity` out of `engines` and set `"acp_agents": true` (below): the host then installs Antigravity
   1.5.27 itself the first time someone connects it, once for everyone on the machine.

   Agents a site admin allows from the ACP list run only on a host whose config also says `"acp_agents": true`. The
   host downloads and installs them in `acp-agents` next to its `.anorak-runner.json` (step 5), or the folder
   `acp_agents_dir` names in that file. Every person's account runs them from there, so every folder on the way needs
   `o+x`; when the host runs from a private folder, set `acp_agents_dir` to one such as `/var/lib/anorak-agents`, owned
   by the host's account. Until the people's accounts can reach it, the host installs none and its log says why.

   `"previews": true` lets the host run tasks' apps for the [Preview](#preview-on-an-agent-host); leave it out and
   tasks on this host have none.

4. **Let the host start the sandbox as each person**, with a sudo rule for the account the host runs as (here
   `anorak-runner`):

   ```
   anorak-runner ALL=(anorak-alex) NOPASSWD: /usr/local/bin/anorak agent-runner sandbox *
   ```

5. **Register it.** In Anorak, pick where it belongs, which decides which repositories may use it:
   - **Site Administration → Agents**, for any repository on the instance
   - an organization's **Settings → Agent hosts**, for that organization's repositories
   - a repository's **Settings → Agents → Host**, for that repository only

   Click **Create registration token**. The page shows the command, `anorak agent-runner register --url … --token …`,
   with a token that works once and for one hour. Run it as the host's account, in the folder the host will run from:
   it writes the host's credentials to `.anorak-runner.json` there.

   ![The instance's agent hosts, and Register an agent host with its Create registration token button](../../assets/admin-agent-hosts.png)

6. **Run it** with `anorak agent-runner run`, as the host's account, from the same folder. Keep it running as a
   systemd service, as the built-in host's `anorak-agent-host.service` does.
7. Pick the new host for your repositories under their **Settings → Agents → Host**.

The host shows **Online** once it reports in, and the people its config maps under **People**. The
[agents spec](https://github.com/greywolflabs/Anorak/blob/main/docs/anorak/agents.md#the-sandbox) describes the
rest of the sandbox config.

## A task's next message continues its agent's session

A task's next message continues the agent's own session, Claude Code's session, Codex's thread or OpenCode's session,
instead of starting the agent again with the task's conversation so far. So the agent still has what it read and did,
and a long chat usually costs far less: in our measurements of a task of 20 messages, about two thirds less with Claude
Code on Sonnet, and with Codex and OpenCode well under half the new input. It depends on the model and how big the
session gets: long tasks on Haiku cost more (see [How long a session lasts](#how-long-a-session-lasts)). It's on for
every agent host, people's own containers on a multi-user install included, and for Claude Code, Codex and OpenCode
(version 2.5.0, the one Anorak installs). Agents of the other engines, and those an admin added from the ACP list, start
again with every message.

### Turn it off

Open the host's page and click the switch under **Kept sessions**. The switch isn't on the list of hosts: a site admin
opens **Site Administration → Agents** and clicks the host's name under **Instance agent hosts**, such as **Built-in**,
or for a person's container its **Last online** time under **People's agent hosts**; an organization's owners and a
repository's admins open the host's page under **Settings**, for their hosts. It's for everyone on the host, from
its next message, with no restart: a message already running finishes as it started. Click it again to turn it back
on. With it off, every message starts the agent again with the conversation so far.

Scripts and agents can do the same through the REST API, as the same people: each host that
`GET /api/v1/admin/agents/hosts` (or an organization's or repository's `agents/hosts`) lists says under
`keep_sessions` whether it keeps sessions from its next message (`on`), what decides it (`source`: the `switch`, the
host's own `file`, or `older_host`), the switch as the page shows it and what the file says. `PUT
.../agents/hosts/<id>/keep-sessions` with `{"on": false}` or `{"on": true}` turns the switch off or on.

![The host page's Kept sessions card: the switch Continue each task's agent session, and what it does](../../assets/admin-agent-host-kept-sessions.png)

Whoever runs the host's machine can also decide it in the host's own file (not in a person's container, whose file
Anorak writes each time it starts), which then wins over the switch:
`"keep_sessions": false` turns it off and `"keep_sessions": true` on, read when the host starts. While the file
decides, the card says so; take the line out and restart the host to use the switch again. An
[agent host you added](#add-another-agent-host) on an older version than the server ignores the switch and keeps
sessions only if its own file turns them on; its card says so until you update it.

| Host | Its file | Restart it with |
|---|---|---|
| The built-in host on Linux, and on Windows inside Ubuntu (WSL2) | `/var/lib/anorak/agent-host/runner.json` | `sudo systemctl restart anorak-agent-host` |
| The built-in host on a Mac | `/var/lib/anorak/agent-host/runner.json` | `sudo launchctl kickstart -k system/sh.anorak.agent-host` |
| [Another agent host](#add-another-agent-host) | `.anorak-runner.json` in the folder the host runs from | however you run it, such as its systemd service |

The built-in host's file belongs to the account Anorak runs as, which edits it without `sudo`, and an upgrade keeps it.

### What is kept, and where

Next to the built-in host's file, `runner.json.spool/workspace-records` holds the host's note of each folder's kept
session. The folders themselves are in that account's `~/.anorak`, and the agent's own files of a session in its home
too, as with the switch off: `~/.claude/projects` for Claude Code, `~/.codex/sessions` for Codex and
`~/.local/share/opencode` for OpenCode, on every system.

A multi-user install keeps a person's session in their own container's files, both Anorak's note of it and the
agent's own, so it carries on after the container restarts, such as after an upgrade of Anorak. After **Delete
files**, or once the host was removed and the person signed in again, the next message starts a new session, as it
does when the agent's own files of the session are gone.

### When a message starts a new session

A message continues the session when it comes from the same person as the one before, runs on the same host, in the
same folder and with the same engine again, and nothing happened in the task since that Anorak can't tell the session in
words. The rules Anorak gives the agent that can change from one message to the next, such as naming the task, its
branch, the issues linked to it or commits not pushed yet, come with every message, and one a message leaves out no
longer applies, so they don't start the session over. Otherwise it starts a new session with the conversation so far,
as with the switch off:

- after a takeover, or after a turn that failed or was stopped
- when planning turns to building, since each has its own folder
- when the folder was made again or brought to another commit
- when what holds for the whole session changed, such as the agent's own instructions after someone edited them
- with Codex, when the message offers the agent a tool its session wasn't given, such as one a setting changed since:
  Codex keeps the tools a session started with
- after a long pause, when the session has grown big: the engine keeps what a session has read ready for a while after
  its last request, Claude Code an hour or five minutes depending on how it caches for the account, Codex about two
  hours (measured: still ready after two hours, gone after four), so Anorak counts two hours for it. With OpenCode it depends on the model's provider (Anthropic's keep five minutes),
  so Anorak counts five minutes whatever the model; one session on OpenCode's free default model was still ready after 65
  minutes when measured. Anorak's time is a safe guess: once the engine no longer keeps the session ready, continuing
  means paying to load all of it again, which for a big session costs more than starting new (5 times as much for a session of about 160,000 tokens, measured with Claude Code
  and Sonnet). So once Anorak's time has passed, a session over 45,000 tokens starts new and a smaller one continues. The
  new session gets the conversation so far, but not everything the agent read, so it may read a file again
- after the engine shortened the session by itself: when a session nears the most the model can hold (with Claude
  Code about 967,000 tokens of a million; Codex has its own limit per model), the engine replaces what came before
  with a summary and goes on. The summary may leave out what Anorak told the agent, such as your memory, so the next
  message starts a new session that gets your memory and the conversation so far again, as with the switch off. The
  message that was running when it happened finishes on the summary
- when the engine can't continue the session, such as one it no longer keeps: when it starts, Claude Code deletes the
  sessions it hasn't written to for 30 days (its `cleanupPeriodDays` setting on the host), and Codex can't continue a
  thread whose file is gone from its home folder on the host, nor OpenCode a session gone from `~/.local/share/opencode`
  there. The message then starts a new session right away,
  without an error

### What the task page says

The task page says it under the message box, after the context figure, for the latest message: **Continued its
session**, or **New session** with the first reason, such as **New session · after a long pause**. A planning or
building's first message says **New session** alone. When the engine shortened the session, it also says **Shortened
its session**. Point at it to see every reason. The **Context used** card in the side column says the same first in
**This task**, for each message, with every reason in words and the size the session was shortened at, and marks the
other tasks and linked issues a continued session already had as **in the session**. With the switch off, only
**Shortened its session** shows (see [Long tasks](/ai-workspace/#long-tasks)). The host's log also says for each
message whether it continued, and when it didn't, why.

![A task whose latest message continued its session and then shortened it: under the message box, the context figure, then Continued its session · Shortened its session, and the Context used card with both first in This task, the second at 967k tokens](../../assets/kept-session-line.png)

### How long a session lasts

A long session has no size limit of Anorak's own. We measured two long Claude Code tasks of big file reads and
changes, with the switch off and on. At Sonnet's prices both cost less kept, though not at every size; on Haiku as
billed the kept task cost far more:

- with small changes on Sonnet, the whole task cost a third less kept, up to half of what the model can hold. The kept
  session also answered a question about a file it had read early on without reading it again
- with bigger changes of six to nine requests each on Haiku, priced at Sonnet's prices, the whole task cost nearly 40%
  less kept. But past about 280,000 tokens each such change cost more in the kept session than in a new one
- in both, we estimate from the measured tokens that starting the session over once, somewhere between 230,000 and
  330,000 tokens, and then continuing the new one would have made the whole task about a sixth cheaper still. The new
  session gets only the start of each file read earlier, so the agent may have to read files again
- on Haiku 5.5 as billed, the kept task cost almost four times the task with the switch off: Haiku's price per token
  rises once a request passes 100,000 tokens, and once a kept session is that big, every request in it is. So if a
  host's long tasks run on Haiku 5.5, [turn kept sessions off](#turn-it-off) on that host

So apart from the engine shortening it, a session's size doesn't end it. Besides the cases above, time limits how long
a session can be continued:

- a session over 45,000 tokens starts new once more time has passed since its last request than Anorak counts the engine
  keeps it ready (Claude Code an hour or five minutes, Codex two hours, and five minutes counted for OpenCode whatever its model), however often it was continued before that
- Claude Code keeps a session 30 days after it last wrote to it, unless its `cleanupPeriodDays` setting on the host
  says otherwise; Codex keeps a thread as long as its file stays in its home folder on the host (`~/.codex/sessions`)
- the task's folder must still be there: it goes when the task is deleted, or once the task has been completed and
  unchanged for 7 days

## When an agent doesn't start

When the agent host refuses to start a turn's agent, such as for a repository with Antigravity MCP servers of its own,
the chat says **The turn failed. The agent didn't start. The agent host says:** and the host's reason, in one line.
Only the person whose agent it is and site admins see that line, with e-mail addresses, what looks like a token, key or
account name, and paths outside the home folder hidden; everyone else reading the task sees **The turn failed** alone.
The host's admin finds the whole message in the host's log.

## When a workspace is blocked

An agent host leaves a folder alone when it can't safely use it: a copy of the repository whose records don't agree on
whose it is, a folder a crash left half changed, or another person's work sharing the same OS user. A turn that needs
that folder fails, and the chat says why in plain words: what the host found, and that sending the message again won't
help, since the host's admin has to check it on the machine. Whoever manages the host gets a link to the host's page
under the message. That is a site admin for the instance's hosts (**Site Administration → Agents**), an
organization's owners for its hosts, a repository's admins for its own host, and you for your own host in a
multi-user install. The other `workspace_*` failures say what to do yourself: send again, wait for a save, or keep
another task's work in your project folder first.

The host's page lists what needs its admin under **Needs its admin**: its entry ID, whose it is, the repository, the
folder, what it is and what clears it, as the host last reported (up to 50; the host's log names the rest).
Organization and repository admins see a person by name only while the host serves them and a repository by name only
while it is in the host's scope; only site admins see the host's own words about it, which can hold paths. A host
older than this list shows only how many there are, and its log names each one.

| Code | What it is | What clears it |
| --- | --- | --- |
| `unattributed` | A copy of the repository whose records don't agree on whose it is | `anorak agent-runner clear`: saves it as no one's, which only the repository's admins see, then removes it. The server takes it only from a host it gave work in that repository |
| `account_collision` | Another person's (or an older account's) folders use this OS user for the repository | Give the person an OS user of their own in the sandbox config to carry on there; the old folders and the entry stay until cleared, so keep the old account |
| `recovery_required` | A folder the host couldn't safely recover: a change cut short, or a program whose launcher was killed | `anorak agent-runner clear`: saves the folder as it stands, then removes it. In **A worktree per task** mode, a new task gets a folder of its own meanwhile |
| `quarantined` | A damaged folder the host moved aside as it was, or a folder waiting for one | `anorak agent-runner clear` on the moved-aside folder: saves every file in it, ignored ones too, and its Git data, then removes it. A folder waiting for one goes on once it's cleared |
| `too_many` | Used by more tasks, or holding more refs, than one save can hold | `anorak agent-runner clear`: saves it in one larger save, up to 65,536 tasks and refs, then removes it. Past that, report it |
| `spool_full` | No room in the host's spool to save the work on the server | Free disk space or raise `save_spool_max` in the runner's file; the host tries again by itself |
| `account_unavailable` | The OS user the folder belongs to is gone or now someone else's | Bring the account back; the host tries again by itself |
| `oversized` | The work is bigger than the server takes | Raise `SAVED_WORK_MAX_SIZE` or `SAVED_WORK_MAX_OBJECT_SIZE` under `[anorak.agents]` in the server's `app.ini`, then `anorak agent-runner clear` |
| `export_failed`, `artifact_missing`, `upload_failed` | Saving the work on the server failed | `anorak agent-runner clear`: saves it again, then removes it |

Never delete a blocked folder by hand: it can hold unsaved work, a task's history or a save under way.

### Clear a blocked folder

On the host, as the account `agent-runner run` runs as, list what is blocked. For your own agent host on a
multi-user install, that's any terminal you open in Anorak:

```sh
anorak agent-runner blockers
```

```
Left for the host's admin, as the runner listed it 4s ago:

3f2a9c1b7e04  recovery_required
  person 2 (anorak-alex), repository 7, build #41, generation 9
  Step: clear saves the folder as it stands to the server as Saved work, then removes it.
  Run: anorak agent-runner clear 3f2a9c1b7e04
```

Then clear it by its entry ID (the host page shows the same ID), or by its first 8 characters or more:

```sh
anorak agent-runner clear --wait 3f2a9c1b7e04
```

The running `agent-runner run` does the work, so a restart carries on where it was:

1. It waits until nothing of the folder runs: no turn or terminal, and no program of that OS user with its working
   directory, program, an open file or a mapped file in the folder. The status names the programs it waits for, so
   you can stop them.
2. It asks the server to save the folder, which needs a server that takes clears (this version or later).
3. It saves the folder the way a removed person's work is saved: the person finds it under the repository's
   [**Saved work**](/ai-workspace/changes/#saved-work), with the reason **Cleared on the host**. A folder left
   `recovery_required` is saved as it stands, and a moved-aside (`quarantined`) one file by file (see below). A copy
   nobody owns (`unattributed`) is saved as no one's: only the repository's admins see it, with no person named.
4. Only on the server's receipt for that save, and after checking a last time that nothing holds the folder open, does
   it remove the folder and the entry. Something found holding it open after the save starts the save over.

`agent-runner blockers` lists each clear and where it stands; `agent-runner clear --cancel <entry-id>` withdraws a
clear the runner hasn't started yet. A clear that ends as `failed` says why (such as a save blocked again); fix that and
clear it again. The checks see programs that hold the folder open while they look: a program of the same OS user
outside the host's control could still write to the folder while it is saved and exit unseen. As with every save,
nothing is removed without a saved copy of the folder as the save read it.

### Restore a cleared moved-aside folder

A folder the host moved aside is broken as a Git checkout, so clearing it saves its files instead, in one commit
under `refs/anorak/export/<generation>` of the bundle that **Download** gives:

- `files/` holds every file of the folder, ignored ones too and its own `.git`, with its executable bit and symlinks.
  A name Git won't keep in a commit, such as `.git`, `.gitmodules` or `.gitattributes`, has `~anorak~` in front, and a name that already started with `~anorak~` before one of those gets
  another; take one `~anorak~` off to get the name back.
- `admin/` holds the folder's own Git data as the host kept it, such as `index` and `HEAD.quarantined`, without its
  config and hooks.
- Its parents are the commit the folder was on, then a commit of the folder's staged changes, each only when the host
  still had it: with the first missing, the staged changes are the first parent. The save's manifest says which it
  holds, in that order (`roles` after `files`), and which are missing (`missing`).

To get the files back, in a clone of the repository:

```sh
git fetch ~/Downloads/myrepo-saved-12.bundle 'refs/anorak/export/*:refs/restored/*'
mkdir restored && git archive refs/restored/9 files | tar -x -C restored --strip-components=1
```

## Remove an agent host

Click **Remove** next to it. The host stops taking work and stops the turns it was running. It then saves its people's
unfinished work on the server, where each person finds it under the repository's [**Saved work**](/ai-workspace/changes/#saved-work), removes
what it holds, and goes. Queued turns wait for the repository's next host.

While a host is retiring, its page shows how far it has got. **Forget this host** deletes it at once instead: work it
hasn't saved yet is lost, and whatever is left on the machine is for its admin to clean up.

## Who uses agents

Two switches decide who runs agents at all:

- **Site Administration → Agents → Turn on agents** turns agents on or off for the whole instance.
- **Who uses agents** there is **Only the instance's owner** (what the install sets) or **Anyone who can write to a
  repository**.

The second setting decides who may use agents, but it doesn't give anyone a host: the built-in host only ever runs the
owner's agents. Someone else also needs a host whose sandbox config runs agents for them: see
[Using Anorak with a team](/install-and-upgrade/#using-anorak-with-a-team).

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
- Google's [Antigravity terms](https://antigravity.google/terms) allow running the unmodified Antigravity CLI through
  "a third-party user interface (e.g., via agent client protocol)", and forbid "sharing, pooling, or reselling
  individual entitlements across multiple users".

[Pull request reviews](/ai-workspace/pull-request-reviews/) run on the login of the person they run as, also for other
people's pull requests: the warning under **Reviews run as** in a repository's settings links here. Check that your
provider's terms allow that before you turn them on.
