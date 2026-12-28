# Checking a release on Linux, Windows and macOS

Anorak installs on Linux, on Windows through WSL2 and on macOS
, and every release is checked on all three before it's promoted
to production ([releases.md](releases.md#promoting-to-production)):

| System | Checked by | How |
|---|---|---|
| Linux, `amd64` and `arm64` | CI, on every pull request and release | `tools/release-smoke.sh` ([releases.md](releases.md#building)) and the deploy to the test node ([install.md](install.md#the-test-node)) |
| Linux multi-user, `amd64` | a person, by hand | a throwaway VM, [below](#multi-user-linux) |
| Windows (WSL2) | a person, by hand | the Windows 11 test VM, [below](#windows-wsl2) |
| macOS, Apple silicon | a person, by hand | the macOS test VM, [below](#macos) |
| The upgrade helper, on all three | a person, by hand | the machines above, [below](#the-upgrade-helper) |

No CI runner runs Windows or macOS, or a multi-user install, so a person runs these lists on the release before it's promoted. The results go
in a comment on the pull request that readies the release, one line per system with the step numbers that passed and
what failed, and a failure holds the promotion. An engine or feature that's new on one system gets its first check in
the issue that adds it (Gemini CLI and Antigravity on macOS: issue 1064);
these lists cover what every release must keep working.

To try the newest release of this repository on a test machine before it's promoted, run
`bash tools/install-dev-release.sh` there (copy the script over on a machine without a checkout). It finds the highest
published release, pre-releases included, and installs or upgrades to it with that release's own `install.sh`, passing
on any of its options, like `--mode multi`. It needs a token that reads this repository (`--token-file FILE`,
`GH_TOKEN`, or gh's sign-in), and curl and jq, which it installs with apt when they're missing.

## Multi-user (Linux)

On a throwaway Ubuntu 24.04 VM with 4 cores and 8 GB, started from a clean disk for each check, never the test node,
which stays single-user. What multi-user does is in [install.md](install.md#peoples-containers-multi-user).

1. **Fresh install.** `sudo bash install.sh --version <tag> --mode multi` downloads and checks the release and loads
   the agent host image. The owner clicks **Sign in to Claude** under Settings → AI → Agents: the card goes through
   making (about 3 minutes the first time), installing and connecting to ready, and the sign-in terminal opens. After
   signing in to Claude Code and Codex, a task with each finishes and pushes its branch.
2. **A second person.** An invited person signs in the same way and their task finishes. Site Administration → Agents
   lists both containers as running, 2 places used.
3. **Remove and sign in again.** **Remove** on the second person's host: the container goes, its files are kept, and
   signing in again brings them back, ready. **Remove** again, then **Delete files** frees the place.
4. **Upgrade.** First check **Kept sessions** is on, as by default, for the owner's host (Site Administration → Agents,
   the host) and send a task two messages: the second says **Continued its session** under the message box. Install the next build with
   another task running: the turn ends, people's containers come back on the new image (Site Administration → Agents),
   a new task finishes, and the first task's next message says **Continued its session** again. The second person
   signs in again and takes that task over: their next message runs in their own container and says **New session ·
   after a takeover**. `sudo bash install.sh --restore-last` puts the previous release back.
5. **Switch.** On a clean disk, install production's latest release single-user, start a task, then run the new
   release's `install.sh` with `--mode multi`: it says `outcome=switched` in `--result-file`, the built-in host's
   retirement finishes (`anorak admin agents builtin-status`, as the install says), the task's unpushed work is saved,
   and the owner signs in to their own container. The next run of the install removes the built-in host's service.
   `--restore` of the backup the switch took brings back single-user with the built-in host, and a task finishes.

## Windows (WSL2)

On the Windows 11 test VM (what the script does differently on WSL is in [install.md](install.md#windows-wsl2)). It's
a Proxmox VM at Windows 11's minimum, built once and rolled back to its `clean` snapshot before each check:

- **Hardware:** OS type Windows 11, machine q35, OVMF with an EFI disk and TPM 2.0, a 64 GB SATA disk, 2 cores, 4 GB
  without ballooning. The CPU type must be `host`: Proxmox's default `x86-64-v2-AES` hides virtualization, and
  `wsl --install` then fails with `HCS_E_HYPERV_NOT_INSTALLED`.
- **Network:** a VirtIO card, since Windows 11 25H2 has no driver for the E1000E. Its driver comes from `virtio-win.iso`:
  `pnputil /add-driver D:\NetKVM\w11\amd64\netkvm.inf /install`.
- **Windows:** Pro without a product key, installed with the network card disconnected so setup takes a local account
  (Shift+F10, `start ms-cxh:localonly`). Set its time zone to the Proxmox host's, as Proxmox starts Windows VMs with the
  host's local time. For copy and paste in the console, set the display's Clipboard to VNC and install
  `virtio-win-guest-tools.exe` from the same ISO.
- **WSL:** `wsl --install -d Ubuntu-24.04` (a restart in between), then Windows' OpenSSH Server, so the check can run
  over SSH. Take the `clean` snapshot here, before Anorak.

1. **Fresh install.** Roll the VM back to `clean`. Copy the release's `install.sh`, `release.json`, `SHA256SUMS` and linux-amd64
   binary to the VM (`gh release download <tag>` fetches them from this repository), and in Ubuntu run
   `sudo bash install.sh --local-binary anorak-<version>-linux-amd64 --release-json release.json --checksums SHA256SUMS`.
   It says how much memory WSL has before it asks about containers (answer yes), ends with `http://localhost:3000/`,
   and asks "Keep Anorak running?": answer yes.
2. **Use it.** `http://localhost:3000/` opens in Edge. Connect Claude and Codex under **Settings → Agents**; a Work
   task with each finishes in a new repository; a Claude task there with a second new repository added (**+ Add repo**)
   commits in both, **Open pull request** opens both pull requests and **Merge all in order** merges them; the
   repository's Terminal keeps its output after its tab is closed and opened again. Check **Kept sessions** is on, as by
   default, for the built-in host (Site Administration → Agents, the host), then start a Claude task and send it a second message:
   that one says **Continued its session** under the message box.
3. **Runners.** **Site Administration → Actions → Runners → Add runners** with one runner of `Memory each` 1G
   deploys and the runner comes online. In a private repository, a workflow on that runner's label with
   `actions/checkout`, a step that uploads an artifact and a job after it that downloads it, and `actions/cache` saving
   and restoring a file, finishes green, its checkout fetching from WSL's 172.x address (`GITHUB_SERVER_URL`).
4. **Restart.** Note WSL's address (`hostname -I` in Ubuntu), close every Ubuntu window and restart Windows: once you
   sign in, Anorak answers without Ubuntu being opened, the runner comes back online and the workflow runs green again,
   at WSL's address of now, and that Claude task's next message says **Continued its session** (or **New session · after
   a long pause**, which also means the host kept it).
5. **Upgrade and restore.** In a second distro, with the first stopped (`wsl --terminate Ubuntu-24.04`, as all
   distros share one network), install the previous release with the one-line command (still production's latest
   before the promotion), then the new release as in step 1: it upgrades, and
   `sudo bash install.sh --restore-last` puts the previous release back (`curl -s localhost:3000/api/v1/version`).
   Over SSH, `wsl --install --name` never downloads, so make the second distro from Ubuntu's image: download
   `ubuntu-24.04.<n>-wsl-amd64.wsl` from https://releases.ubuntu.com/noble/, check it against `SHA256SUMS`, run
   `wsl --install --from-file <file> --name AnorakUpgrade --no-launch`, then as root add the account and
   `[user] default=<account>` to its `/etc/wsl.conf`.
6. **Remove.** `sudo bash install.sh --uninstall` stops the runner (`podman ps` as the account lists nothing) and
   keeps its files; installing again starts it and the workflow runs green. `sudo bash install.sh --uninstall --purge`
   removes it with its volumes.
7. **After the promotion.** Roll back to `clean` and run `wget -qO- https://anorak.sh/install | sudo bash` in Ubuntu,
   the way people install: it installs the promoted release, asks to keep Anorak running, and `http://localhost:3000/`
   opens in Edge.

## macOS

On the macOS test VM (what the script does differently on macOS is in [install.md](install.md#macos)): UTM on TJ's Mac
with Apple silicon, a macOS VM on Apple's Virtualization framework, with Homebrew installed, automatic login off and
FileVault off, so a restart reaches Anorak with nobody logged in. Keep one copy of it clean (UTM's **Clone**) and check
on a fresh clone each time. The check runs the release's own darwin-arm64 binary, the one thing CI can't run.

1. **Fresh install.** Copy the release's `install.sh`, `release.json`, `SHA256SUMS` and darwin-arm64 binary to the VM
   (`gh release download <tag>` fetches them from this repository), and in Terminal run
   `sudo bash install.sh --local-binary anorak-<version>-darwin-arm64 --release-json release.json --checksums SHA256SUMS`.
   It asks nothing about containers and ends with `http://<name>.local:3000/`.
2. **Use it.** The address opens in Safari on the VM and on the host Mac. Connect Claude and Codex under
   **Settings → Agents**; a Work task with each finishes in a new repository; a Claude task there with a second new
   repository added (**+ Add repo**) commits in both, **Open pull request** opens both pull requests and **Merge all in
   order** merges them; the repository's Terminal keeps its output after its tab is closed and opened again. Check
   **Kept sessions** is on, as by default, for the built-in host (Site Administration → Agents, the host), then start a Claude task and
   send it a second message: that one says **Continued its session** under the message box. Turn on **Pull request
   reviews** for that repository (**Settings → Agents → Host**) with a Claude and a Codex reviewer: a pull request
   there gets a review from each, a reply to one of their comments gets an answer, and **Apply** on a suggested change
   commits it. A reviewer whose engine version isn't one the engines' proof passed on can't be ticked: note the
   version.
3. **Restart.** Restart the VM and log in to nothing: from the host Mac the address answers, **Site Administration →
   Agents** shows the built-in host online, a Claude task finishes, and the kept-sessions task's next message says
   **Continued its session** (or **New session · after a long pause**, which also means the host kept it).
4. **Upgrade and restore.** On a fresh clone, install production's latest release with the one-line command, then the
   new release as in step 1: it upgrades, and `sudo bash install.sh --restore-last` puts the previous release back
   (`curl -s localhost:3000/api/v1/version`). Upgrade again, then put it back with
   `sudo bash install.sh --restore /var/backups/anorak/upgrades/<the newest>`. Skip this until production has a release
   with a macOS build.
5. **Nightly backup.** `sudo launchctl kickstart system/sh.anorak.dump` writes a zip into
   `/var/backups/anorak/nightly`.
6. **Remove.** `sudo bash install.sh --uninstall` leaves no job (`sudo launchctl print system/sh.anorak.server` finds
   none) and no program (`ps -A -E -ww | grep '[A]NORAK_SUPERVISED'` lists nothing); installing again brings back the
   owner account and a task finishes. `sudo bash install.sh --uninstall --purge` then removes `/etc/anorak`,
   `/var/lib/anorak`, `/var/backups/anorak` and `~/.anorak`, and a fresh install's first task in a new repository
   finishes.
7. **After the promotion.** On a fresh clone, `curl -fsSL https://anorak.sh/install | sudo bash` installs the promoted
   release and its address opens.

## The upgrade helper

The helper ([install.md](install.md#the-upgrade-helper)) upgrades only to production's releases, so these checks start
from production's first release that carries it and need the next one; until then, check only step 1 and step 7 of a
release that carries it. Run them on the Linux VM single-user and multi-user (as in
[Multi-user](#multi-user-linux), amd64), on the Windows VM's Ubuntu, and on a fresh clone of the macOS VM, each
installed with the one-line command (`wget -qO- https://anorak.sh/install | sudo bash`, `curl -fsSL` on the Mac).

1. **Set up.** `sudo cat /etc/anorak/install-source` says `release`; `sudo ls -la /var/lib/anorak-upgrade` shows
   `requests` the account's 0700, `status` 0750 and `work` 0700, root's. Linux and WSL2:
   `systemctl status anorak-upgrade.path` is active (waiting) and `anorak-upgrade.service` enabled. macOS:
   `sudo launchctl print system/sh.anorak.upgrade` finds the job; `ls -le /var/lib/anorak-upgrade/status` shows the
   ACL entry for the account; `/bin/bash --version` says 3.2, and `/opt/homebrew/bin/flock` and `jq` are there.
2. **A refused request.** As the account, `touch /var/lib/anorak-upgrade/requests/upgrade-v0.0.1`: within seconds
   the folder is empty (the removal ran as the account: `runuser -u` on Linux, `sudo -u` on macOS) and
   `cat /var/lib/anorak-upgrade/status/refused`, as the account, ends `reason=not-newer`. On macOS, another account
   can't read that file. A request for an older or unpublished tag is refused the same way, and the helper isn't started
   again and again (`journalctl -u anorak-upgrade.service` on Linux, `work/helper.log` on macOS, show one run).
3. **An upgrade by a request file**, once the next production release is out: as the account,
   `touch /var/lib/anorak-upgrade/requests/upgrade-v<next>`. `status/steps` goes `accepted`, `downloaded`,
   `upgrading`, (`waiting-for-agents` on multi-user), `stopping`, `backed-up`, `switched`, `started`, `finished`;
   `status/result` says `outcome=upgraded`; `curl -s localhost:3000/api/v1/version` names the new release; the
   built-in host (single-user) or people's containers (multi-user) run again and a task finishes after the helper
   ended. `install-source` still says `release`, and the helper script is the new release's.
4. **By the button**: the same as 3 from **Upgrade** on the admin dashboard, on a machine put back to the earlier
   release. The question names the release and the agent tasks working (start one first), and on multi-user the
   10-minute wait. The progress page follows the steps, says "Anorak is restarting" while it's down and ends "You're
   on …"; another browser signed in as someone else shows "Anorak is upgrading to …" at the top until Anorak stops;
   a second site admin sees the result once on their next page. Repeat from the admin panel's box, and with 5's
   drop-in for "went back to …". A `--local-binary` install and a `--token-file` one show the command instead (the
   second with `--token-file TOKEN_FILE`), with no **Upgrade**.
5. **Put back by itself.** Linux and WSL2, on the earlier release again: a drop-in that refuses to start any binary
   but the installed one, `sudo systemctl edit anorak.service` with
   `[Service]` and `ExecStartPre=/bin/sh -c 'readlink /usr/local/bin/anorak | grep -q anorak-<installed version>-'`,
   then a request as in 3: `steps` ends `restoring`, `finished`, `result` says `outcome=restored`, and the earlier
   release answers. Remove the drop-in (`sudo systemctl revert anorak.service`). macOS has no drop-ins: there, run the
   restore the helper's log names by hand (`sudo bash /var/lib/anorak-upgrade/work/install.sh --restore <snapshot>`),
   which puts the backup back.
6. **Cut short.** Restart the machine while `steps` is between `stopping` and `started`: after the boot the helper has
   run by itself, `result` says `interrupted` and `hold` is there; a new request is refused `held`; the restore the log
   names puts Anorak back and removes `hold`.
7. **Proxy and removal.** `sudo bash install.sh --proxy http://<a proxy>:3128` (the release's script) writes
   `/var/lib/anorak-upgrade/proxy`, root's 0600; while the helper runs, `ps -ef` shows no proxy in curl's arguments.
   A `--local-binary` install of a build removes the helper (`/var/lib/anorak-upgrade` gone, no unit or job) and
   `install-source` says `local`. `sudo bash install.sh --uninstall` leaves none of it either.
