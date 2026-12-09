# Installing Anorak

`tools/install.sh` installs Anorak on a machine and upgrades it in place
. Everything Anorak runs, the server, the built-in agent host and
the agents, runs as the account that installs it, as T3 Code runs as whoever starts it: the script makes no account.
The install sets the account up with Claude Code and Codex for the agents, and with rootless containers when asked
(see [Containers](#containers)); Actions runners come later.

## Requirements

A machine running Debian 13 or Ubuntu 24.04 or 26.04, `amd64` or `arm64`, with systemd, and bash, and an account on it
that isn't root, owns its home and can log in. The script needs root once, to install what Anorak needs
(ca-certificates, curl, git, iproute2, jq, and with containers rootless Podman, subordinate IDs and lingering for the
account), its binary and its services, and asks for `sudo` when it isn't root; nothing it installs runs as root. Anorak
runs as `--install-user`, or as whoever ran `sudo`, or the account it asks for, and stays that account: an upgrade never
moves it to another, or to an account whose UID changed.

The system `bubblewrap` package is recommended on hosts running Codex, and on Ubuntu 24.04 its AppArmor profile
(`bwrap-userns-restrict` from `apparmor-profiles`) too. The installer runs `codex sandbox -- true` as the account, with
the built-in agent host's `PATH` and the engine environment it found, from an empty folder. It warns and continues when
the sandbox doesn't start (Codex then asks before every command of a build turn, and planning turns run none). Otherwise
it warns when the check itself fails, and when `bwrap` is missing from that `PATH`, as Codex then uses its bundled copy.

## Installing

Each release carries its own `install.sh`, which installs that release and refuses another `--version`, as the steps
change from one release to the next. The repo's `tools/install.sh` takes any `--version`, but a first install stops
before anything is installed when the release's binary can't check the owner account (`check-new-user`, which v0.1.0
lacks). Production (https://github.com/greywolflabs/Anorak) is public, and promote puts its latest release's
`install.sh` on the homepage as https://anorak.sh/install (docs/anorak/releases.md), so the usual install is

```bash
wget -qO- https://anorak.sh/install | sudo bash
```

or a release's `install.sh` and `SHA256SUMS` downloaded, the script checked with
`grep '  install.sh$' SHA256SUMS | sha256sum -c -` and run with `sudo bash install.sh`. That checksum comes from the
same release as the script, so it catches a broken download, not a compromised one. The script's steps all run from
one function called on its last line, so a piped script is read whole before anything runs, and a cut-off download
runs nothing; it never runs under plain `sh`. A private repository's releases, such as this repository's, download
with `--token-file FILE`, a file holding a token that can read it.
The script downloads the release's binary for this machine, its `release.json` and `SHA256SUMS`, and accepts the
binary only when `SHA256SUMS` lists it and `release.json` exactly once each with matching digests and `release.json`
describes it for that version (docs/anorak/releases.md). `--local-binary FILE --release-json FILE --checksums FILE`
installs a binary built elsewhere, checked the same way. The token goes to curl in a header file, never on a command
line, and only to `api.github.com`.

Before Anorak is installed (only the system packages it needs, the install's lock under `/run/anorak`, the release's
download into `/var/tmp` and, with containers, their setup come first), a first install gets the owner account:
`--admin-user`, `--admin-email` and `--admin-password-file`, or, on an interactive install, what isn't given is asked
for: the email, then a username made from it, shown as `Username [user123]:` to take with Enter or type over, then the
password twice. The username is the email's part before the `@`, cut at a `+`, with accents dropped from letters (other
letters, as `ø` or `ł`, are dropped whole), lower-cased, keeping only letters, digits, `-`, `_` and `.`, a run of those
three cut to its first, and none at either end; when that isn't a usable name, nothing is suggested. The binary about to
be installed checks each with Anorak's own rules, as root, with `anorak check-new-user`, which reads no config and
writes nothing: a username Anorak takes, of at most 40 characters and not reserved, a valid email address of at most
254, and a password of 8 to 255 characters. A wrong answer is asked again, and a wrong option stops the install. A
`--non-interactive` first install refuses to start without all three, and `--domain` without `--accept-acme-tos` stops
it there too.

A first install:

1. makes the folders: `/var/lib/anorak` (data, the SQLite database, repositories, logs, and `home`, the server's own
   git home; the account's, 0700), `/etc/anorak` (root's, 0755, with `app.ini` the account's, 0600, and the install
   state root's, 0600) and `/var/backups/anorak`;
2. installs the binary as `/usr/local/lib/anorak/anorak-<version>-<digest>`, linked from `/usr/local/bin/anorak`;
3. writes `app.ini`: SQLite, `INSTALL_LOCK`, sign-up off, freshly generated secrets, HTTP on port 3000 at this
   machine's address (or `--root-url`, `--http-port`), or HTTPS for `--domain` with a Let's Encrypt certificate on
   ports 443 and 80 (`--accept-acme-tos`, and `--acme-email`, by default the owner account's email, which Let's
   Encrypt must accept, or the install stops once Anorak can't start); git over SSH goes
   through Anorak's own SSH server on port 2222 (`--ssh-port`), as the user `git` (`git@<host>:2222`, a name in the
   URL, not an account), so the system's SSH and the account's `~/.ssh` are left alone and no `authorized_keys` file
   is written;
4. migrates the database, creates the owner account, saves it as the instance's owner, the only account that uses
   agents, and turns agents on, before
   anything listens; Site Administration > Agents changes both later, and `anorak admin agents enable` or `disable`
   switches agents from the server, refusing while `ENABLED` in app.ini's `[anorak.agents]` keeps them the other way;
5. installs and starts `anorak.service` and `anorak-dump.timer`, and checks Anorak answers healthy with its database
   as the version it installed;
6. sets up the built-in agent host, the default host of every repository, which runs as the account too, with its
   agents and terminals in the account's `~/.anorak` (docs/anorak/agents.md, the sandbox's account mode): it makes the
   host's UUID and token once into `/var/lib/anorak/agent-host/runner.json` (the account's, 0600), records them with
   `anorak admin agents builtin-host`, the token on a pipe, writes `/etc/anorak/agent-runner-sandbox.json` (root's,
   0644, as the sandbox needs: the owner mapped to the account, tmux, Claude Code and Codex, and a `PATH` with
   `~/.local/bin`), and installs and starts `anorak-agent-host.service`. It needs no sudo rule: the host starts the
   sandbox's launcher itself. Claude Code and Codex are the account's own: each the one its login shell finds from a
   clean environment, or else, unless `--no-claude` or `--no-codex`, the one its official installer puts in
   `~/.local/bin`, run as the account: Anthropic's from its stable channel, and OpenAI's
   (`curl -fsSL https://chatgpt.com/codex/install.sh | sh`, without prompts), which also adds `~/.local/bin` to the
   `PATH` in the account's shell profile. Their folders go first on the agents' `PATH`, as an npm install keeps its
   `node` there. One that doesn't run on the machine is left out, and the host runs no agents with it. It also
   puts tea, Gitea's command line, in `/usr/local/bin`, a pinned version checked against its pinned checksum, which the
   agents use for pull requests and issues; a failed download only means agents can't use it yet. When the
   account's login shell sets `CLAUDE_CONFIG_DIR` or `CODEX_HOME`, as its terminal runs it (`-l -i`, inside tmux),
   the sandbox's config keeps them as `engine_env`, so the agents use the logins its terminal signs in to; when the
   shell doesn't answer, the config keeps what it named before. The install never signs in: the owner connects Claude
   and Codex on **Settings → Agents**, which runs each one's own sign-in in a private terminal on the built-in host,
   or runs `claude` or `codex` once on the Terminal page under the AI tab of any repository, and the host finds that sign-in by itself
   within two minutes.

A later run never rewrites `app.ini`, creates the owner account only when it is missing, never changing a password,
and leaves the agents switch and who uses agents as the admin set them. It keeps the built-in host's credentials,
records them again, writes the sandbox's config anew for the owner saved and the Claude Code and Codex it finds or installs, and
restarts the host with an upgrade, or when its config or service changed, as with a Claude Code found since, which
stops it with the server and backs up its folder with the data (a full backup adds the account's `~/.anorak`, never
the rest of its home).

## Containers

`--mode single` is the only mode for now: `--mode multi` stops the install until multi-user lands
. A single-user install's agents run as the account, so it needs
no containers; they are for Actions runners. A first interactive install asks whether to set them up (default yes), and
a `--non-interactive` one sets them up only with `--containers`. A later run keeps what was chosen; `--containers` turns
them on, and `--no-containers` stops using them, leaving what was set up for them as it is. With containers on, every
run does this before anything of Anorak's changes:

1. it uses the account's own rootless Docker when it runs one (a `docker.service` in its `~/.config/systemd/user`),
   or else installs rootless Podman (`podman`, `uidmap`, `dbus-user-session`, `slirp4netns`, `passt`), refusing a
   Podman older than 4.9; it never uses the system's Docker, and never puts the account in its `docker` group;
2. it gives an account without them 65536 subordinate user and group IDs, after every range in use in `/etc/subuid`
   and `/etc/subgid`, and runs `podman system migrate` whenever the account's Podman doesn't map them yet;
3. it keeps the account's systemd user session running without a login (`loginctl enable-linger`), so its containers
   outlive logouts and reboots, and starts its Podman socket (`/run/user/<uid>/podman/podman.sock`) or its Docker; a
   user session that ran before `dbus-user-session` was installed is reloaded to get its bus;
4. it runs a pinned busybox container as the account with a memory, process and CPU limit, and stops, leaving Anorak
   as it was, when that fails, naming Ubuntu's `kernel.apparmor_restrict_unprivileged_userns` when it is on. A limit
   the user session can't set, as systemd doesn't hand it that control, is only a warning.

The install state records the mode, the choice, and the engine with its socket.

With rootless Podman, the install also writes `/etc/anorak/containers.json` (root's, 0644), which gives site admins
**Add runners** on Site Administration's Actions runners page, which deploys the runner fleet (`docs/site/.../runner-templates/index.md`,
Add runners; the other runners pages link to it), and `POST /api/v1/admin/actions/runners/containers` with optional
`labels`, for scripts. That runner is site-wide: any repository's jobs that match its labels can use it. It starts an Actions runner with its own Docker,
`gitea/act_runner:0.6.1-dind` pinned by digest, in the account's rootless Podman, as the container check proved it: a
Quadlet unit named after the runner (`anorak-container-` and 12 hex digits),
`~/.config/containers/systemd/<name>.container` in the account's home, under the account's own systemd, which lingering
keeps across logouts and reboots, with `--privileged` (inside the account's user namespace), 3 GB of memory, 2 CPUs and
4096 processes where the user session can set those limits, `Restart=always`, and a volume for its Docker's images, so a
restart doesn't download them again. The server makes the runner itself and hands it only its own credentials, in
`~/.local/share/anorak/runners/<name>/.runner` (0600), so no registration token goes into the container; the runner
takes act_runner's default labels (`ubuntu-latest`, `ubuntu-24.04`, `ubuntu-22.04`, Gitea's runner images, which have
bash). It starts in the background, its first start downloading the image; the runner's page shows the unit's state, and
`journalctl --user -u <name>` its log. Deleting the runner, alone, in bulk or through the API, stops it and removes its
container, volume, files and unit, ending a job it runs. At most 4 such runners, as each takes up to 3 GB and 2 CPUs. A
runner reaches Anorak at its ROOT_URL, which has to be reachable from a container: a loopback ROOT_URL is refused, and
Podman 5's pasta networking (Debian 13, Ubuntu 26.04) and a `--domain` without hairpin NAT are untested. With the account's rootless
Docker there is no Add runner, as Quadlet is Podman's; `--no-containers` hides it, while runners added before keep
running until deleted. A newer Anorak with a newer image rewrites their units at startup, and each takes the image at
its next restart. A job's Docker reaches the runner's own credentials, so these runners give their jobs none: their
`config.yaml` sets act_runner's `docker_host: "-"`, and startup rewrites an older one with a fresh token and restarts
the runner, ending a job it runs, before the new token reaches it.

## Inviting people

Sign-up stays off; Site Administration → User Accounts → **Invite links** makes a link that lets one person make an
account, and there is no mail server: copy the link and send it yourself. It is shown once, as only its hash is kept,
lasts 7 days unless you choose 1 to 30, can be locked to one email, and can be revoked while unused; the list shows who
made each link and who used it. The person opens the link, enters their email (or finds it filled in and locked), takes
the username made from it (`josé.núñez@…` → `jose.nunez`, with `-2` and so on when taken) or types another, sets a
password twice, and is signed in. Claiming the link and making the account are one transaction, so a link makes one
account even when it is opened twice at once. The link's token stays out of Anorak's request and access logs, the page
sends no referrer, a cross-site form can't post it, and an address that tries 20 unknown links waits 10 minutes (valid
links still work); behind a proxy on another machine, set `REVERSE_PROXY_TRUSTED_PROXIES` so that address is the
visitor's. People who join this way have no agents
of their own on a single-user install: the built-in agent host is the owner's alone.

