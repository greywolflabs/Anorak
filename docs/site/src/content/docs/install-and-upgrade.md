---
title: Install and upgrade
description: Install Anorak on a Linux machine with its install script, invite people, upgrade, back up and restore.
---

Anorak installs with one script, on one Linux machine. Everything runs as your own account: the server, the
built-in agent host and your agents. The script makes no system account.

## Before you start

You need:

- Debian 13, Ubuntu 24.04 or Ubuntu 26.04, on `amd64` or `arm64`, with systemd
- a normal account on it, not root, that owns its home folder and can log in. Anorak runs as this account.
- `sudo`, to run the install script: it installs the packages Anorak needs, its binary and its services, on every
  install, upgrade and restore. Nothing it installs runs as root.
- free ports: 3000 for the web (or 443 and 80 with a domain) and 2222 for Git over SSH

If you plan to use Codex, install the `bubblewrap` package too: Codex runs a task's commands in a sandbox it builds.
On Ubuntu 24.04 the sandbox also needs bubblewrap's AppArmor profile:

```sh
sudo apt install bubblewrap apparmor-profiles
sudo install -m 0644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/
sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
```

The script warns when Codex's sandbox doesn't start. Without it, a Codex task asks before every command, even one that
only reads, and a planning turn can't run commands at all.

## Install

Run this on the machine, as the account Anorak will run as:

```bash
wget -qO- https://anorak.sh/install | sudo bash
```

