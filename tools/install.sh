#!/usr/bin/env bash
# Installs Anorak on a Debian or Ubuntu machine, Ubuntu in Windows' WSL 2 included, or a Mac with Apple silicon, or
# upgrades it in place (docs/anorak/install.md). Everything Anorak runs, the server, the built-in agent host and the
# agents, runs as the account that installs it: no system accounts. On macOS it runs under /bin/bash 3.2 with BSD tools.
#
#   wget -qO- https://anorak.sh/install | sudo bash  # the latest release's install.sh, which installs that release
#   curl -fsSL https://anorak.sh/install | sudo bash # the same, on a Mac
#   sudo bash install.sh                             # a release's install.sh, downloaded
#   sudo bash install.sh --version v1.2.3 --token-file ~/github-token  # from a private repo
#   sudo bash install.sh --local-binary anorak-1.2.3-linux-amd64 --release-json release.json --checksums SHA256SUMS
#     [--local-image anorak-agent-host-1.2.3-linux-amd64.oci.tar]  # with --mode multi
#   sudo bash install.sh --restore-last
#   sudo bash install.sh --uninstall [--purge]       # removes Anorak, keeping its data unless --purge
if [ -z "${BASH_VERSION:-}" ]; then
  if [ -f "$0" ]; then exec bash "$0" "$@"; fi
  echo "install.sh needs bash: pipe it to bash, not sh" >&2
  exit 1
fi
set -euo pipefail
umask 022

etc=/etc/anorak
conf=$etc/app.ini
state=$etc/install.state
data=/var/lib/anorak
libdir=/usr/local/lib/anorak
bin=/usr/local/bin/anorak
backups=/var/backups/anorak
units=/etc/systemd/system
# the built-in agent host's own folder (credentials, spool, workspace records) and the sandbox's config, root's
hostdir=$data/agent-host
restore_pending=$backups/restore-pending # names the backup a restore after an uninstall is putting back
# a restore putting people's volumes back (multi-user): its journal, and the copies of what they held before
volumes_journal=$backups/restore-volumes
rollback_pending=$backups/rollback-host # a restore undoing a switch to multi-user, until its built-in host runs again
sandbox_conf=$etc/agent-runner-sandbox.json
# tells the server it may add runner containers (services/anorak/runners), root's, 0644
containers_conf=$etc/containers.json
# root's own folder, made at each boot by systemd-tmpfiles: in the sticky /run/lock a lock the dump made first, as the account,
# couldn't be opened by root (fs.protected_regular)
lock=/run/anorak/install.lock
repo=greywolflabs/Anorak
production=greywolflabs/Anorak # the only repository whose releases the upgrade helper upgrades to
# the upgrade helper's folder and script, root's (docs/anorak/install.md, The upgrade helper)
upgrade_dir=/var/lib/anorak-upgrade
helper=/usr/local/lib/anorak/anorak-upgrade-helper
origin_file=$etc/install-source # where the install came from, for the server, which can't read the install state
root_uid=0
proxy_re='^(https?|socks5h?)://[^[:space:]]+$'
# the release this copy installs, written in by the release build (docs/anorak/releases.md); the repo's copy has none
release_tag=''
# what the container check runs, pinned by digest; amd64 and arm64
test_image=docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
min_podman=4.9.0 # Ubuntu 24.04's, the oldest of the supported systems
opencode_version=2.5.0 # the release Anorak's OpenCode config was checked on (agent.Engines)
gemini_version=0.73.0 # the release Anorak's Gemini CLI config was checked on (agent.Engines)
antigravity_version=1.5.27 # the release Anorak's Antigravity CLI settings were checked on (agent.Engines)
antigravity_url=https://storage.googleapis.com/antigravity-public/antigravity-cli/$antigravity_version-6126849739325440

args=("$@")
version='' token_file='' local_binary='' local_image='' release_json='' checksums='' root_url='' http_port=3000 domain='' acme_email=''
accept_acme_tos=false admin_user='' admin_email='' admin_password_file='' non_interactive=false allow_restart=false
full_backup=false restore='' allow_unsupported_os=false result_file='' install_user='' ssh_port=2222 reset_legacy=false
install_claude=true install_codex=true install_opencode=false install_gemini=false install_antigravity=false mode='' containers='' engine='' engine_socket=''
uninstall=false purge=false memory_noted=false proxy='' proxy_given=false progress_file='' max_people='' drain_wait=10 staging=''
user='' uid='' gid='' group='' home='' login_shell='' claude='' claude_dir='' codex='' codex_dir='' opencode='' opencode_dir='' gemini='' gemini_dir='' antigravity='' antigravity_dir='' node_dir='' found='' found_dir='' engine_env='{}'
host_changed=false
# a switch from single- to multi-user (issue 351, part I), and who uses
# agents after it: writers, whoever can write to a repo, as on a fresh multi-user install
switching=false switch_policy=writers
# multi-user's agent host image (docs/anorak/releases.md): its file in $work and what release.json says of it
image_asset='' image_id='' image_contract='' image_unpacked=0
outcome=failed-before-change snapshot=
# Windows' WSL, whose kernel names itself <version>-microsoft-standard-WSL2 (docs/anorak/install.md, Windows (WSL2))
wsl=false
if grep -qi microsoft /proc/sys/kernel/osrelease 2>/dev/null; then wsl=true; fi
install_docs=https://docs.anorak.sh/install-and-upgrade/
# macOS, single-user, with launchd jobs and Homebrew's git, tmux, jq and flock (docs/anorak/install.md, macOS)
macos=false goos=linux rootgroup=root host_job=$units/anorak-agent-host.service
gemini_settings=/etc/gemini-cli/settings.json # where Gemini CLI reads its system settings (agent.GeminiSystemDir)
node_home=.local/share/anorak-node # in the account's home: the Node.js --gemini brings when the account has none
if [[ "$(uname -s)" == Darwin ]]; then
  macos=true goos=darwin
  gemini_settings="/Library/Application Support/GeminiCli/settings.json"
  rootgroup=wheel # macOS has no root group
  lock=/var/run/anorak/install.lock # /run can't be made on macOS
  brew=/opt/homebrew # Homebrew's own place on Apple silicon
  daemons=/Library/LaunchDaemons
  host_job=$daemons/sh.anorak.agent-host.plist
  PATH=$brew/bin:$PATH
fi

say() { echo "anorak install: $*"; }
fail() {
  echo "anorak install: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: install.sh [options]

What to install (one of):
  --version vX.Y.Z           a published release, downloaded from GitHub; a release's own install.sh
                             installs that release, and no other
  --token-file FILE          a GitHub token that can read the repo, while it is private
  --local-binary FILE        a binary built here, with --release-json FILE and --checksums FILE
  --local-image FILE         with --local-binary and --mode multi: the agent host image built with it
  --restore FILE             put back a backup an upgrade took, instead of installing
  --restore-last             put back the last backup taken while the install was healthy
  --uninstall                remove Anorak: its services, programs and runner containers' services, keeping its
                             data (settings, database, repositories, backups, and the agents' folders in
                             ~/.anorak), which the next install picks up again; asked whether to remove the data
                             too when run interactively
  --purge                    with --uninstall: remove the data too, /etc/anorak, /var/lib/anorak,
                             /var/backups/anorak and the account's ~/.anorak together, with Anorak's runner
                             containers, their volumes and ~/.local/share/anorak

Settings (first install only; a later run keeps app.ini as it is):
  --root-url URL             the URL people use (default: http://<this machine's address>:3000/,
                             http://localhost:3000/ on WSL, or http://<the Mac's name>.local:3000/ on macOS)
  --http-port N              (default 3000)
  --domain NAME              serve HTTPS for NAME with a Let's Encrypt certificate, on ports 443 and 80
  --acme-email EMAIL         with --domain (default: the owner account's email)
  --accept-acme-tos          with --domain: accept Let's Encrypt's terms

Who Anorak runs as (first install only; a later run keeps it):
  --install-user NAME        the account the server, the agent host and the agents run as (default: whoever ran
                             sudo); never root, and no account is made for it
  --ssh-port N               Anorak's own SSH server for git (default 2222), which leaves the system's SSH alone
  --reset-legacy             an install from before, whose server ran as the git account: move it aside to
                             /var/backups/anorak and install afresh

How it is used (every run):
  --mode single              just you: your agents run on the built-in host, as this account (the default)
  --mode multi               you and other people: each person's agents, yours too, run in a container of their
                             own on this server (Linux and WSL2, amd64 only for now); on a single-user install it
                             switches it to multi-user, which can't go back
  --containers               set up rootless containers for the account, for Actions runners: asked on a first
                             interactive install (default yes), off on a --non-interactive one unless given; a
                             later run keeps what was chosen, or turns them on; not on macOS
  --no-containers            don't use containers (installed packages stay)

Agents (every run):
  --no-claude                don't install Claude Code for the account when it has none (one it has is used anyway)
  --no-codex                 don't install Codex for the account when it has none (one it has is used anyway)
  --opencode                 install OpenCode 2.5.0 for the account when it has none (one it has is used
                             anyway)
  --gemini                   install Gemini CLI 0.73.0 for the account when it has none, with npm, on the account's
                             Node.js 20 or later, or else on Anorak's own, downloaded and checked into
                             ~/.local/share/anorak-node, and write its machine-wide settings in /etc/gemini-cli, on
                             macOS in /Library/Application Support/GeminiCli (one it has is used anyway)
  --antigravity              install Antigravity CLI 1.5.27 for the account when it has none, checked against its
                             SHA-512, or put it back in place of another version in ~/.local/bin (one elsewhere is
                             used anyway); on Linux it needs a processor with PCLMUL

Owner account (created only when missing; a first install makes it the instance's owner, the only account that
uses agents, and checks it before Anorak is installed; a first interactive install asks for what isn't given: the
email, then a username made from it, then the password twice; a first --non-interactive one needs all three):
  --admin-user NAME --admin-email EMAIL --admin-password-file FILE

  --non-interactive          never ask; fail instead
  --allow-restart            restart a running Anorak for an upgrade without asking
  --drain-wait MINUTES       multi-user: how long an upgrade waits for people's agents to end their turns before it
                             restarts their containers anyway (default 10, 0 not to wait)
  --full-backup              back up repositories too before an upgrade, not just the database and settings, and in
                             multi-user people's volumes
  --allow-unsupported-os     try another Linux than Debian 13 or Ubuntu 24.04 or 26.04
  --result-file FILE         write what this run did there: outcome=fresh, unchanged, upgraded, switched,
                             reinstalled, restored, failed-before-change or failed-after-change, and snapshot=the
                             backup it took
  --progress-file FILE       the upgrade helper's: add a "<unix time> <step>" line to FILE as an upgrade goes on

The upgrade helper (every run; only an install of a production release by its own install.sh sets it up):
  --proxy URL                the proxy the helper reaches GitHub through (http://, https:// or socks5://); kept for
                             later runs, which without it keep the one saved, or take https_proxy from their
                             environment when none is; this script's own downloads use the environment's proxy
  --no-proxy                 the helper reaches GitHub directly
EOF
}

while (($#)); do
  case "$1" in
  --version) version=$2; shift 2 ;;
  --token-file) token_file=$2; shift 2 ;;
  --local-binary) local_binary=$2; shift 2 ;;
  --local-image) local_image=$2; shift 2 ;;
  --release-json) release_json=$2; shift 2 ;;
  --checksums) checksums=$2; shift 2 ;;
  --restore) restore=$2; shift 2 ;;
  --restore-last) restore=last; shift ;;
  --uninstall) uninstall=true; shift ;;
  --purge) purge=true; shift ;;
  --root-url) root_url=$2; shift 2 ;;
  --http-port) http_port=$2; shift 2 ;;
  --domain) domain=$2; shift 2 ;;
  --acme-email) acme_email=$2; shift 2 ;;
  --accept-acme-tos) accept_acme_tos=true; shift ;;
  --admin-user) admin_user=$2; shift 2 ;;
  --admin-email) admin_email=$2; shift 2 ;;
  --admin-password-file) admin_password_file=$2; shift 2 ;;
  --non-interactive) non_interactive=true; shift ;;
  --allow-restart) allow_restart=true; shift ;;
  --full-backup) full_backup=true; shift ;;
  --allow-unsupported-os) allow_unsupported_os=true; shift ;;
  --result-file) result_file=$2; shift 2 ;;
  --progress-file) progress_file=$2; shift 2 ;;
  --proxy) proxy=$2; proxy_given=true; shift 2 ;;
  --no-proxy) proxy=''; proxy_given=true; shift ;;
  --install-user) install_user=$2; shift 2 ;;
  --ssh-port) ssh_port=$2; shift 2 ;;
  --reset-legacy) reset_legacy=true; shift ;;
  --no-claude) install_claude=false; shift ;;
  --no-codex) install_codex=false; shift ;;
  --opencode) install_opencode=true; shift ;;
  --gemini) install_gemini=true; shift ;;
  --antigravity) install_antigravity=true; shift ;;
  --mode) mode=$2; shift 2 ;;
  --containers) containers=yes; shift ;;
  --max-people) max_people=$2; shift 2 ;;
  --drain-wait) drain_wait=$2; shift 2 ;;
  --no-containers) containers=no; shift ;;
  -h | --help) usage; exit 0 ;;
  *) usage >&2; fail "unknown option $1" ;;
  esac
done

# a later run keeps the install's mode, and finishes a switch to multi-user a run cut short started; only root reads the
# state, and main refuses a switch back once it is root
if [[ -r "$state" && -n "$(sed -n 's/^switch=//p' "$state" | tail -n 1)" ]]; then
  [[ -z "$mode" || "$mode" == multi ]] || fail "a switch to multi-user didn't finish: run the script again with --mode multi"
  mode=multi
elif [[ -z "$mode" && -r "$state" ]]; then
  mode=$(sed -n 's/^mode=//p' "$state" | tail -n 1)
fi
case "$mode" in
"" | single) mode=single ;;
multi) ;;
*) fail "--mode is single or multi" ;;
esac

if [[ "$purge" == true && "$uninstall" == false ]]; then fail "--purge goes with --uninstall"; fi
if [[ -n "$proxy" && ! "$proxy" =~ $proxy_re ]]; then fail "--proxy is a URL like http://proxy.example:3128 (http, https or socks5)"; fi
if [[ -n "$local_image" && ( -z "$local_binary" || "$mode" != multi ) ]]; then fail "--local-image goes with --local-binary and --mode multi"; fi
if [[ ! "$drain_wait" =~ ^[0-9]+$ ]] || ((drain_wait > 1440)); then fail "--drain-wait is a number of minutes from 0 to 1440"; fi
if [[ -n "$max_people" ]]; then
  [[ "$mode" == multi ]] || fail "--max-people goes with --mode multi"
  if [[ ! "$max_people" =~ ^[1-9][0-9]*$ ]] || ((max_people > 256)); then fail "--max-people is a number from 1 to 256"; fi
fi
if [[ "$uninstall" == true ]]; then
  for a in ${args[@]+"${args[@]}"}; do
    case "$a" in
    --uninstall | --purge | --non-interactive | --install-user | --result-file) ;;
    --*) fail "--uninstall takes only --purge, --non-interactive, --install-user and --result-file, not $a" ;;
    esac
  done
fi

# a release's install.sh installs that release only, as the steps change from one release to the next
if [[ -n "$release_tag" && -z "$restore" && "$uninstall" == false ]]; then
  if [[ -z "$version" && -z "$local_binary" ]]; then version=$release_tag; fi
  [[ -z "$version" || "$version" == "$release_tag" ]] ||
    fail "this install.sh installs $release_tag only: download the install.sh of the release you want"
fi

if ((EUID != 0)); then
  [[ -f "$0" ]] || fail "run it as root: pipe it to sudo bash"
  say "asking for sudo"
  exec sudo bash "$0" ${args[@]+"${args[@]}"} # bash 3.2, macOS's, takes an empty array for unset
fi

work=$(mktemp -d /var/tmp/anorak-install.XXXXXX)
finish() {
  if [[ -n "$result_file" ]]; then printf 'outcome=%s\nsnapshot=%s\n' "$outcome" "$snapshot" >"$result_file"; fi
  rm -rf "$work"
  if [[ -n "$staging" ]]; then rm -rf -- "$staging"; fi
}
trap finish EXIT

# ask reads an answer from the terminal, never from a pipe
ask() {
  local prompt=$1 secret=${2:-} answer
  [[ "$non_interactive" == false && -r /dev/tty ]] || fail "$prompt is needed: give it as an option"
  # an end of input stops the install, rather than asking again for ever
  if [[ -n "$secret" ]]; then
    IFS= read -r -s -p "$prompt: " answer </dev/tty || fail "no answer to $prompt"
    echo >/dev/tty
  else
    read -r -p "$prompt: " answer </dev/tty || fail "no answer to $prompt"
  fi
  printf '%s' "$answer"
}

state_get() {
  [[ -f "$state" ]] && sed -n "s/^$1=//p" "$state" | tail -n 1
  return 0
}

# state_set saves key=value pairs together, replacing the file at once, which only root reads
state_set() {
  local keys=() kv
  for kv in "$@"; do keys+=(-e "^${kv%%=*}="); done
  touch "$state"
  (umask 077 && { grep -v "${keys[@]}" "$state" || true; printf '%s\n' "$@"; } >"$state.new")
  mv "$state.new" "$state"
}

# as_account runs a command as the account Anorak runs as; macOS has no runuser, and its sudo starts from a clean
# environment, so the command gets the install's PATH, Homebrew's first
as_account() {
  if [[ "$macos" == true ]]; then
    sudo -u "$user" -- env PATH="$PATH" "$@"
  else
    runuser -u "$user" -- "$@"
  fi
}

# clean_env runs a command as the account from its home, as the folder the install runs in may be one the account can't
# read, with only the environment given, for at most the seconds given; macOS has no timeout, and its env takes no -C
clean_env() { # seconds, NAME=value..., the command
  local secs=$1
  shift
  if [[ "$macos" == true ]]; then
    (cd "$home" && perl -e 'alarm shift; exec @ARGV or exit 127' "$secs" sudo -u "$user" -- env -i "$@")
  else
    timeout "$secs" runuser -u "$user" -- env -i -C "$home" "$@"
  fi
}

# as_user runs an anorak command as the account Anorak runs as
as_user() {
  as_account env HOME="$data/home" USER="$user" GITEA_WORK_DIR="$data" "$bin" "$@" --config "$conf" --work-path "$data"
}

# sha256 prints a file's SHA-256 (- for stdin); macOS has shasum, not sha256sum
sha256() {
  if [[ "$macos" == true ]]; then shasum -a 256 "$1"; else sha256sum "$1"; fi | cut -d' ' -f1
}

file_uid() { if [[ "$macos" == true ]]; then stat -f %u "$1"; else stat -c %u "$1"; fi; }
file_size() { if [[ "$macos" == true ]]; then stat -f %z "$1"; else stat -c %s "$1"; fi; }

# link_bin points /usr/local/bin/anorak at a binary at once; BSD mv has no -T, and renaming a link to a file over one
# replaces it at once anyway
link_bin() {
  ln -sfn "$1" "$bin.new"
  if [[ "$macos" == true ]]; then mv -f "$bin.new" "$bin"; else mv -T "$bin.new" "$bin"; fi
}

# account_attr prints an attribute of a macOS account from Directory Services, which Anorak's own lookup reads too
account_attr() {
  dscl -plist /Search -read "/Users/$1" "$2" 2>/dev/null | plutil -extract "dsAttrTypeStandard:$2.0" raw -o - - 2>/dev/null
}

# label is a service's launchd job on macOS, by its systemd unit's name
label() {
  case $1 in
  anorak) echo sh.anorak.server ;;
  anorak-agent-host) echo sh.anorak.agent-host ;;
  anorak-dump) echo sh.anorak.dump ;;
  esac
}

# logs_of says where a service's log is: the journal on Linux, files in Anorak's log folder on macOS, which keeps no
# journal of a job's output
logs_of() {
  if [[ "$macos" == false ]]; then
    echo "journalctl -u $1"
  elif [[ "$1" == anorak ]]; then
    echo "see $data/log/anorak.log and $data/log/server.log"
  else
    echo "see $data/log/agent-host.log"
  fi
}

# svc_active, svc_pid, svc_start, svc_stop and svc_restart run systemctl on Linux and launchctl on macOS, whose job is
# loaded and running at once: stopping one boots it out, and starting one loads it again with its plist as it is now
svc_active() {
  if [[ "$macos" == true ]]; then
    launchctl print "system/$(label "$1")" 2>/dev/null | grep -qE '^[[:space:]]+state = running$'
  else
    systemctl is-active -q "$1"
  fi
}

svc_pid() {
  if [[ "$macos" == true ]]; then
    launchctl print "system/$(label "$1")" 2>/dev/null | awk '$1 == "pid" && $2 == "=" { print $3; exit }'
  else
    systemctl show -p MainPID --value "$1"
  fi
}