## Upgrading

Running the script again with another build upgrades to it. An identical build (by its digest, so two builds of one
version are told apart) only checks the install, sets the built-in agent host up again, and starts what isn't running,
restarting the host when its config or service changed, as with a Claude Code found since. Otherwise, after asking (or with
`--allow-restart`), it stops Anorak, which lets the git over SSH running in it finish first (it waits up to 90
seconds), backs up `/etc/anorak`, `/var/lib/anorak/data` (with `--full-backup`,
all of `/var/lib/anorak`) and the binary into `/var/backups/anorak/upgrades`, keeping 3, and reads the backup back. A
backup that fails changes nothing and starts the old version again. Then it switches the binary, migrates and starts
it, and checks the service runs that binary and answers healthy with its database as the new version. The previous
binary stays. `--result-file FILE` writes what the run did: `outcome=` `fresh`, `unchanged`, `upgraded`, `restored`,
`failed-before-change` or `failed-after-change`, and `snapshot=` the backup it took.

When the migration or the health check fails, Anorak stays stopped and the script names the backup to put back. It
never starts the old binary on a database the new one may have migrated. `--restore FILE` puts a backup back: it first
checks the backup holds its install state and binary, then what is there moves to `/var/backups/anorak/failed` (the
last 2 kept), the backup's files return (all of `/var/lib/anorak` for a full backup, its data folder otherwise), and
its binary starts again. `--restore-last` puts back the last backup taken while the install answered healthy.

