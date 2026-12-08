#!/usr/bin/env bash
# Installs Anorak on a Debian or Ubuntu machine, or upgrades it in place (docs/anorak/install.md). Everything Anorak
# runs, the server, the built-in agent host and the agents, runs as the account that installs it: no system accounts.
#
#   wget -qO- https://anorak.sh/install | sudo bash  # the latest release's install.sh, which installs that release
#   sudo bash install.sh                             # a release's install.sh, downloaded
#   sudo bash install.sh --version v1.2.3 --token-file ~/github-token  # from a private repo
#   sudo bash install.sh --local-binary anorak-1.2.3-linux-amd64 --release-json release.json --checksums SHA256SUMS
#   sudo bash install.sh --restore-last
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
sandbox_conf=$etc/agent-runner-sandbox.json
# tells the server it may add runner containers (services/anorak/runners), root's, 0644
containers_conf=$etc/containers.json
# root's own folder, made at each boot by systemd-tmpfiles: in the sticky /run/lock a lock the dump made first, as the account,
# couldn't be opened by root (fs.protected_regular)
lock=/run/anorak/install.lock
repo=greywolflabs/Anorak
# the release this copy installs, written in by the release build (docs/anorak/releases.md); the repo's copy has none
release_tag=''
# what the container check runs, pinned by digest; amd64 and arm64
test_image=docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
min_podman=4.9.0 # Ubuntu 24.04's, the oldest of the supported systems

args=("$@")
version='' token_file='' local_binary='' release_json='' checksums='' root_url='' http_port=3000 domain='' acme_email=''
accept_acme_tos=false admin_user='' admin_email='' admin_password_file='' non_interactive=false allow_restart=false
full_backup=false restore='' allow_unsupported_os=false result_file='' install_user='' ssh_port=2222 reset_legacy=false
install_claude=true install_codex=true mode='' containers='' engine='' engine_socket=''
user='' uid='' gid='' group='' home='' login_shell='' claude='' claude_dir='' codex='' codex_dir='' found='' found_dir='' engine_env='{}'
host_changed=false
outcome=failed-before-change snapshot=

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
  --restore FILE             put back a backup an upgrade took, instead of installing
  --restore-last             put back the last backup taken while the install was healthy

Settings (first install only; a later run keeps app.ini as it is):
  --root-url URL             the URL people use (default: http://<this machine's address>:3000/)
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
  --mode single              just you, the only mode until multi-user lands
                            
  --containers               set up rootless containers for the account, for Actions runners: asked on a first
                             interactive install (default yes), off on a --non-interactive one unless given; a later
                             run keeps what was chosen, or turns them on
  --no-containers            don't use containers (installed packages stay)

Agents (every run):
  --no-claude                don't install Claude Code for the account when it has none (one it has is used anyway)
  --no-codex                 don't install Codex for the account when it has none (one it has is used anyway)

Owner account (created only when missing; a first install makes it the instance's owner, the only account that
uses agents, and checks it before Anorak is installed; a first interactive install asks for what isn't given: the
email, then a username made from it, then the password twice; a first --non-interactive one needs all three):
  --admin-user NAME --admin-email EMAIL --admin-password-file FILE

  --non-interactive          never ask; fail instead
  --allow-restart            restart a running Anorak for an upgrade without asking
  --full-backup              back up repositories too before an upgrade, not just the database and settings
  --allow-unsupported-os     try another OS than Debian 13 or Ubuntu 24.04 or 26.04
  --result-file FILE         write what this run did there: outcome=fresh, unchanged, upgraded, restored,
                             failed-before-change or failed-after-change, and snapshot=the backup it took
EOF
}

while (($#)); do
  case "$1" in
  --version) version=$2; shift 2 ;;
  --token-file) token_file=$2; shift 2 ;;
  --local-binary) local_binary=$2; shift 2 ;;
  --release-json) release_json=$2; shift 2 ;;
  --checksums) checksums=$2; shift 2 ;;
  --restore) restore=$2; shift 2 ;;
  --restore-last) restore=last; shift ;;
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
  --install-user) install_user=$2; shift 2 ;;
  --ssh-port) ssh_port=$2; shift 2 ;;
  --reset-legacy) reset_legacy=true; shift ;;
  --no-claude) install_claude=false; shift ;;
  --no-codex) install_codex=false; shift ;;
  --mode) mode=$2; shift 2 ;;
  --containers) containers=yes; shift ;;
  --no-containers) containers=no; shift ;;
  -h | --help) usage; exit 0 ;;
  *) usage >&2; fail "unknown option $1" ;;
  esac
