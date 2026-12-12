# Checking a release on Linux, Windows and macOS

Anorak installs on Linux, on Windows through WSL2 and on macOS
, and every release is checked on all three before it's promoted
to production ([releases.md](releases.md#promoting-to-production)):

| System | Checked by | How |
|---|---|---|
| Linux, `amd64` and `arm64` | CI, on every pull request and release | `tools/release-smoke.sh` ([releases.md](releases.md#building)) and the deploy to the test node ([install.md](install.md#the-test-node)) |
| Windows (WSL2) | a person, by hand | the Windows 11 test VM, [below](#windows-wsl2) |
| macOS, Apple silicon | a person, by hand | the macOS test VM, [below](#macos) |

No CI runner runs Windows or macOS, so a person runs both lists on the release before it's promoted. The results go
in a comment on the pull request that readies the release, one line per system with the step numbers that passed and
what failed, and a failure holds the promotion. An engine or feature that's new on one system gets its first check in
the issue that adds it (Gemini CLI and Antigravity on macOS: issue 1064);
these lists cover what every release must keep working.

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
   task with each finishes in a new repository; the repository's Terminal keeps its output after its tab is closed and
   opened again.
3. **Runners.** **Site Administration → Actions → Runners → Add runners** with one runner of `Memory each` 1G
   deploys and the runner comes online. In a private repository, a workflow on that runner's label with
   `actions/checkout`, a step that uploads an artifact and a job after it that downloads it, and `actions/cache` saving
   and restoring a file, finishes green, its checkout fetching from WSL's 172.x address (`GITHUB_SERVER_URL`).
4. **Restart.** Note WSL's address (`hostname -I` in Ubuntu), close every Ubuntu window and restart Windows: once you
   sign in, Anorak answers without Ubuntu being opened, the runner comes back online and the workflow runs green again,
   at WSL's address of now.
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
   **Settings → Agents**; a Work task with each finishes in a new repository; the repository's Terminal keeps its
   output after its tab is closed and opened again.
3. **Restart.** Restart the VM and log in to nothing: from the host Mac the address answers, **Site Administration →
   Agents** shows the built-in host online, and a Claude task finishes.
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