Every run holds `/run/anorak/install.lock`, which the nightly dump also takes, so two never overlap; the folder is root's own, made at each boot by `systemd-tmpfiles`.

An install from before, whose server ran as a `git` account, is refused: `--reset-legacy` stops it and moves its
`/etc/anorak`, `/var/lib/anorak` and nightly dumps to `/var/backups/anorak/legacy-<time>`, keeping them and the `git`
account, and installs afresh as the account. It does that only once the account, the binary and the owner account's
options checked out, so a run that would fail leaves the old install running; a run cut short carries on with the
same folder (`/var/backups/anorak/legacy-reset` names it), moving the settings, which mark the install as from before,
last. A first install that stops halfway carries on, as the same account, when the script runs again.

## Backups

`anorak-dump.timer` runs `anorak dump` every night at 03:00, as the account, into `/var/backups/anorak/nightly` (0700), keeping
the last 7. It runs while Anorak does, so it isn't one consistent snapshot of the database and the repositories; the
upgrade backups, taken while Anorak is stopped, are. Both hold secrets, so only `root` and the account read them.

Running as the account means the server, like its agents, can read and change everything the account can, and the
account everything of Anorak's: it is the person's own system, trusted as their own programs are.

## Where Anorak keeps things on Linux and macOS

Anorak keeps the same paths on every system it installs on
, so the docs, support and agents learn one layout. Linux is
what ships today; the macOS column is what the macOS steps of issue 592
build, single-user only. On macOS, `/etc` and `/var` are links into `/private` on the writable data volume, outside
the paths System Integrity Protection guards, and `/usr/local` is left to other software; `/run` can't be made there,
so only the install's lock moves, to `/var/run/anorak`, the same folder as `/run/anorak` on Linux.