done

case "$mode" in
"" | single) mode=single ;;
multi) fail "multi-user isn't ready yet: install single-user now, and switch once it is" ;;
*) fail "--mode is single or multi" ;;
esac

# a release's install.sh installs that release only, as the steps change from one release to the next
if [[ -n "$release_tag" && -z "$restore" ]]; then
  if [[ -z "$version" && -z "$local_binary" ]]; then version=$release_tag; fi
  [[ -z "$version" || "$version" == "$release_tag" ]] ||
    fail "this install.sh installs $release_tag only: download the install.sh of the release you want"
fi

if ((EUID != 0)); then
  [[ -f "$0" ]] || fail "run it as root: pipe it to sudo bash"
  say "asking for sudo"
  exec sudo bash "$0" "${args[@]}"
fi

work=$(mktemp -d /var/tmp/anorak-install.XXXXXX)
finish() {
  if [[ -n "$result_file" ]]; then printf 'outcome=%s\nsnapshot=%s\n' "$outcome" "$snapshot" >"$result_file"; fi
  rm -rf "$work"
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

# as_user runs an anorak command as the account Anorak runs as
as_user() {
  runuser -u "$user" -- env HOME="$data/home" USER="$user" GITEA_WORK_DIR="$data" "$bin" "$@" --config "$conf" --work-path "$data"
}

# resolve_user finds the account Anorak runs as: the one the install state names, else --install-user, else whoever
# ran sudo, else asked. It must exist, not be root, own its home and be able to log in, and it never changes.
resolve_user() {
  local name entry shell saved
  saved=$(state_get user)
  name=${saved:-${install_user:-${SUDO_USER:-}}}
  [[ -n "$name" ]] || name=$(ask "Account to run Anorak as (not root)")
  [[ -z "$saved" || -z "$install_user" || "$install_user" == "$saved" ]] || fail "Anorak runs as $saved here; it can't move to $install_user"
  entry=$(getent passwd "$name") || fail "there is no account $name"
  IFS=: read -r user _ uid gid _ home shell <<<"$entry"
  login_shell=$shell
  ((uid != 0)) || fail "Anorak doesn't run as root: give --install-user, or run the script with sudo from your account"
  [[ "$home" == /* && "$home" != / && -d "$home" && "$(stat -c %u "$home")" == "$uid" ]] || fail "$user needs a home of its own"
  case "$shell" in "" | */nologin | */false) fail "$user can't log in, with the shell ${shell:-none}" ;; esac
  [[ -z "$(state_get uid)" || "$(state_get uid)" == "$uid" ]] || fail "$user isn't the account Anorak was installed for: its uid changed"
  group=$(getent group "$gid" | cut -d: -f1)
  [[ -n "$group" ]] || fail "$user's group $gid has no name"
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
  if [[ "$first" == true && "$non_interactive" == false ]]; then
    answer=$(ask "Set up rootless containers for Actions runners? [Y/n]")
    [[ "$answer" == [nN]* ]] || containers=yes
  fi
}

# as_session runs a command as the account in its systemd user session, which rootless containers need
as_session() {
  (cd / && runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" PATH="$home/bin:/usr/local/bin:/usr/bin:/bin" \
    XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" "$@")
}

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

# ensure_subids gives the account the subordinate IDs a rootless container maps, 65536 after every range in use
ensure_subids() {
  local file start
  for file in /etc/subuid /etc/subgid; do
    [[ -f "$file" ]] || install -m 0644 /dev/null "$file"
    awk -F: -v u="$user" -v i="$uid" '$1 == u || $1 == i { found = 1 } END { exit !found }' "$file" && continue
    start=$(awk -F: 'BEGIN { m = 100000 } $2 + $3 > m { m = $2 + $3 } END { print m }' "$file")
    if [[ "$file" == /etc/subuid ]]; then
      usermod --add-subuids "$start-$((start + 65535))" "$user"
    else
      usermod --add-subgids "$start-$((start + 65535))" "$user"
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
    # Podman keeps the IDs a namespace started with until it migrates, also after a run cut short
    want=$(awk -F: -v u="$user" -v i="$uid" 'FNR == 1 { done = 0 } !done && ($1 == u || $1 == i) { print $2; done = 1 }' /etc/subuid /etc/subgid | paste -sd ' ')
    have=$(as_session podman unshare cat /proc/self/uid_map /proc/self/gid_map 2>/dev/null | awk '$1 == 1 { print $2 }' | paste -sd ' ') || have=''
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
    jq -n --arg mode "$mode" '{mode: $mode, engine: "podman"}' >"$containers_conf.new"
    chmod 0644 "$containers_conf.new"
    mv "$containers_conf.new" "$containers_conf"
  elif [[ -f "$containers_conf" ]]; then
    rm -f "$containers_conf"
    say "containers are off: runners added on the Actions runners page keep running until deleted there"
  fi
}

preflight() {
  [[ -d /run/systemd/system ]] || fail "this machine doesn't run systemd"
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
  for pkg in ca-certificates curl git iproute2 jq tmux; do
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
  curl -fsS --proto '=https' "${auth[@]}" -H "Accept: application/vnd.github+json" \
    "https://api.github.com/repos/$repo/releases/tags/$version" -o "$work/release-api.json" ||
    fail "can't read release $version (a private repo needs --token-file)"
  jq -e '.draft == false' "$work/release-api.json" >/dev/null || fail "release $version isn't published"
  version=${version#v}
  asset=anorak-$version-linux-$arch
  local name id
  for name in "$asset" release.json SHA256SUMS; do
    id=$(jq -r --arg n "$name" '[.assets[] | select(.name == $n) | .id] | if length == 1 then .[0] else empty end' "$work/release-api.json")
    [[ -n "$id" ]] || fail "release v$version doesn't hold exactly one $name"
    # GitHub redirects to its storage; curl sends the header only to api.github.com
    curl -fsSL --proto '=https' "${auth[@]}" -H "Accept: application/octet-stream" \
      "https://api.github.com/repos/$repo/releases/assets/$id" -o "$work/$name" || fail "can't download $name"
  done
  rm -f "$work/auth"
}

# verify accepts the binary only when SHA256SUMS lists it, and release.json, exactly once each with matching digests,
# and release.json names it with that digest and size for this version
verify() {
  [[ "$asset" == "anorak-$version-linux-$arch" ]] || fail "$asset isn't the binary of $version for $arch"
  if grep -Evq '^[0-9a-f]{64}  [^/ ][^/]*$' "$work/SHA256SUMS"; then fail "SHA256SUMS is malformed"; fi
  if cut -c67- "$work/SHA256SUMS" | sort | uniq -d | grep -q .; then fail "SHA256SUMS lists a file twice"; fi
  local name want got
  for name in "$asset" release.json; do
    want=$(awk -v n="$name" 'substr($0, 67) == n { print substr($0, 1, 64) }' "$work/SHA256SUMS")
    [[ -n "$want" ]] || fail "SHA256SUMS doesn't list $name"
    got=$(sha256sum "$work/$name" | cut -d' ' -f1)
    [[ "$got" == "$want" ]] || fail "$name doesn't match SHA256SUMS"
  done
  digest=$(sha256sum "$work/$asset" | cut -d' ' -f1)
  jq -e --arg v "$version" --arg n "$asset" --arg d "$digest" --argjson s "$(stat -c %s "$work/$asset")" \
    '.version == $v and ([.assets[] | select(.name == $n and .sha256 == $d and .size == $s)] | length == 1)' \
    "$work/release.json" >/dev/null || fail "release.json doesn't describe $asset"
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
  until systemctl is-active -q anorak && curl -fsSk --max-time 5 "$url/api/healthz" -o "$work/health.json" 2>/dev/null; do
    ((SECONDS < deadline)) || return 1
    sleep 2
  done
  pid=$(systemctl show -p MainPID --value anorak)
  [[ "$(sha256sum "/proc/$pid/exe" 2>/dev/null | cut -d' ' -f1)" == "$digest" ]] || return 1
  grep -q '"database:ping"' "$work/health.json" && grep -q '"status": *"pass"' "$work/health.json" || return 1
  [[ "$(curl -fsSk --max-time 5 "$url/api/v1/version")" == "{\"version\":\"$want\"}" ]]
}

install_binary() {
  local target=$libdir/anorak-$version-${digest:0:12}
  install -d -m 0755 "$libdir"
  [[ -x "$target" ]] || install -m 0755 "$work/$asset" "$target"
  ln -sfn "$target" "$bin.new" && mv -T "$bin.new" "$bin"
}

write_config() {
  [[ -f "$conf" ]] && return 0
  local host scheme=http port=$http_port
  if [[ -n "$domain" ]]; then
    [[ -n "$acme_email" ]] || acme_email=$admin_email
    host=$domain scheme=https port=443
  elif [[ -n "$root_url" ]]; then
    host=$(sed -E 's#^[a-z]+://([^/:]+).*#\1#' <<<"$root_url")
  else
    host=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{ for (i = 1; i < NF; i++) if ($i == "src") print $(i + 1) }')
  fi
  [[ -n "$host" ]] || fail "can't tell this machine's address: give --root-url"
  [[ -n "$root_url" ]] || root_url="$scheme://$host$([[ "$port" == 443 || "$port" == 80 ]] || echo ":$port")/"
  local secret_key internal_token jwt lfs_jwt
  secret_key=$(runuser -u "$user" -- "$bin" generate secret SECRET_KEY)
  internal_token=$(runuser -u "$user" -- "$bin" generate secret INTERNAL_TOKEN)
  jwt=$(runuser -u "$user" -- "$bin" generate secret JWT_SECRET)
  lfs_jwt=$(runuser -u "$user" -- "$bin" generate secret JWT_SECRET)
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
    echo "MODE = console"
    echo "LEVEL = info"
    echo "ROOT_PATH = $data/log"
  } >"$conf.new"
  chown "$user:$gid" "$conf.new"
  chmod 0600 "$conf.new"
  mv "$conf.new" "$conf"
}

write_units() {
  local caps=
  if grep -q '^PROTOCOL *= *https' "$conf"; then caps="AmbientCapabilities=CAP_NET_BIND_SERVICE"; fi
  cat >"$units/anorak.service" <<EOF
[Unit]
Description=Anorak
After=network-online.target
Wants=network-online.target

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
# finds from a clean environment, or else the one the engine's official installer puts in ~/.local/bin, which this runs
# as the account when there is none and install is true. One that doesn't run here is left out, and the host runs no
# agents with it. Signing in is the account's, in its terminal with the program: never during install.
find_engine() { # program, name, install, the installer's command
  local program=$1 name=$2 install=$3 installer=$4 path log=$work/$1-install.log
  found='' found_dir=''
  path=$(timeout 30 runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin \
    "$login_shell" -l -c "command -v $program" </dev/null 2>/dev/null | tail -n 1) || path='' # a profile may say more first
  [[ "$path" == /* ]] || path=$home/.local/bin/$program
  if [[ ! -x "$path" && "$install" == true ]]; then
    say "installing $name for $user with its official installer"
    if ! timeout 600 runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin \
      bash -o pipefail -c "$installer" </dev/null >"$log" 2>&1; then
      say "installing $name failed, so agents can't use it yet: $(tail -n 3 "$log" | tr '\n' ' ')"
    fi
  fi
  [[ -x "$path" ]] || return 0
  if ! timeout 60 runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" PATH="$(dirname "$path"):$home/.local/bin:/usr/local/bin:/usr/bin:/bin" \
    "$path" --version </dev/null >/dev/null 2>&1; then
    say "$name at $path doesn't run on this machine, so agents can't use it"
    return 0
  fi
  found=$path found_dir=$(dirname "$path")
}

# install_tea puts tea, Gitea's command line, in /usr/local/bin, where the agents find it: they open pull requests and
# work with issues through it, signed in by their host. Its checksums are pinned here, not fetched beside it.
tea_version=0.16.0
install_tea() {
  local sum
  [[ "$("/usr/local/bin/tea" --version 2>/dev/null)" == *"$tea_version"* ]] && return 0
  case "$arch" in
  amd64) sum=9c142c8a0b31485eea2387031c1c404f12b7141075eb4ffbd7ced49441590636 ;;
  arm64) sum=0e14a036322eeb1fc55e266acafeb8490e523ed99f9232034ae74861e2339879 ;;
  *) return 0 ;;
  esac
  say "installing tea $tea_version"
  if ! curl -fsSL --proto '=https' "https://dl.gitea.com/tea/$tea_version/tea-$tea_version-linux-$arch" -o "$work/tea" ||
    [[ "$(sha256sum "$work/tea" | cut -d' ' -f1)" != "$sum" ]]; then
    say "installing tea failed, so agents can't open pull requests yet"
    return 0
  fi
  install -o root -g root -m 0755 "$work/tea" /usr/local/bin/tea
}

# find_engine_env sets engine_env to where the account keeps Claude Code's and Codex's config when its login shell says
# so, as the shell its terminal runs does, inside tmux, so the agents use the logins it signs in to there. The shell runs
# env, which any shell can, between markers; when they don't come back, the config keeps what it named before.
find_engine_env() {
  local out claude_conf codex_home
  out=$(timeout 30 runuser -u "$user" -- env -i HOME="$home" USER="$user" LOGNAME="$user" SHELL="$login_shell" PATH=/usr/local/bin:/usr/bin:/bin \
    TMUX=/nonexistent/anorak-install,0,0 TMUX_PANE=%0 "$login_shell" -l -i -c 'echo anorak-env-begin; env; echo anorak-env-end' </dev/null 2>/dev/null) || true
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
  claude_conf=$(sed -n 's/^CLAUDE_CONFIG_DIR=//p' <<<"$out" | tail -n 1)
  codex_home=$(sed -n 's/^CODEX_HOME=//p' <<<"$out" | tail -n 1)
  if [[ "$claude_conf" == /* ]]; then claude_conf=$(realpath -ms -- "$claude_conf"); else claude_conf=''; fi
  if [[ "$codex_home" == /* ]]; then codex_home=$(realpath -ms -- "$codex_home"); else codex_home=''; fi
  engine_env=$(jq -cn --arg c "$claude_conf" --arg x "$codex_home" \
    '(if $c == "" then {} else {CLAUDE_CONFIG_DIR: $c} end) + (if $x == "" then {} else {CODEX_HOME: $x} end)')
}

# check_codex_sandbox runs a command in Codex's read-only sandbox as the account, with the environment its turns get,
# and warns when the sandbox can't start: a build turn then asks before every command, and a planning turn runs none.
check_codex_sandbox() {
  local path=$1 dir out env_args
  [[ -n "$codex" ]] || return 0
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
  before=$({ cat "$sandbox_conf" "$units/anorak-agent-host.service" 2>/dev/null || true; } | sha256sum) # none on a first install
  install -d -o "$user" -g "$gid" -m 0700 "$hostdir"
  if [[ ! -f "$hostdir/runner.json" ]]; then
    uuid=$(cat /proc/sys/kernel/random/uuid)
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
  find_engine_env
  install_tea
  path=$home/.local/bin:/usr/local/bin:/usr/bin:/bin
  for dir in "$codex_dir" "$claude_dir"; do
    if [[ -n "$dir" && ":$path:" != *":$dir:"* ]]; then path=$dir:$path; fi
  done
  check_codex_sandbox "$path"
  jq -n --arg owner "$owner_id" --arg user "$user" --arg path "$path" --arg tmux "$tmux" --arg claude "$claude" --arg codex "$codex" \
    --argjson env "$engine_env" '{mode: "account", users: {($owner): $user}, path: $path, tmux: $tmux,
      engines: ((if $claude == "" then {} else {claude: $claude} end) + (if $codex == "" then {} else {codex: $codex} end))}
      + (if $env == {} then {} else {engine_env: $env} end)' >"$sandbox_conf.new"
  chown root:root "$sandbox_conf.new"
  chmod 0644 "$sandbox_conf.new"
  mv "$sandbox_conf.new" "$sandbox_conf"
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
Restart=always
RestartSec=5
TimeoutStopSec=60
Environment=USER=$user HOME=$home

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable -q anorak-agent-host.service
  # a host reads its config when it starts, so one that changed, such as a Claude Code found since, needs a restart
  if [[ "$(cat "$sandbox_conf" "$units/anorak-agent-host.service" | sha256sum)" != "$before" ]]; then host_changed=true; fi
}

# start_host (re)starts the built-in host and checks it keeps running
start_host() {
  systemctl restart anorak-agent-host
  sleep 3
  systemctl is-active -q anorak-agent-host || fail "the built-in agent host doesn't run: journalctl -u anorak-agent-host"
}

ensure_dirs() {
  install -d -o "$user" -g "$gid" -m 0700 "$data" "$data/data" "$data/repos" "$data/log" "$data/home"
  install -d -o root -g root -m 0755 "$etc"
  install -d -o root -g root -m 0700 "$backups" "$backups/upgrades" "$backups/failed"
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
  local kind=data paths=(etc/anorak var/lib/anorak/data) current
  current=$(readlink -f "$bin")
  if [[ -d "$hostdir" ]]; then paths+=("${hostdir#/}"); fi
  if [[ "$full_backup" == true ]]; then
    kind=full paths=(etc/anorak var/lib/anorak)
    if [[ -d "$home/.anorak" ]]; then paths+=("${home#/}/.anorak"); fi # the agents' folders, never the whole home
  fi
  paths+=("${current#/}")
  snapshot=$backups/upgrades/$(date -u +%Y%m%dT%H%M%SZ)-$(state_get version)-$kind.tar.gz
  if ! tar -C / -czf "$snapshot.part" "${paths[@]}" || ! tar -tzf "$snapshot.part" >/dev/null; then
    rm -f "$snapshot.part"
    snapshot=''
    return 1
  fi
  chmod 0600 "$snapshot.part"
  mv "$snapshot.part" "$snapshot"
}

rotate() {
  local dir=$1 keep=$2
  find "$dir" -mindepth 1 -maxdepth 1 -printf '%T@ %p\n' | sort -rn | tail -n +$((keep + 1)) | cut -d' ' -f2- | xargs -r rm -rf --
}

recovery_hint() {
  echo "anorak install: Anorak is stopped. Put back the state from before this upgrade with:" >&2
  if [[ -f "$0" ]]; then
    echo "  sudo bash $0 --restore $1" >&2
  else # piped, so there's no script to run again
    echo "  wget -qO- https://anorak.sh/install | sudo bash -s -- --restore $1" >&2
  fi
}

fresh_install() {
  say "installing Anorak $version"
  outcome='failed-after-change'
  # who it runs as first, so a run cut short carries on as the same account, as a first install still
  install -d -o root -g root -m 0755 "$etc"
  state_set "user=$user" "uid=$uid" "phase=installing" "mode=$mode" "containers=$containers" "engine=$engine" "engine_socket=$engine_socket"
  ensure_dirs
  install_binary
  write_config
  as_user migrate
  ensure_admin
  # upgrades keep what the admin chose
  as_user admin agents owner --username "$admin_user"
  as_user admin agents enable
  write_units
  systemctl start anorak
  healthy "$version" "$digest" || fail "Anorak doesn't answer healthy: journalctl -u anorak"
  setup_host
  start_host
  state_set "version=$version" "digest=$digest" "binary=$(readlink -f "$bin")" "phase=installed"
  outcome=fresh
  say "fresh install done: $(sed -n 's/^ROOT_URL *= *//p' "$conf")"
}

upgrade() {
  local installed was_healthy=false
  installed=$(state_get version)
  ensure_dirs
  write_units
  if [[ "$(state_get digest)" == "$digest" ]]; then
    systemctl is-active -q anorak || systemctl start anorak
    healthy "$version" "$digest" || fail "Anorak $version doesn't answer healthy: journalctl -u anorak"
    ensure_admin
    setup_host
    if [[ "$host_changed" == true ]] || ! systemctl is-active -q anorak-agent-host; then start_host; fi
    outcome=unchanged
    say "Anorak $version is installed already"
    return
  fi
  if [[ "$allow_restart" == false ]]; then
    [[ "$(ask "Restart Anorak $installed to upgrade it to $version? [y/N]")" == [yY]* ]] || fail "not upgraded"
  fi
  say "upgrading Anorak $installed to $version"
  healthy "$installed" "$(state_get digest)" && was_healthy=true
  local host_ran=false
  if systemctl is-active -q anorak-agent-host; then host_ran=true; fi
  systemctl stop anorak-agent-host 2>/dev/null || true
  systemctl stop anorak # its git over SSH runs inside it, so its graceful stop lets those finish first
  if ! backup; then
    systemctl start anorak
    if [[ "$host_ran" == true ]]; then systemctl start anorak-agent-host || true; fi
    fail "backing up failed, so nothing changed: Anorak $installed runs again"
  fi
  outcome='failed-after-change'
  if [[ "$was_healthy" == true ]]; then state_set "last_good_backup=$snapshot"; fi
  state_set "previous_binary=$(readlink -f "$bin")"
  rotate "$backups/upgrades" 3
  install_binary
  if ! as_user migrate; then
    recovery_hint "$snapshot"
    fail "migrating the database to $version failed"
  fi
  systemctl start anorak
  if ! healthy "$version" "$digest"; then
    systemctl stop anorak
    recovery_hint "$snapshot"
    fail "Anorak $version doesn't answer healthy: journalctl -u anorak"
  fi
  ensure_admin
  setup_host
  start_host
  state_set "version=$version" "digest=$digest" "binary=$(readlink -f "$bin")"
  find "$libdir" -mindepth 1 -maxdepth 1 -name 'anorak-*' ! -path "$(readlink -f "$bin")" ! -path "$(state_get previous_binary)" -exec rm -f -- {} +
  outcome=upgraded
  say "upgraded to $version"
}

# restore_backup puts back a backup an upgrade took. It first checks the backup holds the install state and that the
# binary it names is in it or still here; then what is there now moves to $backups/failed, the backup's files come
# back (all of /var/lib/anorak for a full backup, its data folder otherwise), and that binary runs again.
restore_backup() {
  local file=$restore kind failed binary was
  [[ "$file" == last ]] && file=$(state_get last_good_backup)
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
  if [[ -z "$binary" ]] || { ! grep -qxF "${binary#/}" "$work/listing" && [[ ! -x "$binary" ]]; }; then
    fail "the binary $file ran with is in neither the backup nor $libdir"
  fi
  systemctl stop anorak-agent-host 2>/dev/null || true
  systemctl stop anorak 2>/dev/null || true
  outcome='failed-after-change'
  failed=$backups/failed/$(date -u +%Y%m%dT%H%M%SZ)
  install -d -m 0700 "$failed"
  if [[ -d "$etc" ]]; then mv "$etc" "$failed/etc"; fi
  if [[ "$kind" == full && -d "$data" ]]; then
    mv "$data" "$failed/data"
  else
    if [[ -d "$data/data" ]]; then mv "$data/data" "$failed/data-data"; fi
    if [[ -d "$hostdir" ]]; then mv "$hostdir" "$failed/agent-host"; fi
  fi
  # a full backup holds the agents' folders of the account it ran as, which come back as they were
  local account_home
  account_home=$(sed -n 's/^user=//p' "$work/etc/anorak/install.state" | tail -n 1 | xargs -r getent passwd | cut -d: -f6)
  if [[ "$kind" == full && -n "$account_home" && -d "$account_home/.anorak" ]] && grep -qx "${account_home#/}/.anorak/" "$work/listing"; then
    mv "$account_home/.anorak" "$failed/home-anorak"
  fi
  tar -C / -xzf "$file"
  ln -sfn "$binary" "$bin.new" && mv -T "$bin.new" "$bin"
  rotate "$backups/failed" 2
  systemctl start anorak
  healthy "$was" "$(sha256sum "$binary" | cut -d' ' -f1)" || fail "the restored Anorak $was doesn't answer healthy: journalctl -u anorak"
  if [[ -f "$units/anorak-agent-host.service" ]]; then start_host; fi
  outcome=restored
  say "restored Anorak $was from $file; what was there is in $failed"
}

# main runs only once the whole script is read, so a piped script can't lose its rest to a command reading
# stdin, and a cut-off download runs nothing
main() {
  preflight
  install -d -m 0755 "$(dirname "$lock")"
  exec 9>>"$lock"
  flock -w 1800 9 || fail "another install or the nightly dump holds $lock"
  if [[ -n "$restore" ]]; then
    restore_backup
    exit 0
  fi
  if legacy; then
    [[ "$reset_legacy" == true ]] || fail "this install is from before, its server running as the git account: run the script again with --reset-legacy, which moves it aside to $backups and installs afresh as your account"
  fi
  resolve_user
  chown "$user:$gid" "$lock"
  stage
  verify
  first=false
  if legacy || [[ ! -f "$state" || "$(state_get phase)" == installing ]]; then first=true; fi
  if [[ "$first" == true ]]; then fresh_inputs; fi
  containers_inputs "$first"
  if [[ "$containers" == yes ]]; then setup_containers; fi
  # a first install saves them with its first state, as a state without an account reads as an install from before
  if [[ "$first" == false ]]; then state_set "mode=$mode" "containers=$containers" "engine=$engine" "engine_socket=$engine_socket"; fi
  if legacy; then reset_legacy_install; fi
  if [[ "$first" == true ]]; then fresh_install; else upgrade; fi
  write_containers_conf
}

main