svc_start() {
  [[ "$macos" == true ]] || {
    systemctl start "$1"
    return
  }
  local job
  job=$(label "$1")
  launchctl enable "system/$job"
  if launchctl print "system/$job" >/dev/null 2>&1; then
    launchctl kickstart "system/$job"
    return
  fi
  # launchd appends a job's output to its file for ever, so a new start begins a new one past 10 MB
  case $1 in
  anorak) roll_log "$data/log/server.log" ;;
  anorak-agent-host) roll_log "$data/log/agent-host.log" ;;
  esac
  launchctl bootstrap system "$daemons/$job.plist"
}

# svc_stop waits for the job to be gone, as long as launchd gives it to stop (ExitTimeOut) and a little more
svc_stop() {
  [[ "$macos" == true ]] || {
    systemctl stop "$1"
    return
  }
  local job i
  job=$(label "$1")
  launchctl bootout "system/$job" 2>/dev/null || true
  for ((i = 0; i < 100; i++)); do
    launchctl print "system/$job" >/dev/null 2>&1 || return 0
    sleep 1
  done
  return 1
}

svc_restart() {
  if [[ "$macos" == true ]]; then
    svc_stop "$1" && svc_start "$1"
  else
    systemctl restart "$1"
  fi
}

roll_log() {
  if [[ -f "$1" ]] && (($(file_size "$1") > 10 * 1024 * 1024)); then mv -f "$1" "$1.1"; fi
}