| What | Linux | macOS | Owner |
| --- | --- | --- | --- |
| the binary | `/usr/local/bin/anorak`, a link to `/usr/local/lib/anorak/anorak-<version>-<digest>` | the same | root, 0755 |
| settings | `/etc/anorak`: `app.ini`, `install.state`, `agent-runner-sandbox.json`, `containers.json` | `/etc/anorak` without `containers.json` (runner containers are off) | root, 0755; `app.ini` the account's, 0600; `install.state` root's, 0600; the sandbox's config root's, 0644 |
| data | `/var/lib/anorak`: `data`, `repos`, `log`, `home`, `agent-host` | the same | the account, 0700 |
| the agents' folders | `~/.anorak` | `~/.anorak`, in `/Users/<account>` | the account, 0700 |
| the terminal socket | `~/.anorak/run/terminal/tmux.sock` | the same | the account, in a 0700 folder |
| backups | `/var/backups/anorak`: `upgrades`, `failed`, `nightly` | the same | root, 0711; `upgrades` and `failed` root's, `nightly` the account's, 0700 |
| the install's lock | `/run/anorak/install.lock` | `/var/run/anorak/install.lock` | root |
| services | systemd units in `/etc/systemd/system` | launchd jobs in `/Library/LaunchDaemons` | root |

