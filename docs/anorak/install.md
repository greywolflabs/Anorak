# Installing Anorak

`tools/install.sh` installs Anorak on a machine and upgrades it in place
. Everything Anorak runs, the server, the built-in agent host and
the agents, runs as the account that installs it, as T3 Code runs as whoever starts it: the script makes no account.
The install sets the account up with Claude Code and Codex for the agents (and OpenCode with `--opencode`, Gemini CLI with `--gemini`), and with rootless containers when asked
(see [Containers](#containers)); Actions runners come later.

## Requirements

A machine running Debian 13 or Ubuntu 24.04 or 26.04, `amd64` or `arm64`, with systemd, or Ubuntu 24.04 in WSL2 on
Windows 11 (see [Windows (WSL2)](#windows-wsl2)), or a Mac with Apple silicon on macOS 13 or later (see
[macOS](#macos)), and bash, and an account on it that isn't root, owns its home and can log in. The script needs root
once, to install what Anorak needs (ca-certificates, curl, git, iproute2, jq, tmux, libatomic1, which the Node.js
builds Anorak downloads need, and with
containers rootless Podman, subordinate IDs and lingering for the account), its binary and its services, and asks for
`sudo` when it isn't root; nothing it installs runs as root. Anorak runs as `--install-user`, or as whoever ran `sudo`,
or the account it asks for, and stays that account: an upgrade never moves it to another, or to an account whose UID
changed.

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
with `--token-file FILE`, a file holding a token that can read it; the upgrade command site admins see for a new
release (templates/admin/update_offer_command.tmpl) is production's, and on such an install (`install-source` says
`token`) it ends with `--token-file TOKEN_FILE` for them to fill in.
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
   as the version it installed; `anorak.service` restarts 2 seconds after Anorak exits, as `anorak web` does when a
   port it needs is taken, with no start limit (`StartLimitIntervalSec=0`), so it keeps trying until the port is free;
6. sets up the built-in agent host, the default host of every repository, which runs as the account too, with its
   agents and terminals in the account's `~/.anorak` (docs/anorak/agents.md, the sandbox's account mode): it makes the
   host's UUID and token once into `/var/lib/anorak/agent-host/runner.json` (the account's, 0600), records them with
   `anorak admin agents builtin-host`, the token on a pipe, writes `/etc/anorak/agent-runner-sandbox.json` (root's,
   0644, as the sandbox needs: the owner mapped to the account, tmux, Claude Code, Codex, OpenCode and Gemini CLI when found, and a `PATH` with
   `~/.local/bin`), and installs and starts `anorak-agent-host.service`. It needs no sudo rule: the host starts the
   sandbox's launcher itself. Claude Code and Codex are the account's own: each the one its login shell finds from a
   clean environment, or else, unless `--no-claude` or `--no-codex`, the one its official installer puts in
   `~/.local/bin`, run as the account: Anthropic's from its stable channel, and OpenAI's
   (`curl -fsSL https://chatgpt.com/codex/install.sh | sh`, without prompts), which also adds `~/.local/bin` to the
   `PATH` in the account's shell profile. OpenCode is found the same way, or else, only with `--opencode`, installed by
   its own installer (`curl -fsSL https://opencode.ai/v2/install | bash -s -- --version 2.5.0 --no-modify-path`, the
   release its config was checked on, pinned in `opencode_version`) into `~/.opencode/bin`, leaving the shell profile
   alone; it is in the config's engines when found. Gemini CLI needs Node.js 20 or later: the one the account's login
   shell finds as it finds the engines, or else Anorak's own in the account's `~/.local/share/anorak-node`
   (`node_home`). Only `--gemini` brings that one, as the account, with `anorak agent-runner node-setup --dir`:
   `acpinstall.EnsureCurrentRuntime` installs `acpinstall.Node`, the pin and checksums hosts use for npm agents
   (docs/anorak/agents.md), under the folder's `.runtimes` and points the folder's `current` at it, so
   `current/bin` stays the same when the pin moves, and removes a version it replaced. A version that is whole there
   is left as it is, not checked again: the folder is the account's, and its `npm install -g` adds to it. A later run,
   with or without `--gemini`, uses `current/bin/node` when it runs at 20 or later. When the download fails, doesn't match its
   checksum or has no build for the machine, `--gemini` says so and leaves Gemini CLI out, and the install goes on;
   `--uninstall` leaves the folder, with `--purge` too, as Gemini CLI stays. Gemini CLI is found
   the same way, or else, only with `--gemini`, installed with that Node.js's `npm` as the account
   (`npm install -g --prefix ~/.local @google/gemini-cli@0.73.0`, pinned in `gemini_version`, with
   `--ignore-scripts` on Anorak's own Node.js, as hosts install npm agents: only the optional `@github/keytar` is then
   without its built file, and Gemini CLI falls back to its own encrypted file) into `~/.local/bin`, and
   the `node` folder joins the agents' `PATH`, as its program starts with `#!/usr/bin/env node`. With `--gemini` the
   install then runs `anorak agent-runner gemini-setup` as root, which writes `agent.GeminiSystemDir`'s `settings.json`
   (`/etc/gemini-cli`, on macOS `/Library/Application Support/GeminiCli`, where Gemini CLI 0.73.0 reads them) for every
   Gemini CLI on the machine, the account's own use too; when it refuses, as with a system policy in that folder's
   `policies`, it says why and leaves Gemini CLI out of the engines. Their folders go first on the agents' `PATH`, as an
   npm install keeps its `node` there. One that doesn't run on the machine is left out, and the host runs no agents with
   it. It also puts tea, Gitea's command line, in `/usr/local/bin`, a pinned version checked against its pinned
   checksum, which the agents use for pull requests and issues; a failed download only means agents can't use it yet.
   When the account's login shell sets `CLAUDE_CONFIG_DIR`, `CODEX_HOME` or `GEMINI_CLI_HOME`, as its terminal runs it
   (`-l -i`, inside tmux), the sandbox's config keeps them as `engine_env`, so the agents use the logins its terminal
   signs in to; when the shell doesn't answer, the config keeps what it named before. The install never signs in: the
   owner connects Claude and Codex on **Settings → Agents**, which runs each one's own sign-in in a private terminal on
   the built-in host, or runs `claude` or `codex` once on the Terminal page of any repository (among its links in the
   task list on Home), and the host finds that sign-in by itself within two minutes.

A later run never rewrites `app.ini`, creates the owner account only when it is missing, never changing a password,
and leaves the agents switch and who uses agents as the admin set them. It keeps the built-in host's credentials,
records them again, writes the sandbox's config anew for the owner saved and the Claude Code, Codex, OpenCode and Gemini CLI it finds or installs, and
restarts the host with an upgrade, or when its config or service changed, as with a Claude Code found since, which
stops it with the server and backs up its folder with the data (a full backup adds the account's `~/.anorak`, never
the rest of its home).

### Windows (WSL2)

On Windows, Anorak installs in Ubuntu 24.04 inside WSL2 with the same script, single-user, or multi-user when WSL
hands the account's user session its memory, pids and cpu controllers (the container check stops it otherwise) and
ROOT_URL isn't WSL's default `localhost` (`multi_preflight` stops a multi-user install on a loopback ROOT_URL, which
people's containers can't reach)
(issue 594; native Windows is parked in
issue 593). The script takes a kernel whose
`/proc/sys/kernel/osrelease` holds `microsoft` (WSL 2's is `<version>-microsoft-standard-WSL2`) as WSL; everything
it does differently there runs only then, so Linux runs what it ran before:

- **No systemd:** instead of "this machine doesn't run systemd", it says how to turn systemd on (`[boot]`
  `systemd=true` in `/etc/wsl.conf`, then `wsl --shutdown`) and that a distro on WSL 1 needs
  `wsl --set-version <distro> 2` first. Ubuntu installed with `wsl --install` runs systemd by default.
- **Home:** it refuses an account whose home is on a Windows drive (`findmnt` type `9p`, `drvfs` or `virtiofs`), which
  doesn't keep the 0700 folders the agents' sign-ins live in.
- **Address:** a first install without `--domain` or `--root-url` writes `http://localhost:<port>/` as `ROOT_URL`, and
  `localhost` as `DOMAIN` and `SSH_DOMAIN`: Windows reaches WSL at `localhost` in both NAT and mirrored networking,
  while WSL's own address depends on the mode (Microsoft doesn't promise the NAT one; on WSL 3.0.5 it kept the same
  across restarts). The built-in host uses `127.0.0.1` on HTTP anyway. As every
  later run keeps `app.ini`, each run on WSL warns when `ROOT_URL` names an IPv4 address the machine no longer has
  (`hostname -I`), as an install from before this kept WSL's address of the day, which mirrored mode replaces.
- **Containers:** asked as on Linux, and set up the same way:
  WSL with systemd has cgroup v2 with the memory, cpu and pids controllers, `/dev/fuse` and unprivileged user
  namespaces. Before the question (or when `--containers` turns them on) a WSL with less than 6 GB of memory hears what it has and
  how to raise it (`memory=` under `[wsl2]` in `.wslconfig`), as WSL takes half of Windows' and a runner's memory is a
  limit, not a reservation. Runners reach the server at WSL's own address on Windows' internal network (172.x in NAT
  mode, see Runner containers below), and their jobs fetch from it too, as `ROOT_URL` is `localhost`.
- **Afterwards** it says where Windows opens Anorak. WSL stops a distro about 15 seconds after its last window closes
  ("systemd services will NOT keep your WSL instance alive", Microsoft's WSL docs) and starts none with Windows, so an
  interactive run offers to keep Anorak running and changes Windows only on a yes: `instanceIdleTimeout=-1` under
  `[general]` in the Windows account's `%USERPROFILE%\.wslconfig` (added under its `[general]`, or as a new one, and
  kept as it is when `[general]` sets one already, as WSL reads it nowhere else), and an
  `Anorak (WSL).lnk` shortcut in its Startup folder running `wsl.exe -d <distro> --exec /bin/true`, minimized. It runs
  PowerShell through WSL's interop as the account, with `-EncodedCommand`, taking the distro's name from the nearest
  process up the tree that has `WSL_DISTRO_NAME`, as sudo drops it (interop works without `WSL_INTEROP`). A
  "no" is kept as `keep_running=no` in the install state and not asked again; a `--non-interactive` run, a "no", a
  distro name that isn't plain letters, digits, `.`, `_` and `-`, or Windows not answering gets a pointer to the user
  docs' "Keep Anorak running" instead.

The by-hand check on the Windows 11 test VM is in [release-checks.md](release-checks.md#windows-wsl2).

### macOS

On a Mac with Apple silicon, Anorak installs single-user with the same script
, in step 3's layout
([Where Anorak keeps things](#where-anorak-keeps-things-on-linux-and-macos)). `uname -s` saying `Darwin` sets
`macos=true`, and every macOS line runs only then; a command that differs goes through a small helper whose Linux
branch is the command Linux ran before, so Linux and WSL run what they ran before.

- **bash 3.2.** `sudo bash` on macOS is `/bin/bash` 3.2, and a piped script can't start itself again under Homebrew's
  bash, so what runs on macOS uses nothing newer (no `mapfile`), and an array that may be empty expands as
  `${a[@]+"${a[@]}"}` under `set -u`.
- **Preflight:** `arm64` only (an Intel Mac is refused), macOS 13 or later (`readlink -f` came with 12.3), and from
  Homebrew in `/opt/homebrew`: git 2.40 or later (the server's draft updates; Apple's is 2.39), tmux 3.2 or later, jq
  and flock (Homebrew's `flock` formula, for the install's lock). What's missing or too old is installed with
  `brew install` (which upgrades an old one) as the account that owns `/opt/homebrew`, as brew refuses root, and
  checked again. Without Homebrew, an interactive run offers to run Homebrew's own installer as whoever ran `sudo`, on
  the terminal, where it asks for their password itself; otherwise the script stops and points at https://brew.sh. The
  script then puts `/opt/homebrew/bin` first on its own `PATH`, and once it knows the account, checks the account runs
  Homebrew's git and tmux.
- **Accounts** come from Directory Services: `id` for the name, UID, group and its name, and `dscl -plist /Search -read`
  read with `plutil` for the home and login shell; the home's owner from `stat -f`.
- **Commands macOS lacks or takes differently:** `runuser` becomes `sudo -u` with the install's `PATH`, `timeout` a perl
  `alarm`, `env -C` a `cd` (macOS's `env` took `-C` only lately), `setsid -w` for the login shell's environment a perl
  fork with `POSIX::setsid` that ends the group after 30 seconds, `sha256sum` `shasum -a 256`, `stat -c` `stat -f`,
  `mv -T` a plain rename (the target is a link to a file), `realpath -ms` perl's `File::Spec->canonpath`, `find -printf`
  in `rotate` the names in order (each starts with the UTC time it was made), the kernel's UUID `uuidgen`, and
  `/proc/<pid>/exe` in the health check the program `lsof` lists among the server's text files under
  `/usr/local/lib/anorak`. `xargs -r` is a no-op flag there; its uses get macOS branches anyway.
- **Address:** a first install without `--domain` or `--root-url` uses the Mac's Bonjour name,
  `http://<LocalHostName>.local:3000/` in lower case as browsers send it (`scutil --get LocalHostName`), which works on
  the Mac and from its network and stays when a laptop changes networks; without one, the default route's address.
- **Logs:** `app.ini` gets `[log] MODE = file` with `[log.file] FILE_NAME = anorak.log`, Anorak's own daily rotation
  keeping 7 days, as launchd keeps no journal and appends a job's output to its file for ever. The server's and the host's
  output files (`server.log` and `agent-host.log` in `/var/lib/anorak/log`) are moved to `.1` when they're over 10 MB
  as their job starts; the dump's (`dump.log`) takes a few lines a night.
- **launchd jobs** in `/Library/LaunchDaemons`, root's (`wheel`), 0644, checked with `plutil -lint`, start at boot with
  nobody logged in (a LaunchAgent would wait for a login), and run as the account (`UserName`, `GroupName`,
  `InitGroups`):
  - `sh.anorak.server`: `anorak web`, `RunAtLoad`, `KeepAlive`, `ThrottleInterval` 2 and `ExitTimeOut` 90 (systemd's
    `RestartSec` and `TimeoutStopSec`), `HOME`, `USER`, `GITEA_WORK_DIR` and a `PATH` with `/opt/homebrew/bin` first,
    so the server finds Homebrew's git. Like systemd's `Restart=always`, `KeepAlive` restarts a server that exits, which
    `anorak web` does when a port it needs is taken.
  - `sh.anorak.agent-host`: `anorak agent-runner run`, `ThrottleInterval` 5, `ExitTimeOut` 60, and
    `AbandonProcessGroup`: the launchers sit in the host's process group, and launchd would otherwise kill what's left
    of the group when the host ends, so a SIGKILLed launcher would leave its workspace `recovery_required`; with it,
    they see the host go through kqueue and end their programs ([agents.md](agents.md#the-sandbox), Processes on macOS).
    No `SessionCreate`: the job runs outside the account's login session, so its programs don't reach the login
    Keychain, which stays locked after a restart until someone logs in. The macOS by-hand check records where Claude
    Code keeps a sign-in made with **Connect** under the job.
  - `sh.anorak.dump`: `StartCalendarInterval` 03:00 (launchd runs one missed while the Mac slept when it wakes, as
    `Persistent=true`), running as root `/usr/local/lib/anorak/anorak-dump`, a script the install writes, which makes
    `/var/run/anorak` and the lock (macOS has no `systemd-tmpfiles`, and may clear `/var/run` at boot), takes the lock
    with Homebrew's `flock`, runs `anorak dump` as the account with `sudo -u`, and keeps the last 7. Login Items shows it
    as `anorak-dump`. The upgrade's clean-up removes only `anorak-<version>-<digest>` binaries, so the script stays.
  - Starting a job loads it (`launchctl enable`, then `bootstrap`, or `kickstart` when it's loaded), stopping one boots
    it out and waits until `launchctl print` no longer finds it (`ExitTimeOut` and 10 seconds), so a changed plist
    takes effect when its job next starts, as a changed unit does after `daemon-reload`. Running is `state = running`
    in `launchctl print`, and the main process its `pid`.
- **Not on macOS:** runner containers (no question; `--containers` says why and leaves them off; no
  `containers.json`) and the Codex sandbox check (macOS's own sandbox, Seatbelt, needs no package). tea is pinned for
  `darwin-arm64` too, and so is Antigravity CLI (`darwin-arm/cli_mac_arm64.tar.gz`, checked with `shasum -a 512`, as
  macOS has no `sha512sum`).
- **Releases:** the binary is `anorak-<version>-darwin-arm64`, in `stage` and `verify` alike; a release without one
  makes the script say it has no macOS build and change nothing. A `--local-binary` macOS marked as downloaded
  (`com.apple.quarantine`) is refused with the `xattr -d` line to run once the person trusts it, rather than lifting
  Gatekeeper's mark for them; curl downloads carry none.
- **Backups:** the install state records `os=macos`; `--restore` reads the backup's state and refuses another system's
  before it stops anything, on both systems. bsdtar won't extract through `/etc` and `/var`, links into `/private`, so it
  puts the files back with `-s` mapping `etc/` and `var/` to `private/etc/` and `private/var/`, keeping bsdtar's refusal
  of `..`, absolute paths and links the archive makes, as GNU tar refuses them on Linux.
- **Afterwards** a first install says where macOS lists the jobs (**Login Items & Extensions**, where turning them off
  stops Anorak), and that a Mac with FileVault on starts Anorak only once someone types the password after a restart.

The by-hand check on the macOS test VM is in [release-checks.md](release-checks.md#macos).

## Containers

`--mode single` (the default) or `--mode multi` sets who uses the install:
`--mode multi` installs multi-user afresh, reruns one installed multi-user before, or switches a single-user one
([Switching to multi-user](#switching-to-multi-user)); a later run without `--mode` keeps the install's mode,
and `--mode single` on a multi-user one is refused, as there is no way back. A single-user install's agents run as the
account, so it needs no containers; they are for Actions runners. Multi-user also runs each person's agent host in a container from
the agent host image every release carries (docs/anorak/releases.md; docs/anorak/agents.md, A person's container), and a
multi-user install sets it up: it refuses a Mac and an account that runs its own rootless Docker before anything
changes, as people's containers need Podman; downloads the image for this machine with the binary and checks it the
same way, against `SHA256SUMS` and the `images` of `release.json` (amd64 only for now, so an arm64 machine stops there);
after the container setup below, loads it into the account's Podman, unless an image with its ID is there already,
once the account's container storage has the image's unpacked size and a tenth more free and `/var/tmp` the archive's
size, and tags it `localhost/anorak-agent-host:<version>`; and records its ID and start contract in `containers.json`
(`agent_host_image`, `agent_host_image_contract`) once the install or upgrade has finished, so a failed one keeps the
record before it. An upgrade leaves the image before in place, so a restore still has it. `--local-image FILE` gives a
`--local-binary` multi-user install its image. A first interactive install asks whether to set them up (default yes), and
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
restart doesn't download them again. Its IDs are the account and the 65536 after it (`UIDMap=0:0:65537`, as a
single-user install's whole map), below every person's slot, so a runner kept after a switch to multi-user shares no ID
with people's containers. A unit made before that takes the map at its next restart; on multi-user, where the switch
restarted it with the account's whole map, startup fences it as below (a `.restart` marker, then stop, ending a job it
runs, new token, start), and a fleet's long-lived runner (`FleetRunnerConfig` 3) takes no job and is replaced once its
job ends (issue 351, part C3). The server makes the runner itself and hands it only its own credentials, in
`~/.local/share/anorak/runners/<name>/.runner` (0600), so no registration token goes into the container; the runner
takes act_runner's default labels (`ubuntu-latest`, `ubuntu-24.04`, `ubuntu-22.04`, Gitea's runner images, which have
bash). It starts in the background, its first start downloading the image; the runner's page shows the unit's state, and
`journalctl --user -u <name>` its log. Deleting the runner, alone, in bulk or through the API, stops it and removes its
container, volume, files and unit, ending a job it runs. At most 4 such runners, as each takes up to 3 GB and 2 CPUs. A
runner reaches Anorak at the machine's own address (`runners.address`: the default route's source address and
`HTTP_PORT` with ROOT_URL's path, on a plain-HTTP server on every interface, else ROOT_URL), over `Network=slirp4netns`; Reconcile and the
fleet pass write a changed address into `.runner` for the runner's next start, as WSL's can change with each boot. Its
jobs fetch code and call the API at ROOT_URL, as the task context's `server_url`, `api_url` and `repositoryUrl` say,
except on a loopback ROOT_URL (WSL's `localhost`), where jobs on Anorak's own runners (Add, fleet and trial: a site
runner with one of their names whose state folder holds its `.runner`) get that address instead (`runners.JobURL`),
so a ROOT_URL that works keeps the links jobs write. A loopback ROOT_URL with no such address (HTTPS, one listen
address, no default route) is refused. The event payload, LFS and submodule URLs keep ROOT_URL. Slirp4netns works
where Podman 5 defaults to pasta: on Ubuntu 26.04 jobs ran with the install's default ROOT_URL, the machine's address.
A `--domain` without hairpin NAT is untested. With the account's rootless
Docker there is no Add runner, as Quadlet is Podman's; `--no-containers` hides it, while runners added before keep
running until deleted. A newer Anorak with a newer image rewrites their units at startup, and each takes the image at
its next restart. A job's Docker reaches the runner's own credentials, so these runners give their jobs none: their
`config.yaml` sets act_runner's `docker_host: "-"`, and startup rewrites an older one with a fresh token and restarts
the runner, ending a job it runs, before the new token reaches it.
A fenced runner's `.restart` marker says `started` once it has its token, and goes only when its unit is active: until
then the server starts it again, waiting 10 seconds and then twice as long each time, up to 5 minutes.

### People's containers (multi-user)

On a multi-user install every person, the owner included, has their own agent host in a container on the server,
always running (docs/anorak/agents.md, A person's container). A fresh multi-user install sets up no built-in host,
lets whoever can write to a repo use agents (`anorak admin agents owner --policy writers`; a single-user install lets only
the owner, and later runs keep what the admin chose) and saves the instance as multi-user (`anorak admin agents mode
multi`, which refuses an instance without the install's people's containers or whose built-in host still serves it, so
it never half-converts a single-user one, and which, the first time, also runs the agents of repos that never picked a host in
each person's own container; Site Administration → Agents shows both lines). The server, as the account,
makes each container a Quadlet unit `anorak-person-<user id>` under the account's systemd, like the runners above:

- **Caps.** `--memory 4g --memory-swap 4g --cpus 2 --pids-limit 4096` by default. `containers.json` holds them as
  `person_limits` `{"memory", "cpus", "pids"}` beside `max_people`; an admin may change them there (memory as `<n>m` or
  `<n>g`, at least 512m; cpus 0.5 to 64; pids 256 to 65536), the install keeps them on a later run, and a running
  container takes them at its next start. Multi-user needs the user session's memory, pids and cpu controllers: the
  container check fails without them rather than warning.
- **How many.** `--max-people N` (default 16, at most 256, saved in the install state) sets how many people can have a
  container; each holds a uid/gid slot until their volume is gone. The install warns when `max_people` times the memory
  cap is more than the machine's memory and swap. An idle container (host running, no agent) takes about 40 MB of memory.
- **Slots and subordinate IDs.** Slot `k` maps the container's IDs 0-2047 to the account's namespace IDs from
  `65537 + k × 2048`, after the account and the 65536 runner containers use, so no two people's files or processes,
  nor a person's and a runner's, share an ID. The install gives the account `65536 + max_people × 2048` subordinate user and group IDs in all, adding a range
  after every one in use when it has fewer, and migrates Podman when its map changes (that stops the account's running
  containers, which systemd starts again). The server refuses to make a container while the account's map doesn't
  cover every slot.
- **What it gets.** The person's volume `anorak-home-<user id>` at `/home/agent` (labelled with the person and the slot),
  the server's binary read-only (`/usr/local/bin/anorak`, resolved at each start, so an upgraded server reaches the host
  at its next restart), the host's credentials as the Podman secret `anorak-host-<user id>` (`/run/secrets/anorak-host`,
  0400), `--security-opt no-new-privileges`, `--stop-timeout 60` with `TimeoutStopSec=90`, `Restart=always`. No host
  sockets and no other mounts. Its network is slirp4netns (`Network=slirp4netns`, as the runners') with full internet
  and the machine's loopback closed: Podman 5's default, pasta, gives the container the machine's own address, where an
  address ROOT_URL such as the install's default would lead back into the container (issue 351,
  part C3); ROOT_URL's name is mapped to the machine (`--add-host <name>:host-gateway`) when the server answers there
  itself: its own `--domain`, or a name that resolves to one of this machine's addresses. A proxy elsewhere is reached as
  people reach it; a loopback ROOT_URL is refused (409 `loopback_root_url`).
- **Kept sessions.** A person's container keeps sessions as every host does, unless a site admin turns them off on its
  host page (Site Administration → Agents, the host, **Kept sessions**;
  issue 1528). The person's volume holds all a kept session needs (docs/anorak/agents.md, A person's container): Anorak's
  record of it and the engine's own session files. So a task's next message continues its session after the container
  restarts, after an upgrade or a reboot. Without the record the next message starts a new session: **Delete files**
  removes the volume with everything in it, and **Remove** then signing in again makes a new host, which sets the old
  one's records aside (the engines' files stay in the volume, unused). With the record but not the engine's files, the
  engine refuses the session and the same message starts a new one.
- **Disk.** Volumes have no quota, and each slot's own ID map makes Podman keep its own copy of the image's layers
  (about 1.1 GB per person with today's image, on top of the image itself). Podman makes it at the container's first
  start, holding every other Podman command of the account for those minutes (about 5 on a slow disk). A start cut
  short copies again from the beginning, and two copies at once slow each other down, so a person's unit may take
  30 minutes to start (`runners.PeopleWait`), and the server's commands for people's containers (making, removing, the
  reconcile) wait as long instead of 30 seconds: after an upgrade the copies run one after another. A sign-in or
  removal carries on after its browser stops waiting, for an hour at most and not past a server stop. The list (the API's `volume_bytes`, null
  when Podman can't measure it, and `anorak admin agents containers`, run as the account with `--config` and
  `--work-path` as the install does) shows the disk each person's volume uses, without those copies or the image.
- **Starting.** A person starts their own container with **Sign in to Claude** or **Sign in to Codex** on Settings →
  Agents (`POST /user/settings/agents/host`, only ever for the person signed in), which shows how far it is and opens
  the sign-in terminal once their host reports in (docs/anorak/agents.md, A person's container). A site admin can also
  start anyone's with `POST /api/v1/admin/agents/containers/{user_id}`. Both are refused while an upgrade drains
  people's hosts (409 `upgrading`), and when every place is taken (409 `no_slot`: the person is told to ask a site
  admin, a site admin how to make room).
- **Listing, removing.** Site Administration → Agents lists people's agent hosts: "N of M places used" (rows and
  volumes holding a slot, out of `max_people`), each container's caps from `containers.json`, and per person the
  container (Running, Getting ready, Didn't start, Stopped, Being removed, Removed with files kept, Left over), the
  image (current, or old until it is made again after an upgrade), the volume's disk and the host's last report. When
  the containers can't be read (Podman or `containers.json` failing), it says why and still lists people's hosts.
  **Remove** retires the person's host; their container comes down once its retirement is over, and their volume stays
  (their files and sign-ins come back when they sign in again). **Delete files**, for a person without a host, deletes
  their volume and frees their place; it is checked again when clicked, so a person who signed in again meanwhile keeps
  everything. The same through the API: `GET /api/v1/admin/agents/containers` and
  `DELETE /api/v1/admin/agents/containers/{user_id}` (`?volume=true` removes the volume too, with everything in it, and
  frees the slot), refused while the person has an agent host, active or retiring. A container that didn't start shows
  why in `journalctl --user -u anorak-person-<user id>` as the account.
- **Reconcile.** At start and every two minutes the server keeps containers in step with hosts and people: every host,
  active or retiring, gets a running container (a retiring one finishes its retirement inside); a container whose host's
  retirement finished or was forgotten goes, with its volume and slot once the person is deleted, keeping them while
  the person exists (their logins come back with their next container); a removal cut short is finished; a container
  or secret no record names goes unless its person has a host, and a volume no record names stays, coming back as a
  kept slot when its label's slot is free, or listed as a conflict, which refuses that person's container until an admin
  removes the volume.

Upgrades, backups and restores of people's containers are under [Upgrading](#upgrading) and [Backups](#backups).

### Switching to multi-user

Running the script with `--mode multi` on a single-user install switches it (TJ's decision 7 in
issue 351). It runs on Linux and WSL2 on amd64, as multi-user does; macOS is
refused. Before Anorak changes it checks and sets up what multi-user needs: the account's rootless Podman with
people's subordinate IDs and the user session's controllers (refused for an account with its own rootless Docker),
and the agent host image, loaded into the account's Podman. That setup is the account's, not Anorak's: a run refused
later keeps it, and the next one reuses it. Anorak stays single-user until the restart. Then, like an upgrade (with a
version change it is one too):

1. it says what changes and asks to restart Anorak (or `--allow-restart`); once approved, the install state journals
   the switch (`switch=`, the release and who uses agents), so any rerun carries on with that release;
2. it stops the built-in agent host and the server, and takes a backup as an upgrade does, the single-user install to
   go back to, which the journal then names (a recorded backup that is gone stops a rerun, as it is the way back); a
   backup that fails clears the journal and starts Anorak again, changing nothing;
3. after the binary and the migration, it writes `containers.json` and, with the server stopped, runs `anorak admin
   agents switch-multi`, one database transaction: the instance becomes multi-user, repos that never chose a host and
   those that chose the built-in host run their agents in each person's own container, the default host goes,
   whoever can write to a repo may use agents, and last the built-in host
   starts its retirement (docs/anorak/agents.md, Removing a host): it takes no new work, the turns it held stop, and it
   saves the work its workspaces hold before the server deletes it. The install state says `mode=multi` from here;
4. it starts the server and the retiring built-in host, whose service now restarts only on a failure, as it ends once
   the server deleted it. A host with nothing left may finish at once. The script doesn't wait for the retirement: it
   says what the retirement waits for (`anorak admin agents builtin-status`), and Site Administration → Agents shows
   it. A retirement that can't finish (`recovery_required`) waits there for an admin, who can forget the host.

The owner then signs in again with **Sign in to Claude** or **Sign in to Codex** on Settings → Agents, which makes
their own container: no login is copied from the account. Every later run of the script asks the server about the
built-in host: while it retires its service keeps running; once the server deleted it, the run signs its config off
(`agent-runner unregister`, which deletes `/var/lib/anorak/agent-host/runner.json` only when the host's spool says its
retirement finished; a forgotten host's config is renamed `runner.json.forgotten` and its folder kept, and the run says
so once) and then removes its service. Nothing of the host's is deleted before that. A run that can't read where the
host stands fails a switch, keeping its journal, and only warns on a later run.

A run cut short is finished by running the script again (`--mode multi` or none): the journal makes it carry on as a
switch with the same release (another release is refused until it finished), keeping the backup it took first, and
every step runs again safely. To go back, `--restore` that backup, which also clears the journal: the single-user
install returns with its built-in host set up again and started (`/var/backups/anorak/rollback-host` marks such a
restore until then, so one cut short and run again still does it), and people's containers stop (found by their unit
files, or by their `anorak-host-<id>` secrets when a setup was cut short; a restore that can't look stops before
changing anything), their secrets go and their unit files move into the restore's `failed` folder; their volumes stay, so
a later switch finds them again (`--uninstall --purge` removes them).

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
backup that fails changes nothing and starts the old version again (on a multi-user install, people's containers too). Then it switches the binary, migrates and starts
it, and checks the service runs that binary and answers healthy with its database as the new version. The previous
binary stays. `--result-file FILE` writes what the run did: `outcome=` `fresh`, `unchanged`, `upgraded`, `switched`, `reinstalled`,
`restored`, `failed-before-change` or `failed-after-change`, and `snapshot=` the backup it took. `--progress-file FILE`
is the upgrade helper's: the script, as root, adds a `<unix time> <step>` line to that file at each of an upgrade's
milestones ([The upgrade helper](#the-upgrade-helper)), and a write that fails never stops the run.

When the migration or the health check fails, Anorak stays stopped and the script names the backup to put back. It
never starts the old binary on a database the new one may have migrated. `--restore FILE` puts a backup back: it first
checks the backup holds its install state and binary and nothing outside what a backup holds (Anorak's settings and
data, the binary it names in Anorak's own folder, and the account's agents' folders), then what is there moves to `/var/backups/anorak/failed` (the
last 2 kept), the backup's files return (all of `/var/lib/anorak` for a full backup, its data folder otherwise), and
its binary starts again. `--restore-last` puts back the last backup taken while the install answered healthy.

On a multi-user install an upgrade also moves people's containers to the new release:

- **The prompt** lists the people's containers that run (`anorak admin agents containers --running`), which restart.
- **The drain.** While the old server still answers, the install runs `anorak admin agents drain --wait <n>m`
  (`--drain-wait MINUTES`, default 10, 0 not to wait): people's own hosts get no new turns (a queued one shows
  "Paused: Anorak is being upgraded"), and it waits until their running turns end or the wait is over, saying whose are
  left. A turn still running then stops with its container and carries on after the restart, resumed from the host's
  spool or, when its lease ran out meanwhile, as a new attempt from the conversation, which asks again for an approval
  it was waiting on. The hold lasts the wait plus 5 minutes at most, and every server start ends it.
- **Then** the server stops, then every `anorak-person-*` unit (as the account, waiting up to 180 seconds), so neither a
  grant nor the server's reconcile starts one in between; a container that doesn't stop starts the old server again and
  changes nothing. The backup follows; `--full-backup` adds people's volumes (below).
- **After the migration**, before the new server starts, `containers.json` gets the new image, so the server's first
  reconcile makes each person's container again on it, once: it stops it, gives its host a new token, writes the
  secret and the unit, starts it, and only then records the image and the token's hash, so a run cut short anywhere
  is made again by the next pass. A container already on the image just starts again, taking the new binary.
  `GET /api/v1/admin/agents/containers` (or the CLI above) shows each one's `image_current`.
- **Pruning.** Once no container is left to make again, the server removes the agent host images
  (`localhost/anorak-agent-host:*`) that neither `containers.json`'s `agent_host_image` nor its
  `keep_agent_host_images` name, nor any person's unit file: the install keeps there the image recorded before and the
  one of each upgrade backup it keeps, so `--restore` and `--restore-last` find theirs. Podman keeps one a running
  container uses.
- **A restore** of a multi-user backup first checks that the image its containers ran is still in the account's
  Podman (else it names the release archive to load again), then stops the server and people's units, removes every
  person's `anorak-host-<id>` secret, so whatever server starts next gives each host a new token (the restored
  database holds older tokens' hashes than the secrets), and puts the files back. A full backup's volumes come back
  journaled in `/var/backups/anorak/restore-volumes`: the list is checked whole first (one entry per person, each slot
  once, below `max_people`, every archive there and readable; a multi-user full backup without the list is refused); every current volume the backup names is exported into
  `/var/backups/anorak/restore-volumes.d` and read back before any is removed; then each is removed, made again with
  the backup's labels and imported. A run cut short is finished by running the same restore again (an install says
  so), never exporting a volume half put back; what the volumes held before ends up in the `failed` folder's `volumes`.
  Volumes the backup doesn't hold stay; one whose slot the backup gives another person gets a warning, and its
  person's container waits until one of the two is removed. The server's reconcile then makes every container again.

Every run holds `/run/anorak/install.lock` (`/var/run/anorak/install.lock` on macOS), which the nightly dump also takes, so two never overlap; the folder is root's own, made at each boot by `systemd-tmpfiles` on Linux and by the dump job's script on macOS.

An install from before, whose server ran as a `git` account, is refused: `--reset-legacy` stops it and moves its
`/etc/anorak`, `/var/lib/anorak` and nightly dumps to `/var/backups/anorak/legacy-<time>`, keeping them and the `git`
account, and installs afresh as the account. It does that only once the account, the binary and the owner account's
options checked out, so a run that would fail leaves the old install running; a run cut short carries on with the
same folder (`/var/backups/anorak/legacy-reset` names it), moving the settings, which mark the install as from before,
last. A first install that stops halfway carries on, as the same account, when the script runs again.

### The upgrade helper

`tools/upgrade-helper.sh` lets the server ask for an upgrade without being root (the Upgrade button,
issue 1748). It runs as root, only when asked, and does one thing: upgrade
to production's newest published release with that release's own `install.sh`.

**Where the install came from.** Every run of the install script that ends with Anorak answering records it as
`source=` in the install state, and for the server, which can't read that, in `/etc/anorak/install-source` (root's,
0644, one word):

- `release`: downloaded without `--token-file` from production's repository (`repo=` in the script is
  `greywolflabs/Anorak`, as promote writes it into a release);
- `token`: downloaded with `--token-file`, or from another repository, such as this one's releases;
- `local`: `--local-binary`, as the test node's deploys.

An install from before keeps no source, read as unknown, until its next run. A `--restore` brings back the backup's own
`/etc/anorak`, which records the source of the binary it puts back (none, for a backup from before).

**Who sets it up.** The release build writes the helper into the release's `install.sh`
(`release.StampInstaller`, into the empty heredoc of `helper_script`), so the repository's copy of the script carries
none. A run whose source is `release` and whose script carries the helper sets it up, as below; any other run removes
whatever it finds of it, and `--uninstall` removes it all, with its folder, keeping only the proxy in the install
state. A `--restore` leaves it as it is, and so does the helper's own run of a release's script that carries no helper
(`--progress-file` given). A run that fails leaves it as it was.

Its folder is `/var/lib/anorak-upgrade`, root's, outside `/var/lib/anorak`, which the account owns. Each root path is
checked to be no link, of its type and root's, writable by no one else, before the script uses it:

| Path | Owner | What it holds |
| --- | --- | --- |
| `requests/` | the account, writable by no one else | the server's requests: an empty file named `upgrade-v<version>`, the version the admin was shown |
| `status/` | root, readable by the account (Linux: the account's group, 0750; macOS: `wheel`, 0750, and an ACL entry that lets the account alone list and read it, as every account's group there is `staff`) | `steps`, `result`, `refused` and `log`, below |
| `work/` | root only | the last upgrade's `install.sh`, `SHA256SUMS`, the release list for a minute, and the install script's output (its last 16 MiB) |
| `proxy` | root only, `0600` | optional: one line, the proxy for GitHub (`http://`, `https://` or `socks5://`), from the install state's `proxy=` |
| `hold` | root | there after an upgrade that may have left Anorak down: nothing runs until root removes it |
| `last-start`, `lock` | root | when the last upgrade started; one run at a time |

The script itself is `/usr/local/lib/anorak/anorak-upgrade-helper` (root's, 0755), written to a temporary file and
renamed over the old one, so a helper running the install script that writes it reads on in its old copy.

**What starts it**, on every system with an empty environment and no startup files
(`/usr/bin/env -i /bin/bash --noprofile --norc <script>`), whenever `requests/` isn't empty and once at every boot,
which finds an upgrade a restart cut short:

- **Linux and WSL2:** `anorak-upgrade.path` (`DirectoryNotEmpty=` the request folder, `WantedBy=paths.target`) starts
  `anorak-upgrade.service`, a `Type=oneshot` with no time limit, `StartLimitIntervalSec=0`, `KillMode=process` (what
  the install script started stays when the helper ends, as with a run by hand) and `WantedBy=multi-user.target`, the
  boot run. The script writes both, enables them, and starts the path unit (restarts it when its file changed). It
  never stops or restarts the service, which runs the install script during an upgrade; the service's changes apply
  from its next start.
- **macOS:** the launchd job `sh.anorak.upgrade` in `/Library/LaunchDaemons`, with `QueueDirectories` the request
  folder, `RunAtLoad` (the boot run) and `AbandonProcessGroup`, its output in `work/helper.log`, which the helper
  empties past 1 MiB. A changed plist is loaded again unless the job runs, and then at its next load.

Both start the helper again while the folder isn't empty, so a request that arrives as a run ends is never lost. A run
leaves entries there only when the folder is unsafe, a removal failed or another run holds the lock; it then waits 10
seconds before it ends, so it starts again at most every 10 seconds, the pace of launchd's own throttle.

**A run.** Started directly, it starts itself again with an empty environment, `bash --noprofile --norc`, and its own
`PATH`; it never takes a proxy, `PATH` or curl setting from whoever started it, nor from the account or `app.ini`. It
checks its folders and `/etc/anorak/install.state` are root's and writable by no one else (else it stops, saying
why), and that `requests/` is a folder, not a link, of the account the install state names. A run that finds another
running leaves the requests to it, and that one looks at the folder again once its upgrade ends. It removes every entry
of `requests/`, at most 64 a run, as the account: a file, link or pipe by unlinking its name, a folder with what is
in it. Only a plain file (one link) whose name is `upgrade-v` and a release tag counts; it is never opened.

**Refusals**, each a line added to `status/refused` (the last 20 kept), `at=<unix time> reason=<reason>
version=<asked> newest=<newest release> retry_after=<unix time>`:

| Reason | When |
| --- | --- |
| `not-a-request` | an entry that isn't a plain file named for a release tag (its name isn't written) |
| `request-folder-unsafe` | `requests/` is a link, someone else's or writable by others; nothing in it is touched |
| `not-removed` | the request couldn't be removed, so it isn't acted on |
| `held` | `hold` is there |
| `not-newer` | the version isn't newer than the installed one |
| `too-soon` | an upgrade started less than 10 minutes ago (`retry_after`); refusals don't count, so asking again after `not-newest` works at once |
| `check-failed` | GitHub's release list didn't load |
| `not-published` | no published release has that tag |
| `not-newest` | it isn't production's newest release any more: `newest` names it, to be asked again |

**The newest release** is what `latest` in `tools/promote.sh` picks: of the published releases (every page of
GitHub's list, at most 2,000, else the check fails), the highest stable one or, before there is one, the highest
pre-release. A refusal may use the list read in the last minute, so repeated requests don't read it again; an upgrade
starts only on a list read for it.

**An upgrade.** It downloads that release's `install.sh` (at most 2 MiB) and `SHA256SUMS` from the repository its own
copy names (production's in a release, as for `install.sh`), checks the script against `SHA256SUMS` and that it
installs that tag, and runs it with `--non-interactive --allow-restart --result-file`, which keeps the install's mode
and account from its state, and `--progress-file status/steps` when the script takes that option. When it ends
`failed-after-change`, the helper runs the same script with `--restore <snapshot>` at once. Steps go to
`status/steps`, one line each, `<unix time> <step>`: the helper's `accepted`, `downloaded`, `upgrading`, then the
install script's own, `waiting-for-agents` (multi-user, while it drains people's turns), `stopping`, `backed-up`,
`switched` (the new binary in place and the database migrated) and `started` (answering as the new version), then
`restoring` when it puts the backup back, and `finished`; the log is published at each of the helper's steps.
`status/result`:

- `id=`: the start's unix time, which is also the time on `steps`' first line
- `version=`, `from=`: the version asked for, and the one installed before
- `outcome=`: `running`, `upgraded`, `failed-before-change`, `restored`, `restore-failed`, `interrupted` or `unknown`
- `reason=`: why it failed, `download`, `checksum`, `install` or `helper`
- `snapshot=`: the backup the upgrade took
- `error=`, `restore_error=`: the install script's last line, of the upgrade and of the restore
- `started=`, `finished=`: unix times

`status/log` is the last 64 KiB of the helper's lines and the install script's output.

**When it may have left Anorak down** (`restore-failed`, `interrupted`, the machine having stopped mid-upgrade, or
`unknown`, the install script ending without a result), it writes `hold` and keeps `work/`. The log ends with what to
run:

```
sudo bash /var/lib/anorak-upgrade/work/install.sh --restore <snapshot>
```

Any run of the install script that ends with Anorak answering healthy, that `--restore` or an install or upgrade,
removes `hold`, as it shows Anorak runs again. Without a snapshot, see what the log says.

**The server's side** (`services/upgrade`, the Upgrade button, rules 4 and 6 to 10 of
issue 1748). The button shows only when `install-source` says `release`
and the helper's folder is as the script leaves it: `/var/lib/anorak-upgrade` root's and `requests/` the server's
account's, neither a link nor writable by anyone else; elsewhere the box and card show the command to copy. A site
admin's **Upgrade now** (the admin pages' sign-in, admin and cross-origin checks) first saves the ask in the app state,
with the version, the time and the status folder's baseline (the result's `id`, `refused`'s last line), then creates
`requests/upgrade-v<version>` through a handle on the checked folder (`os.OpenRoot`), never following a link. The
version must be the offer shown, or the `newest` the helper named when it refused this ask as `not-newest`. Only the
baseline tells this ask's result (a greater `id`, the same version) and refusal (a later line naming its version or
none) from older ones, so the restarted server picks up where the old one was. **Withdraw** removes that one request
after a minute without `accepted`; it counts only when that removal wins, as the helper acts only on a request its own
removal took. Every ended result the server reads is kept 7 days in the app state, and each site admin sees each once
(`admin.upgrade_seen`). A watcher reads `status/` every 2 seconds while an ask is under way and keeps "Anorak is
upgrading" on every page, sent to open pages over `/-/ws` (topic `site`), from the ask until `stopping`. Files are read
without following links, at most 64 KiB (the log 128 KiB), and shown only as text.

**What a forged request can do**, from anything running as the account: ask for the upgrade an admin would do anyway,
to production's newest release, at most once in 10 minutes, which still interrupts work while Anorak restarts.

**A restricted network:** GitHub's API (`api.github.com`) and its release downloads must be reachable from the
server, through the proxy in `proxy` when there is one, which the install script gets too. The helper hands it to
curl in its environment, which only root reads, never in its arguments. The install script saves it from
`--proxy URL` (`--no-proxy` for none); a later run without either keeps the one saved, or with none saved takes
`https_proxy`, `HTTPS_PROXY`, `all_proxy` or `ALL_PROXY` from its own environment. A password in `--proxy URL` shows
in the process list while the script runs, as any argument does. The script's own downloads use its environment's
proxy, as before.

## Uninstalling

`--uninstall` removes Anorak on Linux, WSL2 and macOS, keeping its data unless `--purge` (or a yes at the prompt that
names each folder) removes it too; it takes no install option. It finds the account as the state's `user`, which must
still have its `uid` (`--install-user` naming another account fails), else `--install-user`, else `SUDO_USER`, and holds
the install lock when `flock` is there. Before anything stops it writes `phase=uninstalling`
in `install.state`; then it stops the services (systemd units, or the launchd jobs and, on macOS, every program left
with `ANORAK_SUPERVISED` in its environment or running one of Anorak's binaries), stops the account's runner
containers and moves their Quadlet files, matched by the exact names `services/anorak/runners` gives them, to
`~/.local/share/anorak/runners/.uninstalled` (the server's `Reconcile` drops a runner whose unit file is missing),
backs up the data as an upgrade does, noting it as `last_good_backup` and `uninstall_backup`, and removes the
services, the upgrade helper with `/var/lib/anorak-upgrade`, the binary, its link, `$libdir`, the lock folder and `tea` when it's the very file the script downloads and
wasn't there before the first install (`tea=theirs`). Kept data ends at `phase=uninstalled`.

The next install run on an `uninstalling` or `uninstalled` state reinstalls: it first stops Anorak and backs the data
up when an uninstall cut short didn't, then binary, services, the parked runner files put back before the server
starts, migration, the built-in host, `phase=installed`, outcome `reinstalled`. `--restore` on such a state, or with
the uninstall's own backup, keeps `phase=uninstalled` until the services, the parked runner files and the built-in
host are back, so a retry brings them back too; `/var/backups/anorak/restore-pending` names the backup meanwhile,
outside the `/etc/anorak` it moves aside, and an install finding it says to run that restore again. A reinstall
whose Anorak doesn't stop changes nothing.

`--purge` writes `phase=purging`, removes the runner containers (live and parked unit files, containers, their
`-docker` volumes and the fleet's cache volumes), the agent host images tagged `localhost/anorak-agent-host:<version>` (one a
container still uses stays, and the uninstall says so), `~/.local/share/anorak`, `~/.anorak`, `/var/lib/anorak`,
`/var/backups/anorak`, and `/etc/anorak` last, each only at its exact path. Until it finishes, an install or a restore
refuses to run and says to finish the purge, and a plain `--uninstall` finishes it; a purge whose account's home can't be found stops before removing anything, as the
records and the folders go together. A fresh install that finds `~/.anorak` without `/var/lib/anorak` moves it to
`~/.anorak-old-<date>` (with `-2`, `-3`, … when taken) before it makes anything.

## Backups

`anorak-dump.timer` (the `sh.anorak.dump` job on macOS) runs `anorak dump` every night at 03:00, as the account, into `/var/backups/anorak/nightly` (0700), keeping
the last 7. It runs while Anorak does, so it isn't one consistent snapshot of the database and the repositories; the
upgrade backups, taken while Anorak is stopped, are. Both hold secrets, so only `root` and the account read them.

On a multi-user install, an upgrade's `--full-backup` also holds people's volumes, their homes with their engines'
sign-ins: with their containers stopped, each `anorak-home-<id>` is exported as the account
(`podman volume export`) into a private staging folder in `/var/backups/anorak` (every file 0600 root from the start),
read back, and stored under `anorak-volumes/` in the backup with `volumes.json` (each volume's person and slot), so
its files come back owned by the same slot. It needs twice the volumes' size free there and says so before it starts.
The default backup, and the nightly dump, leave people's volumes out.

Running as the account means the server, like its agents, can read and change everything the account can, and the
account everything of Anorak's: it is the person's own system, trusted as their own programs are.

## Where Anorak keeps things on Linux and macOS

Anorak keeps the same paths on every system it installs on
, so the docs, support and agents learn one layout. The macOS
column is what `install.sh` sets up on a Mac ([macOS](#macos)), single-user only. On macOS, `/etc` and `/var` are links into `/private` on the writable data volume, outside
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
| where the install came from | `/etc/anorak/install-source` | the same | root, 0644 |
| the upgrade helper (a production release's install only) | `/var/lib/anorak-upgrade` ([The upgrade helper](#the-upgrade-helper)), `/usr/local/lib/anorak/anorak-upgrade-helper`, `anorak-upgrade.path` and `.service` | the same folder and script, the launchd job `sh.anorak.upgrade` | root, 0755; `requests/` the account's, 0700 |
| services | systemd units in `/etc/systemd/system` | launchd jobs `sh.anorak.server`, `sh.anorak.agent-host` and `sh.anorak.dump` in `/Library/LaunchDaemons`, and the dump's script `/usr/local/lib/anorak/anorak-dump` | root |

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
looks accounts up with `getent` on Linux, and with `id` and `dscl` on macOS, which has no `getent`.

**Backups across systems.** An upgrade backup is a rollback point for the machine that took it, holding the binary
that ran there, so it is put back only on the same system: `install.sh` records `os=macos` in the install state on a Mac,
and refuses another system's backup on either before it stops anything (a state that records none is Linux's). The
nightly dump is the copy meant to move between machines: since the paths are the same, a Linux dump should go back on
macOS, and the other way, as the dump docs describe, with `RUN_USER` set to the new machine's account. That is untried
until the macOS by-hand check on issue 600 does it, and the user docs
don't say it until then.

**Terminals and sign-ins.** macOS hosts have terminals and sign-in terminals as Linux hosts do
. tmux 3.2 or later comes from Homebrew: the sandbox config's
`tmux` is `/opt/homebrew/bin/tmux` on Apple silicon, and its `path` has `/opt/homebrew/bin`, before the system's
folders, for git and the engines too; `install.sh` installs
them and writes both. Claude Code keeps its sign-in in the account's login Keychain on macOS, which a host started from
a Terminal window reaches; the host's launchd job runs outside that login session, so the macOS by-hand check confirms
where a sign-in made through Anorak is kept, and that turns read it back, under the job. Codex keeps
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
must be 2.40 or later for draft updates (`merge-tree --merge-base`), which Apple's `/usr/bin/git` (2.39) isn't:
`install.sh` puts Homebrew's first on the server job's `PATH` and the sandbox config's `path`.

**A turn's processes.** macOS has no subreaper, so the agent host follows a turn's processes, and a terminal's or a sign-in's, through the process table and ends them before it lets the workspace go. What that can miss, and how an admin finds what a killed launcher left running, is in [agents.md](agents.md#the-sandbox) (Processes on macOS); the user docs' "Install on macOS" repeats it for users.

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
ExitPlanMode, a Codex plan approved and built, a command a Codex sub-agent runs (asked and denied), an effort the Codex model refuses, the background memory review of
each engine, Drive files fetched with `docs_fetch`, and artifacts published with `publish_artifact` (from content and by
path, revised) and downloaded from the web, and the Drive mounted over WebDAV (`webdav`, issue 643): a throwaway
account with read-write and read-only tokens lists, writes, reads and moves files with a pinned, SHA256-checked rclone
downloaded into the check's folder (and `rclone mount` or `gio` when the node has FUSE or gvfs), checking each write's
revision on the Drive tab and the 403/404 refusals; it installs nothing. `added-repos` makes two throwaway repos, starts a task in one with the other added, lets Claude Code commit a probe file in both in one build turn, opens both pull requests with Open pull request and merges them with Merge all, checking both merged and the journal's `repo_pr.merged` and `merge_all.finished`, all through the API (the pages have their own tests). `engines` (issue 1012; `acp` is its old name) runs last and alone, for each engine the owner is signed in to on the built-in host, Claude Code, Codex, the ACP engines and agents from the ACP list alike: the sign-in as Settings shows it, a task whose first command card is allowed and must run and whose second is denied, each card matched to its command, a pipeline agent node (on the ACP engine one saying it has no tools of its own, elsewhere one giving an output back), a planning turn that asks to change nothing, a turn stopped in its middle after which the next message's turn runs, and a turn the same attempt finishes after `sudo -n systemctl restart anorak-agent-host`, only while the host's spool (`-spool`) holds no attempt but the probe's (one it takes in the moment before the restart is named in the report and resumed like the probe's), waiting for the host to be online again; a route starts only in the check's first 60 minutes and stops at its 72nd, leaving cleanup its time before the unit's 80, and says so; node, planning and restart only on versions the engine list checked, never for agents from the ACP list, and each step it can't try says why. `model-servers`, named only, runs after it, the same steps for Claude Code, Codex and OpenCode on model servers: on a fake the check serves on loopback (`services/anorak/modelfake`, scripted by probe words in the prompt), which it adds as the owner's model server with an agent per engine for the run and removes after, with any an earlier run cut off left (the owner's own servers named `real-cli-check real-cli-check-…` on loopback, where only the fake serves, and their agents; when those can't all go, the scenario doesn't run), and on every agent the owner has on a model server of their own, so a real model's run needs one; for each route it reports whether the engine's requests reached the fake and the header names of any that carried a credential other than the fake's own key, such as a sign-in of the same person, and keeps no header value. `shares`, named only, proves Drives on shares against a real Samba server, a pinned `crazymax/samba` image the check runs in a rootless Podman container of the install account on a free port of 127.0.0.1 (so the node's `[security] ALLOWED_HOST_LIST` must allow loopback), with a throwaway Samba user, its container and volume removed at the end (and by `tools/real-cli-check.sh`'s trap after a killed check), changed from "another computer" with the pinned rclone's `smb` backend: an empty Drive tested, connected and written through the API, files added there listed as added and a PDF's text found after Check now, a change there listed, in History, refused as a stale edit and kept when the edit goes through, a file deleted there in Deleted files and restored onto the share, a Drive pipeline (one approval node) started once by a file added there, a Claude Code build turn listing, reading and writing it, a WebDAV write by a throwaway writer of the repo, the server stopped (unreachable, 503) and started again (ok), a second Drive with five files and a name clash connected with Keep and switched back, the share's own files unchanged, as the site admin, a Drive on a folder in the check's own folder changed beside Anorak, and the Samba place, opened by the check itself, refusing a name the share has for a new file (also one another computer takes while the file streams in, with nothing standing for the name meanwhile) and for a file or folder renamed onto it, with the share's files unchanged and no temporary or empty file left, and a file keeping its version when its folder is renamed. Its three repos and the account go at the end. `preview`, named only, runs after `engines`: the check's repo gets a small Python web app (the node has Python 3, not Node.js), and for each engine the owner is signed in to on the built-in host a build turn starts it with `start_app` (the card allowed once), which must journal `x.preview.started` and keep running after the turn; then, as a browser signed in at ROOT_URL (`-root-url`, which `tools/real-cli-check.sh` reads from app.ini; its requests for ROOT_URL's host and for preview names under the preview domain go to Anorak's own port on the node, with their own `Host`, as the node needn't reach its own proxy), it asks for a pass. Without a `PREVIEW_DOMAIN` the real page must be refused (`not_set_up`) and the browser's checks don't run. With one, it redeems the pass at the preview's own name, sees the page with its marker and the helper, its script and a WebSocket upgrade, and tries step 4's ways in there: the used pass again, a request another site started, a POST from a foreign origin, the preview's name with another port, a browser without the cookie, Anorak asked from the preview's origin, the API with only the sign-in cookie, and a reader of the repo asking for a pass (a throwaway account, removed after). Either way Stop the app must journal `x.preview.stopped` (`driver`), and with a domain the preview must stop serving it. The test node runs Preview's default, on (`tools/deploy-node.sh` drops a `PREVIEWS` its app.ini had). `kept-sessions-one`, `-two` and `-three`, named only and each alone (the check refuses one named with anything else), measure the kept-sessions trial: one Claude Code task of up to 20 short build messages on a throwaway repo of five generated Go files, started as the web composer starts one (no title, so its first turn is asked to name it), sent twice, with the built-in host's `keep_sessions` off and on (`-two` starts with it on, so the order isn't always the same), the second arm sending only as many messages as the first finished. For each arm it changes `keep_sessions` in the host's own file (`-runner-config`, written through a file beside it and read back, never printed; `false` for off, and no line for on, so the on arm runs the default: the host page's switch, which the check first reads on the built-in host's admin page and stops if it shows off or says the file decides), restarts the host only while its spool holds no attempt (it waits up to 4 minutes for one to end) and waits for it online, so nothing else should use the test node's Anorak meanwhile. While the switch is changed, a marker beside the host's file (`runner.json.kept-sessions-check`) holds what it was: the scenario's end puts it back and restarts the host, `tools/real-cli-check.sh`'s trap does after a killed check (`real-cli-check -restore-kept-sessions`), and so does the start of every later check, which fails while it can't; by hand it is setting `keep_sessions` back, `sudo systemctl restart anorak-agent-host` and removing the marker. A turn gets 5 minutes and an arm 30, its time in the queue included, inside the check's first 66, and a turn past its time is stopped. It reports per message what the host logged (whether the session was new, continued, or why it started new, with the names of what kept it from continuing and of the turn's rules and blocks that changed or went before a continued turn, only names the host can give, the time to the engine's first output, and the input, cache write, cache read and output tokens), the turn's cost (what it added to its session's running cost, as the engine reports it), the turn's time and its reads of the seed files, then both arms' totals over the messages both finished (`INCOMPLETE` when not all 20, `INCONCLUSIVE` when under three in four of the on arm's turns among those messages continued, `MISMATCH` when an arm's claimed costs don't add up to what the host logged of its sessions' running costs), and from the pushed files how many of the changes asked for are there and carry the comment a rule in message 2 asked for, and per arm who named the task (the message whose `set_title` call succeeded in a turn that completed with its title, and whether that title stands or the title job's, which drops the agent's when it comes first, else that neither stands yet; Anorak's title job alone; or nobody), and the task's pull request with its state and the message whose tea call opened it, or that tea's call failed or never came; each a failure when it isn't so. It spends up to 40 Claude Code turns and their memory reviews. `kept-sessions-pause`, named only and alone, measures a kept session after a pause longer than the prompt cache lives: five Claude Code tasks on throwaway repos, started the same way, a warm one, then a short one (messages 1 to 3 above) and a long one (messages 1 and 2, four messages that each read a generated 1,100-line text file whole with the Read tool, then message 3), each with the switch off and on. With the switch off it sends the warm task's first message and the off arms' messages, with it on the on arms', then waits 65 minutes from the last of those turns' end, past the hour the node account's cache writes live; then, with the switch still on and the host's spool empty, the warm task's second message, which warms the prompt prefix all of the account's sessions share (Claude Code's own), and the on arms' messages after the pause, then with the switch off the off arms'. After the pause each arm first gets "Answer only OK", one request that costs what the pause does and not any work, then message 4, and the long arms a question they can answer without reading again only if they still have a file read before the pause in mind. The messages before the pause must end by the check's 40th minute and everything by its 125th, and the workflow gives this scenario alone 140 minutes for its unit and 160 for its job, so it holds the test node and a runner about 100 minutes and at most 160, and the node's deploys wait meanwhile. It reports the trial's rows with each turn's cache kind and context and the pause's length, and per size the first message after the pause in both arms (the session, cost, cache write and read, the context before the pause, on's cost as a share of off's and per 1,000 tokens it wrote more), the messages after it, and the recall's answer and reads; `INCONCLUSIVE`, with every reason, unless the warm task's message after the pause completed, each on message before the pause after the first continued, each pause is at least 61 minutes, the host ran no attempt as the messages after it began, the OK ran in one attempt and called no tool, continued with a cold cache (reading no more of it than the warm task's message after the pause, a new session that reads only the prefix all sessions share) in the on arm (or started new for the pause, as a host with the rule does) and started new in the off arm, without telling a reference block again, the tokens and the cache's kind were logged for every message up to it, and the long arms read the four files whole without their context falling by a fifth, as at a compaction. It spends about 30 Claude Code turns. `kept-sessions-long`, named only and alone, measures a long kept session with big tool output: one Claude Code task of 28 messages, with the switch off and then on as the trial's, on a throwaway repo of the five Go files and sixteen generated 1,100-line text files: messages 1 and 2 above, eight rounds of two messages that each read one of the text files whole with the Read tool and one change, then the question on a file read at message 4 and a last change, so the on arm's session grows to about 500,000 tokens (a model whose window is 200,000 makes Claude Code compact it first). The trial's limits hold. It reports the trial's rows with each turn's requests, cache kind, context, window and a compaction the host logged, the totals, then the token prices fitted to every row with each row's cost checked against them, per message the on arm's context before it, both arms' requests and costs and the context at which continuing would have cost what starting new did (the break-even of that message alone), the largest context, the recall, each arm's requests per change message, the cost of one reset of the on arm's session at each counted change message (that message costs the off arm's, each later one reads the context the reset dropped fewer times) and the reset that pays most, and from the change messages that count (both rows complete, the on one continued without telling a reference block again, the off one new, before any compaction of the on arm's) the median, smallest and largest break-even and the size rule's N, the median rounded up to 10,000, or why there is none: `INCONCLUSIVE`, with every reason, unless the prices explain every row (within 2% or $0.002), both arms finished at least 24 messages, every on message after the first continued (but the one after a compaction) and every off message started new, every row has its claimed cost and context, ran in one attempt and has its tokens line with `requests=` and a one-hour cache, the host's journal could be read, each read message read its file whole in one Read call, the on arm's context never fell by a fifth without a compaction, and at least six change messages count; no N either when the largest break-even is over twice the smallest, fewer than two counted messages had less context than N or more, or N is past 900,000. It spends up to 56 Claude Code turns. `kept-sessions-heavy`, named only and alone, is `kept-sessions-long` with changes of many requests, on Haiku: six rounds, 22 messages, each change asked in seven steps of their own (read the file, read SUMMARY.md, change, `git diff --stat`, commit, `git log --oneline -1`, push), so the on arm's session grows to about 400,000 tokens. Haiku's prices rise five times past 100,000-token prompts, so it reports the claimed cost as the run's usage and prices every comparison with Sonnet 5.5's (input $2, cache write $4, cache read $0.10, output $10 per million) instead of fitting them; `INCONCLUSIVE` as `kept-sessions-long`, but for the fit, with at least 17 messages and four counted change messages, and also when a turn ran another model, over a third of an arm's change messages made fewer than five requests, an arm didn't push every change asked for, the on arm's context stayed under 300,000 tokens, or Claude Code compacted it. Its comparisons reprice Haiku's work: Sonnet may do the same messages in other requests and tokens. It spends up to 44 Claude Code turns of Haiku. `kept-sessions-codex`, named only and alone, is the trial's measurement with Codex: the same messages, limits and switch handling as `kept-sessions-one`, off then on, with Codex's gpt-6-luna when the host's Codex lists it, else its default model, at its default effort. Codex reports no cost, so the totals are by kind (uncached input, cached input, output, requests) with a weighted figure as a proxy for what they cost (cached input at a tenth of uncached and output at eight times, OpenAI's published ratios for its GPT-5 models), and what a new thread at the last message read; `GO` when the on arm used less uncached input and less by the weighted figure and lost nothing the off arm kept (the changes and the rule's comments in the pushed files, the task's name and its pull request), `NO GO` otherwise, and `INCONCLUSIVE`, with every reason, when not all 20 messages finished in both arms, a turn's tokens weren't logged, an arm's pushed files couldn't be read, under three in four of the on arm's messages after the first continued, or the two figures disagree. It spends up to 40 Codex turns. `tools/real-cli-check.sh` runs `tools/real-cli-check.go` on the node under the deploys' lock, as the
admin, in a private repo it makes and archives at the end, so the task a push notification links to still opens (it
keeps the newest five, `-keep`, and deletes its older ones; one where something may still run is deleted at once),
with the task's build reviews off; its `scenarios` input runs
some of them. `workflow-move`, run only when named (`all` leaves it out), moves a migrated repo's workflows to pipelines
end to end: the Triggers card's button making the pipeline repo,
the agent's pipeline pull request (merged by the check), its triggers added turned off, its own pull request removing the
workflows, the triggers turning on at that merge, and its report naming the secret and runner label that didn't carry over;
it makes and deletes two more private repos. `personal-mcp`, also run only when named, proves a `sign-in: person` MCP
server with an OAuth MCP server the check starts on
`127.0.0.1`, its certificate signed by the node's CA: the admin connects it in Settings → AI → Agents through its sign-in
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