# resolve_user finds the account Anorak runs as: the one the install state names, else --install-user, else whoever
# ran sudo, else asked. It must exist, not be root, own its home and be able to log in, and it never changes.
resolve_user() {
  local name entry shell saved
  saved=$(state_get user)
  name=${saved:-${install_user:-${SUDO_USER:-}}}
  [[ -n "$name" ]] || name=$(ask "Account to run Anorak as (not root)")
  [[ -z "$saved" || -z "$install_user" || "$install_user" == "$saved" ]] || fail "Anorak runs as $saved here; it can't move to $install_user"
  if [[ "$macos" == true ]]; then # no getent: Directory Services holds the accounts
    user=$(id -un "$name" 2>/dev/null) || fail "there is no account $name"
    uid=$(id -u "$user") gid=$(id -g "$user") home=$(account_attr "$user" NFSHomeDirectory) shell=$(account_attr "$user" UserShell)
  else
    entry=$(getent passwd "$name") || fail "there is no account $name"
    IFS=: read -r user _ uid gid _ home shell <<<"$entry"
  fi
  login_shell=$shell
  ((uid != 0)) || fail "Anorak doesn't run as root: give --install-user, or run the script with sudo from your account"
  [[ "$home" == /* && "$home" != / && -d "$home" && "$(file_uid "$home")" == "$uid" ]] || fail "$user needs a home of its own"
  if [[ "$wsl" == true ]]; then # a Windows drive doesn't keep the 0700 folders the agents' sign-ins live in
    case "$(findmnt -n -o FSTYPE --target "$home" 2>/dev/null)" in
    9p | drvfs | virtiofs) fail "$user's home $home is on a Windows drive: Anorak needs a home on WSL's own Linux filesystem, such as /home/$user" ;;
    esac
  fi
  case "$shell" in "" | */nologin | */false) fail "$user can't log in, with the shell ${shell:-none}" ;; esac
  [[ -z "$(state_get uid)" || "$(state_get uid)" == "$uid" ]] || fail "$user isn't the account Anorak was installed for: its uid changed"
  if [[ "$macos" == true ]]; then group=$(id -gn "$user"); else group=$(getent group "$gid" | cut -d: -f1); fi
  [[ -n "$group" ]] || fail "$user's group $gid has no name"
  # Homebrew may be another account's, which can leave its folder to that account alone
  if [[ "$macos" == true ]] && ! { as_account "$brew/bin/git" --version && as_account "$brew/bin/tmux" -V; } >/dev/null 2>&1; then
    fail "$user can't run Homebrew's git and tmux in $brew/bin, which belong to $(stat -f %Su "$brew")"
  fi
}

# legacy is an install from before, whose server ran as the git account and which keeps no account in its state
legacy() { [[ -f "$state" && -z "$(state_get user)" ]]; }

# reset_legacy_install stops the old install and moves its settings and data aside, keeping them, never deleting the
# git account, so a fresh install can follow
# reset_legacy_install stops the old install and moves its settings and data aside, keeping them, never deleting the
# git account, so a fresh install can follow. It runs only once everything else checked out, and a run cut short
# carries on with the same folder: the settings, with the state that marks the install as from before, move last.
reset_legacy_install() {
  local aside unit
  install -d -o root -g root -m 0700 "$backups"
  aside=$(cat "$backups/legacy-reset" 2>/dev/null || true)
  if [[ -z "$aside" ]]; then
    aside=$backups/legacy-$(date -u +%Y%m%dT%H%M%SZ)
    install -d -o root -g root -m 0700 "$aside"
    echo "$aside" >"$backups/legacy-reset"
  fi
  say "moving the install from before, which ran as git, to $aside"
  for unit in anorak-dump.timer anorak.service; do
    if systemctl cat "$unit" >/dev/null 2>&1; then
      systemctl disable --now -q "$unit" || fail "can't stop $unit, so the install from before stays as it is"
    fi
  done
  if [[ -d "$data" ]]; then mv "$data" "$aside/data"; fi
  if [[ -d "$backups/nightly" ]]; then mv "$backups/nightly" "$aside/nightly"; fi
  mv "$etc" "$aside/etc"
  rm -f "$backups/legacy-reset"
}

# check_new checks the owner account with the staged binary's own rules, as root: a command that reads no config and
# writes nothing. It prints a suggested name, or the problem without the binary's prefix.
check_new() {
  local out
  if out=$(env -i HOME="$work" PATH=/usr/sbin:/usr/bin:/sbin:/bin "$work/$asset" check-new-user "$@" 2>"$work/check.err"); then
    printf '%s' "$out"
    return 0
  fi
  out=$(<"$work/check.err")
  printf '%s\n' "${out#Command error: }"
  return 1
}

# fresh_inputs gets what a first install needs before Anorak is installed: Let's Encrypt's terms with --domain, and the
# owner account, as agents start on for it alone. Each option given is checked, and what is missing is asked for until
# it passes.
fresh_inputs() {
  [[ -z "$domain" || "$accept_acme_tos" == true ]] || fail "--domain needs --accept-acme-tos"
  if [[ "$non_interactive" == true ]] && [[ -z "$admin_user" || -z "$admin_email" || ! -r "$admin_password_file" ]]; then
    fail "a first install needs the owner account: --admin-user, --admin-email and a readable --admin-password-file"
  fi
  local problem suggested first second
  # a binary that can't check stops here, rather than every answer reading as wrong
  problem=$(check_new --suggest-from-email owner@example.com) ||
    fail "$asset can't check the owner account, so install it with the install.sh its release carries ($problem)"
  if [[ -n "$domain" && -n "$acme_email" ]]; then
    problem=$(check_new --email "$acme_email") || fail "--acme-email: $problem"
  fi
  if [[ -z "$admin_email" || -z "$admin_user" || -z "$admin_password_file" ]]; then
    say "the owner account, the site admin and the only account that uses agents:"
  fi
  if [[ -n "$admin_email" ]]; then
    problem=$(check_new --email "$admin_email") || fail "--admin-email: $problem"
  else
    while :; do
      admin_email=$(ask "Email")
      problem=$(check_new --email "$admin_email") && break
      say "$problem"
    done
  fi
  if [[ -n "$admin_user" ]]; then
    problem=$(check_new --username "$admin_user") || fail "--admin-user: $problem"
  else
    suggested=$(check_new --suggest-from-email "$admin_email") || suggested=''
    while :; do
      admin_user=$(ask "Username${suggested:+ [$suggested]}")
      admin_user=${admin_user:-$suggested}
      problem=$(check_new --username "$admin_user") && break
      say "$problem"
    done
  fi
  if [[ -n "$admin_password_file" ]]; then
    if [[ "$admin_password_file" != "$work/admin-password" ]]; then # read once: it may be a pipe
      [[ -r "$admin_password_file" ]] || fail "can't read --admin-password-file $admin_password_file"
      (umask 077 && cat -- "$admin_password_file" >"$work/admin-password")
      admin_password_file=$work/admin-password
    fi
    problem=$(check_new --password-file "$admin_password_file") || fail "--admin-password-file: $problem"
  else
    while :; do
      first=$(ask "Password" secret)
      if [[ -z "$first" ]]; then
        say "a password is needed"
        continue
      fi
      second=$(ask "Password again" secret)
      if [[ "$first" != "$second" ]]; then
        say "the passwords don't match"
      else
        (umask 077 && printf '%s' "$first" >"$work/admin-password")
        problem=$(check_new --password-file "$work/admin-password") && break
        say "$problem"
      fi
    done
    admin_password_file=$work/admin-password
  fi
}

# containers_inputs settles whether this install uses containers: the option, else what a run before chose, else asked
# on a first interactive install (default yes)
containers_inputs() {
  local first=$1 answer
  [[ -n "$containers" ]] || containers=$(state_get containers)
  [[ -z "$containers" ]] || return 0
  containers=no
  if [[ "$first" == true && "$non_interactive" == false && "$macos" == false ]]; then
    if [[ "$wsl" == true ]]; then wsl_memory_note; fi
    answer=$(ask "Set up rootless containers for Actions runners? [Y/n]")
    [[ "$answer" == [nN]* ]] || containers=yes
  fi
}

# wsl_memory_note tells a WSL with little memory, half of Windows' unless .wslconfig says otherwise, what runners fit
wsl_memory_note() {
  [[ "$memory_noted" == false ]] || return 0
  memory_noted=true
  local kib
  kib=$(awk '$1 == "MemTotal:" { print $2 }' /proc/meminfo)
  ((kib < 6 * 1024 * 1024)) || return 0
  say "WSL has $(awk -v k="$kib" 'BEGIN { printf "%.1f", k / 1024 / 1024 }') GB of memory, which Actions runners share with Anorak and its agents: give each runner 1G or less (Memory each in Add runners), or let WSL use more with memory=<size> under [wsl2] in your Windows .wslconfig, such as 6GB on a PC with 8 GB, then run wsl --shutdown in PowerShell (${install_docs}#install-on-windows-wsl2)"
}

# as_session runs a command as the account in its systemd user session, which rootless containers need
as_session() {
  (cd / && runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" PATH="$home/bin:/usr/local/bin:/usr/bin:/bin" \
    XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" "$@")
}

# volume_export writes a volume's tarball to standard output through a pipe of the account's: podman reopens
# /dev/stdout, which the account can't do for root's file or root's pipe
volume_export() { as_session bash -c 'set -o pipefail; podman volume export "$1" | cat' _ "$1"; }

install_podman() {
  local missing=() pkg have
  for pkg in podman uidmap dbus-user-session slirp4netns passt; do
    dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null | grep -q "ok installed" || missing+=("$pkg")
  done
  if ((${#missing[@]})); then
    say "installing ${missing[*]}"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends "${missing[@]}" >/dev/null
  fi
  have=$(podman --version | awk '{ print $3 }')
  [[ "$(printf '%s\n' "$min_podman" "$have" | sort -V | head -n 1)" == "$min_podman" ]] ||
    fail "Podman $have is older than $min_podman, the oldest Anorak's containers were checked with"
}

# ensure_subids gives the account the subordinate IDs its rootless containers map: 65536 for a container without a map,
# and in multi-user 2048 more for each person's slot (services/anorak/runners), added after every range in use
ensure_subids() {
  local file need=65536 have start
  if [[ "$mode" == multi ]]; then need=$((65536 + max_people * 2048)); fi
  for file in /etc/subuid /etc/subgid; do
    [[ -f "$file" ]] || install -m 0644 /dev/null "$file"
    have=$(awk -F: -v u="$user" -v i="$uid" '$1 == u || $1 == i { n += $3 } END { print n + 0 }' "$file")
    ((have < need)) || continue
    start=$(awk -F: 'BEGIN { m = 100000 } $2 + $3 > m { m = $2 + $3 } END { print m }' "$file")
    if [[ "$file" == /etc/subuid ]]; then
      usermod --add-subuids "$start-$((start + need - have - 1))" "$user"
    else
      usermod --add-subgids "$start-$((start + need - have - 1))" "$user"
    fi
  done
}

# wait_bus waits up to 30 seconds for the account's user bus
wait_bus() {
  local i
  for ((i = 0; i < 30; i++)); do
    [[ -S "/run/user/$uid/bus" ]] && return 0
    sleep 1
  done
  return 1
}

# setup_containers readies rootless containers for the account before Anorak changes: its own rootless Docker when it
# runs one, else rootless Podman, never the system's Docker or its group, kept running across logouts and reboots
setup_containers() {
  local docker=false out want have
  if [[ -f "$home/.config/systemd/user/docker.service" ]]; then
    docker=true
  else
    install_podman
    ensure_subids
  fi
  loginctl enable-linger "$user"
  systemctl start "user@$uid.service"
  if ! wait_bus; then
    # a user manager that ran before dbus-user-session was installed doesn't know its bus yet
    as_session systemctl --user daemon-reload || true
    as_session systemctl --user start dbus.socket || true
    wait_bus || fail "$user's user session has no bus: sudo systemctl restart user@$uid.service, then run this again"
  fi
  if [[ "$docker" == true ]]; then
    engine=docker engine_socket=/run/user/$uid/docker.sock
    out=$(as_session systemctl --user enable --now docker.service 2>&1) || fail "$user's rootless Docker doesn't start: $out"
  else
    engine=podman engine_socket=/run/user/$uid/podman/podman.sock
    # Podman keeps the IDs a namespace started with until it migrates, also after a run cut short: the first range's
    # start and the count of every range, for uids and gids. Migrating stops the account's containers, which restart.
    want=$(awk -F: -v u="$user" -v i="$uid" 'FNR == 1 { if (NR > 1) print s, n; s = ""; n = 0 } ($1 == u || $1 == i) { if (s == "") s = $2; n += $3 } END { print s, n }' /etc/subuid /etc/subgid | paste -sd ' ')
    have=$(for f in uid_map gid_map; do as_session podman unshare cat "/proc/self/$f" | awk '$1 == 1 { s = $2 } $1 != 0 { n += $3 } END { print s, n }'; done 2>/dev/null | paste -sd ' ') || have=''
    if [[ "$have" != "$want" ]]; then
      out=$(as_session podman system migrate 2>&1) || fail "Podman doesn't take $user's subordinate IDs: $out"
    fi
    out=$(as_session systemctl --user enable --now podman.socket 2>&1) || fail "$user's Podman socket doesn't start: $out"
  fi
  check_containers
}

# check_containers runs a container as the account with the limits Anorak's containers get; a limit its user session
# can't set is only a warning
check_containers() {
  local controllers c limits=() out cli=(podman)
  controllers=$(cat "/sys/fs/cgroup/user.slice/user-$uid.slice/user@$uid.service/cgroup.controllers" 2>/dev/null || true)
  for c in memory pids cpu; do
    if [[ " $controllers " != *" $c "* ]]; then
      # people's containers are capped, so no one person starves the rest
      [[ "$mode" != multi ]] || fail "multi-user caps each person's container, and $user's containers can't be limited in $c, as systemd doesn't hand it to the user session"
      say "warning: $user's containers can't be limited in $c, as systemd doesn't hand it to the user session"
      continue
    fi
    case $c in
    memory) limits+=(--memory 64m) ;;
    pids) limits+=(--pids-limit 64) ;;
    cpu) limits+=(--cpus 0.5) ;;
    esac
  done
  if [[ "$engine" == docker ]]; then cli=(env DOCKER_HOST="unix://$engine_socket" docker); fi
  out=$(as_session "${cli[@]}" run --rm "${limits[@]}" "$test_image" true 2>&1) && return 0
  if [[ "$(sysctl -n kernel.apparmor_restrict_unprivileged_userns 2>/dev/null)" == 1 ]]; then
    out+=" (AppArmor restricts unprivileged user namespaces here: kernel.apparmor_restrict_unprivileged_userns = 1)"
  fi
  fail "a container doesn't run as $user, so Anorak stays as it was: $out"
}

# write_containers_conf lets the server add runner containers: only with Podman, which runs them as Quadlet units.
# The server reads it on each request, so no restart is needed.
write_containers_conf() {
  if [[ "$containers" == yes && "$engine" == podman ]]; then
    # multi-user records the image each person's container starts from, which only a finished install changes, and
    # people's count and caps, keeping the caps an admin changed in the file
    jq -n --arg mode "$mode" --arg image "$image_id" --arg contract "$image_contract" --arg max "$max_people" --argjson old "$(old_containers_conf)" \
      --argjson keep "$(if [[ -n "$image_id" ]]; then kept_images; else echo '[]'; fi)" \
      '{mode: $mode, engine: "podman"} + if $image == "" then {} else {agent_host_image: $image, agent_host_image_contract: ($contract | tonumber),
        max_people: ($max | tonumber), person_limits: ({memory: "4g", cpus: 2, pids: 4096} + ($old.person_limits // {})),
        keep_agent_host_images: $keep} end' \
      >"$containers_conf.new"
    chmod 0644 "$containers_conf.new"
    mv "$containers_conf.new" "$containers_conf"
  elif [[ -f "$containers_conf" ]]; then
    rm -f "$containers_conf"
    say "containers are off: runners added on the Actions runners page keep running until deleted there"
  fi
}

# old_containers_conf is containers.json as it is, {} when it is missing or isn't JSON
old_containers_conf() { jq -c 'if type == "object" then . else {} end' "$containers_conf" 2>/dev/null || echo '{}'; }

# backup_image is the agent host image a backup's people's containers ran, empty for none
backup_image() { tar -xzOf "$1" --occurrence=1 etc/anorak/containers.json 2>/dev/null | jq -r '.agent_host_image // empty' 2>/dev/null || true; }

# kept_images lists, as JSON, the agent host images a restore may want again, which the server never prunes: the one
# recorded before this run and the one of each upgrade backup kept
kept_images() {
  local f ids=()
  ids+=("$(old_containers_conf | jq -r '.agent_host_image // empty')")
  for f in "$backups"/upgrades/*.tar.gz; do
    if [[ -f "$f" ]]; then ids+=("$(backup_image "$f")"); fi
  done
  printf '%s\n' "${ids[@]}" | jq -R . | jq -sc --arg now "$image_id" 'map(select(test("^sha256:[0-9a-f]{64}$") and . != $now)) | unique'
}

# people_running lists the units of people's containers that run (multi-user)
people_running() { as_session systemctl --user list-units --state=active --plain --no-legend 'anorak-person-*.service' 2>/dev/null | awk '{ print $1 }'; }

# stop_people stops every person's container before an upgrade or a restore changes anything; the server starts them
# again, making each on the release's image. It says what still runs when that fails.
stop_people() {
  local out left
  session_bus || { say "$user's user session doesn't start: sudo systemctl restart user@$uid.service, then run this again"; return 1; }
  out=$(as_session timeout 180 systemctl --user stop 'anorak-person-*.service' 2>&1) || { say "people's containers don't stop: $out"; return 1; }
  left=$(people_running)
  [[ -z "$left" ]] || { say "people's containers still run: $(tr '\n' ' ' <<<"$left")"; return 1; }
}

# people_note lists the people's containers an upgrade restarts, before it asks
people_note() {
  local list
  list=$(as_user admin agents containers --running 2>/dev/null) || return 0 # a release before it lists nothing
  (($(wc -l <<<"$list") > 1)) || return 0
  say "people's containers running, which restart on $version once their turns end (waiting up to $drain_wait minutes):"
  sed 's/^/  /' <<<"$list"
}

# drain_people holds new turns off people's agents and waits for theirs to end, up to --drain-wait; whatever is left
# stops with its container and carries on after the restart
drain_people() {
  say "holding new turns off people's agents, waiting up to $drain_wait minutes for theirs to end"
  as_user admin agents drain --wait "${drain_wait}m" ||
    say "warning: people's turns couldn't be waited for, so their containers stop as they are"
}

# remove_person_secrets takes every person's host credentials away, so the next server to start gives each host a new
# token: a restored database holds older tokens' hashes than the secrets
remove_person_secrets() {
  local names n
  names=$(as_session podman secret ls --format '{{.Name}}') || fail "Podman can't list $user's secrets: $names"
  for n in $names; do
    if [[ "$n" =~ ^anorak-host-[1-9][0-9]*$ ]]; then as_session podman secret rm "$n" >/dev/null || fail "can't remove the secret $n"; fi
  done
}

# volume_bytes is the disk a volume of the account's uses, its files as the account's namespace sees them
volume_bytes() {
  local mp
  mp=$(as_session podman volume inspect --format '{{.Mountpoint}}' "$1") || return 1
  as_session podman unshare du -s -B1 -- "$mp" 2>/dev/null | awk -v p="$mp" '$2 == p { print $1 }'
}

# person_volumes lists people's volumes, by the name and label the server gives them
person_volumes() {
  local names n
  names=$(as_session podman volume ls --quiet --filter label=sh.anorak.person) || return 1
  for n in $names; do
    if [[ "$n" =~ ^anorak-home-[1-9][0-9]*$ ]]; then echo "$n"; fi
  done
}

# export_volumes writes each person's volume, as the account's Podman exports it, into the folder's anorak-volumes,
# with their person and slot labels in volumes.json, every file root's and 0600 from the start; it fails when one can't
# be exported or read back, or they wouldn't fit twice (the export, and the backup holding it)
export_volumes() {
  local dir=$1/anorak-volumes names n size need=0 labels list='[]'
  (umask 077 && mkdir -p "$dir") || return 1
  names=$(person_volumes) || { say "Podman can't list $user's volumes"; return 1; }
  for n in $names; do
    size=$(volume_bytes "$n") && [[ "$size" =~ ^[0-9]+$ ]] || { say "can't measure the volume $n"; return 1; }
    need=$((need + 2 * size))
  done
  (($(free_bytes "$1") >= need)) || { say "people's volumes need $((need / 1024 / 1024)) MiB free in $backups to be backed up, and it has $(($(free_bytes "$1") / 1024 / 1024)) MiB"; return 1; }
  for n in $names; do
    labels=$(as_session podman volume inspect --format '{{index .Labels "sh.anorak.person"}} {{index .Labels "sh.anorak.slot"}}' "$n") || return 1
    say "backing up $n"
    if ! (umask 077 && volume_export "$n" >"$dir/$n.tar") || ! tar -tf "$dir/$n.tar" >/dev/null; then
      say "can't export the volume $n"
      return 1
    fi
    list=$(jq -c --arg n "$n" --arg l "$labels" '. + [{name: $n, person: ($l | split(" ")[0]), slot: ($l | split(" ")[1])}]' <<<"$list")
  done
  (umask 077 && echo "$list" >"$dir/volumes.json")
}

# memory_note warns when every person's container at its memory cap wouldn't fit in the machine's memory and swap
memory_note() {
  local cap bytes have
  cap=$(old_containers_conf | jq -r '.person_limits.memory // "4g"')
  case $cap in
  *g) bytes=$((${cap%g} * 1024 * 1024 * 1024)) ;;
  *m) bytes=$((${cap%m} * 1024 * 1024)) ;;
  *) return 0 ;;
  esac
  have=$(awk '$1 == "MemTotal:" || $1 == "SwapTotal:" { k += $2 } END { print k * 1024 }' /proc/meminfo)
  ((max_people * bytes > have)) || return 0
  say "warning: $max_people people's containers at $cap each would need $((max_people * bytes / 1024 / 1024 / 1024)) GiB, and this machine has $((have / 1024 / 1024 / 1024)) GiB of memory and swap: fewer people (--max-people) or a lower person_limits.memory in $containers_conf"
}

# multi_preflight stops a multi-user install that can't run people's containers, before anything changes
multi_preflight() {
  [[ -n "$max_people" ]] || max_people=$(state_get max_people)
  [[ -n "$max_people" ]] || max_people=16
  [[ "$macos" == false ]] || fail "multi-user runs on Linux only: install single-user on a Mac"
  [[ ! -f "$home/.config/systemd/user/docker.service" ]] ||
    fail "multi-user runs each person's agents in rootless Podman, and $user runs a rootless Docker: install single-user, or as an account without one"
  local url=$root_url host # as write_config picks it
  if [[ -f "$conf" ]]; then url=$(sed -n 's/^ROOT_URL *= *//p' "$conf" | head -n 1)
  elif [[ -n "$url" ]]; then :
  elif [[ -n "$domain" ]]; then url=https://$domain/
  elif [[ "$wsl" == true ]]; then url=http://localhost:$http_port/
  fi
  host=$(sed -E 's#^[a-z]+://(\[[^]]*\]|[^/:]*).*#\1#' <<<"$url")
  case "$host" in
  localhost | 127.* | '[::1]')
    local fix="give --root-url"
    [[ ! -f "$conf" ]] || fix="set ROOT_URL, DOMAIN and SSH_DOMAIN in $conf"
    [[ "$wsl" == false ]] || fix+=" with Windows' own address, WSL in mirrored mode (Install on Windows: Change the address)"
    fail "multi-user's containers, and the people using it, can't reach Anorak at $url, this machine's loopback: $fix, then run this again" ;;
  esac
}

# free_bytes is what the filesystem holding the folder has free
free_bytes() { df -B1 --output=avail "$1" | tail -n 1 | tr -d ' '; }

# load_image loads multi-user's agent host image into the account's Podman, once: an image with its ID already there
# is kept. A failure leaves Anorak as it was; the image goes into containers.json only once the install finishes.
load_image() {
  local id=${image_id#sha256:} out root need
  if ! as_session podman image exists "$id"; then
    root=$(as_session podman info --format '{{.Store.GraphRoot}}') || fail "Podman doesn't run as $user: $root"
    need=$((image_unpacked * 11 / 10))
    (($(free_bytes "$root") >= need)) ||
      fail "the agent host image needs $((need / 1024 / 1024)) MiB free in $root, $user's container storage, and it has $(($(free_bytes "$root") / 1024 / 1024)) MiB"
    need=$(file_size "$work/$image_asset")
    (($(free_bytes /var/tmp) >= need)) ||
      fail "loading the agent host image needs $((need / 1024 / 1024)) MiB free in /var/tmp, and it has $(($(free_bytes /var/tmp) / 1024 / 1024)) MiB"
    say "loading the agent host image into $user's Podman"
    out=$(as_session podman load -q <"$work/$image_asset" 2>&1) || fail "Podman can't load the agent host image as $user, so Anorak stays as it was: $out"
    as_session podman image exists "$id" || fail "the agent host image Podman loaded isn't $image_id: $out"
  fi
  out=$(as_session podman image inspect --format '{{index .Labels "sh.anorak.agent-host.contract"}}' "$id") &&
    [[ "$out" == "$image_contract" ]] || fail "the agent host image $image_id has contract $out, not $image_contract"
  as_session podman tag "$id" "localhost/anorak-agent-host:$version" >/dev/null || fail "can't tag the agent host image $image_id"
}

# at_least succeeds when the version, its letters dropped (tmux's 3.5a), is the minimum given or later
at_least() {
  local IFS=. have want i
  read -r -a have <<<"${1//[!0-9.]/}"
  read -r -a want <<<"$2"
  for ((i = 0; i < ${#want[@]}; i++)); do
    ((${have[i]:-0} > want[i])) && return 0
    ((${have[i]:-0} < want[i])) && return 1
  done
  return 0
}

# install_homebrew offers, on an interactive install, to run Homebrew's own installer as whoever ran sudo, on the
# terminal, where it asks for their password itself
install_homebrew() {
  local who=${SUDO_USER:-} answer script steps="install Homebrew from https://brew.sh, then run this again"
  say "Anorak gets git, tmux, jq and flock from Homebrew (https://brew.sh), which this Mac doesn't have"
  [[ "$non_interactive" == false && -r /dev/tty && -n "$who" && "$who" != root ]] || fail "$steps"
  answer=$(ask "Install Homebrew now with its own installer, as $who? [Y/n]")
  [[ "$answer" != [nN]* ]] || fail "$steps"
  script=$(curl -fsSL --proto '=https' https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh) || fail "Homebrew's installer didn't download: $steps"
  (cd / && sudo -H -u "$who" /bin/bash -c "$script") </dev/tty || true
  [[ -x "$brew/bin/brew" ]] || fail "Homebrew didn't install: $steps"
}

# mac_preflight checks the Mac has Apple silicon, and gets from Homebrew what Anorak needs: git 2.40 or later for the
# server's draft updates (Apple's is older), tmux 3.2 or later for terminals, jq, and flock for the install's lock. Brew
# refuses root, so it runs as the account that owns Homebrew.
mac_preflight() {
  [[ "$(uname -m)" == arm64 ]] || fail "Anorak runs on Macs with Apple silicon only"
  arch=arm64
  local missing owner
  at_least "$(sw_vers -productVersion)" 13 || fail "Anorak needs macOS 13 or later, and this Mac runs $(sw_vers -productVersion)"
  [[ -x "$brew/bin/brew" ]] || install_homebrew
  missing=$(brew_missing)
  [[ -n "$missing" ]] || return 0
  owner=$(stat -f %Su "$brew")
  [[ "$owner" != root ]] || fail "Homebrew in $brew belongs to root, and brew doesn't run as root: give it back to your account"
  say "installing $missing with Homebrew, as $owner, who owns it"
  # brew install upgrades one that is installed but too old
  # shellcheck disable=SC2086 # the formulas' names, one word each
  if ! (cd / && sudo -u "$owner" -- env -i HOME="$(account_attr "$owner" NFSHomeDirectory)" USER="$owner" LOGNAME="$owner" \
    PATH="$brew/bin:/usr/bin:/bin:/usr/sbin:/sbin" HOMEBREW_NO_ENV_HINTS=1 "$brew/bin/brew" install --quiet $missing) >"$work/brew.log" 2>&1; then
    fail "Homebrew didn't install $missing: $(tail -n 3 "$work/brew.log" | tr '\n' ' ')"
  fi
  missing=$(brew_missing)
  [[ -z "$missing" ]] || fail "Homebrew installed, but $brew/bin still lacks $missing (git 2.40, tmux 3.2 or later)"
}

# brew_missing names what Anorak needs that Homebrew's folder lacks, or has too old
brew_missing() {
  local missing=''
  { [[ -x "$brew/bin/git" ]] && at_least "$("$brew/bin/git" --version | awk '{ print $3 }')" 2.40; } || missing+=' git'
  { [[ -x "$brew/bin/tmux" ]] && at_least "$("$brew/bin/tmux" -V | awk '{ print $2 }')" 3.2; } || missing+=' tmux'
  [[ -x "$brew/bin/jq" ]] || missing+=' jq'
  [[ -x "$brew/bin/flock" ]] || missing+=' flock'
  echo "${missing# }"
}

preflight() {
  if [[ "$macos" == true ]]; then
    mac_preflight
    return
  fi
  if [[ ! -d /run/systemd/system ]]; then
    [[ "$wsl" == true ]] || fail "this machine doesn't run systemd"
    fail "this WSL distro doesn't run systemd. In PowerShell, wsl -l -v lists your distros: one on version 1 needs wsl --set-version <distro> 2. Then add the lines [boot] and systemd=true to /etc/wsl.conf, run wsl --shutdown in PowerShell, open Ubuntu again and run this again (${install_docs}#install-on-windows-wsl2)"
  fi
  # shellcheck disable=SC1091 # the system's own file
  . /etc/os-release
  case "${ID:-}-${VERSION_ID:-}" in
  debian-13 | ubuntu-24.04 | ubuntu-26.04) ;;
  *)
    [[ "$allow_unsupported_os" == true ]] || fail "${PRETTY_NAME:-this OS} isn't supported: Debian 13 or Ubuntu 24.04 or 26.04 (--allow-unsupported-os to try anyway)"
    say "warning: ${PRETTY_NAME:-this OS} isn't supported"
    ;;
  esac
  arch=$(dpkg --print-architecture)
  [[ "$arch" == amd64 || "$arch" == arm64 ]] || fail "$arch isn't supported: amd64 or arm64"
  local missing=() pkg
  for pkg in ca-certificates curl git iproute2 jq libatomic1 tmux; do # libatomic1: Node.js's own builds need it
    dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null | grep -q "ok installed" || missing+=("$pkg")
  done
  if ((${#missing[@]})); then
    say "installing ${missing[*]}"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends "${missing[@]}" >/dev/null
  fi
}

# stage puts the binary and its release's release.json and SHA256SUMS in $work, downloaded or given
stage() {
  if [[ -n "$local_binary" ]]; then
    [[ -n "$release_json" && -n "$checksums" ]] || fail "--local-binary needs --release-json and --checksums"
    cp -- "$local_binary" "$work/" && cp -- "$release_json" "$work/release.json" && cp -- "$checksums" "$work/SHA256SUMS"
    asset=$(basename -- "$local_binary")
    if [[ "$mode" == multi ]]; then
      [[ -n "$local_image" ]] || fail "--mode multi with --local-binary needs --local-image, the agent host image built with it"
      cp -- "$local_image" "$work/"
      image_asset=$(basename -- "$local_image")
    fi
    local given=$version
    version=$(jq -r .version "$work/release.json")
    [[ -z "$given" || "$given" == "v$version" ]] || fail "--version $given isn't the binary's release, v$version"
    [[ -z "$release_tag" || "$release_tag" == "v$version" ]] || fail "this install.sh installs $release_tag only, and the binary is v$version"
    return
  fi
  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?$ ]] || fail "--version must be a release tag like v1.2.3"
  local auth=()
  if [[ -n "$token_file" ]]; then
    # the token goes to curl in a header file, never on a command line
    printf 'Authorization: Bearer %s\n' "$(tr -d '[:space:]' <"$token_file")" >"$work/auth"
    chmod 0600 "$work/auth"
    auth=(-H @"$work/auth")
  fi
  curl -fsS --proto '=https' ${auth[@]+"${auth[@]}"} -H "Accept: application/vnd.github+json" \
    "https://api.github.com/repos/$repo/releases/tags/$version" -o "$work/release-api.json" ||
    fail "can't read release $version (a private repo needs --token-file)"
  jq -e '.draft == false' "$work/release-api.json" >/dev/null || fail "release $version isn't published"
  version=${version#v}
  asset=anorak-$version-$goos-$arch
  local name id names=("$asset" release.json SHA256SUMS)
  if [[ "$mode" == multi ]]; then
    image_asset=anorak-agent-host-$version-linux-$arch.oci.tar
    jq -e --arg n "$image_asset" 'any(.assets[]; .name == $n)' "$work/release-api.json" >/dev/null ||
      fail "Anorak v$version has no agent host image for $arch, which multi-user runs each person's agents in: it needs an amd64 machine for now ($install_docs)"
    names+=("$image_asset")
  fi
  for name in "${names[@]}"; do
    id=$(jq -r --arg n "$name" '[.assets[] | select(.name == $n) | .id] | if length == 1 then .[0] else empty end' "$work/release-api.json")
    if [[ -z "$id" && "$name" == "$asset" && "$macos" == true ]] && ! jq -e --arg n "$name" 'any(.assets[]; .name == $n)' "$work/release-api.json" >/dev/null; then
      fail "Anorak v$version has no macOS build: a Mac installs a release that has one ($install_docs#install-on-macos)"
    fi
    [[ -n "$id" ]] || fail "release v$version doesn't hold exactly one $name"
    # GitHub redirects to its storage; curl sends the header only to api.github.com
    curl -fsSL --proto '=https' ${auth[@]+"${auth[@]}"} -H "Accept: application/octet-stream" \
      "https://api.github.com/repos/$repo/releases/assets/$id" -o "$work/$name" || fail "can't download $name"
  done
  rm -f "$work/auth"
}

# listed fails unless SHA256SUMS lists the file in $work once, with its digest
listed() {
  local want
  want=$(awk -v n="$1" 'substr($0, 67) == n { print substr($0, 1, 64) }' "$work/SHA256SUMS")
  [[ -n "$want" ]] || fail "SHA256SUMS doesn't list $1"
  [[ "$(sha256 "$work/$1")" == "$want" ]] || fail "$1 doesn't match SHA256SUMS"
}

# verify_image accepts multi-user's agent host image only as verify does the binary, and when release.json's images
# describe it once for this machine, and reads its ID, contract and unpacked size from there
verify_image() {
  [[ "$image_asset" == "anorak-agent-host-$version-linux-$arch.oci.tar" ]] ||
    fail "$image_asset isn't the agent host image of $version for linux-$arch, which multi-user runs each person's agents in (amd64 only for now)"
  listed "$image_asset"
  local described
  described=$(jq -r --arg n "$image_asset" --arg a "$arch" --arg d "$(sha256 "$work/$image_asset")" \
    --argjson s "$(file_size "$work/$image_asset")" \
    '[.images[]? | select(.name == $n)] | if length == 1 then .[0] else empty end |
      select(.os == "linux" and .arch == $a and .sha256 == $d and .size == $s) | "\(.id) \(.contract) \(.unpacked_size)"' \
    "$work/release.json")
  read -r image_id image_contract image_unpacked <<<"$described"
  [[ "$image_id" =~ ^sha256:[0-9a-f]{64}$ && "$image_contract" =~ ^[1-9][0-9]*$ && "$image_unpacked" =~ ^[1-9][0-9]*$ ]] ||
    fail "release.json doesn't describe $image_asset"
}

# verify accepts the binary only when SHA256SUMS lists it, and release.json, exactly once each with matching digests,
# and release.json names it with that digest and size for this version
verify() {
  [[ "$asset" == "anorak-$version-$goos-$arch" ]] || fail "$asset isn't the binary of $version for $goos-$arch"
  if grep -Evq '^[0-9a-f]{64}  [^/ ][^/]*$' "$work/SHA256SUMS"; then fail "SHA256SUMS is malformed"; fi
  if cut -c67- "$work/SHA256SUMS" | sort | uniq -d | grep -q .; then fail "SHA256SUMS lists a file twice"; fi
  local name
  for name in "$asset" release.json; do listed "$name"; done
  digest=$(sha256 "$work/$asset")
  jq -e --arg v "$version" --arg n "$asset" --arg d "$digest" --argjson s "$(file_size "$work/$asset")" \
    '.version == $v and ([.assets[] | select(.name == $n and .sha256 == $d and .size == $s)] | length == 1)' \
    "$work/release.json" >/dev/null || fail "release.json doesn't describe $asset"
  # a binary a browser downloaded carries Gatekeeper's mark, under which macOS won't run it; lifting it is the person's call
  if [[ "$macos" == true ]] && xattr -p com.apple.quarantine "$work/$asset" >/dev/null 2>&1; then
    fail "macOS marks $asset as downloaded from the internet and won't run it: once you trust it, run xattr -d com.apple.quarantine $local_binary, then this again"
  fi
  chmod 0755 "$work/$asset"
  local reported
  reported=$("$work/$asset" --version) || fail "$asset doesn't run here"
  [[ "$reported" == "anorak version $version"* ]] || fail "$asset says it is $reported"
}

http_url() {
  if grep -q '^PROTOCOL *= *https' "$conf" 2>/dev/null; then echo "https://127.0.0.1:$(sed -n 's/^HTTP_PORT *= *//p' "$conf")"; else echo "http://127.0.0.1:$(sed -n 's/^HTTP_PORT *= *//p' "$conf")"; fi
}

# healthy checks the service runs the binary with the expected digest and answers healthy, with its database, as the
# expected version
healthy() {
  local want=$1 digest=$2 url deadline=$((SECONDS + 180)) pid
  url=$(http_url)
  until svc_active anorak && curl -fsSk --max-time 5 "$url/api/healthz" -o "$work/health.json" 2>/dev/null; do
    ((SECONDS < deadline)) || return 1
    sleep 2
  done
  pid=$(svc_pid anorak)
  [[ "$(sha256 "$(running_binary "$pid")" 2>/dev/null)" == "$digest" ]] || return 1
  grep -q '"database:ping"' "$work/health.json" && grep -q '"status": *"pass"' "$work/health.json" || return 1
  [[ "$(curl -fsSk --max-time 5 "$url/api/v1/version")" == "{\"version\":\"$want\"}" ]]
}

# running_binary is the file a process runs: /proc on Linux; on macOS the program lsof lists among its text files
running_binary() {
  if [[ "$macos" == true ]]; then
    lsof -a -p "$1" -d txt -Fn 2>/dev/null | sed -n "s#^n\($libdir/.*\)#\1#p" | head -n 1
  else
    echo "/proc/$1/exe"
  fi
}

install_binary() {
  local target=$libdir/anorak-$version-${digest:0:12}
  install -d -m 0755 "$libdir"
  [[ -d "${bin%/*}" ]] || install -d -m 0755 "${bin%/*}" # a new Mac has no /usr/local/bin: Homebrew uses /opt/homebrew
  [[ -x "$target" ]] || install -m 0755 "$work/$asset" "$target"
  link_bin "$target"
}

write_config() {
  [[ -f "$conf" ]] && return 0
  local host scheme=http port=$http_port
  if [[ -n "$domain" ]]; then
    [[ -n "$acme_email" ]] || acme_email=$admin_email
    host=$domain scheme=https port=443
  elif [[ -n "$root_url" ]]; then
    host=$(sed -E 's#^[a-z]+://([^/:]+).*#\1#' <<<"$root_url")
  elif [[ "$wsl" == true ]]; then
    host=localhost # Windows reaches WSL at localhost, NAT or mirrored, while WSL's own address depends on the mode
  elif [[ "$macos" == true ]]; then
    host=$(mac_host)
  else
    host=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{ for (i = 1; i < NF; i++) if ($i == "src") print $(i + 1) }')
  fi
  [[ -n "$host" ]] || fail "can't tell this machine's address: give --root-url"
  [[ -n "$root_url" ]] || root_url="$scheme://$host$([[ "$port" == 443 || "$port" == 80 ]] || echo ":$port")/"
  local secret_key internal_token jwt lfs_jwt
  secret_key=$(as_account "$bin" generate secret SECRET_KEY)
  internal_token=$(as_account "$bin" generate secret INTERNAL_TOKEN)
  jwt=$(as_account "$bin" generate secret JWT_SECRET)
  lfs_jwt=$(as_account "$bin" generate secret JWT_SECRET)
  {
    echo "APP_NAME = Anorak"
    echo "RUN_USER = $user"
    echo "RUN_MODE = prod"
    echo "WORK_PATH = $data"
    echo "[database]"
    echo "DB_TYPE = sqlite3"
    echo "PATH = $data/data/anorak.db"
    echo "[repository]"
    echo "ROOT = $data/repos"
    echo "[server]"
    echo "PROTOCOL = $scheme"
    echo "HTTP_ADDR = 0.0.0.0"
    echo "HTTP_PORT = $port"
    echo "ROOT_URL = $root_url"
    echo "DOMAIN = $host"
    echo "SSH_DOMAIN = $host"
    # git over SSH through Anorak's own server, as the user git, which leaves the system's SSH and ~/.ssh alone
    echo "START_SSH_SERVER = true"
    echo "SSH_PORT = $ssh_port"
    echo "SSH_LISTEN_PORT = $ssh_port"
    echo "BUILTIN_SSH_SERVER_USER = git"
    echo "SSH_USER = git"
    echo "SSH_CREATE_AUTHORIZED_KEYS_FILE = false"
    echo "SSH_CREATE_AUTHORIZED_PRINCIPALS_FILE = false"
    echo "LFS_START_SERVER = true"
    echo "LFS_JWT_SECRET = $lfs_jwt"
    if [[ -n "$domain" ]]; then
      echo "ENABLE_ACME = true"
      echo "ACME_ACCEPTTOS = true"
      echo "ACME_EMAIL = \`$acme_email\`" # quoted, as a # or ; would start a comment
      echo "ACME_DIRECTORY = $data/acme"
      echo "REDIRECT_OTHER_PORT = true"
      echo "PORT_TO_REDIRECT = 80"
    fi
    echo "[security]"
    echo "INSTALL_LOCK = true"
    echo "SECRET_KEY = $secret_key"
    echo "INTERNAL_TOKEN = $internal_token"
    echo "[oauth2]"
    echo "JWT_SECRET = $jwt"
    echo "[service]"
    echo "DISABLE_REGISTRATION = true"
    echo "[log]"
    if [[ "$macos" == true ]]; then
      echo "MODE = file" # launchd keeps no journal and can't rotate a job's output; this rotates daily, keeping 7 days
    else
      echo "MODE = console"
    fi
    echo "LEVEL = info"
    echo "ROOT_PATH = $data/log"
    if [[ "$macos" == true ]]; then
      echo "[log.file]"
      echo "FILE_NAME = anorak.log"
    fi
  } >"$conf.new"
  chown "$user:$gid" "$conf.new"
  chmod 0600 "$conf.new"
  mv "$conf.new" "$conf"
}

# mac_host is the Mac's Bonjour name, which works on the Mac and from its network wherever a laptop goes, lowercased as
# browsers send it; else the address of its default route
mac_host() {
  local name iface
  name=$(scutil --get LocalHostName 2>/dev/null) || name=''
  if [[ "$name" =~ ^[A-Za-z0-9-]+$ ]]; then
    tr '[:upper:]' '[:lower:]' <<<"$name.local"
    return
  fi
  iface=$(route -n get default 2>/dev/null | awk '$1 == "interface:" { print $2 }')
  if [[ -n "$iface" ]]; then ipconfig getifaddr "$iface" 2>/dev/null || true; fi
}

# plist puts a launchd job's plist, read from stdin, in place, root's as launchd needs, once plutil reads it as valid,
# and says whether it changed
plist() { # path; returns 1 when unchanged, as callers run it in a condition, where errexit is off
  local file=$1 same=false
  cat >"$file.new" || fail "can't write $file.new"
  { chown "root:$rootgroup" "$file.new" && chmod 0644 "$file.new"; } || fail "can't set $file.new's owner and mode"
  plutil -lint -s "$file.new" || fail "$file isn't valid"
  if cmp -s "$file.new" "$file"; then same=true; fi
  mv -f "$file.new" "$file" || fail "can't replace $file" # also when unchanged, for its owner and mode
  [[ "$same" == false ]]
}

# mac_write_jobs writes the server's and the nightly dump's launchd jobs, which start at boot with nobody logged in, as
# LaunchDaemons running as the account. The dump job runs as root a script that makes the lock first, as macOS may clear
# /var/run at boot and has no systemd-tmpfiles, and then the dump as the account.
mac_write_jobs() {
  local path=$brew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin dump=$libdir/anorak-dump
  plist "$daemons/sh.anorak.server.plist" <<EOF || true
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>sh.anorak.server</string>
  <key>ProgramArguments</key>
  <array><string>$bin</string><string>web</string><string>--config</string><string>$conf</string><string>--work-path</string><string>$data</string></array>
  <key>UserName</key><string>$user</string>
  <key>GroupName</key><string>$group</string>
  <key>InitGroups</key><true/>
  <key>WorkingDirectory</key><string>$data</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>USER</key><string>$user</string>
    <key>HOME</key><string>$data/home</string>
    <key>GITEA_WORK_DIR</key><string>$data</string>
    <key>PATH</key><string>$path</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>2</integer>
  <key>ExitTimeOut</key><integer>90</integer>
  <key>StandardOutPath</key><string>$data/log/server.log</string>
  <key>StandardErrorPath</key><string>$data/log/server.log</string>
</dict>
</plist>
EOF
  cat >"$dump.new" <<EOF
#!/bin/sh
# Anorak's nightly dump as $user, keeping the last 7, from install.sh; launchd runs it as root to make the lock
set -e
install -d -o root -g wheel -m 0755 '$(dirname "$lock")'
touch '$lock'
cd '$data'
'$brew/bin/flock' -w 3600 '$lock' /usr/bin/sudo -u '$user' -- /usr/bin/env -i USER='$user' HOME='$data/home' GITEA_WORK_DIR='$data' PATH='$path' \\
  '$bin' dump --config '$conf' --work-path '$data' --tempdir '$backups/nightly' --file "$backups/nightly/anorak-\$(date -u +%Y%m%dT%H%M%SZ).zip"
ls -1t '$backups/nightly'/anorak-*.zip | tail -n +8 | xargs rm -f --
EOF
  chown "root:$rootgroup" "$dump.new"
  chmod 0755 "$dump.new"
  mv -f "$dump.new" "$dump"
  if plist "$daemons/sh.anorak.dump.plist" <<EOF || ! launchctl print system/sh.anorak.dump >/dev/null 2>&1; then
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>sh.anorak.dump</string>
  <key>ProgramArguments</key><array><string>$dump</string></array>
  <key>StartCalendarInterval</key><dict><key>Hour</key><integer>3</integer><key>Minute</key><integer>0</integer></dict>
  <key>StandardOutPath</key><string>$data/log/dump.log</string>
  <key>StandardErrorPath</key><string>$data/log/dump.log</string>
</dict>
</plist>
EOF
    svc_stop anorak-dump
    launchctl enable system/sh.anorak.dump
    launchctl bootstrap system "$daemons/sh.anorak.dump.plist"
  fi
}

write_units() {
  if [[ "$macos" == true ]]; then
    mac_write_jobs
    return
  fi
  local caps=
  if grep -q '^PROTOCOL *= *https' "$conf"; then caps="AmbientCapabilities=CAP_NET_BIND_SERVICE"; fi
  cat >"$units/anorak.service" <<EOF
[Unit]
Description=Anorak
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
User=$user
Group=$group
WorkingDirectory=$data
ExecStart=$bin web --config $conf --work-path $data
Restart=always
RestartSec=2
TimeoutStopSec=90
Environment=USER=$user HOME=$data/home GITEA_WORK_DIR=$data
$caps

[Install]
WantedBy=multi-user.target
EOF
  cat >"$units/anorak-dump.service" <<EOF
[Unit]
Description=Anorak nightly dump

[Service]
Type=oneshot
User=$user
Group=$group
WorkingDirectory=$data
Environment=USER=$user HOME=$data/home GITEA_WORK_DIR=$data
ExecStart=/bin/sh -c 'exec /usr/bin/flock -w 3600 $lock $bin dump --config $conf --work-path $data --tempdir $backups/nightly --file $backups/nightly/anorak-\$\$(date -u +%%Y%%m%%dT%%H%%M%%SZ).zip'
ExecStartPost=/bin/sh -c 'ls -1t $backups/nightly/anorak-*.zip | tail -n +8 | xargs -r rm -f --'
EOF
  printf 'd %s 0755 root root -\nf %s 0644 %s %s -\n' "$(dirname "$lock")" "$lock" "$user" "$group" >/etc/tmpfiles.d/anorak.conf
  chown "$user:$gid" "$lock" # the nightly dump, as the account, opens it to take it
  cat >"$units/anorak-dump.timer" <<EOF
[Unit]
Description=Anorak nightly dump, keeping the last 7

[Timer]
OnCalendar=*-*-* 03:00:00
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
EOF
  systemctl daemon-reload
  systemctl enable -q anorak.service anorak-dump.timer
  systemctl start anorak-dump.timer
}

# host_url is where the built-in host reaches the server: on this machine over HTTP, or at the public name with HTTPS,
# whose certificate is for it
host_url() {
  if grep -q '^PROTOCOL *= *https' "$conf"; then sed -n 's/^ROOT_URL *= *//p' "$conf"; else echo "http://127.0.0.1:$(sed -n 's/^HTTP_PORT *= *//p' "$conf")/"; fi
}

# find_engine sets found to the account's program of an engine, which the built-in host's agents run, and found_dir to
# its folder, which the agents' PATH gets, as an npm install keeps its node there: the one the account's login shell
# finds from a clean environment, or else the one the engine's official installer puts in ~/.local/bin (or the folder
# given), which this runs as the account when there is none and install is true. One that doesn't run here is left out, and the host runs no
# agents with it. Signing in is the account's, in its terminal with the program: never during install.
find_engine() { # program, name, install, the installer's command[, the folder it installs to in the home[, a folder it needs on its PATH]]
  local program=$1 name=$2 install=$3 installer=$4 dir=${5:-.local/bin} needs=${6:+$6:} path log=$work/$1-install.log
  found='' found_dir=''
  path=$(login_path "$program")
  [[ "$path" == /* ]] || path=$home/$dir/$program
  if [[ ! -x "$path" && "$install" == true ]]; then
    say "installing $name for $user with its official installer"
    run_installer "$name" "$installer" "$log"
  fi
  [[ -x "$path" ]] || return 0
  if ! clean_env 60 HOME="$home" USER="$user" LOGNAME="$user" PATH="$(dirname "$path"):$needs$home/.local/bin:/usr/local/bin:/usr/bin:/bin" \
    "$path" --version </dev/null >/dev/null 2>&1; then
    say "$name at $path doesn't run on this machine, so agents can't use it"
    return 0
  fi
  found=$path found_dir=$(dirname "$path")
}

# run_installer runs an engine's installer command as the account and says so when it fails
run_installer() { # name, the installer's command, its log
  if ! clean_env 600 HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin \
    bash -o pipefail -c "$2" </dev/null >"$3" 2>&1; then
    say "installing $1 failed, so agents can't use it yet: $(tail -n 3 "$3" | tr '\n' ' ')"
  fi
}

# login_path is where the account's login shell finds a program from a clean environment, as its terminal does
login_path() {
  clean_env 30 HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin \
    "$login_shell" -l -c "echo anorak-path-begin; command -v $1; echo anorak-path-end" </dev/null 2>/dev/null |
    awk '/^anorak-path-begin$/ { on = 1; next } /^anorak-path-end$/ { if (on) print p; exit } on { p = $0 }' || true # a profile may say more around it; no end, no path
}

# node_usable reports whether a path is a Node.js at 20 or later, which Gemini CLI needs, as the account runs it; what
# one that doesn't run says is in $work/node.log
node_usable() {
  local major
  [[ "$1" == /* ]] || return 1
  major=$(clean_env 30 HOME="$home" PATH="$(dirname "$1"):/usr/local/bin:/usr/bin:/bin" "$1" --version </dev/null 2>"$work/node.log") || return 1
  major=${major#v} major=${major%%.*}
  [[ "$major" =~ ^[0-9]+$ ]] && ((major >= 20))
}

# find_gemini finds Gemini CLI as find_engine does, or installs it with npm into ~/.local with --gemini, and sets
# node_dir to the folder of the Node.js it runs on, which the agents' PATH gets: the login PATH's at 20 or later, or
# else Anorak's own in $node_home, which --gemini has the binary download and check (agent-runner node-setup) and a
# later run finds again. With --gemini it then writes the host's settings Anorak runs it with, which are machine-wide:
# Gemini CLI is left out when that is refused.
find_gemini() {
  local node npm scripts='' own=$home/$node_home log=$work/gemini-setup.log
  gemini='' gemini_dir='' node_dir=''
  node=$(login_path node)
  if node_usable "$node"; then
    npm=$(login_path npm)
  else
    if [[ "$install_gemini" == true ]]; then
      if [[ -e "$own/current" ]]; then
        say "using the Node.js Anorak brought for Gemini CLI in $own"
      else
        say "bringing Node.js for Gemini CLI into $own, as $user's login PATH has none at 20 or later"
      fi
      if ! clean_env 900 HOME="$home" USER="$user" LOGNAME="$user" PATH=/usr/local/bin:/usr/bin:/bin \
        "$bin" agent-runner node-setup --dir "$own" </dev/null >"$work/node-setup.log" 2>&1; then
        say "Gemini CLI needs Node.js 20 or later, and bringing Anorak's own failed, so agents can't use it: $(tail -n 1 "$work/node-setup.log" | sed 's/^Command error: //')"
        return 0
      fi
    fi
    node=$own/current/bin/node npm='' scripts='--ignore-scripts ' # as hosts install npm agents on this Node.js
    if ! node_usable "$node"; then
      if [[ "$install_gemini" == true ]]; then say "the Node.js in $own doesn't run on this machine, so agents can't use Gemini CLI: $(head -n 1 "$work/node.log")"; fi
      return 0
    fi
  fi
  node_dir=$(dirname "$node")
  [[ "$npm" == /* ]] || npm=$node_dir/npm
  find_engine gemini "Gemini CLI" "$install_gemini" \
    "PATH=$(printf %q "$node_dir"):\$PATH $(printf %q "$npm") install -g ${scripts}--prefix \"\$HOME/.local\" @google/gemini-cli@$gemini_version" .local/bin "$node_dir"
  gemini=$found gemini_dir=$found_dir
  [[ -n "$gemini" && "$install_gemini" == true ]] || return 0
  say "writing Anorak's settings for Gemini CLI into $gemini_settings, which apply to every Gemini CLI on this machine, $user's own use of it too"
  if ! "$bin" agent-runner gemini-setup </dev/null >"$log" 2>&1; then
    say "Gemini CLI's settings weren't written, so agents can't use it: $(tail -n 1 "$log")"
    gemini='' gemini_dir=''
  fi
}

# install_tea puts tea, Gitea's command line, in /usr/local/bin, where the agents find it: they open pull requests and
# work with issues through it, signed in by their host. Its checksums are pinned here, not fetched beside it.
tea_version=0.16.0
tea_sum() {
  case "$1" in
  linux-amd64) echo 9c142c8a0b31485eea2387031c1c404f12b7141075eb4ffbd7ced49441590636 ;;
  linux-arm64) echo 0e14a036322eeb1fc55e266acafeb8490e523ed99f9232034ae74861e2339879 ;;
  darwin-arm64) echo f7f70f57dac1616d17edc0d010469648222642bf3462e09c05bca26b38f3dfdb ;;
  esac
}

install_tea() {
  local sum
  [[ "$("/usr/local/bin/tea" --version 2>/dev/null)" == *"$tea_version"* ]] && return 0
  sum=$(tea_sum "$goos-$arch")
  [[ -n "$sum" ]] || return 0
  say "installing tea $tea_version"
  if ! curl -fsSL --proto '=https' "https://dl.gitea.com/tea/$tea_version/tea-$tea_version-$goos-$arch" -o "$work/tea" ||
    [[ "$(sha256 "$work/tea")" != "$sum" ]]; then
    say "installing tea failed, so agents can't open pull requests yet"
    return 0
  fi
  install -o root -g "$rootgroup" -m 0755 "$work/tea" /usr/local/bin/tea
  state_set "tea=installed" # --uninstall removes only a tea the script put there
}

# preview_browser_packages are the Debian and Ubuntu packages the preview browser's build loads
# (agent.PreviewBrowserPackages, which a test keeps this equal to)
preview_browser_packages=(libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libcairo2 libcups2t64
  libdbus-1-3 libdrm2 libexpat1 libgbm1 libnspr4 libnss3 libpango-1.0-0 libxcomposite1 libxdamage1 libxfixes3
  libxkbcommon0 libxrandr2 fonts-liberation)

# install_preview_browser gets the headless Chrome the built-in host shows Preview's pictures with, which the new
# binary downloads and checks against the checksum it pins (agent-runner preview-browser-setup), and on Linux the
# libraries and bubblewrap it needs, and the box's own bubblewrap that only the account may run (with its AppArmor
# profile where the kernel restricts user namespaces). A checksum that doesn't match fails the install, as for Anorak's own binary;
# anything else leaves the host without it, which its page then says.
install_preview_browser() {
  local missing=() pkg out
  if [[ "$macos" == false ]]; then
    for pkg in bubblewrap "${preview_browser_packages[@]}"; do
      dpkg-query -W -f='${Status}' "$pkg" 2>/dev/null | grep -q "ok installed" || missing+=("$pkg")
    done
    if ((${#missing[@]})); then
      say "installing ${missing[*]} for Preview's picture"
      DEBIAN_FRONTEND=noninteractive apt-get update -qq
      DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends "${missing[@]}" >/dev/null ||
        say "installing them failed, so the built-in host can't show Preview's picture yet"
    fi
  fi
  if out=$("$bin" agent-runner preview-browser-setup --dir "$libdir/preview-browser" ${user:+--member "$user"} </dev/null 2>&1); then
    return 0
  fi
  [[ "$out" != *"doesn't match the checksum"* ]] || fail "the preview browser's download doesn't match the checksum Anorak pins"
  say "setting up the preview browser failed, so the built-in host can't show Preview's picture yet: $(tail -n 1 <<<"$out" | sed 's/^Command error: //')"
}

# antigravity_installer prints the command that installs Antigravity CLI's checked release into ~/.local/bin/agy from
# Google's own versioned download, checked against its SHA-512, and removes the copies its own updates kept beside it;
# Google's installer always takes the newest release and runs `agy install`, which changes the shell's profile.
antigravity_installer() {
  local file sum check='sha512sum -c --quiet'
  case "$goos-$(uname -m)" in
  darwin-arm64) file=darwin-arm/cli_mac_arm64.tar.gz sum=3a6b3b50c27d2977439518818bfedb18f76df7248be7b0a9fe8cfdc2fd70e1fdd761be1fff08ef58311f9b90484ae80cf169d00a4925ecbdd8307875423b1ff2 check='shasum -a 512 -c' ;; # macOS has shasum, not sha512sum
  linux-x86_64) file=linux-x64/cli_linux_x64.tar.gz sum=10e4b681c388e020d56f25e07c1838d5dee2a23a57b2cd36bc354c02a58d212b6cbc3b0b7e713c8acd697ac1e74317abbd60aeebb6351ae21c3a158c7ecef8be ;;
  linux-aarch64 | linux-arm64) file=linux-arm/cli_linux_arm64.tar.gz sum=a3fd0c0844122e9c49471dca97064a34767291243466465be87ade0a258c2f3f36b206b3d0b3c4d281464a8541f56f8675c179952bb258b75d018b95e4d2bf23 ;;
  *) echo "echo 'Antigravity CLI has no build for $(uname -m)'; exit 1"; return ;;
  esac
  printf '%s' "d=\$(mktemp -d) && trap 'rm -rf \"\$d\"' EXIT && curl -fsSL -o \"\$d/agy.tgz\" $antigravity_url/$file && echo \"$sum  \$d/agy.tgz\" | $check && tar xzf \"\$d/agy.tgz\" -C \"\$d\" antigravity && mkdir -p \"\$HOME/.local/bin\" && install -m 755 \"\$d/antigravity\" \"\$HOME/.local/bin/agy\" && for f in \"\$HOME\"/.local/bin/agy.*.old; do if [[ \"\${f##*/}\" =~ ^agy\\.[0-9]{19}\\.old\$ ]]; then rm -f \"\$f\"; fi; done"
}

# find_antigravity finds Antigravity CLI as find_engine does, or installs it with --antigravity, and says so plainly
# on a processor without PCLMUL, which its build needs. With --antigravity, one of another version where it installs
# it, as Antigravity's own updates leave it, gets the checked release back.
find_antigravity() {
  local path have
  if [[ "$(uname -m)" == x86_64 ]] && ! grep -qw pclmulqdq /proc/cpuinfo; then
    if [[ "$install_antigravity" == true ]]; then say "this machine's processor lacks PCLMUL, which Antigravity CLI needs (on a VM, pick a CPU type that passes it on), so agents can't use it"; fi
    antigravity='' antigravity_dir=''
    return 0
  fi
  path=$(login_path agy)
  [[ "$path" == /* ]] || path=$home/.local/bin/agy
  if [[ "$install_antigravity" == true && "$path" == "$home/.local/bin/agy" && -x "$path" ]]; then
    have=$(clean_env 60 HOME="$home" USER="$user" LOGNAME="$user" PATH=/usr/local/bin:/usr/bin:/bin AGY_CLI_DISABLE_AUTO_UPDATE=true \
      "$path" --version </dev/null 2>/dev/null | head -n 1) || have=''
    if [[ "$have" != "$antigravity_version" ]]; then
      say "putting back Antigravity CLI $antigravity_version, the release Anorak was checked with, in place of ${have:-one that gives no version} in $home/.local/bin"
      run_installer "Antigravity CLI" "$(antigravity_installer)" "$work/agy-install.log"
    fi
  fi
  find_engine agy "Antigravity CLI" "$install_antigravity" "$(antigravity_installer)"
  antigravity=$found antigravity_dir=$found_dir
}

# engine_env_keys are the variables naming an engine's folder (the engine list's Homes), which engine_env may set.
engine_env_keys=(CLAUDE_CONFIG_DIR CODEX_HOME GEMINI_CLI_HOME)

# find_engine_env sets engine_env to where the account keeps Claude Code's and Codex's config when its login shell says
# so, as the shell its terminal runs does, inside tmux, so the agents use the logins it signs in to there. The shell runs
# env, which any shell can, between markers; when they don't come back, the config keeps what it named before.
find_engine_env() {
  local out key value env_args
  env_args=(HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin "TMUX=/nonexistent/anorak-install,0,0" TMUX_PANE=%0)
  # in a session of its own: an interactive shell in the background of the install's terminal stops itself, which
  # timeout can't end; macOS has no setsid command, so perl makes the session and ends its group after 30 seconds
  if [[ "$macos" == true ]]; then
    out=$(cd "$home" && perl -MPOSIX -e '$t = shift; $p = fork; defined $p or exit 127; if (!$p) { POSIX::setsid(); exec @ARGV or POSIX::_exit(127) }
      $SIG{ALRM} = sub { kill "TERM", -$p; sleep 5; kill "KILL", -$p; exit 124 }; alarm $t; waitpid $p, 0; exit($? >> 8)' \
      30 sudo -u "$user" -- env -i "${env_args[@]}" "$login_shell" -l -i -c 'echo anorak-env-begin; env; echo anorak-env-end' </dev/null 2>/dev/null) || true
  else
    out=$(timeout -k 5 30 runuser -u "$user" -- setsid -w env -i -C "$home" "${env_args[@]}" \
      "$login_shell" -l -i -c 'echo anorak-env-begin; env; echo anorak-env-end' </dev/null 2>/dev/null) || true
  fi
  out=$(sed -n '/^anorak-env-begin$/,/^anorak-env-end$/p' <<<"$out")
  if [[ "$out" != *$'\n'anorak-env-end* ]]; then
    engine_env=$(jq -c '.engine_env // {}' "$sandbox_conf" 2>/dev/null) || engine_env='{}'
    if [[ "$engine_env" == '{}' ]]; then
      say "the account's login shell didn't say where it keeps Claude Code's and Codex's config, so the agents use their defaults"
    else
      say "the account's login shell didn't say where it keeps Claude Code's and Codex's config, so the agents keep what the config named"
    fi
    return 0
  fi
  engine_env='{}'
  for key in "${engine_env_keys[@]}"; do
    value=$(sed -n "s/^$key=//p" <<<"$out" | tail -n 1)
    [[ "$value" == /* ]] || continue
    if [[ "$macos" == true ]]; then # BSD realpath resolves links and needs the path to exist
      value=$(perl -MFile::Spec -e 'print File::Spec->canonpath(shift)' "$value")
    else
      value=$(realpath -ms -- "$value")
    fi
    engine_env=$(jq -c --arg k "$key" --arg v "$value" '. + {($k): $v}' <<<"$engine_env")
  done
}

# check_codex_sandbox runs a command in Codex's read-only sandbox as the account, with the environment its turns get,
# and warns when the sandbox can't start: a build turn then asks before every command, and a planning turn runs none.
check_codex_sandbox() {
  local path=$1 dir out env_args
  [[ -n "$codex" && "$macos" == false ]] || return 0 # macOS's sandbox, Seatbelt, comes with the system
  mapfile -t env_args < <(jq -r 'to_entries[] | "\(.key)=\(.value)"' <<<"$engine_env")
  dir=$(runuser -u "$user" -- mktemp -d) || return 0
  if out=$(cd "$dir" && timeout 60 runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" PATH="$path" "${env_args[@]}" \
    "$codex" sandbox -c sandbox_mode=read-only -- true 2>&1 </dev/null); then
    out=''
  elif [[ -z "$out" ]]; then
    out='no output'
  fi
  runuser -u "$user" -- rm -rf -- "$dir" || true
  if [[ "$out" == *bwrap* || "$out" == *bubblewrap* || "$out" == *namespace* ]]; then
    say "warning: Codex's sandbox doesn't start as $user ($(head -n 1 <<<"$out")), so a Codex build turn asks before every command and a planning turn can't run any. Install the bubblewrap package; on Ubuntu 24.04 also load its AppArmor profile, as the install docs say."
    return 0
  fi
  if [[ -n "$out" ]]; then
    say "warning: Codex's sandbox couldn't be checked as $user: $(head -n 1 <<<"$out")"
  fi
  if ! runuser -u "$user" -- env -i PATH="$path" /bin/bash -c 'command -v bwrap' >/dev/null; then
    say "warning: install the bubblewrap package for Codex. Codex will use its bundled bubblewrap in the meantime."
  fi
}

# setup_host sets up the built-in agent host, which runs as the account too, and its agents and terminals in the
# account's ~/.anorak: its UUID and token, made once and kept, recorded on the server with the token on a pipe, the
# sandbox's config, root's as the sandbox needs, mapping the instance's owner to the account, and its service.
setup_host() {
  local uuid token ids owner_id tmux path before dir
  before=$({ cat "$sandbox_conf" "$host_job" 2>/dev/null || true; } | sha256 -) # none on a first install
  install -d -o "$user" -g "$gid" -m 0700 "$hostdir"
  if [[ ! -f "$hostdir/runner.json" ]]; then
    if [[ "$macos" == true ]]; then uuid=$(uuidgen | tr '[:upper:]' '[:lower:]'); else uuid=$(cat /proc/sys/kernel/random/uuid); fi
    token=$(head -c 20 /dev/urandom | od -An -tx1 | tr -d ' \n')
    (umask 077 && jq -n --arg url "$(host_url)" --arg uuid "$uuid" --arg token "$token" \
      '{url: $url, uuid: $uuid, token: $token, name: "Built-in"}' >"$hostdir/runner.json.new")
    chown "$user:$gid" "$hostdir/runner.json.new"
    mv "$hostdir/runner.json.new" "$hostdir/runner.json"
  fi
  uuid=$(jq -r .uuid "$hostdir/runner.json")
  ids=$(jq -r .token "$hostdir/runner.json" | as_user admin agents builtin-host --uuid "$uuid") || fail "recording the built-in agent host failed"
  owner_id=$(jq -r .owner_id <<<"$ids")
  state_set "host_id=$(jq -r .host_id <<<"$ids")"
  tmux=$(command -v tmux) || fail "tmux is missing"
  find_engine claude "Claude Code" "$install_claude" 'curl -fsSL https://claude.ai/install.sh | bash -s stable'
  claude=$found claude_dir=$found_dir
  find_engine codex Codex "$install_codex" 'curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh'
  codex=$found codex_dir=$found_dir
  find_engine opencode OpenCode "$install_opencode" \
    "curl -fsSL https://opencode.ai/v2/install | bash -s -- --version $opencode_version --no-modify-path" .opencode/bin
  opencode=$found opencode_dir=$found_dir
  find_gemini
  find_antigravity
  find_engine_env
  install_tea
  install_preview_browser
  path=$home/.local/bin:/usr/local/bin:/usr/bin:/bin
  if [[ "$macos" == true ]]; then path=$home/.local/bin:$brew/bin:/usr/local/bin:/usr/bin:/bin; fi # Homebrew's git, not Apple's older one
  for dir in "$antigravity_dir" "$gemini_dir" "$opencode_dir" "$codex_dir" "$claude_dir" "$node_dir"; do
    if [[ -n "$dir" && ":$path:" != *":$dir:"* ]]; then path=$dir:$path; fi
  done
  check_codex_sandbox "$path"
  jq -n --arg owner "$owner_id" --arg user "$user" --arg path "$path" --arg tmux "$tmux" --arg claude "$claude" --arg codex "$codex" --arg opencode "$opencode" --arg gemini "$gemini" --arg antigravity "$antigravity" \
    --argjson env "$engine_env" '{mode: "account", users: {($owner): $user}, path: $path, tmux: $tmux, acp_agents: true, previews: true,
      engines: ((if $claude == "" then {} else {claude: $claude} end) + (if $codex == "" then {} else {codex: $codex} end)
        + (if $opencode == "" then {} else {opencode: $opencode} end) + (if $gemini == "" then {} else {gemini: $gemini} end)
        + (if $antigravity == "" then {} else {antigravity: $antigravity} end))}
      + (if $env == {} then {} else {engine_env: $env} end)' >"$sandbox_conf.new"
  chown "root:$rootgroup" "$sandbox_conf.new"
  chmod 0644 "$sandbox_conf.new"
  mv "$sandbox_conf.new" "$sandbox_conf"
  if [[ "$macos" == true ]]; then
    mac_host_job
  else
    linux_host_unit
  fi
  # a host reads its config when it starts, so one that changed, such as a Claude Code found since, needs a restart
  if [[ "$({ cat "$sandbox_conf" "$host_job"; } | sha256 -)" != "$before" ]]; then host_changed=true; fi
}

# mac_host_job writes the built-in host's launchd job. Its launchers stay in its process group, and launchd would kill
# what is left of the group when the host ends: AbandonProcessGroup leaves them to see the host go and end their
# programs themselves (docs/anorak/agents.md, Processes on macOS). It runs outside the account's login session, so its
# programs don't reach the login Keychain.
mac_host_job() {
  plist "$host_job" <<EOF || true
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>sh.anorak.agent-host</string>
  <key>ProgramArguments</key>
  <array><string>$bin</string><string>agent-runner</string><string>run</string><string>--runner-config</string><string>$hostdir/runner.json</string><string>--sandbox-config</string><string>$sandbox_conf</string></array>
  <key>UserName</key><string>$user</string>
  <key>GroupName</key><string>$group</string>
  <key>InitGroups</key><true/>
  <key>WorkingDirectory</key><string>$hostdir</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>USER</key><string>$user</string>
    <key>LOGNAME</key><string>$user</string>
    <key>HOME</key><string>$home</string>
    <key>PATH</key><string>$brew/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>5</integer>
  <key>ExitTimeOut</key><integer>60</integer>
  <key>AbandonProcessGroup</key><true/>
  <key>StandardOutPath</key><string>$data/log/agent-host.log</string>
  <key>StandardErrorPath</key><string>$data/log/agent-host.log</string>
</dict>
</plist>
EOF
  launchctl enable system/sh.anorak.agent-host
}

linux_host_unit() {
  cat >"$units/anorak-agent-host.service" <<EOF
[Unit]
Description=Anorak's built-in agent host
After=anorak.service
Wants=anorak.service

[Service]
Type=simple
User=$user
Group=$group
WorkingDirectory=$hostdir
ExecStart=$bin agent-runner run --runner-config $hostdir/runner.json --sandbox-config $sandbox_conf
Restart=$([[ "$mode" == multi ]] && echo on-failure || echo always)
RestartSec=5
TimeoutStopSec=60
Environment=USER=$user HOME=$home

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable -q anorak-agent-host.service
}

# start_host (re)starts the built-in host and checks it keeps running
start_host() {
  svc_restart anorak-agent-host
  sleep 3
  svc_active anorak-agent-host || fail "the built-in agent host doesn't run: $(logs_of anorak-agent-host)"
}

ensure_dirs() {
  install -d -o "$user" -g "$gid" -m 0700 "$data" "$data/data" "$data/repos" "$data/log" "$data/home"
  install -d -o root -g "$rootgroup" -m 0755 "$etc"
  [[ -d "${backups%/*}" ]] || install -d -o root -g "$rootgroup" -m 0711 "${backups%/*}" # a Mac has none
  chmod a+x "${backups%/*}" # the dump, as the account, passes through it to nightly; earlier Mac installs made it 0700
  install -d -o root -g "$rootgroup" -m 0700 "$backups" "$backups/upgrades" "$backups/failed"
  install -d -o "$user" -g "$gid" -m 0700 "$backups/nightly"
  chmod 0711 "$backups" # the dump, as the account, reaches its own folder in it
}

ensure_admin() {
  [[ -n "$admin_user" ]] || return 0
  [[ -n "$admin_email" ]] || admin_email=$(ask "Email of the owner account")
  local password_file=$admin_password_file
  if [[ -z "$password_file" ]]; then
    password_file=$work/admin-password
    (umask 077 && ask "Password of the owner account" secret >"$password_file")
  fi
  as_user admin user create --admin --username "$admin_user" --email "$admin_email" --password-file - \
    --if-missing --must-change-password=false <"$password_file"
}

# backup saves what an upgrade could change, while the server is stopped, into $snapshot: settings and the install
# state, data and database, and the binary they ran with; --full-backup adds repositories and the home folder. The
# backup's kind is in its name. It returns non-zero, leaving nothing, when the backup can't be made and read back.
backup() {
  local kind=data paths=(etc/anorak var/lib/anorak/data) current volumes=()
  current=$(readlink -f "$bin")
  if [[ -d "$hostdir" ]]; then paths+=("${hostdir#/}"); fi
  if [[ "$full_backup" == true ]]; then
    kind=full paths=(etc/anorak var/lib/anorak)
    if [[ -d "$home/.anorak" ]]; then paths+=("${home#/}/.anorak"); fi # the agents' folders, never the whole home
  fi
  paths+=("${current#/}")
  if [[ "$full_backup" == true && "$mode" == multi ]]; then # people's homes, which hold their sign-ins too
    rm -rf -- "$backups"/.staging-* # a run cut short; the install's lock keeps out any other
    staging=$backups/.staging-$$
    if ! export_volumes "$staging"; then
      rm -rf -- "$staging"
      snapshot=''
      return 1
    fi
    volumes=(-C "$staging" anorak-volumes)
  fi
  snapshot=$backups/upgrades/$(date -u +%Y%m%dT%H%M%SZ)-$(state_get version)-$kind.tar.gz
  if ! (umask 077 && tar -czf "$snapshot.part" -C / "${paths[@]}" ${volumes[@]+"${volumes[@]}"}) || ! tar -tzf "$snapshot.part" >/dev/null; then
    rm -f "$snapshot.part"
    if [[ -n "$staging" ]]; then rm -rf -- "$staging"; fi
    snapshot=''
    return 1
  fi
  if [[ -n "$staging" ]]; then rm -rf -- "$staging"; fi
  chmod 0600 "$snapshot.part"
  mv "$snapshot.part" "$snapshot"
}

rotate() {
  local dir=$1 keep=$2 names
  if [[ "$macos" == true ]]; then # BSD find has no -printf; each name starts with the UTC time it was made, so sorts by it
    names=("$dir"/*)
    if [[ -e "${names[0]}" ]] && ((${#names[@]} > keep)); then rm -rf -- "${names[@]:0:${#names[@]}-keep}"; fi
    return 0
  fi
  find "$dir" -mindepth 1 -maxdepth 1 -printf '%T@ %p\n' | sort -rn | tail -n +$((keep + 1)) | cut -d' ' -f2- | xargs -r rm -rf --
}

recovery_hint() {
  echo "anorak install: Anorak is stopped. Put back the state from before this upgrade with:" >&2
  if [[ -f "$0" ]]; then
    echo "  sudo bash $0 --restore $1" >&2
  elif [[ "$macos" == true ]]; then # piped, so there's no script to run again; macOS has curl, not wget
    echo "  curl -fsSL https://anorak.sh/install | sudo bash -s -- --restore $1" >&2
  else # piped, so there's no script to run again
    echo "  wget -qO- https://anorak.sh/install | sudo bash -s -- --restore $1" >&2
  fi
}

fresh_install() {
  say "installing Anorak $version"
  outcome='failed-after-change'
  # who it runs as first, so a run cut short carries on as the same account, as a first install still
  install -d -o root -g "$rootgroup" -m 0755 "$etc"
  state_set "user=$user" "uid=$uid" "phase=installing" "mode=$mode" "containers=$containers" "engine=$engine" "engine_socket=$engine_socket" "max_people=$max_people"
  if [[ "$macos" == true ]]; then state_set "os=macos"; fi # a backup goes back only on its own system; none is Linux
  if [[ -e /usr/local/bin/tea && -z "$(state_get tea)" ]]; then state_set "tea=theirs"; fi
  set_aside_old_home
  ensure_dirs
  install_binary
  write_config
  as_user migrate
  ensure_admin
  # upgrades keep what the admin chose; multi-user lets whoever can write to a repo use agents, each in their container
  as_user admin agents owner --username "$admin_user" --policy "$([[ "$mode" == multi ]] && echo writers || echo owner)"
  as_user admin agents enable
  write_units
  svc_start anorak
  healthy "$version" "$digest" || fail "Anorak doesn't answer healthy: $(logs_of anorak)"
  if [[ "$mode" == single ]]; then # multi-user runs each person's agents in their own container instead
    setup_host
    start_host
  fi
  state_set "version=$version" "digest=$digest" "binary=$(readlink -f "$bin")" "phase=installed"
  outcome=fresh
  say "fresh install done: $(sed -n 's/^ROOT_URL *= *//p' "$conf")"
}

upgrade() {
  local installed was_healthy=false what
  installed=$(state_get version)
  ensure_dirs
  write_units
  if [[ "$switching" == false && "$(state_get digest)" == "$digest" ]]; then
    svc_active anorak || svc_start anorak
    healthy "$version" "$digest" || fail "Anorak $version doesn't answer healthy: $(logs_of anorak)"
    ensure_admin
    if [[ "$mode" == single ]]; then
      setup_host
      if [[ "$host_changed" == true ]] || ! svc_active anorak-agent-host; then start_host; fi
    else
      builtin_host_followup || true # it said why
    fi
    outcome=unchanged
    say "Anorak $version is installed already"
    return
  fi
  what="to upgrade it to $version"
  if [[ "$switching" == true ]]; then
    # the way back this switch recorded must still be there before anything stops
    snapshot=$(state_get switch_backup)
    if [[ -n "$snapshot" && ! -f "$snapshot" ]]; then
      fail "the backup this switch took before it changed anything, $snapshot, is gone: put it back to carry on, or restore another backup from before the switch"
    fi
    switch_note
    what="to switch it to multi-user"
    if [[ "$(state_get digest)" != "$digest" ]]; then what+=" and upgrade it to $version"; fi
  elif [[ "$mode" == multi ]]; then
    people_note
  fi
  if [[ "$allow_restart" == false ]]; then
    [[ "$(ask "Restart Anorak $installed $what? [y/N]")" == [yY]* ]] || fail "not $([[ "$switching" == true ]] && echo switched || echo upgraded)"
  fi
  if [[ "$switching" == true ]]; then
    say "switching Anorak $installed to multi-user"
    # from here a rerun carries on as this switch, with this release; a restore of its backup clears it
    if [[ -z "$(state_get switch)" ]]; then
      state_set "switch=started" "switch_version=$version" "switch_digest=$digest" "switch_policy=$switch_policy"
    fi
  else
    say "upgrading Anorak $installed to $version"
  fi
  healthy "$installed" "$(state_get digest)" && was_healthy=true
  # people's turns end only through a server that answers; its stop then keeps any grant or reconcile from starting more
  if [[ "$mode" == multi && "$switching" == false && "$was_healthy" == true ]]; then
    progress waiting-for-agents
    drain_people
  fi
  progress stopping
  local host_ran=false
  if svc_active anorak-agent-host; then host_ran=true; fi
  svc_stop anorak-agent-host 2>/dev/null || true
  svc_stop anorak # its git over SSH runs inside it, so its graceful stop lets those finish first
  if [[ "$mode" == multi ]] && ! stop_people; then
    svc_start anorak
    fail "people's containers didn't stop, so nothing changed: Anorak $installed runs again"
  fi
  # a switch a run cut short started keeps the backup from before it, the single-user install to go back to
  snapshot=$(state_get switch_backup)
  if [[ "$switching" == false || -z "$snapshot" ]] && ! backup; then
    if [[ "$(state_get switch)" == started ]]; then switch_forget; fi
    svc_start anorak
    if [[ "$host_ran" == true ]]; then svc_start anorak-agent-host || true; fi
    fail "backing up failed, so nothing changed: Anorak $installed runs again"
  fi
  outcome='failed-after-change'
  progress backed-up
  if [[ "$was_healthy" == true ]]; then state_set "last_good_backup=$snapshot"; fi
  if [[ "$switching" == true ]]; then state_set "switch=backed-up" "switch_backup=$snapshot"; fi
  state_set "previous_binary=$(readlink -f "$bin")"
  rotate "$backups/upgrades" 3
  install_binary
  if ! as_user migrate; then
    recovery_hint "$snapshot"
    fail "migrating the database to $version failed"
  fi
  # before the server starts, so its first reconcile makes each person's container again on the new image, once; a
  # restore of the backup puts the old file back
  if [[ "$mode" == multi ]]; then write_containers_conf; fi
  if [[ "$switching" == true ]] && ! switch_server; then
    recovery_hint "$snapshot"
    fail "switching the instance to multi-user failed"
  fi
  progress switched
  svc_start anorak
  if ! healthy "$version" "$digest"; then
    svc_stop anorak
    recovery_hint "$snapshot"
    fail "Anorak $version doesn't answer healthy: $(logs_of anorak)"
  fi
  progress started
  ensure_admin
  if [[ "$mode" == single ]]; then
    setup_host
    start_host
  elif ! builtin_host_followup && [[ "$switching" == true ]]; then
    fail "the switch can't tell whether the built-in agent host retires: run the script again with --mode multi"
  fi
  state_set "version=$version" "digest=$digest" "binary=$(readlink -f "$bin")"
  # binaries only, as anorak-<version>-<digest>, which leaves macOS's anorak-dump
  find "$libdir" -mindepth 1 -maxdepth 1 -name 'anorak-[0-9]*' ! -path "$(readlink -f "$bin")" ! -path "$(state_get previous_binary)" -exec rm -f -- {} +
  if [[ "$switching" == true ]]; then
    switch_forget
    outcome=switched
    say "switched to multi-user: sign in again in Settings > Agents (Sign in to Claude / Codex), which makes your own container; people you invite do the same"
    say "the backup from before the switch is $snapshot: sudo bash install.sh --restore $snapshot puts the single-user install back"
    return
  fi
  outcome=upgraded
  say "upgraded to $version"
  if [[ "$mode" == multi ]]; then
    say "the server makes people's containers again on $version, each with a new token: GET /api/v1/admin/agents/containers lists them"
  fi
}

# switch_forget clears a switch's journal: it finished, or was undone
switch_forget() { state_set "switch=" "switch_backup=" "switch_version=" "switch_digest=" "switch_policy="; }

# switch_note says what a switch to multi-user does, before it asks
switch_note() {
  say "switching to multi-user: each person's agents, yours too, run in their own container on this server, where each signs in to Claude and Codex again; repos on the built-in agent host move to each person's own container, and the built-in host saves the work it holds and retires; $([[ "$switch_policy" == writers ]] && echo "whoever can write to a repo can use agents" || echo "who uses agents stays as saved"); there's no way back to single-user but restoring the backup taken now"
}

# switch_server switches the instance to multi-user, with the server stopped: the server's reconcile then writes the
# stops of the built-in host's turns. The install is multi-user from here, with the built-in host retiring.
switch_server() {
  local out
  out=$(as_user admin agents switch-multi --policy "$(state_get switch_policy)") || { say "$out"; return 1; }
  state_set "mode=multi" "containers=$containers" "engine=$engine" "engine_socket=$engine_socket" "max_people=$max_people" "switch=switched"
  # its runner ends once its retirement finishes, and must then stay ended
  if [[ -f "$units/anorak-agent-host.service" ]]; then linux_host_unit; fi
}

# builtin_host_followup looks after the built-in host a switch to multi-user retired: its service runs until the server
# deleted the host, which then signs its config off, and only then is the service removed. It fails when the server
# can't say where the host stands.
builtin_host_followup() {
  local st
  [[ -f "$units/anorak-agent-host.service" || -f "$hostdir/runner.json" ]] || return 0
  st=$(as_user admin agents builtin-status) || { say "warning: the built-in agent host's retirement can't be read: $st"; return 1; }
  if [[ "$(jq -r .state <<<"$st")" == retiring ]]; then
    start_retiring_host
    st=$(as_user admin agents builtin-status) || { say "warning: the built-in agent host's retirement can't be read: $st"; return 1; }
  fi
  case $(jq -r .state <<<"$st") in
  retiring)
    say "the built-in agent host is retiring: it saves or removes the work it holds, then the server deletes it (waiting for: $(jq -r '(.waiting_for // []) | join(", ")' <<<"$st")); Site Administration > Agents shows it, and the next run of this script removes its service"
    ;;
  none)
    svc_stop anorak-agent-host 2>/dev/null || true
    if [[ -f "$hostdir/runner.json" ]] && ! as_account "$bin" agent-runner unregister --runner-config "$hostdir/runner.json" >/dev/null 2>&1; then
      mv -f -- "$hostdir/runner.json" "$hostdir/runner.json.forgotten" # kept, and not signed off again
      say "the built-in agent host was forgotten before its retirement finished: $hostdir keeps what it held, for you to look through and remove"
    fi
    if [[ -f "$units/anorak-agent-host.service" ]]; then
      systemctl disable -q anorak-agent-host.service 2>/dev/null || true
      rm -f -- "$units/anorak-agent-host.service"
      systemctl daemon-reload
      say "the built-in agent host retired: its service is removed"
    fi
    ;;
  *) say "warning: the built-in agent host still serves this multi-user instance: $st" ;;
  esac
}

# start_retiring_host starts the retiring built-in host, which may finish at once and end: then the server deleted it
start_retiring_host() {
  svc_active anorak-agent-host || svc_start anorak-agent-host
  sleep 3
  svc_active anorak-agent-host && return 0
  [[ "$(as_user admin agents builtin-status | jq -r .state)" != none ]] || return 0
  fail "the retiring built-in agent host doesn't run, so it can't save the work it holds: $(logs_of anorak-agent-host)"
}

# check_backup_volumes refuses, before anything changes, a full backup whose people's volumes don't add up: each listed
# once, named for its person, in a slot of its own below max_people, its archive in the backup
check_backup_volumes() {
  local file=$1 max
  tar -C "$work" -xzf "$file" --occurrence=1 anorak-volumes/volumes.json || fail "$file holds no list of people's volumes"
  max=$(tar -xzOf "$file" --occurrence=1 etc/anorak/containers.json 2>/dev/null | jq -r '.max_people // 16') || max=16
  jq -e --argjson max "$max" 'type == "array" and all(.[]; (.name | test("^anorak-home-[1-9][0-9]*$")) and .person == (.name | ltrimstr("anorak-home-"))
    and (.slot | test("^[0-9]+$")) and (.slot | tonumber) < $max) and (map(.name) | unique | length) == length and (map(.slot) | unique | length) == length' \
    "$work/anorak-volumes/volumes.json" >/dev/null || fail "$file's list of people's volumes doesn't add up, so it can't be put back"
  for n in $(jq -r '.[].name' "$work/anorak-volumes/volumes.json"); do
    grep -qxF "anorak-volumes/$n.tar" "$work/listing" || fail "$file lists the volume $n but doesn't hold it"
    tar -xzOf "$file" --occurrence=1 "anorak-volumes/$n.tar" | tar -tf - >/dev/null || fail "$file's copy of the volume $n can't be read"
  done
  local slot
  for n in $(person_volumes); do # the ones it doesn't name stay, and F1's adoption lists one in a taken slot as a conflict
    if jq -e --arg n "$n" 'any(.[]; .name == $n)' "$work/anorak-volumes/volumes.json" >/dev/null; then continue; fi
    slot=$(as_session podman volume inspect --format '{{index .Labels "sh.anorak.slot"}}' "$n") || continue
    if jq -e --arg s "$slot" 'any(.[]; .slot == $s)' "$work/anorak-volumes/volumes.json" >/dev/null; then
      say "warning: $n isn't in the backup and stays, but the backup gives its slot $slot to another person: its person's container waits until one of the two volumes is removed (anorak admin agents containers lists both)"
    fi
  done
  if [[ -f "$volumes_journal" ]]; then return 0; fi # the restore cut short set them aside already
  local size need=0
  for n in $(jq -r '.[].name' "$work/anorak-volumes/volumes.json"); do
    if as_session podman volume exists "$n"; then
      size=$(volume_bytes "$n") && [[ "$size" =~ ^[0-9]+$ ]] || fail "can't measure the volume $n"
      need=$((need + size))
    fi
  done
  (($(free_bytes "$backups") >= need)) || fail "setting people's volumes aside needs $((need / 1024 / 1024)) MiB free in $backups, and it has $(($(free_bytes "$backups") / 1024 / 1024)) MiB"
}

# check_backup_members refuses a backup holding names a backup of this script never does, as it goes back as root into
# /: only Anorak's settings and data, the binary it ran with, the account's agents' folders and people's volumes
check_backup_members() {
  local bad
  bad=$(awk -v b="${2#/}" -v h="${3:+${3#/}/.anorak/}" '/(^|\/)\.\.(\/|$)/ || /^\// { print; next }
    index($0, "etc/anorak/") == 1 || index($0, "var/lib/anorak/") == 1 || index($0, "anorak-volumes/") == 1 || $0 == b { next }
    h != "" && (index($0, h) == 1 || $0 == substr(h, 1, length(h) - 1)) { next }
    { print }' "$work/listing" | head -n 3)
  [[ -z "$bad" ]] || fail "$1 holds files outside what an Anorak backup holds, so it isn't put back: ${bad//$'\n'/, }"
}

# restore_volumes puts a full backup's people's volumes back, journaled in $volumes_journal so a run cut short is
# finished by running it again: first every current one the backup names is exported into $volumes_journal.d and read
# back, and only then is each removed, made again with the backup's labels and imported, one by one. Volumes the backup
# doesn't name stay. What they held before ends up in the folder given.
restore_volumes() {
  local file=$1 failed=$2 keep=$volumes_journal.d n person slot
  if [[ ! -f "$volumes_journal" ]]; then
    rm -rf -- "${keep:?}"
    (umask 077 && mkdir -p "$keep" && echo "file=$file" >"$volumes_journal")
  fi
  if ! grep -qx set-aside "$volumes_journal"; then # nothing is removed before this, so it runs again whole
    for n in $(jq -r '.[].name' "$work/anorak-volumes/volumes.json"); do
      if as_session podman volume exists "$n"; then
        say "setting $n aside"
        if ! (umask 077 && volume_export "$n" >"$keep/$n.tar") || ! tar -tf "$keep/$n.tar" >/dev/null; then
          fail "can't set the volume $n aside, so people's volumes stay as they were: run the restore again once that's fixed"
        fi
      fi
    done
    echo set-aside >>"$volumes_journal"
  fi
  for n in $(jq -r '.[].name' "$work/anorak-volumes/volumes.json"); do
    if grep -qx "done=$n" "$volumes_journal"; then continue; fi
    person=$(jq -r --arg n "$n" '.[] | select(.name == $n) | .person' "$work/anorak-volumes/volumes.json")
    slot=$(jq -r --arg n "$n" '.[] | select(.name == $n) | .slot' "$work/anorak-volumes/volumes.json")
    say "putting $n back"
    if as_session podman volume exists "$n" && ! as_session podman volume rm --force "$n" >/dev/null ||
      ! as_session podman volume create --label "sh.anorak.person=$person" --label "sh.anorak.slot=$slot" "$n" >/dev/null ||
      ! tar -xzOf "$file" --occurrence=1 "anorak-volumes/$n.tar" | as_session podman volume import "$n" -; then
      fail "putting the volume $n back failed; what it held before is in $keep: run sudo bash install.sh --restore $file again"
    fi
    echo "done=$n" >>"$volumes_journal"
  done
  if [[ -d "$keep" ]]; then mv "$keep" "$failed/volumes"; fi # a run cut short after it moved them finishes here
  rm -f -- "$volumes_journal"
}

# restore_backup puts back a backup an upgrade took. It first checks the backup holds the install state and that the
# binary it names is in it or still here; then what is there now moves to $backups/failed, the backup's files come
# back (all of /var/lib/anorak for a full backup, its data folder otherwise), and that binary runs again.
restore_backup() {
  local file=$restore kind failed binary was taken_on gone=false
  [[ "$file" == last ]] && file=$(state_get last_good_backup)
  if [[ "$(state_get phase)" == uninstall* || -f "$restore_pending" ]]; then gone=true; fi
  [[ -f "$file" ]] || fail "no backup to restore${file:+: $file}"
  case "$file" in
  *-full.tar.gz) kind=full ;;
  *-data.tar.gz) kind=data ;;
  *) fail "$file isn't a backup this script took" ;;
  esac
  tar -tzf "$file" >"$work/listing" || fail "$file can't be read"
  tar -C "$work" -xzf "$file" etc/anorak/install.state || fail "$file holds no install state"
  was=$(sed -n 's/^version=//p' "$work/etc/anorak/install.state" | tail -n 1)
  binary=$(sed -n 's/^binary=//p' "$work/etc/anorak/install.state" | tail -n 1)
  # it holds the binary and paths of the system that took it; a nightly dump is what moves between systems
  taken_on=$(sed -n 's/^os=//p' "$work/etc/anorak/install.state" | tail -n 1)
  if [[ "$(sed -n 's/^phase=//p' "$work/etc/anorak/install.state" | tail -n 1)" == uninstall* ]]; then gone=true; fi # the uninstall's own backup
  if [[ "${taken_on:-linux}" != "$([[ "$macos" == true ]] && echo macos || echo linux)" ]]; then
    fail "$file was taken on ${taken_on:-Linux}, and an upgrade backup goes back only on the system that took it: move Anorak with a nightly dump instead"
  fi
  [[ "$binary" =~ ^$libdir/anorak-[0-9A-Za-z.+-]+-[0-9a-f]{12}$ ]] || fail "$file names ${binary:-no binary} as its binary, which isn't one this script installs"
  if ! grep -qxF "${binary#/}" "$work/listing" && [[ ! -x "$binary" ]]; then
    fail "the binary $file ran with is in neither the backup nor $libdir"
  fi
  # a full backup holds the agents' folders of the account it ran as, which come back as they were
  local account_home account
  account=$(sed -n 's/^user=//p' "$work/etc/anorak/install.state" | tail -n 1)
  if [[ "$macos" == true ]]; then
    account_home=$([[ -z "$account" ]] || account_attr "$account" NFSHomeDirectory)
  else
    account_home=$(xargs -r getent passwd <<<"$account" | cut -d: -f6)
  fi
  check_backup_members "$file" "$binary" "$account_home"
  # multi-user: people's containers stop first, and every host gets a new token from the restored server, as the
  # backup's database holds older tokens' hashes than their secrets; a full backup puts their volumes back too
  local multi=false image has_volumes=false
  if [[ "$(sed -n 's/^mode=//p' "$work/etc/anorak/install.state" | tail -n 1)" == multi ]]; then
    multi=true
    # shellcheck disable=SC2034 # gid: the passwd fields in order
    IFS=: read -r user _ uid gid _ home _ <<<"$(getent passwd "$(sed -n 's/^user=//p' "$work/etc/anorak/install.state" | tail -n 1)")"
    [[ -n "$home" ]] || fail "the account $file's install ran as is gone"
    session_bus || fail "$user's user session doesn't start: sudo systemctl restart user@$uid.service, then run this again"
    image=$(backup_image "$file")
    if [[ -n "$image" ]] && ! as_session podman image exists "${image#sha256:}"; then
      fail "the agent host image people's containers ran with then, $image, isn't in $user's Podman any more: load it again from that release's anorak-agent-host-$was-linux-amd64.oci.tar (as $user: podman load -i FILE), then run this again"
    fi
    if [[ -f "$volumes_journal" && "$(sed -n 's/^file=//p' "$volumes_journal")" != "$file" ]]; then
      fail "a restore of people's volumes from $(sed -n 's/^file=//p' "$volumes_journal") didn't finish: run sudo bash install.sh --restore $(sed -n 's/^file=//p' "$volumes_journal") again"
    fi
    if [[ "$kind" == full ]]; then # every multi-user full backup lists people's volumes, none or more
      has_volumes=true
      check_backup_volumes "$file"
    fi
  fi
  # a backup from before a switch to multi-user, put back over it: nothing serves people's containers then, so they
  # stop and their unit files go aside; their volumes stay, for a later switch to find again
  # a single-user backup over a multi-user install, or one a switch started on: its built-in host is set up again
  # outside /etc/anorak, which the backup replaces, until the host runs, so a restore run again still knows
  local rollback=false
  if [[ "$multi" == false && ( -f "$rollback_pending" || "$(state_get mode)" == multi || -n "$(state_get switch)" ) ]]; then
    rollback=true
    touch "$rollback_pending"
  fi
  local people_units=() people=false
  if [[ "$multi" == false && "$macos" == false && -n "$account_home" ]]; then
    people_units=("$account_home"/.config/containers/systemd/anorak-person-*.container)
    [[ -f "${people_units[0]}" ]] || people_units=()
    # shellcheck disable=SC2034 # gid: the passwd fields in order
    IFS=: read -r user _ uid gid _ home _ <<<"$(getent passwd "$account")"
    if ((${#people_units[@]} > 0)); then
      people=true
    elif [[ -f "/var/lib/systemd/linger/$account" ]] && command -v podman >/dev/null; then
      local secrets
      session_bus || fail "$user's user session doesn't start, so people's containers can't be looked for: sudo systemctl restart user@$uid.service, then run this again"
      secrets=$(as_session podman secret ls --format '{{.Name}}') || fail "Podman can't list $user's secrets, so people's containers can't be looked for: $secrets"
      if grep -qE '^anorak-host-[1-9][0-9]*$' <<<"$secrets"; then people=true; fi # a container's setup cut short before its unit file
    fi
  fi
  if [[ "$people" == true ]]; then
    session_bus || fail "$user's user session doesn't start: sudo systemctl restart user@$uid.service, then run this again"
  fi
  svc_stop anorak-agent-host 2>/dev/null || true
  svc_stop anorak 2>/dev/null || true
  if [[ "$multi" == true || "$people" == true ]]; then # once the server is down, so neither a grant nor its reconcile starts one again
    if ! stop_people; then
      svc_start anorak || true
      fail "people's containers didn't stop, so nothing changed"
    fi
    remove_person_secrets
  fi
  outcome='failed-after-change'
  # outside /etc/anorak, which moves aside next: a restore after an uninstall cut short is finished by running it again
  if [[ "$gone" == true ]]; then echo "$file" >"$restore_pending"; fi
  failed=$backups/failed/$(date -u +%Y%m%dT%H%M%SZ)
  install -d -m 0700 "$failed"
  if ((${#people_units[@]} > 0)); then # last, as their files are how a restore run again finds them
    install -d -m 0700 "$failed/people-units"
    mv -- "${people_units[@]}" "$failed/people-units/"
    as_session systemctl --user daemon-reload
  fi
  if [[ -d "$etc" ]]; then mv "$etc" "$failed/etc"; fi
  if [[ "$kind" == full && -d "$data" ]]; then
    mv "$data" "$failed/data"
  else
    if [[ -d "$data/data" ]]; then mv "$data/data" "$failed/data-data"; fi
    if [[ -d "$hostdir" ]]; then mv "$hostdir" "$failed/agent-host"; fi
  fi
  if [[ "$kind" == full && -n "$account_home" && -d "$account_home/.anorak" ]] && grep -qx "${account_home#/}/.anorak/" "$work/listing"; then
    mv "$account_home/.anorak" "$failed/home-anorak"
  fi
  if [[ "$macos" == true ]]; then # bsdtar won't extract through /etc and /var, links into /private: the names go there
    tar -C / -xzf "$file" -s '#^etc/#private/etc/#S' -s '#^var/#private/var/#S'
  else
    tar -C / --anchored --exclude=anorak-volumes -xzf "$file" # people's volumes go back into Podman, below
  fi
  link_bin "$binary"
  switch_forget # a switch's own backup holds its journal: putting it back undoes the switch
  if [[ "$has_volumes" == true ]]; then restore_volumes "$file" "$failed"; fi
  rotate "$backups/failed" 2
  # after an uninstall, or with a backup the uninstall took, the services and parked runners come back first
  if [[ "$(state_get phase)" == uninstall* ]]; then gone=true; fi
  if [[ "$gone" == true ]]; then
    state_set "phase=uninstalled" # until everything runs, so a retry brings the services back again
    resolve_user
    write_units
    unpark_runners
  fi
  svc_start anorak
  healthy "$was" "$(sha256 "$binary")" || fail "the restored Anorak $was doesn't answer healthy: $(logs_of anorak)"
  if [[ "$rollback" == true ]]; then # a unit as a switch left it, or none once it retired
    mode=single
    resolve_user
    setup_host
    start_host
    rm -f -- "${rollback_pending:?}"
  elif [[ -f "$host_job" ]]; then
    start_host
  elif [[ "$gone" == true ]]; then
    setup_host
    start_host
  fi
  if [[ "$gone" == true ]]; then
    state_set "phase=installed" "uninstall_backup="
    rm -f -- "${restore_pending:?}"
  fi
  if [[ "$multi" == true ]]; then rm -f -- "${rollback_pending:?}"; fi # a multi-user install again, with no built-in host to set up
  outcome=restored
  say "restored Anorak $was from $file; what was there is in $failed"
  clear_hold
}

progress() {
  if [[ -n "$progress_file" ]]; then printf '%s %s\n' "$(date +%s)" "$1" >>"$progress_file" 2>/dev/null || true; fi
}

# the release build writes tools/upgrade-helper.sh in; the repository's copy has none
helper_script() {
  cat <<'ANORAK_UPGRADE_HELPER'
ANORAK_UPGRADE_HELPER
}

# only production's releases are what the helper upgrades to
install_origin() {
  if [[ -n "$local_binary" ]]; then
    echo local
  elif [[ -n "$token_file" || "$repo" != "$production" ]]; then
    echo token
  else
    echo release
  fi
}

root_path() { [[ -n "$(find "$1" -maxdepth 0 -type "$2" -user "$root_uid" ! -perm -0020 ! -perm -0002 2>/dev/null)" ]]; }

# in the install state, which only root reads, as a proxy URL may hold a password
save_proxy() {
  local p
  if [[ "$proxy_given" == true ]]; then
    state_set "proxy=$proxy"
  elif ! grep -q '^proxy=' "$state" 2>/dev/null; then
    p=${https_proxy:-${HTTPS_PROXY:-${all_proxy:-${ALL_PROXY:-}}}}
    if [[ "$p" =~ $proxy_re ]]; then
      state_set "proxy=$p"
    elif [[ -n "$p" ]]; then
      say "the environment's proxy isn't a URL the upgrade helper takes, so it gets none: give it with --proxy URL"
    fi
  fi
}

put_file() { # path, mode; sets changed
  changed=true
  (umask 077 && cat >"$1.new") || fail "can't write $1.new"
  { chown "root:$rootgroup" "$1.new" && chmod "$2" "$1.new"; } || fail "can't set $1.new's owner and mode"
  if cmp -s "$1.new" "$1"; then changed=false; fi
  mv -f "$1.new" "$1" || fail "can't replace $1" # also when unchanged, for its owner and mode
}

# It never stops the helper's service, which runs this script during an upgrade.
setup_helper() {
  local d path_changed=false
  for d in "$upgrade_dir" "$upgrade_dir/status" "$upgrade_dir/work"; do
    if [[ -e "$d" || -L "$d" ]] && ! root_path "$d" d; then fail "$d isn't a folder only root writes to: remove it, then run this again"; fi
  done
  if [[ -e "$upgrade_dir/requests" || -L "$upgrade_dir/requests" ]] && [[ -z "$(find "$upgrade_dir/requests" -maxdepth 0 -type d)" ]]; then
    fail "$upgrade_dir/requests isn't a folder: remove it, then run this again"
  fi
  install -d -o root -g "$rootgroup" -m 0755 "$upgrade_dir"
  install -d -o root -g "$rootgroup" -m 0700 "$upgrade_dir/work"
  install -d -o "$user" -g "$gid" -m 0700 "$upgrade_dir/requests"
  if [[ "$macos" == true ]]; then # every account's group is staff there, so only an ACL lets the account alone read it
    install -d -o root -g "$rootgroup" -m 0750 "$upgrade_dir/status"
    chmod -N "$upgrade_dir/status" 2>/dev/null || true # none yet
    chmod +a "user:$user allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit" "$upgrade_dir/status"
  else
    install -d -o root -g "$gid" -m 0750 "$upgrade_dir/status"
  fi
  if [[ -n "$(state_get proxy)" ]]; then
    put_file "$upgrade_dir/proxy" 0600 <<<"$(state_get proxy)"
  else
    rm -f "$upgrade_dir/proxy"
  fi
  helper_script >"$helper.sh"
  bash -n "$helper.sh" || fail "the upgrade helper in this install.sh doesn't parse"
  put_file "$helper" 0755 <"$helper.sh" # renamed into place: a helper running this install reads on in its old copy
  rm -f "$helper.sh"
  if [[ "$macos" == true ]]; then
    mac_helper_job
    return
  fi
  put_file "$units/anorak-upgrade.service" 0644 <<EOF
[Unit]
Description=Anorak upgrade helper
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=/usr/bin/env -i /bin/bash --noprofile --norc $helper
TimeoutStartSec=infinity
KillMode=process

[Install]
WantedBy=multi-user.target
EOF
  put_file "$units/anorak-upgrade.path" 0644 <<EOF
[Unit]
Description=Anorak upgrade requests

[Path]
DirectoryNotEmpty=$upgrade_dir/requests

[Install]
WantedBy=paths.target
EOF
  path_changed=$changed
  systemctl daemon-reload
  systemctl enable -q anorak-upgrade.path anorak-upgrade.service
  systemctl reset-failed anorak-upgrade.path 2>/dev/null || true
  if [[ "$path_changed" == true ]]; then systemctl restart anorak-upgrade.path; else systemctl start anorak-upgrade.path; fi
}

# a running job takes a changed plist at its next load, as booting it out would end an upgrade it runs
mac_helper_job() {
  local job=sh.anorak.upgrade changed=false i
  plist "$daemons/$job.plist" <<EOF && changed=true
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$job</string>
  <key>ProgramArguments</key>
  <array><string>/usr/bin/env</string><string>-i</string><string>/bin/bash</string><string>--noprofile</string><string>--norc</string><string>$helper</string></array>
  <key>QueueDirectories</key><array><string>$upgrade_dir/requests</string></array>
  <key>RunAtLoad</key><true/>
  <key>AbandonProcessGroup</key><true/>
  <key>StandardOutPath</key><string>$upgrade_dir/work/helper.log</string>
  <key>StandardErrorPath</key><string>$upgrade_dir/work/helper.log</string>
</dict>
</plist>
EOF
  launchctl enable "system/$job"
  if launchctl print "system/$job" >/dev/null 2>&1; then
    [[ "$changed" == true ]] || return 0
    if launchctl print "system/$job" | grep -qE '^[[:space:]]+state = running$'; then return 0; fi
    launchctl bootout "system/$job" 2>/dev/null || true
    for ((i = 0; i < 30; i++)); do
      launchctl print "system/$job" >/dev/null 2>&1 || break
      sleep 1
    done
  fi
  launchctl bootstrap system "$daemons/$job.plist"
}

# the account can't reach into its request folder once that is root's, and rm doesn't follow the links it left there
remove_helper() {
  local had=false
  if [[ "$macos" == true ]]; then
    if [[ -f "$daemons/sh.anorak.upgrade.plist" ]] || launchctl print system/sh.anorak.upgrade >/dev/null 2>&1; then
      had=true
      launchctl bootout system/sh.anorak.upgrade 2>/dev/null || true
      rm -f -- "${daemons:?}/sh.anorak.upgrade.plist"
    fi
  elif [[ -f "$units/anorak-upgrade.path" || -f "$units/anorak-upgrade.service" ]]; then
    had=true
    systemctl disable -q --now anorak-upgrade.path 2>/dev/null || true
    systemctl disable -q --now anorak-upgrade.service 2>/dev/null || true
    rm -f -- "${units:?}/anorak-upgrade.path" "$units/anorak-upgrade.service"
    systemctl daemon-reload
    systemctl reset-failed anorak-upgrade.path anorak-upgrade.service 2>/dev/null || true
  fi
  if [[ -e "$upgrade_dir" || -L "$upgrade_dir" ]]; then
    had=true
    if root_path "$upgrade_dir" d && [[ -n "$(find "$upgrade_dir/requests" -maxdepth 0 -type d 2>/dev/null)" ]]; then
      chown -h "root:$rootgroup" "$upgrade_dir/requests"
      chmod 0700 "$upgrade_dir/requests"
    fi
    rm -rf -- "${upgrade_dir:?}"
  fi
  if [[ -e "$helper" ]]; then
    had=true
    rm -f -- "$helper"
  fi
  if [[ "$had" == true ]]; then say "removed the upgrade helper"; fi
}

# the hold says an upgrade may have left Anorak down, which a run that leaves it answering disproves
clear_hold() {
  if [[ -f "$upgrade_dir/hold" ]] && root_path "$upgrade_dir" d; then
    rm -f -- "$upgrade_dir/hold"
    say "the Upgrade button's upgrades can run again"
  fi
}

record_origin() {
  local origin
  origin=$(install_origin)
  save_proxy
  state_set "source=$origin"
  put_file "$origin_file" 0644 <<<"$origin" # for the server, which can't read the install state
  if [[ "$origin" == release && -n "$(helper_script)" ]]; then
    setup_helper
  elif [[ "$origin" == release ]]; then
    say "this copy of install.sh carries no upgrade helper: the install.sh of a release sets it up"
    [[ -n "$progress_file" ]] || remove_helper # the helper's own run keeps it
  else
    remove_helper
  fi
  clear_hold
}

# wsl_notes tells a WSL install where Windows opens Anorak, or that ROOT_URL names an address WSL no longer has, as an
# install from before localhost was the default keeps the one it had, and that WSL stops when its last window closes
wsl_notes() {
  local url host
  url=$(sed -n 's/^ROOT_URL *= *//p' "$conf")
  host=$(sed -E 's#^[a-z]+://([^/:]+).*#\1#' <<<"$url")
  if [[ "$host" =~ ^[0-9.]+$ && "$host" != 127.* && " $(hostname -I) " != *" $host "* ]]; then
    say "warning: ROOT_URL is $url, an address this machine no longer has, so its links and terminals don't work: change it to localhost (${install_docs}#change-the-address)"
  else
    say "on Windows, open $url in your browser"
  fi
  wsl_keep_running
}

# wsl_env prints a variable WSL gives its sessions, from the nearest process up the tree that has it, as sudo drops them
wsl_env() {
  local pid=$$ value
  while [[ "$pid" =~ ^[0-9]+$ ]] && ((pid > 1)); do
    value=$(tr '\0' '\n' <"/proc/$pid/environ" 2>/dev/null | sed -n "s/^$1=//p" | head -n 1)
    if [[ -n "$value" ]]; then
      printf '%s' "$value"
      return 0
    fi
    pid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ')
  done
  return 0
}

# win_ps runs a PowerShell script on Windows as the account, through WSL's interop, encoded so no quoting gets in the
# way, and prints its output without carriage returns
win_ps() {
  local ps encoded interop=()
  ps=$(wslpath -u 'C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe' 2>/dev/null) || return 1
  [[ -x "$ps" ]] || return 1
  if [[ -n "$(wsl_env WSL_INTEROP)" ]]; then interop=("WSL_INTEROP=$(wsl_env WSL_INTEROP)"); fi # WSL finds it without, too
  encoded=$(printf '%s' "$1" | iconv -f UTF-8 -t UTF-16LE | base64 -w 0) || return 1
  # from the program's own folder: Windows can't start in a Linux one
  (cd "$(dirname "$ps")" && timeout 60 runuser -u "$user" -- env "${interop[@]}" "$ps" -NoProfile -NonInteractive \
    -EncodedCommand "$encoded" </dev/null 2>/dev/null) | tr -d '\r'
}

# wsl_keep_running offers what keeps Anorak running with no Ubuntu window open, as WSL stops a distro about 15 seconds
# after its last window closes and starts none with Windows: instanceIdleTimeout=-1 in the Windows account's .wslconfig,
# and a shortcut in its Startup folder that starts the distro at sign-in. It changes Windows only when asked, keeps an
# instanceIdleTimeout set already, and gives the steps otherwise.
wsl_keep_running() {
  local distro script have answer steps="to keep Anorak running, see ${install_docs}#keep-anorak-running"
  local stops="WSL stops Ubuntu, and Anorak with it, about 15 seconds after its last window closes, and doesn't start it with Windows"
  distro=$(wsl_env WSL_DISTRO_NAME)
  if [[ ! "$distro" =~ ^[A-Za-z0-9._-]+$ ]]; then
    say "$stops: $steps"
    return 0
  fi
  IFS= read -r -d '' script <<'EOF' || true # read stops at the end, which it reports as a failure
$f = Join-Path $env:USERPROFILE '.wslconfig'
$l = Join-Path ([Environment]::GetFolderPath('Startup')) 'Anorak (WSL).lnk'
function Text { if (Test-Path $f) { [IO.File]::ReadAllText($f) } else { '' } }
function Timeout { # WSL reads it under [general] only
  $section = ''
  foreach ($line in ((Text) -split "`r?`n")) {
    if ($line -match '^\s*\[([^\]]+)\]') { $section = $Matches[1].Trim() }
    elseif ($section -eq 'general' -and $line -match '^\s*instanceIdleTimeout\s*=\s*(\S+)') { return $Matches[1] }
  }
  'none'
}
if ($apply) {
  if ((Timeout) -eq 'none') {
    $t = Text
    $m = [regex]::Match($t, '(?im)^[ \t]*\[general\][^\r\n]*(\r?\n)?')
    if ($m.Success) {
      $t = $t.Insert($m.Index + $m.Length, $(if ($m.Groups[1].Success) { "instanceIdleTimeout=-1`r`n" } else { "`r`ninstanceIdleTimeout=-1`r`n" }))
    } else {
      $t = $(if ($t.Trim()) { $t.TrimEnd() + "`r`n`r`n" } else { '' }) + "[general]`r`ninstanceIdleTimeout=-1`r`n"
    }
    [IO.File]::WriteAllText($f, $t)
  }
  if (-not (Test-Path $l)) {
    $s = (New-Object -ComObject WScript.Shell).CreateShortcut($l)
    $s.TargetPath = "$env:WINDIR\System32\wsl.exe"
    $s.Arguments = '-d DISTRO --exec /bin/true'
    $s.WindowStyle = 7
    $s.Save()
  }
}
"timeout=$(Timeout) shortcut=$(Test-Path $l)"
EOF
  script=${script//DISTRO/$distro}
  have=$(win_ps "$script") || have=''
  if [[ "$have" != timeout=*shortcut=* ]]; then
    say "$stops, and Windows didn't answer from here: $steps"
    return 0
  fi
  [[ "$have" == "timeout=-1 shortcut=True" ]] && return 0
  if [[ "$have" != timeout=none* && "$have" != timeout=-1* ]]; then
    say "your .wslconfig sets instanceIdleTimeout=${have#timeout=}, so WSL stops Ubuntu, and Anorak with it, once idle that long: -1 keeps it running ($steps)"
    return 0
  fi
  if [[ "$non_interactive" == true || "$(state_get keep_running)" == no || ! -r /dev/tty ]]; then
    say "$stops: $steps"
    return 0
  fi
  say "$stops. Keeping it running sets instanceIdleTimeout=-1 in your Windows .wslconfig, which keeps every WSL distro on this PC running once started, and adds an 'Anorak (WSL)' shortcut to your Startup folder, which starts $distro when you sign in to Windows."
  answer=$(ask "Keep Anorak running? [Y/n]") || answer=n
  if [[ "$answer" == [nN]* ]]; then
    state_set "keep_running=no"
    say "Windows left as it was: $steps"
    return 0
  fi
  have=$(win_ps "\$apply = \$true"$'\n'"$script") || have=''
  if [[ "$have" != "timeout=-1 shortcut=True" ]]; then
    say "keeping Anorak running couldn't be set up from here (${have:-no answer from Windows}): $steps"
    return 0
  fi
  state_set "keep_running=yes"
  say "Anorak keeps running from the next time WSL starts: after a Windows restart, or once you run wsl --shutdown in PowerShell and open Ubuntu again"
}

# mac_notes tells a first install on macOS where its jobs show, as switching them off there stops them, and that
# FileVault holds a restarted Mac at its password before anything of Anorak's starts
mac_notes() {
  say "macOS lists Anorak's jobs as anorak and anorak-dump under System Settings > General > Login Items & Extensions: keep them on"
  if fdesetup isactive >/dev/null 2>&1; then
    say "FileVault is on, so after a restart Anorak starts once someone types their password at the Mac"
  fi
}

# set_aside_old_home moves an account's ~/.anorak that a fresh install finds without /var/lib/anorak, as when Anorak was
# removed by hand: the agent host's records of its folders went with /var/lib/anorak, so it would block on them
set_aside_old_home() {
  local base dest n=1
  [[ ! -d "$data" && -e "$home/.anorak" ]] || return 0
  base=$home/.anorak-old-$(date -u +%Y%m%d) dest=$base
  while [[ -e "$dest" || -L "$dest" ]]; do
    n=$((n + 1))
    dest=$base-$n
  done
  mv -- "$home/.anorak" "$dest" || fail "can't move $home/.anorak, which no record here explains, aside to $dest"
  say "moved $home/.anorak to $dest: it is from an install whose records are gone, so agents couldn't use it; nothing in it was deleted"
}

# runner_key says whether a name is one of the runner containers the server adds to the account's Podman, by the exact
# names services/anorak/runners gives them
runner_key() {
  local one='^anorak-(container|trial)-[0-9a-f]{12}$' fleet='^anorak-fleet-[a-z][a-z0-9-]{0,30}-[0-9]{1,2}-[0-9a-f]{8}$' person='^anorak-person-[1-9][0-9]*$'
  [[ "$1" =~ $one || "$1" =~ $fleet || "$1" =~ $person ]] # people's own agent hosts, multi-user's, park and go the same way
}

runner_units() { echo "$home/.config/containers/systemd"; }
parked_units() { echo "$home/.local/share/anorak/runners/.uninstalled"; }

# session_bus makes sure the account's user session runs, which its runner containers live in
session_bus() {
  [[ -S "/run/user/$uid/bus" ]] && return 0
  systemctl start "user@$uid.service" 2>/dev/null || true
  wait_bus
}

# park_runners stops the runner containers' units an uninstall finds, and moves their unit files aside, so nothing of
# Anorak's runs or starts at boot, and a reinstall that keeps the data puts them back with their runners
park_runners() {
  local dir parked f key names n=0
  dir=$(runner_units) parked=$(parked_units)
  for f in "$dir"/anorak-*.container; do
    key=$(basename "$f" .container)
    [[ -f "$f" ]] || continue
    runner_key "$key" || continue
    if ((n == 0)); then
      session_bus || fail "$user's user session doesn't start, so its runner containers can't be stopped: sudo systemctl restart user@$uid.service, then run this again"
      as_account mkdir -p -m 0700 "$parked"
    fi
    as_session systemctl --user stop "$key.service" 2>/dev/null || ! as_session systemctl --user is-active -q "$key.service" ||
      fail "can't stop the runner container $key"
    if [[ -e "$parked/$key.container" ]]; then
      cmp -s "$f" "$parked/$key.container" || fail "$parked/$key.container is there already, and differs from $f: move one of them away, then run this again"
      rm -f -- "${f:?}"
    else
      mv -- "$f" "$parked/"
    fi
    n=$((n + 1))
  done
  if command -v podman >/dev/null && { ((n > 0)) || [[ "$(state_get containers)" == yes ]]; }; then
    session_bus || fail "$user's user session doesn't start, so Anorak's image builders can't be checked: sudo systemctl restart user@$uid.service, then run this again"
    names=$(as_session podman ps --all --format '{{.Names}}') || fail "Podman can't list $user's containers: $names"
    for key in $names; do
      [[ "$key" =~ ^anorak-builder-[0-9a-f]{12}$ ]] || continue
      as_session podman rm --force --ignore "$key" >/dev/null || fail "can't remove the image builder $key"
    done
  fi
  if ((n > 0)); then
    as_session systemctl --user daemon-reload
    if [[ "$purge" == true ]]; then say "stopped $n runner containers"; else say "stopped $n runner containers; their unit files wait in $parked for a reinstall"; fi
  fi
}

# unpark_runners puts back the runner containers' unit files an uninstall moved aside, before the server starts, as it
# drops a runner whose unit file is missing
unpark_runners() {
  local dir parked f n=0
  [[ "$macos" == false ]] || return 0
  dir=$(runner_units) parked=$(parked_units)
  for f in "$parked"/*.container; do
    [[ -f "$f" ]] || continue
    as_account mkdir -p "$dir"
    if [[ -e "$dir/$(basename "$f")" ]]; then
      cmp -s "$f" "$dir/$(basename "$f")" || fail "$dir/$(basename "$f") is there already, and differs from $f: move one of them away, then run this again"
      rm -f -- "${f:?}"
    else
      mv -- "$f" "$dir/"
    fi
    n=$((n + 1))
  done
  rmdir "$parked" 2>/dev/null || true
  ((n > 0)) || return 0
  if session_bus; then as_session systemctl --user daemon-reload || true; fi
  say "put back $n runner containers, which Anorak starts again"
}

# reinstall installs Anorak again over the data an uninstall kept, or one cut short left: everything the uninstall
# removed comes back, and the data, migrated to this version, runs as before. The uninstall backed the data up first.
reinstall() {
  local hint
  say "installing Anorak $version again, with the data kept in $data"
  # an uninstall cut short before it stopped Anorak and backed the data up leaves both to do
  svc_stop anorak-agent-host 2>/dev/null || true
  svc_stop anorak 2>/dev/null || true
  if svc_active anorak-agent-host || svc_active anorak; then fail "Anorak doesn't stop, so it wasn't installed again: $(logs_of anorak)"; fi
  if [[ -z "$(state_get uninstall_backup)" && -e "$bin" ]]; then
    backup || fail "backing up the data failed, so nothing changed: Anorak stays stopped"
    state_set "last_good_backup=$snapshot" "uninstall_backup=$snapshot"
  fi
  outcome='failed-after-change'
  ensure_dirs
  install_binary
  write_units
  unpark_runners
  hint=$(state_get last_good_backup)
  if ! as_user migrate; then
    if [[ -n "$hint" ]]; then recovery_hint "$hint"; fi
    fail "migrating the database to $version failed"
  fi
  svc_restart anorak # an uninstall cut short may have left it running
  healthy "$version" "$digest" || fail "Anorak doesn't answer healthy: $(logs_of anorak)"
  ensure_admin
  setup_host
  start_host
  state_set "version=$version" "digest=$digest" "binary=$(readlink -f "$bin")" "phase=installed" "uninstall_backup="
  outcome=reinstalled
  say "installed again: $(sed -n 's/^ROOT_URL *= *//p' "$conf")"
}

# uninstall_user finds the account Anorak ran as, whose home holds the agents' folders: the one the install state names,
# which must still have its uid, else --install-user, else whoever ran sudo. Without one, user and home are empty.
uninstall_user() {
  local name saved entry
  saved=$(state_get user)
  [[ -z "$saved" || -z "$install_user" || "$install_user" == "$saved" ]] || fail "Anorak was installed for $saved, not $install_user"
  name=${saved:-${install_user:-${SUDO_USER:-}}}
  user='' home=''
  [[ -n "$name" && "$name" != root ]] || return 0
  if [[ "$macos" == true ]]; then
    entry=$(id -un "$name" 2>/dev/null) || return 0
    user=$entry uid=$(id -u "$user") gid=$(id -g "$user") home=$(account_attr "$user" NFSHomeDirectory)
  else
    entry=$(getent passwd "$name") || return 0
    IFS=: read -r user _ uid gid _ home _ <<<"$entry"
  fi
  if [[ -n "$(state_get uid)" && "$uid" != "$(state_get uid)" ]]; then
    say "$user's uid is $uid now, not the $(state_get uid) Anorak was installed for, so its home is left alone"
    user='' home=''
  elif ((uid == 0)); then
    user='' home=''
  elif [[ "$home" != /?* || "$home" == */ || "$home" == */../* || (-d "$home" && "$(file_uid "$home")" != "$uid") ]]; then
    say "$user's home ${home:-(none)} isn't its own, so it is left alone"
    home=''
  fi
}

# remove_tree removes one of Anorak's own folders, by its exact path only
remove_tree() {
  local ok=false p
  for p in "$etc" "$data" "$backups" "$libdir" "$(dirname "$lock")"; do [[ "$1" == "$p" ]] && ok=true; done
  if [[ -n "$home" && ("$1" == "$home/.anorak" || "$1" == "$home/.local/share/anorak") ]]; then ok=true; fi
  [[ "$ok" == true && "$1" == /?*/?* ]] || fail "refusing to remove $1"
  [[ -e "$1" || -L "$1" ]] || return 0
  rm -rf -- "${1:?}" || fail "removing $1 failed: fix that, then run sudo bash install.sh --uninstall --purge again"
}

# end_mac_programs ends what an agent's task left running once its host stopped, as macOS has no cgroup that ends it:
# programs carrying ANORAK_SUPERVISED in their environment, and Anorak's own binaries
mac_leftovers() {
  ps -A -E -ww -o pid=,command= 2>/dev/null | awk -v me=$$ -v up="$PPID" -v lib="$libdir/" -v bin="$bin" \
    '$1 != me && $1 != up && ($0 ~ / [A]NORAK_SUPERVISED=[A-Z2-7]+( |$)/ || index($2, lib) == 1 || $2 == bin) { print $1 }'
}

end_mac_programs() {
  local pids i
  pids=$(mac_leftovers)
  [[ -n "$pids" ]] || return 0
  say "stopping programs agents' tasks left running: $(echo "$pids" | wc -l | tr -d ' ')"
  # shellcheck disable=SC2086 # one PID per word
  kill -TERM $pids 2>/dev/null || true
  for ((i = 0; i < 10; i++)); do
    pids=$(mac_leftovers)
    [[ -n "$pids" ]] || return 0
    sleep 1
  done
  # shellcheck disable=SC2086 # one PID per word
  kill -KILL $pids 2>/dev/null || true
  sleep 1
  pids=$(mac_leftovers)
  [[ -z "$pids" ]] || fail "programs of Anorak's tasks still run (ps -p $(echo "$pids" | paste -sd , -)): end them, then run this again"
}

stop_services() {
  local u state
  if [[ "$macos" == true ]]; then
    for u in anorak-agent-host anorak anorak-dump; do svc_stop "$u" || fail "$(label "$u") doesn't stop"; done
    end_mac_programs
    return
  fi
  for u in anorak-agent-host.service anorak.service anorak-dump.timer anorak-dump.service; do
    [[ -f "$units/$u" ]] || continue
    systemctl disable -q "$u" 2>/dev/null || true
    systemctl stop "$u" || fail "can't stop $u"
    state=$(systemctl show -p ActiveState --value "$u" 2>/dev/null) || state=''
    case $state in active | activating | deactivating | reloading) fail "$u is still $state" ;; esac
  done
}

remove_services() {
  local u
  if [[ "$macos" == true ]]; then
    for u in sh.anorak.server sh.anorak.agent-host sh.anorak.dump; do rm -f -- "${daemons:?}/$u.plist"; done
    return
  fi
  for u in anorak.service anorak-dump.service anorak-dump.timer anorak-agent-host.service; do rm -f -- "${units:?}/$u"; done
  rm -f /etc/tmpfiles.d/anorak.conf
  systemctl daemon-reload
  systemctl reset-failed anorak.service anorak-dump.service anorak-dump.timer anorak-agent-host.service 2>/dev/null || true
}

# remove_tea removes tea when it is the very file the script downloads, unless it was there before the first install
# remove_preview_box removes what preview-browser-setup added outside $libdir: the box's AppArmor profile, the apt
# hook that keeps its bubblewrap current and its group.
remove_preview_box() {
  [[ "$macos" == false ]] || return 0
  if [[ -f /etc/apparmor.d/anorak-preview-box ]]; then
    apparmor_parser -R /etc/apparmor.d/anorak-preview-box 2>/dev/null || true
    rm -f /etc/apparmor.d/anorak-preview-box
  fi
  rm -f /etc/apt/apt.conf.d/50anorak-preview-box
  if getent group anorak-preview >/dev/null; then groupdel anorak-preview || true; fi
}

remove_tea() {
  local a
  [[ -f /usr/local/bin/tea ]] || return 0
  if [[ "$macos" == true ]]; then a=darwin-arm64; else a=linux-$(dpkg --print-architecture 2>/dev/null); fi
  if [[ "$(state_get tea)" == theirs ]]; then
    say "left /usr/local/bin/tea, which was there before Anorak"
  elif [[ "$(sha256 /usr/local/bin/tea)" != "$(tea_sum "$a")" ]]; then
    say "left /usr/local/bin/tea, which isn't the one the script installs"
  else
    rm -f /usr/local/bin/tea
  fi
}

# remove_wsl_shortcut removes the Startup shortcut an install made to start this distro at sign-in, only when it still
# does just that; .wslconfig's instanceIdleTimeout stays, as it keeps every distro running
remove_wsl_shortcut() {
  local distro script have steps
  [[ "$wsl" == true && -n "$user" ]] || return 0
  distro=$(wsl_env WSL_DISTRO_NAME)
  steps="if your Windows Startup folder holds an 'Anorak (WSL).lnk' shortcut, delete it (Win+R, shell:startup)"
  if [[ ! "$distro" =~ ^[A-Za-z0-9._-]+$ ]]; then
    say "$steps"
    return 0
  fi
  IFS= read -r -d '' script <<'EOF' || true # read stops at the end, which it reports as a failure
$l = Join-Path ([Environment]::GetFolderPath('Startup')) 'Anorak (WSL).lnk'
if (-not (Test-Path $l)) { 'none'; exit }
$s = (New-Object -ComObject WScript.Shell).CreateShortcut($l)
if ($s.TargetPath -like '*\System32\wsl.exe' -and $s.Arguments -eq '-d DISTRO --exec /bin/true') { Remove-Item $l; 'removed' } else { 'other' }
EOF
  have=$(win_ps "${script//DISTRO/$distro}") || have=''
  case $have in
  none) ;;
  removed) say "removed the 'Anorak (WSL)' shortcut from your Windows Startup folder" ;;
  other) say "left the 'Anorak (WSL)' shortcut in your Windows Startup folder, as it doesn't start this distro" ;;
  *) say "Windows didn't answer from here: $steps" ;;
  esac
  if [[ "$(state_get keep_running)" == yes ]]; then
    say "instanceIdleTimeout=-1 stays in your Windows .wslconfig, which keeps every WSL distro running once started: remove that line if you don't need it"
  fi
}

# purge_runners removes Anorak's runner containers, their unit files (where they run and where an uninstall parked
# them), their Docker volumes and the fleet's cache volumes, matched by the exact names the server gives them
purge_runners() {
  local dir parked f key n names
  [[ "$macos" == false && -n "$home" ]] || return 0
  dir=$(runner_units) parked=$(parked_units)
  for f in "$dir"/anorak-*.container "$parked"/anorak-*.container; do
    key=$(basename "$f" .container)
    if [[ -f "$f" ]] && runner_key "$key"; then rm -f -- "${f:?}"; fi
  done
  if command -v podman >/dev/null; then
    session_bus || fail "$user's user session doesn't start, so Anorak's runner containers can't be removed: sudo systemctl restart user@$uid.service, then run this again"
    as_session systemctl --user daemon-reload || true
    names=$(as_session podman ps --all --format '{{.Names}}') || fail "Podman can't list $user's containers: $names"
    for n in $names; do
      if runner_key "$n" || [[ "$n" =~ ^anorak-builder-[0-9a-f]{12}$ ]]; then
        as_session podman rm --force --ignore "$n" >/dev/null || fail "can't remove the container $n"
      fi
    done
    names=$(as_session podman volume ls --quiet) || fail "Podman can't list $user's volumes: $names"
    for n in $names; do
      if { [[ "$n" == *-docker ]] && runner_key "${n%-docker}"; } ||
        { [[ "$n" =~ ^anorak-cache-[a-z][a-z0-9-]{0,30}-[0-9a-f]{32}$ ]] &&
          [[ -n "$(as_session podman volume inspect --format '{{index .Labels "anorak.fleet-cache"}}' "$n" 2>/dev/null)" ]]; } ||
        { [[ "$n" =~ ^anorak-home-[1-9][0-9]*$ ]] &&
          [[ -n "$(as_session podman volume inspect --format '{{index .Labels "sh.anorak.person"}}' "$n" 2>/dev/null)" ]]; }; then
        as_session podman volume rm --force "$n" >/dev/null || fail "can't remove the volume $n"
      fi
    done
    names=$(as_session podman secret ls --format '{{.Name}}') || fail "Podman can't list $user's secrets: $names"
    for n in $names; do
      if [[ "$n" =~ ^anorak-host-[1-9][0-9]*$ ]]; then as_session podman secret rm "$n" >/dev/null || fail "can't remove the secret $n"; fi
    done
    # multi-user's agent host images, by the name the release and the install give them; one a container still uses stays
    names=$(as_session podman image ls --filter reference='localhost/anorak-agent-host:*' --filter label=sh.anorak.agent-host.contract --format '{{.Repository}}:{{.Tag}}') ||
      fail "Podman can't list $user's images: $names"
    for n in $names; do
      as_session podman image rm "$n" >/dev/null 2>&1 || say "kept the agent host image $n, which a container still uses"
    done
  fi
  remove_tree "$home/.local/share/anorak"
}

# uninstall removes Anorak: its services first, so nothing runs, then its programs, keeping its data unless purging.
# Each step skips what is gone, and install.state's phase (uninstalling, uninstalled, purging) makes a run cut short
# carry on, whether the next run uninstalls or installs.
uninstall() {
  local answer kept=() p saved_user
  saved_user=$(state_get user)
  uninstall_user
  if [[ "$(state_get phase)" == purging && "$purge" == false ]]; then
    say "finishing the purge a run before began"
    purge=true
  fi
  if [[ "$purge" == false && -d "$data" && "$non_interactive" == false && -r /dev/tty ]]; then
    say "the data stays unless you remove it: /etc/anorak (settings), /var/lib/anorak (database, repositories, logs, the agent host's records), /var/backups/anorak (upgrade backups, nightly dumps)${home:+, $home/.anorak (agent folders)}$([[ "$macos" == true ]] || echo ", and Anorak's runner containers with their volumes and ${home:-the home}/.local/share/anorak")"
    answer=$(ask "Remove all of it too? This can't be undone [y/N]")
    if [[ "$answer" == [yY]* ]]; then purge=true; fi
  fi
  if [[ "$purge" == true && -z "$home" && (-d "$data" || -d "$etc") ]]; then
    fail "Anorak ran as ${saved_user:-the account it ran as}, which isn't here as it was, so the ~/.anorak that goes with /var/lib/anorak can't be found and nothing was removed: run sudo bash install.sh --uninstall, which keeps the data, then remove that account's ~/.anorak if it's still there and sudo rm -r /etc/anorak /var/lib/anorak /var/backups/anorak"
  fi
  if command -v flock >/dev/null && [[ -d "$(dirname "$lock")" ]]; then
    exec 9>>"$lock"
    flock -w 1800 9 || fail "another install or the nightly dump holds $lock, so nothing was removed"
  fi
  if [[ -f "$state" ]]; then
    case "$(state_get phase)" in uninstalled | purging) ;; *) state_set "phase=uninstalling" ;; esac
  fi
  stop_services
  remove_helper
  if [[ "$macos" == false && -n "$user" ]]; then park_runners; fi
  if [[ "$purge" == false && -d "$data/data" && -z "$(state_get uninstall_backup)" && -e "$bin" ]]; then
    say "backing up the data, which a reinstall migrates, into $backups/upgrades"
    backup || fail "backing up the data failed, so Anorak stays stopped but installed: run this again"
    state_set "last_good_backup=$snapshot" "uninstall_backup=$snapshot"
  fi
  remove_services
  rm -f /usr/local/bin/anorak
  remove_tree "$libdir"
  remove_preview_box
  remove_tea
  remove_wsl_shortcut
  if [[ "$purge" == false ]]; then
    if [[ -f "$state" ]]; then state_set "phase=uninstalled"; fi
    remove_tree "$(dirname "$lock")" # while holding it, so no install takes it in between
    exec 9>&-
    for p in "$etc" "$data" "$backups" ${home:+"$home/.anorak"} ${home:+"$(parked_units)"}; do
      if [[ -e "$p" ]]; then kept+=("$p"); fi
    done
    say "Anorak is removed${kept[0]:+, and its data stays in ${kept[*]}: installing again picks it up, and sudo bash install.sh --uninstall --purge removes it}"
  else
    if [[ -f "$state" ]]; then state_set "phase=purging"; fi
    purge_runners
    if [[ -n "$home" ]]; then remove_tree "$home/.anorak"; fi
    remove_tree "$data"
    remove_tree "$backups"
    remove_tree "$etc" # last: its state says a purge cut short has to be finished
    remove_tree "$(dirname "$lock")"
    exec 9>&-
    say "Anorak and its data are removed"
  fi
  say "left as they were: Claude Code, Codex and the other agents' programs and sign-ins$([[ "$macos" == true ]] && echo ", Homebrew and its packages" || echo ", Podman, its packages and the account's subordinate IDs and lingering")$([[ -n "$home" && -d "$home/$node_home" ]] && echo ", the Node.js Anorak brought for Gemini CLI in $home/$node_home")$([[ -f "$gemini_settings" ]] && echo ", and $gemini_settings, which Gemini CLI reads for every account")"
}

# main runs only once the whole script is read, so a piped script can't lose its rest to a command reading
# stdin, and a cut-off download runs nothing
main() {
  if [[ "$uninstall" == true ]]; then
    uninstall
    exit 0
  fi
  preflight
  install -d -m 0755 "$(dirname "$lock")"
  exec 9>>"$lock"
  flock -w 1800 9 || fail "another install or the nightly dump holds $lock"
  if [[ "$(state_get phase)" == purging ]]; then fail "a purge didn't finish: run sudo bash install.sh --uninstall --purge again, then install"; fi
  if [[ -f "$restore_pending" && -z "$restore" ]]; then fail "a restore didn't finish: run sudo bash install.sh --restore $(cat "$restore_pending") again"; fi
  if [[ -f "$volumes_journal" && -z "$restore" ]]; then fail "a restore of people's volumes didn't finish: run sudo bash install.sh --restore $(sed -n 's/^file=//p' "$volumes_journal") again"; fi
  if [[ -n "$restore" ]]; then
    restore_backup
    exit 0
  fi
  if legacy; then
    [[ "$reset_legacy" == true ]] || fail "this install is from before, its server running as the git account: run the script again with --reset-legacy, which moves it aside to $backups and installs afresh as your account"
  fi
  resolve_user
  chown "$user:$gid" "$lock"
  if [[ -f "$state" ]]; then # one started, also one cut short, finishes in its mode; one from before modes is single
    local saved
    saved=$(state_get mode)
    if [[ "$mode" != "${saved:-single}" ]]; then
      [[ "$mode" == multi ]] ||
        fail "this install is multi-user, which doesn't go back to single-user: run the script with --mode multi, or remove it first with --uninstall --purge"
      [[ "$(state_get phase)" == installed ]] || fail "only a finished single-user install switches to multi-user: run the script with --mode single first"
      switching=true
    fi
    if [[ -n "$(state_get switch)" ]]; then switching=true; fi
  fi
  if [[ "$mode" == multi ]]; then multi_preflight; fi
  stage
  verify
  if [[ "$mode" == multi ]]; then verify_image; fi
  if [[ "$switching" == true && -n "$(state_get switch_digest)" && "$(state_get switch_digest)" != "$digest" ]]; then
    fail "a switch to multi-user with Anorak $(state_get switch_version) didn't finish: run that release's install.sh again with --mode multi"
  fi
  first=false
  if legacy || [[ ! -f "$state" || "$(state_get phase)" == installing ]]; then first=true; fi
  if [[ "$first" == true ]]; then fresh_inputs; fi
  containers_inputs "$first"
  if [[ "$mode" == multi ]]; then containers=yes; fi # each person's agents run in a container
  if [[ "$wsl" == true && "$containers" == yes && "$(state_get containers)" != yes ]]; then wsl_memory_note; fi
  if [[ "$macos" == true && "$containers" == yes ]]; then
    say "runner containers aren't supported on macOS, which lacks the systemd and rootless Podman they need, so they stay off"
    containers=no
  fi
  if [[ "$containers" == yes ]]; then setup_containers; fi
  if [[ "$mode" == multi ]]; then load_image; fi
  # a first install saves them with its first state, as a state without an account reads as an install from before; a
  # switch once the server is multi-user, so its backup holds the single-user state
  if [[ "$first" == false && "$switching" == false ]]; then state_set "mode=$mode" "containers=$containers" "engine=$engine" "engine_socket=$engine_socket" "max_people=$max_people"; fi
  if legacy; then reset_legacy_install; fi
  if [[ "$first" == true ]]; then
    fresh_install
  elif [[ "$(state_get phase)" == uninstall* ]]; then
    reinstall
  else
    upgrade
  fi
  write_containers_conf
  if [[ "$mode" == multi ]]; then
    as_user admin agents mode multi >/dev/null || fail "saving the instance as multi-user failed"
    memory_note
  fi
  record_origin
  if [[ "$wsl" == true ]]; then wsl_notes; fi
  if [[ "$macos" == true && "$outcome" == fresh ]]; then mac_notes; fi
}

main