Root's files are group `root` on Linux and `wheel` on macOS, which has no `root` group; the sandbox checks only that
root owns its config. An account's own group is `staff` on macOS, shared by every account there, so the 0700 folders
keep Anorak's files private, as on Linux. macOS keeps a launchd job out of `~/Desktop`, `~/Documents` and
`~/Downloads` unless it is given Full Disk Access, which Anorak doesn't need. Go signs its darwin/arm64 binaries
ad hoc when it links them, and installing must leave that signature as it is.

**Sockets.** A Unix socket's path takes at most 107 bytes on Linux and 103 on macOS. The only one Anorak makes is a
person's tmux socket, `run/terminal/tmux.sock` in their sandbox, which for the account is `~/.anorak`: 31 bytes after
the home, so a home of up to 72 bytes fits on macOS, and every `/Users/<account>` does, as account names have at most
32 characters. The host refuses a longer one and says what to shorten, on both systems. Anything that makes a socket
checks it the same way, against `unix.RawSockaddrUnix`, whose size is the system's. A socket an admin chooses, as
`HTTP_ADDR` with `PROTOCOL=http+unix`, must fit too.

**Accounts.** Everything about an account, its UID, groups and home, comes from Go's `os/user`, which reads
`/etc/passwd` and `/etc/group` on Linux in release builds (no cgo) and asks the system's library, so Directory
Services, on macOS, also without cgo; builds never use the `osusergo` tag, which would make macOS read `/etc/passwd`,
where only its system accounts are. The login shell a terminal runs, which `os/user` doesn't give, comes from
`/etc/passwd` on Linux and from `dscl /Search -read /Users/<account> UserShell` on macOS; either way the terminal
runs it only when `/etc/shells` lists it, and `/bin/sh` otherwise. An account name the sandbox maps is lowercase
letters, digits, `_`, `-` and `.`, not first, at most 32 characters, so `first.last` accounts work. `install.sh`
looks accounts up with `getent`, which macOS lacks: the macOS installer uses `dscl` or `id`.

**Backups across systems.** An upgrade backup is a rollback point for the machine that took it, holding the binary
that ran there, so it is put back only on the same system: the macOS installer records the system in the install
state, and both refuse another system's backup before they stop anything (a state that records none is Linux's). The
nightly dump is the copy that moves between machines: since the paths are the same, a Linux dump is meant to be put
back on macOS, and the other way, as the dump docs describe, with `RUN_USER` set to the new machine's account. The
macOS installer's checks try that on the macOS test machine before the user docs say so.

**Terminals and sign-ins.** macOS hosts have terminals and sign-in terminals as Linux hosts do
. tmux 3.2 or later comes from Homebrew: the sandbox config's
`tmux` is `/opt/homebrew/bin/tmux` on Apple silicon, and its `path` has `/opt/homebrew/bin`, before the system's
folders, for git and the engines too; the macOS installer
installs them and writes both. Claude Code keeps its sign-in in the account's login Keychain on macOS, which a host
started from a Terminal window reaches; a launchd job runs outside that login session, so the macOS installer's checks
confirm that a sign-in made through Anorak is kept, and read back by turns, under its job. Codex keeps
`~/.codex/auth.json` on both systems.

