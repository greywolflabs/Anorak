---
title: Install and upgrade
head:
  - tag: title
    content: "Install Anorak on Linux, Windows (WSL2) or macOS"
description: Install Anorak on Linux, on Windows through WSL2 or on a Mac with its install script, invite people, upgrade, back up, restore and remove it.
---

Anorak installs with one script on Linux, on Windows through WSL2 and on a Mac. Everything runs as your own account:
the server, the built-in agent host and your agents. The script makes no system account.

## Pick your system

| | Linux | Windows (WSL2) | macOS |
|---|---|---|---|
| System | Debian 13, Ubuntu 24.04 or Ubuntu 26.04, with systemd | Windows 11, with Ubuntu 24.04 in WSL2 | macOS 13 or later |
| Processor | `amd64` or `arm64` | a PC that runs WSL2 (checked on `amd64`) | Apple silicon (M1 or later) |
| Packages | from `apt`, by the script | from `apt`, by the script | from Homebrew, which the script offers to install |
| Codex's sandbox | `bubblewrap`, plus its AppArmor profile on Ubuntu 24.04 | `bubblewrap` | built into macOS |
| Runner containers | yes | yes | no |
| Starts | at boot | when you sign in to Windows, [if you let it](#keep-anorak-running) | at boot, with nobody logged in |
| Address | `http://<your machine>:3000/` | `http://localhost:3000/` | `http://<your Mac's name>.local:3000/` |
| | [Install on Linux](#install-on-linux) | [Install on Windows](#install-on-windows-wsl2) | [Install on macOS](#install-on-macos) |

On every system you need:

- a normal account, not root, that owns its home folder and can log in. Anorak runs as this account.
- `sudo`, to run the install script: it installs the packages Anorak needs, its binary and its services, on every
  install, upgrade and restore. Nothing it installs runs as root.
- free ports: 3000 for the web (or 443 and 80 with a domain) and 2222 for Git over SSH. If one is taken when Anorak
  starts, Anorak stops and its service starts it again a few seconds later, until the port is free.

## Install on Linux

On Debian 13, Ubuntu 24.04 or Ubuntu 26.04, on `amd64` or `arm64`, with systemd, run this on the machine, as the
account Anorak will run as:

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

### Codex's sandbox

If you plan to use Codex, install the `bubblewrap` package too: Codex runs a task's commands in a sandbox it builds.
On Ubuntu 24.04 the sandbox also needs bubblewrap's AppArmor profile:

```sh
sudo apt install bubblewrap apparmor-profiles
sudo install -m 0644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/
sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
```

The agent host's preview browser needs none of this: the install gives its box a copy of bubblewrap of its own, which
only Anorak's account can run, and on Ubuntu 24.04 an AppArmor profile for that copy alone.

The script warns when Codex's sandbox doesn't start. Without it, a Codex task asks before every command, even one that
only reads, and a planning turn can't run commands at all. Windows (WSL2) runs without AppArmor, so it needs only the
`bubblewrap` package, and a Mac needs neither: Codex uses macOS's own sandbox there.

### Check the script first

To read the script before running it, or to install another release, download it from the release with its checksums
and check it. Each release carries its own `install.sh`, which installs only that release:

```bash
version=v0.3.0-beta.5   # the release to install
mkdir -p ~/anorak-"$version" && cd ~/anorak-"$version"
wget -q https://github.com/greywolflabs/Anorak/releases/download/"$version"/{install.sh,SHA256SUMS}
grep '  install.sh$' SHA256SUMS | sha256sum -c -
sudo bash install.sh
```

## Install on Windows (WSL2)

On Windows 11, Anorak runs inside WSL2, Windows' built-in Linux, in Ubuntu 24.04. It's the same install as on Linux,
for you alone: inviting people works, but agents run only for you, as on Linux.

1. Right-click Start, open **Terminal (Admin)** and install WSL with Ubuntu 24.04. Restart Windows if it asks.

   ```powershell
   wsl --install -d Ubuntu-24.04
   ```

2. Ubuntu opens and asks for a username and a password. That's the Linux account Anorak runs as.
3. Check that Ubuntu runs systemd, which it does by default: `ps -p 1 -o comm=` prints `systemd`. If it prints
   something else, add these two lines to `/etc/wsl.conf` (`sudo nano /etc/wsl.conf`), run `wsl --shutdown` in
   PowerShell and open Ubuntu again:

   ```ini
   [boot]
   systemd=true
   ```

4. In Ubuntu, run the one-line [Linux install](#install-on-linux).
5. Open `http://localhost:3000/` in your Windows browser.

The install sets Anorak's address to `http://localhost:3000/`, as Windows reaches WSL at `localhost` in both of WSL's
networking modes, while WSL's own address depends on the mode. Only this PC opens that address. Git over SSH works at
`ssh://git@localhost:2222/<owner>/<repo>.git`.

### Keep Anorak running

WSL stops Ubuntu, and Anorak with it, about 15 seconds after its last Ubuntu window closes, and it doesn't start
Ubuntu when Windows starts. The install offers to change both, and asks first:

- it sets `instanceIdleTimeout=-1` under `[general]` in your `%USERPROFILE%\.wslconfig`, so WSL doesn't stop a Linux
  it runs when it's idle. That applies to every Linux in WSL on this PC, so they all keep their memory until
  `wsl --shutdown`. When your `.wslconfig` sets `instanceIdleTimeout` under `[general]` already, the install leaves it as it is.
- it adds an **Anorak (WSL)** shortcut to your Startup folder, which starts Ubuntu when you sign in to Windows.
  **Task Manager → Startup apps** lists it, where you can turn it off.

It takes hold the next time WSL starts: after a Windows restart, or once you run `wsl --shutdown` and open Ubuntu
again. To make the same changes yourself, run these in PowerShell, as yourself rather than as admin (with your
distro's name from `wsl -l` in place of `Ubuntu-24.04`):

```powershell
Add-Content "$env:USERPROFILE\.wslconfig" "`n[general]`ninstanceIdleTimeout=-1"
$s = (New-Object -ComObject WScript.Shell).CreateShortcut("$([Environment]::GetFolderPath('Startup'))\Anorak (WSL).lnk"); $s.TargetPath = "$env:WINDIR\System32\wsl.exe"; $s.Arguments = '-d Ubuntu-24.04 --exec /bin/true'; $s.WindowStyle = 7; $s.Save()
wsl --shutdown
```

### Change the address

To reach Anorak at another address, change `ROOT_URL`, `DOMAIN` and `SSH_DOMAIN` in `/etc/anorak/app.ini`
(`sudo nano /etc/anorak/app.ini`), then run `sudo systemctl restart anorak`.

To reach Anorak from other devices on your network:

1. Put WSL in mirrored mode, where it shares Windows' own network address: add these lines to
   `%USERPROFILE%\.wslconfig`, then run `wsl --shutdown` and open Ubuntu again.

   ```ini
   [wsl2]
   networkingMode=mirrored
   ```

2. Let other devices in, in PowerShell as admin:

   ```powershell
   New-NetFirewallHyperVRule -Name AnorakWeb -DisplayName "Anorak web" -Direction Inbound -VMCreatorId '{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}' -Protocol TCP -LocalPorts 3000
   ```

3. Change the address to Windows' own, such as `http://192.168.1.20:3000/`, as above (`ipconfig` shows it).

Right after switching modes, Anorak can take a few seconds longer to load: if its port is still taken when it starts,
it stops and starts again by itself.

### What's different on Windows

- **Your home folder must be on Ubuntu's own filesystem**, such as `/home/<you>`, not on a Windows drive under
  `/mnt/c`: Windows drives don't keep the permissions that protect your agents' sign-ins. Keep your repositories
  there too.
- **Runner containers** work as on Linux: the install asks about them (yes by default), and **Add runners** starts
  [runners](#containers-for-actions-runners) in Ubuntu. Their jobs fetch code from the address WSL has on Windows'
  internal network (such as `172.22.129.161`), as `localhost` inside a container is the container. That address can
  change when WSL restarts, which Anorak follows by itself. You keep opening Anorak at `localhost`.
- **WSL gets half of Windows' memory** by default, which runners share with Anorak and your agents: on a PC with
  8 GB, WSL has about 4 GB. When it has less than 6 GB, the install says so: give each runner 1G or less
  (**Memory each** in Add runners), or give WSL more: set `memory=` under `[wsl2]` in `%USERPROFILE%\.wslconfig`,
  such as `memory=6GB` on a PC with 8 GB, then run `wsl --shutdown` in PowerShell and open Ubuntu again.
- **Codex** needs only the `bubblewrap` package, no AppArmor profile: `sudo apt install bubblewrap`.
- **Backups:** the upgrade backups and the nightly ones stay inside Ubuntu, in `/var/backups/anorak`. To copy or move
  the whole of Ubuntu, Anorak included, use `wsl --export Ubuntu-24.04 <file>.tar` and `wsl --import`. The copy opens
  as your account and runs Anorak with everything in it; the export only warns that it can't keep the terminal's
  `tmux.sock`, which Anorak makes again. Stop the original (`wsl --terminate Ubuntu-24.04`) before you start a copy:
  every Linux in WSL shares one network, so only one can have Anorak's ports.

## Install on macOS

On a Mac with Apple silicon (M1 or later) and macOS 13 or later, Anorak installs with the same script, for you
alone, as on Linux: inviting people works, but agents run only for you.

1. Install [Homebrew](https://brew.sh) if your Mac doesn't have it. Anorak gets git, tmux, jq and flock from it, and
   the script offers to install Homebrew itself when it's missing.
2. In Terminal, run:

   ```bash
   curl -fsSL https://anorak.sh/install | sudo bash
   ```

   `sudo` asks for your password. The script asks [what it asks](#what-the-install-does) on Linux, apart from containers.
3. Open the address it ends with, `http://<your Mac's name>.local:3000/`.

Releases up to 0.2.0-beta.5 have no macOS build, the file `anorak-<version>-darwin-arm64`: asked for one of them,
the script says so and changes nothing. To check the script first on a Mac, download the files with `curl -fsSLO` and
check them with `grep '  install.sh$' SHA256SUMS | shasum -a 256 -c -`.

The address uses your Mac's network name, the **Local hostname** under **System Settings → General → Sharing**. It
works on the Mac and from other devices on its network, and stays the same when a laptop moves between networks.
Git over SSH works at `ssh://git@<your Mac's name>.local:2222/<owner>/<repo>.git`. To use another address, give
`--root-url` on the first install, or change `ROOT_URL`, `DOMAIN` and `SSH_DOMAIN` in `/etc/anorak/app.ini` and
restart Anorak.

### Start at boot

Anorak runs as three launchd jobs, background services that start with the Mac, with nobody logged in, as your
account:

| Job | What |
|---|---|
| `sh.anorak.server` | the server |
| `sh.anorak.agent-host` | the built-in agent host |
| `sh.anorak.dump` | the nightly backup, at 03:00 |

- macOS says **Background Items Added** when they're installed, and lists them as `anorak` and `anorak-dump` under
  **System Settings → General → Login Items & Extensions**. Keep them on: turned off there, they don't run.
- With FileVault on, which new Macs have, a Mac that restarts waits for a password before it starts anything, so
  Anorak starts once someone types it.
- A Mac that sleeps doesn't answer. To keep Anorak reachable, stop the Mac sleeping by itself: on a desktop Mac, turn
  on **Prevent automatic sleeping when the display is off** under **System Settings → Energy**.

Where this page says `systemctl` or `journalctl`, a Mac uses:

| On Linux | On a Mac |
|---|---|
| `sudo systemctl restart anorak` | `sudo launchctl kickstart -k system/sh.anorak.server` |
| `sudo systemctl stop anorak` | `sudo launchctl bootout system/sh.anorak.server` |
| `sudo systemctl start anorak` | `sudo launchctl bootstrap system /Library/LaunchDaemons/sh.anorak.server.plist` |
| `journalctl -u anorak` | `/var/lib/anorak/log/anorak.log`, a new file each day, 7 days kept, and `server.log` beside it for what Anorak prints before its log starts |
| `journalctl -u anorak-agent-host` | `/var/lib/anorak/log/agent-host.log` |

The same `launchctl` commands take `sh.anorak.agent-host` for the agent host. The logs are your account's, so
`tail -f /var/lib/anorak/log/anorak.log` needs no `sudo`.

### What's different on macOS

- **Connect Claude in Anorak.** Connect Claude and Codex under **Settings → AI → Agents** once Anorak runs. The agent host
  runs in the background, outside your login, so it may not see a Claude Code sign-in you made in Terminal, which
  Claude Code keeps in your login Keychain, the Mac's own store for passwords. Codex keeps its sign-in in
  `~/.codex/auth.json`, as on Linux.
- **Homebrew's git first.** Anorak and your agents use Homebrew's git, as some of Anorak's features need a newer git
  than Apple's.
- **Runner containers aren't available on macOS**: they need systemd and rootless Podman, which macOS doesn't have.
  **Add runners** shows greyed out with the reason; register runners on a Linux machine instead.
- **Gemini CLI** runs on the Node.js on your login `PATH`, such as Homebrew's (`brew install node`), or on the one
  `--gemini` brings when you have none, and its settings are in
  `/Library/Application Support/GeminiCli/settings.json` (see [Gemini CLI](#gemini-cli)).
- **The macOS firewall**, when you've turned it on, may keep other devices from reaching Anorak until you allow
  `anorak` under **System Settings → Network → Firewall → Options**. An upgrade installs a new program, which you allow
  again. The Mac itself always reaches Anorak.
- **A task's programs.** On Linux the agent host adopts every program a task starts. macOS has no way to do that, so
  the host follows them itself and ends them when the task stops. A program that leaves the task's group, whose
  parent ends before the host sees it, and that clears the environment it was given can outlive the task. To find
  one, run `ps -A -E -ww | grep '[A]NORAK_SUPERVISED'`: every program a task starts carries that name, so this lists
  what's left.
- **Upgrade backups go back only on the system that took them**: the script refuses to put a backup from Linux back
  on a Mac, or the other way, before it stops anything.

## What the install does

On a first install, on every system, the script asks for:

1. **Your email**, for the owner account.
2. **A username**. It suggests one made from the email; press Enter to take it, or type another.
3. **A password**, twice.
4. **Whether to set up containers** for Actions runners, on Linux and Windows (yes by default; see
   [Containers](#containers-for-actions-runners)).

It ends with the address Anorak answers on ([Pick your system](#pick-your-system) has each system's). Open it, sign in
and go on with [Getting started](/getting-started/).

The install also:

- starts the built-in agent host, which runs your agents, and connects it to Anorak
- installs Claude Code and Codex for your account with their official installers, unless your account already has
  them (`--no-claude` and `--no-codex` skip that), and OpenCode and Gemini CLI only when you ask with `--opencode` and
  `--gemini` (or your account already has them). Antigravity the agent host installs the first time someone connects
  it, or the script does ahead of time with `--antigravity`. It never signs in to them: you do that in Anorak.
- installs `tea`, Gitea's command-line tool, which agents use for pull requests and issues
- on Linux and Windows (WSL2), installs the preview browser, a headless Chrome Anorak pins and checks, into
  `/usr/local/lib/anorak/preview-browser`, with `bubblewrap` and the libraries it needs, and its box's own copy of
  bubblewrap, which only Anorak's account can run (on Ubuntu 24.04 with an AppArmor profile for it). It will show apps in a task's
  Preview as a live picture. If it can't, the install goes on and the agent host's page says why
  ([Preview on an agent host](/agent-hosts/#preview-on-an-agent-host)).
- turns sign-up off. People join with an [invite link](#invite-people).
- runs Git over SSH through Anorak's own SSH server on port 2222, as `git@<your machine>:2222`, and leaves the
  system's SSH and your `~/.ssh` alone

Anorak keeps its files in the same places on every system:

| Where | What |
|---|---|
| `/usr/local/bin/anorak` | the `anorak` command |
| `/etc/anorak/app.ini` | Anorak's settings ([Gitea's config cheat sheet](https://docs.gitea.com/28/administration/config-cheat-sheet/) covers them) |
| `/var/lib/anorak` | the database, repositories and logs |
| `/var/backups/anorak` | backups |
| `~/.anorak` | your agents' and terminals' folders |
| `anorak.service`, `anorak-agent-host.service`, `anorak-dump.timer` on Linux and Windows, the `sh.anorak.server`, `sh.anorak.agent-host` and `sh.anorak.dump` launchd jobs on a Mac ([Start at boot](#start-at-boot)) | the server, the built-in agent host and the nightly backup |
| `/var/lib/anorak-upgrade`, `anorak-upgrade.path` and `anorak-upgrade.service` on Linux and Windows, the `sh.anorak.upgrade` launchd job on a Mac | the upgrade helper ([Upgrades from Anorak](#upgrades-from-anorak)) |

### Options

`wget -qO- https://anorak.sh/install | bash -s -- --help` (on a Mac, `curl -fsSL https://anorak.sh/install | bash -s -- --help`) lists all of them. The ones you're most likely to need:

| Option | What it does |
|---|---|
| `--domain NAME --accept-acme-tos` | serve HTTPS for `NAME` with a Let's Encrypt certificate, on ports 443 and 80 (first install only) |
| `--root-url URL` | the address people use, such as `https://git.example.com/` behind your own reverse proxy (first install only) |
| `--http-port N` | the web port, 3000 by default (first install only) |
| `--ssh-port N` | the port for Git over SSH, 2222 by default (first install only) |
| `--install-user NAME` | the account Anorak runs as, by default whoever ran `sudo` (first install only) |
| `--mode multi` | give everyone who can write to a repository their own agent host, or switch a single-user install (see [Using Anorak with a team](#using-anorak-with-a-team)) |
| `--max-people N` | how many people can have an agent host on a multi-user install, 16 by default |
| `--containers`, `--no-containers` | set up containers for Actions runners, or stop using them |
| `--opencode` | install OpenCode 2.5.0, the version Anorak was checked with, in `~/.opencode/bin`, when your account has none |
| `--gemini` | install Gemini CLI 0.73.0, the version Anorak was checked with (not yet checked on a Mac), in `~/.local/bin` with npm, when your account has none, bringing its own Node.js when your account has none at 20 or later, and write Anorak's settings for it (see [Gemini CLI](#gemini-cli)) |
| `--antigravity` | install Antigravity CLI 1.5.27, the version Anorak was checked with (not yet checked on a Mac), in `~/.local/bin` ahead of time, when your account has none or has another version there; without it, the agent host installs it the first time someone connects it (see [Antigravity](#antigravity)) |
| `--admin-user`, `--admin-email`, `--admin-password-file` | the owner account, without being asked |
| `--non-interactive` | never ask; fail instead |
| `--allow-restart` | restart a running Anorak for an upgrade without asking |
| `--full-backup` | back up the repositories too before an upgrade |
| `--proxy URL`, `--no-proxy` | the proxy the upgrade helper reaches GitHub through, kept for later runs, or none (see [Upgrades from Anorak](#upgrades-from-anorak)) |
| `--uninstall`, `--uninstall --purge` | remove Anorak, keeping its data or removing it too (see [Remove Anorak](#remove-anorak)) |

Behind your own reverse proxy (Traefik, Caddy, nginx and others), set `--root-url` to the public address and forward
it to the web port; Gitea's [reverse proxy docs](https://docs.gitea.com/28/administration/reverse-proxies/) have
examples. The [phone app](/phone-app/) needs HTTPS. Agent hosts reach Anorak at the address they were set up
with, not the public one: on an HTTP install the built-in host uses the web port on the same machine, so the machine
doesn't need to reach its own public address. On an HTTPS install it uses `ROOT_URL`, which the machine must reach.
To [mount the Drive](/drive/mount/), the proxy must also pass the WebDAV methods (`PROPFIND`,
`PROPPATCH`, `MKCOL`, `COPY`, `MOVE`, `LOCK`, `UNLOCK`) and the `Host` header unchanged, and allow request bodies and
timeouts for files up to `MAX_FILE_SIZE`.
The [Preview](/ai-workspace/preview/) needs nothing more from the proxy: its picture comes over Anorak's own address.
The real page needs a preview domain: see [A preview domain](#a-preview-domain).

### Gemini CLI

Gemini CLI is for Gemini Code Assist Standard or Enterprise and Code Assist for GitHub. Personal Google accounts use
[Antigravity](#antigravity) instead.

Gemini CLI runs on Node.js 20 or later. `--gemini` uses the one on your account's login `PATH`. When there is none,
the script brings Anorak's own into `~/.local/share/anorak-node` in your home: Node.js 26 from nodejs.org, the
download agent hosts use for [agents from the list](/agent-hosts/#on-each-host), checked against the checksum Anorak
pins for it. Your agents and the terminal you sign in with find it by themselves, and so does a later upgrade; to run
`gemini` in your own terminal too, add `~/.local/share/anorak-node/current/bin` to your `PATH`. When the download
fails or doesn't match its checksum, the script says so, leaves Gemini CLI out and installs the rest.

The script installs Gemini CLI 0.73.0 with `npm install -g --prefix ~/.local`, so the program is
`~/.local/bin/gemini`. On Anorak's own Node.js it adds `--ignore-scripts`, so no package runs an install step of its
own, as with agents from the list. Gemini CLI's keychain helper is then not set up, and Gemini CLI keeps what it would
put in the system keychain in an encrypted file of its own, as it does on a machine without a keychain.

The script then runs `anorak agent-runner gemini-setup` as root, which writes Anorak's settings where
Gemini CLI reads them: `/etc/gemini-cli/settings.json`, or `/Library/Application Support/GeminiCli/settings.json` on
macOS. That file applies to every Gemini CLI on the machine, including your own use of it outside Anorak. If the
machine has a Gemini CLI policy in the `policies` folder beside it, the setup refuses and the agents don't get Gemini
CLI. [What Gemini CLI may do](/agent-hosts/#what-gemini-cli-may-do) has what these settings change.

### Antigravity

Antigravity (Google's Antigravity CLI) is for everyone with a personal Google account. You don't need to install it:
the first time someone clicks **Connect** next to it in **Settings → AI → Agents**, the agent host downloads release
1.5.27 from Google, checks it against the checksum Anorak carries, installs it with the agents from the ACP list, and
opens the sign-in. Each person's own agent host does the same on a multi-user server.

To install it ahead of time instead, `--antigravity` installs its
release 1.5.27 as `~/.local/bin/agy`, from Google's own download for that release, checked against its SHA-512. It
doesn't run Google's installer or `agy install`, which take the newest release and change your shell's profile.
Anorak turns Antigravity's own updates off, in its agents and in the host's terminal, so a newer one arrives with the
Anorak upgrade that was checked with it. If it was updated anyway, for example by running `agy` yourself outside
Anorak, running the script again with `--antigravity` puts the checked release back and removes the old copies
Antigravity kept beside it. An `agy` you installed somewhere else than `~/.local/bin` is left as it is.
On Linux, Antigravity needs a processor with PCLMUL: on a virtual machine whose CPU type doesn't pass it on, the
script says so and installs the rest, and Antigravity doesn't show on the agents page. Change the VM's CPU type (for
example to `host`) and run the script again. [What Antigravity may do](/agent-hosts/#what-antigravity-may-do) has how
Anorak runs it.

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

Runner containers outside the fleet, which scripts add with `POST /api/v1/admin/actions/runners/containers` (as the
container check does), keep running, show as `Container` on
the Runners page and go with Delete. Each takes up to 3 GB of memory and 2 CPUs, at most 4 of them. They give jobs no
Docker: `docker build` and `docker run` in a step fail, while service containers and `uses: docker://` steps still
work. Add runners offers to remove one whose labels it takes, and the fleet counts each in its capacity check.

[Removing Anorak](#remove-anorak) stops every runner container and keeps its files, which a reinstall starts again;
`--purge` removes them with their volumes and caches.

Fleet runners use Docker's containerd image store inside, which keeps an image both packed and unpacked, so each takes
more disk than an older runner container. A template with an image recipe is built in a builder container,
`quay.io/buildah/stable`, which Podman pulls on the first build. It needs `/dev/fuse`, which Podman's own
fuse-overlayfs dependency already uses, and packages turned on in Anorak, as built images are kept there. A template's
[caches](/runner-templates/files/#caches) are Podman volumes of your account, which take disk until they're removed;
`podman volume ls --filter label=anorak.fleet-cache` lists them. Runner containers, image builds and caches run on
Linux and on Windows in WSL2, not on macOS.

On an HTTP install, runners reach Anorak at this machine's own address and web port, like the built-in agent host, so
they start even when the machine can't reach its public address. Their jobs clone from `ROOT_URL`, so that address has
to work from inside a container. When `ROOT_URL` is `localhost`, as on Windows, jobs on these runners fetch code and
call the API at the machine's own address instead, which job steps can see in `GITHUB_SERVER_URL`. Links in the
event a job gets, and Git LFS and submodule URLs a repository names, still say `localhost`.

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

What the people you invite can do with agents is in [Using Anorak with a team](#using-anorak-with-a-team).

## Using Anorak with a team

People you invite use Git, issues, pull requests and comments, and can read the tasks of repositories whose code they
can read. Whether they run agents too depends on the install:

- **Single-user**, the default: only the owner, the account you made during the install, runs agents, on the built-in
  agent host. To let other people run agents, [switch to multi-user](#switch-to-multi-user), or set it up by hand: a
  site administrator sets **Who uses agents** to **Anyone who can write to a repository** under
  **Site Administration → Agents** and [adds another agent host](/agent-hosts/#add-another-agent-host) on a Linux
  machine, with an OS user for each person. A repository admin then picks that host under the repository's
  **Settings → Agents → Host**, and each person signs in on it with their own account
  ([Accounts and terms](/agent-hosts/#accounts-and-terms)).
- **Multi-user**, on Linux and Windows (WSL2), amd64 only for now: everyone who can write to a repository runs agents,
  each in an agent host of their own, a container on the server that keeps their sign-ins and work while they're away.
  Each person starts theirs from **Settings → AI → Agents**
  ([Your agent host](/agent-hosts/#your-agent-host-on-a-multi-user-install)), and **Site Administration → Agents** lists
  them. Install it with `--mode multi`:

  ```bash
  wget -qO- https://anorak.sh/install | sudo bash -s -- --mode multi
  ```

Each person's container can use up to 4 GB of memory and 2 CPUs, and takes about 1 GB of disk besides their files.
Up to 16 people get one (`--max-people N` changes that); the install warns when that many could need more memory than
the machine has. macOS can't run multi-user. Anorak needs an address the containers and other people reach, so the
install stops on `localhost`: on Windows, first [change the address](#change-the-address) to Windows' own, in mirrored
mode, or give `--root-url` on a new install.

### Switch to multi-user

Run the install with `--mode multi` on a single-user install to switch it. Later runs keep it multi-user, with or
without `--mode`. It asks before restarting Anorak and takes a backup first, as an upgrade does. Then:

1. Everyone who can write to a repository may use agents, and repositories that used the built-in agent host run their
   agents in each person's own container.
2. The built-in host takes no more work. The turns it was running stop, and what their folders held that wasn't pushed
   is saved. Once that's done, the server removes the host, and the next run of the install removes its service.
3. You, the owner, sign in again under **Settings → AI → Agents**, which makes your own container: your sign-ins on
   the built-in host aren't copied.

A switch cut short, by a lost connection or a reboot, carries on when you run the install again. There's no switch
back: the only way to single-user is to [put back](#put-a-backup-back) the backup the switch took, which also undoes
everything done since.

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

### Upgrades from Anorak

When you install with the one-line command, or a release's own `install.sh`, the script also sets up a small upgrade
helper, so Anorak can upgrade itself when a site administrator asks. The helper runs as root, only when asked, and
does one thing: it runs the newest release's own `install.sh`, after checking it against the release's checksums, the
same upgrade as above. If the new version fails to start, it puts the backup back by itself. It also runs once at each
start of the machine, to notice an upgrade a restart cut short. On Linux and Windows it is the
`anorak-upgrade.path` and `anorak-upgrade.service` units, on a Mac the `sh.anorak.upgrade` launchd job, and its
files are in `/var/lib/anorak-upgrade`.

It isn't set up, and upgrading stays the command above, when Anorak was installed from a binary you built or
downloaded yourself (`--local-binary`), or by a script that didn't come with a release, and on an install from before
this helper until its next upgrade with the script. `--uninstall` removes it.

If the server reaches GitHub only through a proxy, give the helper that proxy once, and later runs keep it:

```bash
wget -qO- https://anorak.sh/install | sudo bash -s -- --proxy http://proxy.example:3128
```

`--no-proxy` takes it away again. The script's own downloads use the proxy in your environment (`https_proxy`), as
before. A password in the proxy's address shows in the list of running programs while the script runs.

### New releases

Once a day Anorak checks for a new release: it reads `https://anorak.sh/version.json`, which names the latest
release, through the proxy in `app.ini`'s `[proxy]` section when one is set. The request sends nothing but itself: no
ID, version or settings, so all anorak.sh sees is the address it comes from. To turn the check off, add this to
`/etc/anorak/app.ini` and restart Anorak:

```ini
[cron.update_checker]
ENABLED = false
```

**Run** next to **Update checker** under **Site Administration → Monitoring → Cron Tasks** checks right away.

When it finds a newer release, only site administrators see it:

- a dot on the admin cog in the top bar, until you open the panel
- a box at the top of the admin panel: the version you run, **What's new** and **Upgrade**
- a card at the top of **Site Administration**: the release's date and highlights, **All changes**, **Later** and
  **Upgrade**. **Later** hides the card for you until the next release; the other administrators still see it, and
  the panel's box stays.

![The Site Administration card for a new release, with its highlights, Later and Upgrade](../../assets/admin-new-release.png)

**Upgrade** is there when the [upgrade helper](#upgrades-from-anorak) is set up. Everywhere else the box and the card
show the one-line install above with a copy button and **How to upgrade** instead; run it on the server to upgrade. On
a server installed from a private repository with `--token-file`, the command ends with `--token-file TOKEN_FILE`: put
the path of your token file there.

### The Upgrade button

**Upgrade** first asks whether you're sure:

![The question before an upgrade, with the agent tasks it stops](../../assets/admin-upgrade-question.png)

- Anorak stops while it upgrades, usually for about a minute, then starts on the new version. Pages people have open
  carry on by themselves.
- It says how many agent tasks are working on this server. The upgrade stops them; send each a message afterwards to
  carry on. Agent hosts on other machines keep theirs.
- On a [multi-user](#using-anorak-with-a-team) server it first waits up to 10 minutes for people's agents to end their
  turns, then stops them anyway.

**Upgrade now** asks the helper for the upgrade, to the version you were shown, and opens the upgrade's own page. It
follows the helper's steps: downloaded and checked against the release's checksum; on multi-user, waiting for people's
agents; stopping Anorak; backed up; switched and the database updated; started and answering as the new version. While
Anorak is away the page says "Anorak is restarting" and keeps trying every few seconds, for up to 30 minutes.

Everyone else sees "Anorak is upgrading to …" at the top of their pages from your click until Anorak stops; open pages
of people who are signed in get it too. A page opened while Anorak is stopped gets the browser's own "can't connect"
error; it works again once Anorak is back.

When it's over, the page says how it ended:

- **You're on** the new version, how long it took and where the backup is.
- **The upgrade didn't finish**, and why: the new version didn't start, so Anorak went back to the version before and
  its backup; or the download or its checksum failed, and nothing changed. **Show what happened** opens the helper's
  log.

Every other site administrator sees the same once, at the top of the next page they open, for 7 days.

The helper may say no, and the page then says why: a newer release came out meanwhile (**Upgrade to** it asks for that
one), an upgrade started less than 10 minutes ago, the version isn't newer than the one installed, GitHub's list of
releases didn't load, or the helper is on hold after an upgrade that may have left Anorak down (below). If the helper
hasn't picked the request up after a minute, the page says so: **Withdraw the request** takes it back while the helper
hasn't, so it can't upgrade later by surprise, and nothing changes.

### When an upgrade doesn't come back

If the new version doesn't start, the helper puts the backup back by itself. Only when that fails too, or the machine
stopped in the middle, is Anorak left stopped, and nothing can show it in the browser. Then, on the server:

```bash
sudo tail -n 40 /var/lib/anorak-upgrade/status/log
sudo bash /var/lib/anorak-upgrade/work/install.sh --restore <snapshot>
```

The log's last lines name the backup (`<snapshot>`) and the command. The helper waits ("on hold") until Anorak runs
again: the restore, or any run of the install script that leaves Anorak running, ends the hold. If the log names no
backup, [Put a backup back](#put-a-backup-back) lists them.

### Pipeline stores become pipeline repositories

Earlier releases kept each repository's [Anorak pipelines](/pipelines/anorak/) in a hidden **pipeline store**,
`<repository>-ci`. The first start after upgrading turns each store into an ordinary
[pipeline repository](/pipelines/anorak/#pipeline-repositories-you-link), still linked to its repository, with the same
name and address:

- Everyone keeps the access they had: the repository's collaborators and teams are added to it with matching rights,
  and its deploy keys stay.
- Where only the repository's admins could put pipeline changes live, the pipeline repository's **Who can put changes
  live** is set to *Repository admins*, so that stays the same too (see
  [Who can do what](/pipelines/build/#who-can-do-what)).
- It shows in repository lists and search, and counts toward the owner's repository limit from now on, also when the
  limit is already reached.
- It's renamed, moved to another owner, made private or public, archived and deleted on its own from now on, not with
  its repository. A store whose repository was archived can be changed again: archive it too to keep it read-only.
- Its pipelines that say `runs-here: true` start off, since a store never ran them: turn each on with its **On**
  switch (see [Run a pipeline in its own repository](/pipelines/repositories/#run-a-pipeline-in-its-own-repository)).
- Other repositories that used it keep using it.

Where ordinary collaborators and teams can't give exactly the store's access, the store still becomes a pipeline
repository, and nobody gets more than the store gave. **Site Administration → System Notices** names it and lists what
changed:

- A feature besides Code and Pull requests that was turned on in the store is turned off. Its data stays, and an admin
  can turn it on again.
- A store that was public while its repository is private is made private.
- Where the repository has **Code** turned off, the store gave access only to its admins, and so does the pipeline
  repository: its writers and readers aren't added, and its teams are left off. A public one is made private.
- A team with other rights on Pull requests than on Code is left off, and its people are added one by one with the
  store's access. People who join that team later don't get it: add them, or give the team matching rights and add it
  back.

Until a store is converted, only its owners can reach it. One that can't be converted, for an error the log names,
stays that way and Anorak tries again at the next start.

### Put a backup back

```bash
sudo ls /var/backups/anorak/upgrades   # the newest is the last upgrade's
sudo bash install.sh --restore /var/backups/anorak/upgrades/<backup>
sudo bash install.sh --restore-last   # the last backup taken while Anorak was healthy
```

What was there before moves to `/var/backups/anorak/failed`, which keeps the last 2.

Running an older release on the data of a newer one is different. A server that ran
[pull request reviews](/ai-workspace/pull-request-reviews/) and is rolled back to a release older than
v0.3.0-beta.1 marks the tasks that hold those reviews damaged, since it doesn't know what they record. Reviews and
comments already posted stay on the pull requests as ordinary ones, without their labels. In the same way, a server
rolled back to v0.3.0-beta.4 or older marks the tasks that ran
[Fix with an agent](/ai-workspace/pull-request-reviews/#fix-with-an-agent) damaged; the commits they pushed stay on the
pull requests.

## Remove Anorak

On Linux, Windows (WSL2) and macOS alike, the install script removes Anorak again:

```bash
sudo bash install.sh --uninstall                                    # the install.sh you have, or
wget -qO- https://anorak.sh/install | sudo bash -s -- --uninstall   # Linux and WSL2
curl -fsSL https://anorak.sh/install | sudo bash -s -- --uninstall  # macOS
```

It:

1. stops Anorak's services: the `anorak`, `anorak-agent-host` and `anorak-dump` systemd units on Linux and WSL2, the
   `sh.anorak.server`, `sh.anorak.agent-host` and `sh.anorak.dump` launchd jobs on macOS, where it also ends any
   program an agent's task left running
2. stops your [runner containers](#containers-for-actions-runners) and moves their unit files to
   `~/.local/share/anorak/runners/.uninstalled`, so none runs or starts at boot
3. backs up the settings and database into `/var/backups/anorak/upgrades`, as an upgrade does
4. removes the services, `/usr/local/bin/anorak`, `/usr/local/lib/anorak`, the lock folder (`/run/anorak`, or
   `/var/run/anorak` on macOS), `/usr/local/bin/tea` when the script installed it, and the preview browser's AppArmor
   profile, apt hook and `anorak-preview` group. On WSL2 it also removes the
   **Anorak (WSL)** shortcut from your Windows Startup folder. `instanceIdleTimeout=-1` stays in your `.wslconfig`, as
   it keeps every WSL distro running: take that line out if you don't need it.

Your data stays: `/etc/anorak`, `/var/lib/anorak`, `/var/backups/anorak` and your agents' `~/.anorak`. Running the
install again brings Anorak back with it, with the same settings, owner account, repositories, tasks and runner
containers, and updates the database when the release is newer. `--restore-last` puts back the backup the uninstall
took.

When you run it in a terminal, the script asks whether to remove the data too, naming each folder. `--purge` removes
it without asking:

```bash
sudo bash install.sh --uninstall --purge
```

That removes `/etc/anorak`, `/var/lib/anorak`, `/var/backups/anorak`, with every backup and nightly dump, and your
`~/.anorak`, always together: the agent host keeps its records in `/var/lib/anorak` and the folders they describe in
`~/.anorak`, and it won't use folders no record explains. On Linux and Windows it also removes Anorak's runner
containers, their volumes and caches, and `~/.local/share/anorak`. Copy what you want to keep first, such as a nightly dump.

The script leaves Homebrew, Claude Code, Codex, the other agents' programs and their sign-ins, Podman and its packages,
and your account's lingering and subordinate IDs as they are. Gemini CLI's `/etc/gemini-cli/settings.json` (on macOS
`/Library/Application Support/GeminiCli/settings.json`) stays too: remove it if you used `--gemini` and no longer want
Anorak's settings for every Gemini CLI on the machine. The Node.js `--gemini` brought stays in
`~/.local/share/anorak-node`, with `--purge` too, as Gemini CLI stays and runs on it: remove the folder when you
remove Gemini CLI. A run cut short carries on when you run it again. Afterwards no
Anorak program runs: on macOS, `ps -A -E -ww | grep '[A]NORAK_SUPERVISED'` lists nothing.

A first install that finds a `~/.anorak` but no `/var/lib/anorak`, as after removing Anorak by hand, moves the folder to
`~/.anorak-old-<date>` and says so, as nothing explains the folders in it. Delete it once you've checked nothing in it
is needed.

## Backups

Every night around 03:00, `anorak dump` writes a backup into `/var/backups/anorak/nightly` and keeps the last 7. It runs
while Anorak runs, so it isn't one consistent snapshot of the database and the repositories; the backups an upgrade
takes, with Anorak stopped, are. Gitea's [backup docs](https://docs.gitea.com/28/administration/backup-and-restore/)
explain what a dump holds and how to restore one, with the [`anorak` command](#the-anorak-command) in place of
`gitea`.

Backups hold secrets, so only root and your account can read them.

What each backup holds of the [Drive storage](#drive-storage):

- The nightly `anorak dump` holds the Drive and agent artifacts under `data/anorak_docs` in the zip, whatever the storage
  type. `anorak dump --skip-anorak-docs` leaves them out. The files of a Drive kept on a share are never in it: back
  up the share itself.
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
| `MAX_FILE_SIZE` | `1 GiB` | the largest file |
| `MAX_DOCS_SIZE` | `10 GiB` | the space a repository's Drive may use, `-1` for no limit |
| `MAX_ARTIFACTS_SIZE` | `1 GiB` | the space a repository's artifacts may use, `-1` for no limit |
| `MAX_PERSONAL_SIZE` | `10 GiB` | the space each person's own Drive may use, `-1` for no limit, `0` to turn personal Drives off |
| `MAX_REVISIONS` | `10` | the revisions kept of each file, `0` for all |
| `BIN_DAYS` | `30` | the days a deleted Drive file stays in [Deleted files](/drive/#deleted-files), where it can be restored, before it's deleted for good; from `1` to `3650` |
| `ALLOWED_TYPES` | empty: any type | a comma-separated list of the media types a Drive file may have, such as `application/pdf, text/markdown`; the type is read from the file's content. Artifacts take any |
| `MAX_TEXT_SIZE` | `8 MiB` | the text read from each file for search; the rest of a longer text isn't searchable |
| `EXTRACT_TIMEOUT` | `2m` | how long reading one file's text may take before Anorak gives up on it |
| `INDEXER_PATH` | `/var/lib/anorak/data/indexers/anorak_docs.bleve` | the folder of the Drive search index |
| `MAX_SOURCE_PAGES` | `5000` | the highest page cap an [outside source](/drive/outside-sources/) may set, at most `100000`, `0` to turn outside sources off |
| `MAX_SOURCES` | `20` | the outside sources each person may add, `0` to turn outside sources off |
| `SHARE_CHECK_INTERVAL` | `5m` | how often Anorak reads a [Drive kept on a share](/drive/shares/) again to find what changed there |
| `SHARE_MAX_FILES` | `100000` | the most files of a Drive on a share that one check reads, at most `10000000` |
| `WEBDAV` | `true` | people can mount the Drive as a network drive at `/-/drive/` (see [Mount the Drive](/drive/mount/)); `false` turns that off |

A site administrator can change the Drive limits without editing `app.ini` or restarting Anorak:

- **Site Administration → Configuration → Settings → Drive** sets the largest file, the space of each repository's Drive
  and the space of each person's own Drive for the whole site. Once saved, it replaces `MAX_FILE_SIZE`,
  `MAX_DOCS_SIZE` and `MAX_PERSONAL_SIZE`. An empty field goes back to `app.ini`'s value, shown greyed.
- **A repository's Settings → Repository → Drive limits** (at the bottom, only site administrators see it) sets that repository's own
  largest file and Drive space.
- **Site Administration → User Accounts → Edit → Drive** sets the same two for that person's own Drive.

The same page's **Drives on shares** box has two switches, both on by default: **Let Drives use a Samba share** (repository
admins connect their repository's Drive, and people their own) and **Let site admins pick a folder on the server** (for
NFS or any share the server mounts). Turning one off keeps connected Drives working, but nobody can connect a new one.
Share addresses follow `ALLOWED_HOST_LIST` in `[security]`: a share on your own network needs its IP listed, with
`:445` under `EGRESS_MODE = strict`. See [Keep a Drive on a share](/drive/shares/).

A repository's or person's own limit wins over the site's, and an empty field takes the site's. Sizes read like
`500 MiB` or `2 GiB`, and `-1` means no limit on space (the largest file always needs a size). A repository's largest
file covers its agents' artifacts too, but the artifacts' space stays `MAX_ARTIFACTS_SIZE`. Turning personal Drives off
(`MAX_PERSONAL_SIZE = 0`) works only in `app.ini`. Large files take a while to move: an agent host has 30 minutes to
fetch or save a Drive file, so very large limits need a fast link to the agent hosts.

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

## The starter project

Everyone who may make repositories gets one [project](/ai-workspace/projects/#your-first-project), **General
questions**, the first time they open Home, so they can ask an agent something before making anything. It counts
toward their repository limit, and nobody gets it twice. For an instance where people shouldn't get a repository they
didn't ask for, set `STARTER_PROJECT = false` in the `[anorak.agents]` section of `app.ini` and restart Anorak: from
then on nobody gets one, and those already made stay.

## Preview

A task's [Preview](/ai-workspace/preview/) shows the web app its agent runs as a live picture, sent over Anorak's own
address like the chat. There are no ports to open or forward, on the server or on agent hosts, and no DNS or proxy
settings: it works wherever Anorak's own address does, behind any reverse proxy. The agent host shows the picture with
its [preview browser](/agent-hosts/#the-preview-browser), which the install and each upgrade set up on the built-in host
and in people's containers.

Preview is on after the install and after an upgrade. A site administrator switches it under **Site Administration →
Agents → Previews**, which also says whether previews are pictures only or also real pages; `PREVIEWS` (`true` or
`false`) in the `[anorak.agents]` section of `app.ini`, when it's there, decides instead. A repository's admins can
switch it off for their repository under **Settings → Agents → Host**.

### A preview domain

A preview domain is needed only for the real page: it lets drivers switch a task's Preview from the picture to the
app itself, running in their own browser with its developer tools. Without one, nothing is missing but that switch.

`PREVIEW_DOMAIN` in `[anorak.agents]`, such as `preview.example.net`, gives each app a name of its own under it, such
as `k3vq2x7a.preview.example.net`. It needs:

- a wildcard DNS record, `*.preview.example.net`, pointing at the machine or proxy that serves Anorak;
- a wildcard certificate for it, which Let's Encrypt gives only with a DNS check (the install's `--domain` doesn't do
  one), so serve it from your own reverse proxy, passed to Anorak's web port with the `Host` header unchanged and
  WebSocket upgrades forwarded;
- HTTPS. The name can't be Anorak's own or one above it.

Pick a domain outside Anorak's own: it keeps apps and Anorak apart entirely, and each app gets a fresh name. A domain
under Anorak's own, such as `preview.git.example.com`, works, but an app shown there can set cookies Anorak's address
gets: it could sign the person out of Anorak, or with some work into another account (whose name then shows).

With [Traefik](https://doc.traefik.io/traefik/) in front of Anorak on the same machine, a certificate resolver with a
[DNS challenge](https://doc.traefik.io/traefik/https/acme/#dnschallenge) for your DNS provider (Cloudflare here) in its
static configuration:

```yaml
certificatesResolvers:
  dns:
    acme:
      email: admin@example.net
      storage: /etc/traefik/acme.json
      dnsChallenge:
        provider: cloudflare # reads its token from CF_DNS_API_TOKEN
```

and a router for the preview names in its dynamic configuration, sent to Anorak's web port like Anorak's own router.
Traefik keeps the `Host` header and forwards WebSockets by default:

```yaml
http:
  routers:
    anorak-previews:
      rule: 'HostRegexp(`^[a-z0-9]+\.preview\.example\.net$`)'
      entryPoints: [websecure]
      service: anorak
      tls:
        certResolver: dns
        domains:
          - main: "*.preview.example.net"
  services:
    anorak:
      loadBalancer:
        servers:
          - url: "http://127.0.0.1:3000"
```

Then set the domain in `app.ini` and restart Anorak:

```ini
[anorak.agents]
PREVIEW_DOMAIN = preview.example.net
```

**Site Administration → Agents → Previews** then says drivers can switch to the real page.

### How long apps run

An app nobody looks at stops after two hours: set `PREVIEW_IDLE` in `[anorak.agents]` (from `15m` to `24h`) to change
that. How many apps run, and where, is in [Preview on an agent host](/agent-hosts/#preview-on-an-agent-host).


## Voice typing

People can talk instead of typing in the prompt boxes once a site administrator points Anorak at a speech server, such
as a Whisper server, under **Site Administration → Agents → Voice typing**, or in the `[anorak.voice_typing]` section
of `app.ini`. Anorak's server calls the speech server, so it must be reachable from there. See
[Voice typing](/ai-workspace/voice-typing/).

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

## Running as your account

Anorak, its agents and their terminals can read and change everything your account can. That's by design: it's your
own machine, and Anorak is trusted the way your own programs are. Install it under an account whose files you're
happy for your agents to work with.