`curl -fsSL https://anorak.sh/install | sudo bash` does the same. The script there is the `install.sh` of Anorak's
latest release, which installs that release: the newest stable one, or the newest pre-release while there's no stable
one yet. To give it [options](#options), put them after `sudo bash -s --`:

```bash
wget -qO- https://anorak.sh/install | sudo bash -s -- --domain git.example.com --accept-acme-tos
```

The script downloads the release's binary for your machine from
[GitHub](https://github.com/greywolflabs/Anorak/releases) and checks it against the release's checksums before
installing it.

### Check the script first

To read the script before running it, or to install another release, download it from the release with its checksums
and check it. Each release carries its own `install.sh`, which installs only that release:

```bash
version=v0.2.0-beta.5   # the release to install
mkdir -p ~/anorak-"$version" && cd ~/anorak-"$version"
wget -q https://github.com/greywolflabs/Anorak/releases/download/"$version"/{install.sh,SHA256SUMS}
grep '  install.sh$' SHA256SUMS | sha256sum -c -
sudo bash install.sh
```

On a first install, the script asks for:

1. **Your email**, for the owner account.
2. **A username**. It suggests one made from the email; press Enter to take it, or type another.
3. **A password**, twice.
4. **Whether to set up containers** for Actions runners (yes by default; see [Containers](#containers-for-actions-runners)).

It ends with the address Anorak answers on, such as `http://<your machine>:3000/`. Open it, sign in and go on with
[Getting started](/getting-started/).

The install also:

- starts the built-in agent host, which runs your agents, and connects it to Anorak
- installs Claude Code and Codex for your account with their official installers, unless your account already has
  them (`--no-claude` and `--no-codex` skip that). It never signs in to them: you do that in Anorak.
- installs `tea`, Gitea's command-line tool, which agents use for pull requests and issues
- turns sign-up off. People join with an [invite link](#invite-people).
- runs Git over SSH through Anorak's own SSH server on port 2222, as `git@<your machine>:2222`, and leaves the
  system's SSH and your `~/.ssh` alone

| Where | What |
|---|---|
| `/usr/local/bin/anorak` | the `anorak` command |
| `/etc/anorak/app.ini` | Anorak's settings ([Gitea's config cheat sheet](https://docs.gitea.com/28/administration/config-cheat-sheet/) covers them) |
| `/var/lib/anorak` | the database, repositories and logs |
| `/var/backups/anorak` | backups |
| `~/.anorak` | your agents' and terminals' folders |
| `anorak.service`, `anorak-agent-host.service`, `anorak-dump.timer` | the server, the built-in agent host and the nightly backup |

### Options

`wget -qO- https://anorak.sh/install | bash -s -- --help` lists all of them. The ones you're most likely to need:

| Option | What it does |
|---|---|
| `--domain NAME --accept-acme-tos` | serve HTTPS for `NAME` with a Let's Encrypt certificate, on ports 443 and 80 (first install only) |
| `--root-url URL` | the address people use, such as `https://git.example.com/` behind your own reverse proxy (first install only) |
| `--http-port N` | the web port, 3000 by default (first install only) |
| `--ssh-port N` | the port for Git over SSH, 2222 by default (first install only) |
| `--install-user NAME` | the account Anorak runs as, by default whoever ran `sudo` (first install only) |
| `--containers`, `--no-containers` | set up containers for Actions runners, or stop using them |
| `--admin-user`, `--admin-email`, `--admin-password-file` | the owner account, without being asked |
| `--non-interactive` | never ask; fail instead |
| `--allow-restart` | restart a running Anorak for an upgrade without asking |
| `--full-backup` | back up the repositories too before an upgrade |

Behind your own reverse proxy (Traefik, Caddy, nginx and others), set `--root-url` to the public address and forward
it to the web port; Gitea's [reverse proxy docs](https://docs.gitea.com/28/administration/reverse-proxies/) have
examples. The [phone app](/phone-app/) needs HTTPS. Agent hosts reach Anorak at the address they were set up
with, not the public one: on an HTTP install the built-in host uses the web port on the same machine, so the machine
doesn't need to reach its own public address. On an HTTPS install it uses `ROOT_URL`, which the machine must reach.
To [mount the Drive](/drive/mount/), the proxy must also pass the WebDAV methods (`PROPFIND`,
`PROPPATCH`, `MKCOL`, `COPY`, `MOVE`, `LOCK`, `UNLOCK`) and the `Host` header unchanged, and allow request bodies and
timeouts for files up to `MAX_FILE_SIZE`.

## Containers for Actions runners

Agents don't need containers: they run as your account. Containers are for Actions runners. When you say yes, the
script sets up rootless containers for your account (rootless Podman, or your account's own rootless Docker when it
has one) and checks they work.

With rootless Podman, a site administrator gets **Add runners** under **Site Administration → Actions → Runners**.
It starts Actions runners as containers in your account's Podman, each with its own Docker inside, from Gitea's runner
images (`ubuntu-latest`, `ubuntu-24.04`, `ubuntu-22.04`) or an image you name: see
[Add runners](/runner-templates/#add-runners). They are the instance's [runner fleet](/runner-templates/),
kept as files in a repository Anorak makes for you, and they take any repository's jobs that match their labels. The
other runners pages link to it for site administrators.

Runner containers outside the fleet, which an older Anorak's **Add runner (container)** made or scripts add with
`POST /api/v1/admin/actions/runners/containers` (as the container check does), keep running, show as `Container` on
the Runners page and go with Delete. Each takes up to 3 GB of memory and 2 CPUs, at most 4 of them. They give jobs no
Docker: `docker build` and `docker run` in a step fail, while service containers and `uses: docker://` steps still
work. Add runners offers to remove one whose labels it takes, and the fleet counts each in its capacity check.

Fleet runners use Docker's containerd image store inside, which keeps an image both packed and unpacked, so each takes
more disk than an older runner container. A template with an image recipe is built in a builder container,
`quay.io/buildah/stable`, which Podman pulls on the first build. It needs `/dev/fuse`, which Podman's own
fuse-overlayfs dependency already uses, and packages turned on in Anorak, as built images are kept there. A template's
[caches](/runner-templates/files/#caches) are Podman volumes of your account, which take disk until they're removed;
`podman volume ls --filter label=anorak.fleet-cache` lists them. Runner containers, image builds and caches run on
Linux only for now.

On an HTTP install, runners reach Anorak at this machine's own address and web port, like the built-in agent host, so
they start even when the machine can't reach its public address. Jobs still clone from `ROOT_URL`, so that address has
to work from inside a container: `localhost` doesn't.

On an upgrade the script doesn't ask about containers. Run it with `--containers` to turn them on, for example
after upgrading from v0.1.0, which had none.

## Invite people

Sign-up is off. To add someone:

1. Open **Site Administration → User Accounts → Invite links**.
2. Optionally lock the link to one email address, and pick how many days it lasts (1 to 30, 7 by default).
3. Click **Create invite link** and copy the link. It's shown only once.
4. Send it yourself: Anorak sends no email.

![The Invite links page, showing a new link once, with the list of invites below](../../assets/invite-links.png)

The person opens the link, enters their email (filled in when the link is locked to one), leaves the username empty
to take the one made from the email or types another, and sets a password.
A link makes one account. You can revoke a link that hasn't been used.

Anorak installs in single-user mode for now. People you invite use Git, issues, pull requests and comments, and can
read the tasks of repositories whose code they can read, but they can't start tasks: the built-in agent host runs only
the owner's agents. A multi-user mode, with agents for each person, is planned
(#351).

## Upgrade

Run the one-line install again, which installs the latest release, or a newer release's `install.sh` as in
[Check the script first](#check-the-script-first). The script:

1. asks before restarting Anorak (`--allow-restart` skips the question)
2. stops Anorak, letting Git pushes over SSH finish first
3. backs up the settings (`/etc/anorak`), the database and data (`/var/lib/anorak/data`), the built-in agent host's
   folder and the binary into `/var/backups/anorak/upgrades`, keeping the last 3. The repositories aren't in it:
   `--full-backup` backs up all of `/var/lib/anorak` and your agents' `~/.anorak` instead.
4. switches to the new binary, updates the database and starts it, then checks it answers as the new version

If the backup fails, nothing changes and the old version starts again. If the new version fails to start, Anorak stays
stopped and the script names the backup to put back.

### Put a backup back

```bash
sudo ls /var/backups/anorak/upgrades   # the newest is the last upgrade's
sudo bash install.sh --restore /var/backups/anorak/upgrades/<backup>
sudo bash install.sh --restore-last   # the last backup taken while Anorak was healthy
```

What was there before moves to `/var/backups/anorak/failed`, which keeps the last 2.

## Backups

Every night around 03:00, `anorak dump` writes a backup into `/var/backups/anorak/nightly` and keeps the last 7. It runs
while Anorak runs, so it isn't one consistent snapshot of the database and the repositories; the backups an upgrade
takes, with Anorak stopped, are. Gitea's [backup docs](https://docs.gitea.com/28/administration/backup-and-restore/)
explain what a dump holds and how to restore one, with the [`anorak` command](#the-anorak-command) in place of
`gitea`.

Backups hold secrets, so only root and your account can read them.

What each backup holds of the [Drive storage](#drive-storage):

- The nightly `anorak dump` holds the Drive and agent artifacts under `data/anorak_docs` in the zip, whatever the storage
  type. `anorak dump --skip-anorak-docs` leaves them out.
- The upgrade backup holds them only when they are in a local folder under `/var/lib/anorak/data`, as by default. It
  doesn't hold object storage, or a local folder outside `data`.
- To restore a dump, copy the files in its `data/anorak_docs` to where `[storage.anorak_docs]` keeps them: the
  local folder it names (by default `/var/lib/anorak/data/anorak_docs`), or the bucket and base path of its object
  storage.
- A dump isn't a snapshot: a file written while it runs may be missing from it, or newer than the database in it.

## Drive storage

Anorak keeps a repository's Drive, the artifacts its agents publish and each person's own Drive outside Git. By default they're files in
`/var/lib/anorak/data/anorak_docs`. To keep them on MinIO, S3 or Azure instead, set up `[storage.anorak_docs]` in
`app.ini` the way [Gitea's config cheat sheet](https://docs.gitea.com/28/administration/config-cheat-sheet/) sets up
storage for attachments.

The `[anorak.docs]` section sets the limits:

| Key | Default | What it does |
|---|---|---|
| `MAX_FILE_SIZE` | `100 MiB` | the largest file |
| `MAX_DOCS_SIZE` | `1 GiB` | the space a repository's Drive may use, `-1` for no limit |
| `MAX_ARTIFACTS_SIZE` | `1 GiB` | the space a repository's artifacts may use, `-1` for no limit |
| `MAX_PERSONAL_SIZE` | `1 GiB` | the space each person's own Drive may use, `-1` for no limit, `0` to turn personal Drives off |
| `MAX_REVISIONS` | `10` | the revisions kept of each file, `0` for all |
| `BIN_DAYS` | `30` | the days a deleted Drive file stays in [Deleted files](/drive/#deleted-files), where it can be restored, before it's deleted for good; from `1` to `3650` |
| `ALLOWED_TYPES` | empty: any type | a comma-separated list of the media types a Drive file may have, such as `application/pdf, text/markdown`; the type is read from the file's content. Artifacts take any |
| `MAX_TEXT_SIZE` | `8 MiB` | the text read from each file for search; the rest of a longer text isn't searchable |
| `EXTRACT_TIMEOUT` | `2m` | how long reading one file's text may take before Anorak gives up on it |
| `INDEXER_PATH` | `/var/lib/anorak/data/indexers/anorak_docs.bleve` | the folder of the Drive search index |
| `MAX_SOURCE_PAGES` | `5000` | the highest page cap an [outside source](/drive/outside-sources/) may set, at most `100000`, `0` to turn outside sources off |
| `MAX_SOURCES` | `20` | the outside sources each person may add, `0` to turn outside sources off |
| `WEBDAV` | `true` | people can mount the Drive as a network drive at `/-/drive/` (see [Mount the Drive](/drive/mount/)); `false` turns that off |

Markdown and text files in the Drive keep their older revisions on any storage. PDFs, images and agent artifacts keep older
revisions only on object storage: in the local folder, Anorak keeps just their latest revision. Revisions beyond the
limit are deleted when the file is next written. Old revisions count toward the space limits.

### Drive search

Anorak reads the text of each Drive file's latest revision once, in the background, and keeps it in the database for
search: PDFs page by page, Markdown and text as they are. Scanned PDFs have no text to read; Anorak doesn't run OCR.
Images have no text, so search finds them only by name.

- A PDF is read by a separate `anorak` process, one at a time, which may use up to 1 GiB of memory. On Linux and
  Windows that limit is enforced; on macOS the process stops itself once it passes it, which a very large allocation
  can overshoot. While it reads a file, Anorak keeps a copy in `/var/lib/anorak/data/tmp/anorak-docs-text`, so that
  folder needs room for one file of `MAX_FILE_SIZE` plus its text.
- The search index is a folder you can delete at any time, with Anorak stopped: it's rebuilt from the text in the
  database when Anorak starts, without reading the files again. `anorak dump --skip-index` leaves it out of the dump.
  After restoring a dump, delete the index folder so it's rebuilt to match the restored database.

## MCP servers

[Tool and agent nodes that call MCP tools](/pipelines/mcp-tools/) reach the MCP servers from Anorak itself, never
from the agent host, under `ALLOWED_HOST_LIST` and `EGRESS_MODE` in the `[security]` section of `app.ini`: public
addresses work by default, and a server on your own network needs its IP address (optionally with `:port`) or a range
such as `private` listed there: a host name isn't enough for an address on your own network.

[Outside sources](/drive/outside-sources/) of Drive search that are websites or Kiwix libraries are fetched by
Anorak under the same two settings, so a wiki on your own network needs its IP address listed there too. Outside
sources that are [git repositories](/drive/outside-sources/#git-repositories) are cloned through Anorak's git proxy, as
repository migrations and mirrors are, so they follow `ALLOWED_HOST_LIST`, `BLOCKED_HOST_LIST` and `EGRESS_MODE` under
`[migrations]` instead.

[Personal MCP connections](/agent-hosts/#connect-mcp-servers) follow the same rules: every request Anorak makes
to sign a person in (the server's and its sign-in server's metadata, registering itself, the token requests, renewing
and signing out) goes out under `ALLOWED_HOST_LIST` and `EGRESS_MODE`, follows no redirects and waits 20 seconds at
most. With `EGRESS_MODE = strict`, only what `ALLOWED_HOST_LIST` names is reached, public addresses included, so list
both the MCP servers and their sign-in servers (such as `mcp.slack.com, slack.com`). Sign-in servers send people back
to `ROOT_URL` + `user/settings/agents/mcp/callback/<sign-in server>`, so `ROOT_URL` must be the address people open
Anorak at; apps people register at a service use that address, which Settings shows. Only the browser goes back to
it, so Anorak needn't be reachable from the internet, with one exception: a sign-in server that neither lets Anorak
register itself nor gets an app from the person can read Anorak's client description at
`ROOT_URL` + `user/settings/agents/mcp/client/<sign-in server>`, which Anorak offers only when `ROOT_URL` is `https://`
and the sign-in server must then reach. The tokens are locked with `SECRET_KEY`: changing it means everyone reconnects.

## Turn agents off or on

Agents are on after a first install. A site administrator switches them under **Site Administration → Agents →
Turn on agents**, or on the server with the [`anorak` command](#the-anorak-command)'s `admin agents disable` and
`admin agents enable`. Turning them off takes effect at once: nothing runs, and their pages and tabs are gone until
they're back on.

`ENABLED` in the `[anorak.agents]` section of `app.ini`, when it's there, decides instead of the switch.

## The anorak command

On the server, run `anorak` as the account Anorak runs as, with its settings and data folder:

```bash
HOME=/var/lib/anorak/home GITEA_WORK_DIR=/var/lib/anorak \
  anorak admin agents disable --config /etc/anorak/app.ini --work-path /var/lib/anorak
```

`anorak help` lists every command.

`anorak admin docs convert-wikis` copies wikis into their repositories' Drives
([Move a wiki into the Drive](/drive/more/#move-a-wiki-into-the-drive)). It's a dry run unless you pass `--write`
with `--repo owner/name` or `--all`. Without a Redis `[global_lock]`, stop the service first and add
`--server-stopped`:

```bash
sudo systemctl stop anorak
HOME=/var/lib/anorak/home GITEA_WORK_DIR=/var/lib/anorak \
  anorak admin docs convert-wikis --write --repo owner/name --server-stopped --config /etc/anorak/app.ini --work-path /var/lib/anorak
sudo systemctl start anorak
```

`anorak admin pipelines convert-triggers` writes the triggers of each repository's own pipeline store into their
pipeline files once ([What starts a store's pipelines](/pipelines/starts/#in-the-file)). It's a dry
run unless you pass `--write`; keep the service running, since its commits go through it:

```bash
HOME=/var/lib/anorak/home GITEA_WORK_DIR=/var/lib/anorak \
  anorak admin pipelines convert-triggers --config /etc/anorak/app.ini --work-path /var/lib/anorak
HOME=/var/lib/anorak/home GITEA_WORK_DIR=/var/lib/anorak \
  anorak admin pipelines convert-triggers --write --config /etc/anorak/app.ini --work-path /var/lib/anorak
```

## Running as your account

Anorak, its agents and their terminals can read and change everything your account can. That's by design: it's your
own machine, and Anorak is trusted the way your own programs are. Install it under an account whose files you're
happy for your agents to work with.