**Runner containers.** They run as Quadlet units under the account's systemd user manager, so where systemd doesn't run
the machine (`/run/systemd/system` is missing: macOS, WSL without systemd, a container) `runners.Check` answers
`ErrUnsupported`, a kind of `ErrNotEnabled`, whatever `containers.json` says. Add, the fleet's apply, deploy and trials
refuse with its words (the containers API with a 404 that says it), and site admins see Add runners greyed out with the
reason. Startup changes nothing there: no fleet pass, no wait for a user manager, and a runner container row a restored
dump brought gets a new token nobody holds, so a container still running on the old machine fetches no job; Delete
takes the row and whatever is left of its files, with no `systemctl` or `podman`. Whether systemd's user manager is up
is a separate question, answered as on Linux today (Reconcile waits for it after a boot).

**What macOS lacks besides.** The agent host gives programs `LC_CTYPE=UTF-8` there, as macOS has no `C.UTF-8` locale,
and its `path` defaults to `/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin`. Multi-user mode isn't supported on macOS,
and would need more: every macOS account belongs to `staff`, `everyone` and `localaccounts`, which the launcher's
own-group check refuses; git resolves a sandbox root under `/var` or `/tmp` to `/private/...`, which the workspace check
refuses; a config placed directly in `/etc`, a link to `/private/etc`, is refused (`/etc/anorak` works). The server's git
must be 2.40 or later for draft updates (`merge-tree --merge-base`), which Apple's `/usr/bin/git` (2.39) isn't: the
macOS installer puts Homebrew's first.

**A turn's processes.** macOS has no subreaper, so the agent host follows a turn's processes, and a terminal's or a sign-in's, through the process table and ends them before it lets the workspace go. What that can miss, and how an admin finds what a killed launcher left running, is in [agents.md](agents.md#the-sandbox) (Processes on macOS); the macOS install docs repeat it for users.

## The test node

CI deploys the builds of `develop` and of this repo's pull requests to the test node, `anorak-ci-test`, never a fork's,
once every other CI job passed (the `deploy-test` job, which runs only on the self-hosted runners). A push to
`develop` that merges exactly what a pull request's run already deployed doesn't deploy it again. It reaches the node
over SSH as `deploy`, whose address is the `ANORAK_TEST_HOST` secret, so it is in neither the repo nor the logs, and
copies the build's amd64 binary, `release.json`, `SHA256SUMS` and `install.sh`, as a release carries them, and
`tools/deploy-node.sh` there. `tools/deploy-node.sh` then runs as a systemd unit of the node's own, one deploy at a
time, while the runner only waits (`tools/deploy-test.sh`), so a cancelled CI job never leaves a deploy halfway. It
pipes `install.sh` to bash, as the one-line install does, and installs or upgrades with `--full-backup` and `--containers` as the node's `deploy` account, so each deploy also checks
its rootless containers, keeping users and repos from one deploy to the next (the node is never reset, but an install
from before the account was moved aside once, with `--reset-legacy`, and the sentinel started anew with it), creates the
admin from the `PREVIEW_ADMIN_USER` and `PREVIEW_ADMIN_PASSWORD` secrets only when missing, checks the admin signs in,
the page's embedded script loads, and the private `deploy-sentinel` repo the first deploy made is still there. Last, it
turns agents on, as every deploy does whatever the switch says, and waits up to two minutes for the built-in agent host
to report in with its capabilities, every engine among them that the install found running here. Once per node it then runs
`anorak admin pipelines convert-triggers`, the dry run and then `--write` as the admin, both in the deploy's log, and
remembers it in `/var/lib/anorak-ci/converted-triggers` (a failed run warns and tries again next deploy). On the test node only, never through
`install.sh`, it also lets Anorak call the node's own loopback addresses (`loopback` added to `[security]
ALLOWED_HOST_LIST`, `EGRESS_MODE = lax` when unset, so nothing else changes) and trust one CA besides the system's: made
once on the node in `/var/lib/anorak-ci-ca`, never in the repo or the logs, readable only by `deploy`, limited to
`127.0.0.0/8` and `localhost` by name constraints, and given to `anorak.service` alone through `SSL_CERT_DIR` in the
drop-in `anorak.service.d/test-node.conf`, restarting Anorak only when one of them changed. The real-CLI check's
`personal-mcp` scenario needs both, for its https MCP server on `127.0.0.1`. When anything fails
after the deploy changed something, it puts back the backup that deploy took, and only that one; a deploy that changed
nothing leaves the node alone. Then the runner checks the node answers healthy as the build's version over the network,
the way people reach it.

`.github/workflows/container-check.yml`, run by hand from any branch of this repo, runs that branch's
`tools/check-containers.sh` on the node as `deploy`, under the deploys' lock, as the admin, prints what it found and
removes what it made, failing when it can't. It first reports what the account's rootless containers run on: Podman's
version, cgroups, network, runtime and storage, the controllers its user session gets, its subordinate IDs, the AppArmor
user-namespace switch, the devices, lingering, the socket, the images and free disk; a probe that fails fails the check.
Then it adds a runner container through the node's Anorak (`POST /api/v1/admin/actions/runners/containers`, see
[Containers](#containers)) with a label of its own whose job image is a pinned Alpine, which proves the server-made
runner authenticates, declares itself and takes jobs. It runs a workflow on it: a job container that reaches Anorak at
its ROOT_URL, a service container, and a job that must find no Docker (Add runner containers keep their Docker from jobs,
issue 651). Then, through `podman exec`, the runner's own Docker runs
`docker build` and privileged containers, one of which mounts the runner's `/` and must find none of the account's
files nor Anorak's data; then a job cancelled once its container runs,
which ends and leaves no container behind. Last it deletes the runner through the API and checks its row, container,
volume, unit and files are gone, removing them by hand when they aren't. Docker runs as root inside the runner, so
nothing needs a nested user namespace, which Ubuntu's `kernel.apparmor_restrict_unprivileged_userns` would refuse; the
job steps run `sh` there, as the job image is Alpine. On the test node (Ubuntu 24.04, Podman 4.9.3 with CNI, cgroups v2
with cpu, memory and pids) the runner it started by hand passed on 2026-11-26, Docker inside only warning that it gets
no cpuset or io limits.

`.github/workflows/real-cli-check.yml`, run by hand on `develop`, tries the paths only fake engines test against the
node's real Claude Code, Codex and `tea`: a planning turn's
approval card (denied), also for a subagent's command, with the account's Claude Code permission rules by tool, `tea` opening a pull request, commenting and reading an issue, the driver as the author of the agents' commits, Claude Code's plan file and
ExitPlanMode, a Codex plan approved and built, an effort the Codex model refuses, the background memory review of
each engine, Drive files fetched with `docs_fetch`, and artifacts published with `publish_artifact` (from content and by
path, revised) and downloaded from the web, and the Drive mounted over WebDAV (`webdav`, issue 643): a throwaway
account with read-write and read-only tokens lists, writes, reads and moves files with a pinned, SHA256-checked rclone
downloaded into the check's folder (and `rclone mount` or `gio` when the node has FUSE or gvfs), checking each write's
revision on the Drive tab and the 403/404 refusals; it installs nothing. `tools/real-cli-check.sh` runs `tools/real-cli-check.go` on the node under the deploys' lock, as the
admin, in a private repo it makes and deletes at the end, with the task's build reviews off; its `scenarios` input runs
some of them. `workflow-move`, run only when named (`all` leaves it out), moves a migrated repo's workflows to pipelines
end to end: the Triggers card's button making the pipeline repo,
the agent's pipeline pull request (merged by the check), its triggers added turned off, its own pull request removing the
workflows, the triggers turning on at that merge, and its report naming the secret and runner label that didn't carry over;
it makes and deletes two more private repos. `personal-mcp`, also run only when named, proves a `sign-in: person` MCP
server with an OAuth MCP server the check starts on
`127.0.0.1`, its certificate signed by the node's CA: the admin connects it in Settings → Agents through its sign-in
page, a tool node and an agent node (Claude Code) run by hand call it, and the server must see the admin's own token on
each call; once disconnected, the tool node must fail with *hasn't connected* and the admin's Home list it under
**Needs your connection** (dismissed after). It makes and deletes a linked pipeline repo, and runs on Linux only, as
the node does. It spends real turns of the node account's logins, a memory review may change the admin's notes there,
and it reports what each path did, the host's log lines of the probed turns included, failing only on its own errors.

## Connecting to the test node

Anorak on the test node listens on every address of the node, on port 3000: open `http://<the node's address>:3000/`
and sign in as the `PREVIEW_ADMIN_USER` account. Git works over HTTP at the same address, and over SSH as
`git@<the node's address>` on port 2222 (`ssh://git@<the node's address>:2222/<owner>/<repo>.git`) once an SSH key is
added under the account's settings. Whether a machine can reach the node
depends only on the network between them.
