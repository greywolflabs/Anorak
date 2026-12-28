#!/usr/bin/env bash
# The upgrade helper (docs/anorak/install.md, The upgrade helper). Root runs it, through the unit the install script sets
# up, when the server asks for an upgrade, and it does one thing: upgrade to production's newest published release with
# that release's install.sh, putting the old version back when the upgrade fails after it changed something. The request
# is an empty file named upgrade-v<version> in a folder the account owns: the helper reads its name, never what is in it.
# Bash 3.2 and BSD tools on macOS, as the install script.
set -euo pipefail

base=/var/lib/anorak-upgrade # root's; not in /var/lib/anorak, which the account owns
requests=$base/requests      # the account's: the server puts requests here
status=$base/status          # root's, which the account reads: steps, result, refused, log
work=$base/work              # root's only: the last run's install.sh and output
proxy_file=$base/proxy       # root's only, optional: the proxy for GitHub, which the install script writes from --proxy
hold=$base/hold              # root's: an upgrade that may have left Anorak down; nothing runs until root removes it
lock=$base/lock
last_start=$base/last-start
state=/etc/anorak/install.state
repo=greywolflabs/Anorak
api=https://api.github.com
root_uid=0
tls=() # curl's TLS options: the system's CAs
wait_between=$((10 * 60)) # seconds from one upgrade's start to the next
list_keep=60              # seconds the release list is used again
log_max=$((64 * 1024))
output_max=$((16 * 1024 * 1024)) # of the install script's output kept in work
most_requests=64
pause=10 # seconds a run that leaves requests waits before it ends, as whatever starts it starts it again for them
helper_log_max=$((1024 * 1024)) # launchd's file of the helper's output on macOS
# build/release's ParseTag: the tags releases have
tag_re='^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,8}))?$'

macos=false user='' uid='' installed='' newest='' tags='' listed='' read_now=false running='' started='' upgraded=false
proxy_args=() proxy_env=()

now() { date +%s; }

# as_account runs a command as the account, so what it does in the account's folder it does with the account's rights
as_account() {
  if [[ "$macos" == true ]]; then sudo -u "$user" -- "$@"; else runuser -u "$user" -- "$@"; fi
}

note() {
  echo "anorak upgrade helper: $*" >&2
  if [[ -n "$running" ]]; then echo "anorak upgrade helper: $*" >>"$work/install.log"; fi
}

die() {
  note "$*"
  settle
  exit 1
}

# fixed_env sets the PATH and leaves out every proxy, curl and TLS setting of the environment the helper was started in
fixed_env() {
  PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin # sudo's secure_path, as the install script runs
  HOME=/root
  if [[ "$(uname -s)" == Darwin ]]; then
    macos=true HOME=/var/root
    PATH=/opt/homebrew/bin:$PATH # jq and flock, from Homebrew, as the install script has them
  fi
  unset -v http_proxy https_proxy all_proxy no_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY \
    CURL_HOME CURL_CA_BUNDLE SSL_CERT_FILE SSL_CERT_DIR
  export PATH HOME LC_ALL=C
  umask 022
}

# settle ends a run that leaves entries in the request folder after a pause: the path unit or launchd starts the helper
# again while the folder isn't empty, so a request the account can't have removed, or another run's, never makes it spin
settle() {
  if [[ -n "$(find "$requests" -mindepth 1 -maxdepth 1 -print 2>/dev/null | head -n 1)" ]]; then sleep "$pause"; fi
}

# owned passes for one entry, never followed when it is a link, of that type and owner, writable by nobody else; find
# runs only after fixed_env, so it is the system's
owned() { # path, type (f or d), uid, [more find tests]
  local path=$1 type=$2 owner=$3
  shift 3
  [[ -n "$(find "$path" -maxdepth 0 -type "$type" -user "$owner" ! -perm -0020 ! -perm -0002 "$@" 2>/dev/null)" ]]
}

state_get() { sed -n "s/^$1=//p" "$state" | tail -n 1; }

sha256() {
  if [[ "$macos" == true ]]; then shasum -a 256 "$1"; else sha256sum "$1"; fi | cut -d' ' -f1
}

# put replaces a status file at once, from stdin
put() {
  local tmp
  tmp=$(mktemp "$status/.new.XXXXXX")
  cat >"$tmp"
  chmod 0644 "$tmp"
  mv -f "$tmp" "$status/$1"
}

step() {
  printf '%s %s\n' "$(now)" "$1" >>"$status/steps"
  write_log
}

# refuse adds a line to refused, which keeps the last 20
refuse() { # reason, [the asked tag], [newest], [retry_after]
  local tag=${2:-} newest=${3:-}
  note "refused ${tag:-a request}: $1"
  {
    tail -n 19 "$status/refused" 2>/dev/null || true
    printf 'at=%s reason=%s version=%s newest=%s retry_after=%s\n' "$(now)" "$1" "${tag#v}" "${newest#v}" "${4:-}"
  } | put refused
}

# newer passes when release version a is newer than b, both without v, as promote.sh's sort -V orders release tags
newer() {
  local a b i
  read -r -a a <<<"$(vkey "$1")"
  read -r -a b <<<"$(vkey "$2")"
  for i in 0 1 2 3 4; do
    if ((a[i] != b[i])); then
      ((a[i] > b[i]))
      return
    fi
  done
  return 1
}

# vkey prints major, minor, patch, the pre-release's rank (alpha 1, beta 2, rc 3, none 4) and its number
vkey() {
  [[ "$1" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)(-(alpha|beta|rc)\.([0-9]+))?$ ]] || {
    echo "0 0 0 0 0"
    return
  }
  local rank=4 n=0
  case "${BASH_REMATCH[5]}" in
  alpha) rank=1 ;;
  beta) rank=2 ;;
  rc) rank=3 ;;
  esac
  if [[ -n "${BASH_REMATCH[6]}" ]]; then n=$((10#${BASH_REMATCH[6]})); fi
  echo "$((10#${BASH_REMATCH[1]})) $((10#${BASH_REMATCH[2]})) $((10#${BASH_REMATCH[3]})) $rank $n"
}

# fetch downloads url into file, failing past max bytes, which head stops writing at whatever curl's version, or secs
# seconds
fetch() { # url, file, max, secs, curl options...
  local url=$1 out=$2 max=$3 secs=$4 size
  shift 4
  rm -f "$out"
  curl -q -fsS --proto '=https' --proto-redir '=https' --max-redirs 5 --connect-timeout 15 --max-time "$secs" \
    --max-filesize "$max" -A anorak-upgrade-helper ${tls[@]+"${tls[@]}"} ${proxy_args[@]+"${proxy_args[@]}"} "$@" "$url" |
    head -c $((max + 1)) >"$out" || return 1
  size=$(wc -c <"$out")
  ((size <= max))
}

# list_releases reads every page of the repository's releases, or with "cached" uses the list read less than a minute
# ago, which only ever refuses: an upgrade starts on a list read for it. It picks
# the newest as promote.sh's latest does: the highest stable release or, before there is one, the highest pre-release
list_releases() {
  local page=1 n at stable t
  at=$(cat "$work/list/at" 2>/dev/null || true)
  if [[ "${1:-}" != cached || ! "$at" =~ ^[0-9]{1,12}$ ]] || (($(now) >= at + list_keep || $(now) < at)); then
    rm -rf "$work/list"
    mkdir -m 0700 "$work/list"
    while :; do
      fetch "$api/repos/$repo/releases?per_page=100&page=$page" "$work/list/$page.json" $((8 * 1024 * 1024)) 30 \
        -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' || return 1
      n=$(jq 'if type == "array" then length else error("not a list") end' "$work/list/$page.json") || return 1
      ((n == 100)) || break
      ((page < 20)) || return 1 # more releases than it reads: never pick from part of them
      page=$((page + 1))
    done
    now >"$work/list/at"
    read_now=true
  fi
  tags=$(jq -rs --arg re "$tag_re" '[.[][] | select(.draft == false) | .tag_name | strings | select(test($re))] | unique | .[]' \
    "$work/list"/*.json) || return 1
  stable=$(grep -v -- - <<<"$tags" || true)
  newest=''
  for t in ${stable:-$tags}; do
    if [[ -z "$newest" ]] || newer "${t#v}" "${newest#v}"; then newest=$t; fi
  done
  [[ -n "$newest" ]]
}

# asset_id prints the id of the newest release's one asset of that name
asset_id() {
  jq -rs --arg t "$newest" --arg n "$1" '[.[][] | select(.draft == false and .tag_name == $t) | .assets[] |
    select(.name == $n) | .id] | unique | if length == 1 and (.[0] | type) == "number" then .[0] else empty end' "$work/list"/*.json
}

# take_requests prints the release tags the request folder's plain files name, at most 64 a run, and removes them as the
# account: a link, a pipe or any other entry with rm -f, which unlinks it, a folder with rm -rf. Other names are refused
# without being written anywhere
take_requests() {
  local path name tag n=0 files=() folders=() asked=()
  while IFS= read -r -d '' path; do
    ((n++ < most_requests)) || break
    name=${path##*/}
    if [[ -n "$(find "$path" -maxdepth 0 -type d 2>/dev/null)" ]]; then
      folders+=("$path")
    else
      files+=("$path")
    fi
    if [[ "$name" == upgrade-v* && "${name#upgrade-}" =~ $tag_re ]] && owned "$path" f "$uid" -links 1; then
      asked+=("${name#upgrade-}")
    else
      refuse not-a-request
    fi
  done < <(find "$requests" -mindepth 1 -maxdepth 1 -print0)
  if ((${#files[@]} > 0)); then printf '%s\0' "${files[@]}" | as_account xargs -0 rm -f -- || note "can't remove a request"; fi
  if ((${#folders[@]} > 0)); then printf '%s\0' "${folders[@]}" | as_account xargs -0 rm -rf -- || note "can't remove a folder"; fi
  for tag in ${asked[@]+"${asked[@]}"}; do
    if [[ -e "$requests/upgrade-$tag" || -L "$requests/upgrade-$tag" ]]; then
      refuse not-removed "$tag" # else the watcher would start the helper on it again and again
    else
      echo "$tag"
    fi
  done | sort
}

result() { # outcome, reason, snapshot, error, restore error
  printf 'id=%s\nversion=%s\nfrom=%s\noutcome=%s\nreason=%s\nsnapshot=%s\nerror=%s\nrestore_error=%s\nstarted=%s\nfinished=%s\n' \
    "$started" "${running#v}" "$installed" "$1" "${2:-}" "${3:-}" "${4:-}" "${5:-}" "$started" \
    "$(if [[ "$1" != running ]]; then now; fi)" | put result
}

# outcome_of reads a result file of the install script, which root wrote
outcome_of() { # file, key
  local v=''
  if [[ -f "$1" ]]; then v=$(sed -n "s/^$2=//p" "$1" | tail -n 1); fi
  case "$2" in
  outcome) [[ "$v" =~ ^[a-z-]{1,32}$ ]] || v='' ;;
  snapshot) [[ "$v" =~ ^/[A-Za-z0-9._/-]{1,255}$ && "$v" != *..* ]] || v='' ;;
  esac
  echo "$v"
}

# last_error is the install script's last line of its own since the mark, cut to one short printable line
last_error() {
  { tail -n "+$1" "$work/install.log" | grep '^anorak install: ' || true; } | tail -n 1 | sed 's/^anorak install: //' |
    tr -cd '[:print:]' | cut -c 1-300
}

# run_install runs the downloaded install script with a fixed environment, keeping the last 16 MiB of its output,
# where its error is
run_install() {
  env -i PATH="$PATH" HOME="$HOME" LC_ALL=C ${proxy_env[@]+"${proxy_env[@]}"} /bin/bash "$work/install.sh" "$@" 2>&1 |
    tail -c "$output_max" >>"$work/install.log" || true
}

write_log() {
  [[ -f "$work/install.log" ]] || return 0
  if (($(wc -c <"$work/install.log") > log_max)); then
    tail -c "$log_max" "$work/install.log" | tail -n +2 | put log # from the first whole line
  else
    put log <"$work/install.log"
  fi
}

# finish writes the run's result; an outcome that may have left Anorak down holds every later upgrade
finish() { # outcome, reason, snapshot, error, restore error
  case "$1" in
  restore-failed | interrupted | unknown) # before the result, so a stop in between still holds
    echo "$1" >"$hold"
    note "upgrades wait until the install script leaves Anorak running again, or root removes $hold"
    ;;
  esac
  result "$@"
  step finished
  running=''
}

upgrade() {
  local tag=$1 id want outcome snapshot error mark
  running=$tag started=$(now) upgraded=true
  echo "$started" >"$last_start"
  rm -f "$work/install.sh" "$work/SHA256SUMS" "$work/install.result" "$work/restore.result"
  : >"$work/install.log"
  result running # first: a run that finds it says the upgrade was cut short
  printf '%s accepted\n' "$started" | put steps
  note "upgrading Anorak $installed to ${tag#v}"
  for want in install.sh SHA256SUMS; do
    id=$(asset_id "$want")
    if [[ -z "$id" ]] || ! fetch "$api/repos/$repo/releases/assets/$id" "$work/$want" \
      "$(if [[ "$want" == install.sh ]]; then echo $((2 * 1024 * 1024)); else echo $((64 * 1024)); fi)" 120 \
      -L -H 'Accept: application/octet-stream'; then
      note "can't download $want of $tag"
      finish failed-before-change download
      return
    fi
  done
  want=$(awk -v n=install.sh 'substr($0, 67) == n { print substr($0, 1, 64) }' "$work/SHA256SUMS")
  if [[ ! "$want" =~ ^[0-9a-f]{64}$ || "$(sha256 "$work/install.sh")" != "$want" ]] ||
    ! grep -qxF "release_tag='$tag'" "$work/install.sh"; then
    note "$tag's install.sh doesn't match its SHA256SUMS, so it didn't run"
    finish failed-before-change checksum
    return
  fi
  step downloaded
  step upgrading
  local progress=()
  if grep -qF -- '--progress-file)' "$work/install.sh"; then progress=(--progress-file "$status/steps"); fi # its milestones
  run_install --non-interactive --allow-restart --result-file "$work/install.result" ${progress[@]+"${progress[@]}"}
  outcome=$(outcome_of "$work/install.result" outcome)
  snapshot=$(outcome_of "$work/install.result" snapshot)
  error=$(last_error 1)
  case "$outcome" in
  failed-after-change) ;;
  failed-before-change)
    finish failed-before-change install "" "$error"
    return
    ;;
  upgraded | unchanged | switched)
    finish "$outcome" "" "$snapshot"
    return
    ;;
  *) # cut short, or an answer it never gives an upgrade: what it changed isn't known
    note "the install script ended without saying how the upgrade went; see its output above"
    finish unknown install "$snapshot" "$error"
    return
    ;;
  esac
  if [[ -z "$snapshot" ]]; then
    note "the upgrade failed after it changed Anorak and named no backup to put back"
    finish restore-failed install "" "$error"
    return
  fi
  step restoring
  note "the upgrade failed after it changed Anorak: putting back $snapshot"
  mark=$(($(wc -l <"$work/install.log") + 1))
  run_install --non-interactive --restore "$snapshot" --result-file "$work/restore.result"
  if [[ "$(outcome_of "$work/restore.result" outcome)" == restored ]]; then
    note "put back Anorak $installed"
    finish restored install "$snapshot" "$error"
  else
    note "putting the backup back failed too, so Anorak is stopped. Put it back by hand, which lets upgrades run again:"
    note "  sudo bash $work/install.sh --restore $snapshot"
    finish restore-failed install "$snapshot" "$error" "$(last_error "$mark")"
  fi
}

handle() {
  local tag=$1 last
  if [[ -e "$hold" ]]; then
    refuse held "$tag"
    return
  fi
  if ! newer "${tag#v}" "$installed"; then
    refuse not-newer "$tag"
    return
  fi
  last=$(cat "$last_start" 2>/dev/null || true)
  [[ "$last" =~ ^[0-9]{1,12}$ ]] || last=0
  if (($(now) < last + wait_between)); then
    refuse too-soon "$tag" "" $((last + wait_between))
    return
  fi
  if [[ -z "$listed" ]]; then
    if list_releases cached; then listed=ok; else listed=failed; fi
  fi
  if [[ "$listed" == ok && "$tag" == "$newest" && "$read_now" == false ]]; then # it would start: never on an older list
    if list_releases; then listed=fresh; else listed=failed; fi
  fi
  if [[ "$listed" == failed ]]; then
    refuse check-failed "$tag"
  elif ! grep -qxF -- "$tag" <<<"$tags"; then
    refuse not-published "$tag" "$newest"
  elif [[ "$tag" != "$newest" ]]; then
    refuse not-newest "$tag" "$newest"
  else
    upgrade "$tag"
  fi
}

read_state() {
  owned "$state" f "$root_uid" || die "$state isn't a file only root writes to"
  user=$(state_get user) uid=$(state_get uid) installed=$(state_get version)
  [[ "$user" =~ ^[a-z_][a-z0-9_.-]{0,31}$ && "$uid" =~ ^[1-9][0-9]{0,9}$ ]] || die "$state names no account"
  [[ "$installed" =~ ^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}(-(alpha|beta|rc)\.[0-9]{1,9})?$ ]] ||
    die "$state names no installed release"
}

on_exit() {
  if [[ -n "$running" ]]; then finish interrupted helper; fi # an error of the helper's own, mid-upgrade
}

main() {
  fixed_env
  ((EUID == root_uid)) || die "run it as root"
  local d tag _ proxy
  for d in "$base" "$status" "$work"; do owned "$d" d "$root_uid" || die "$d isn't a folder only root writes to"; done
  read_state
  if [[ -e "$proxy_file" || -L "$proxy_file" ]]; then
    owned "$proxy_file" f "$root_uid" ! -perm -0040 ! -perm -0004 || die "$proxy_file isn't a file only root reads"
    proxy=$(head -n 1 "$proxy_file")
    [[ "$proxy" =~ ^(https?|socks5h?)://[^[:space:]]+$ ]] || die "$proxy_file doesn't hold a proxy URL"
    export https_proxy=$proxy # curl's, in its environment, which only root reads, not in its arguments, which all do
    proxy_args=()
    proxy_env=(http_proxy="$proxy" https_proxy="$proxy" HTTP_PROXY="$proxy" HTTPS_PROXY="$proxy")
  else
    proxy_args=(--noproxy '*')
  fi
  if [[ "$macos" == true && -f "$work/helper.log" ]] && (($(wc -c <"$work/helper.log") > helper_log_max)); then
    : >"$work/helper.log" # launchd keeps it open for appending
  fi
  # one run at a time: another finds the lock taken and leaves the requests to it, which looks again when it's done
  exec 9>>"$lock"
  if ! flock -n 9; then
    settle
    return 0
  fi
  trap on_exit EXIT
  if [[ "$(sed -n 's/^outcome=//p' "$status/result" 2>/dev/null)" == running ]]; then # the machine stopped mid-upgrade
    echo interrupted >"$hold"
    sed -e 's/^outcome=running$/outcome=interrupted/' -e "s/^finished=.*/finished=$(now)/" "$status/result" | put result
    step finished
  fi
  if ! owned "$requests" d "$uid"; then
    refuse request-folder-unsafe
    settle
    return 0
  fi
  for _ in 1 2; do # the second pass answers requests that came during an upgrade
    upgraded=false listed='' read_now=false # an upgrade takes minutes: the list from before it is old
    for tag in $(take_requests); do handle "$tag"; done
    [[ "$upgraded" == true ]] || break
    read_state
  done
  settle
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  # whatever started it, it runs with an empty environment and no startup files
  if [[ "${ANORAK_UPGRADE_HELPER:-}" != clean ]]; then exec /usr/bin/env -i ANORAK_UPGRADE_HELPER=clean /bin/bash --noprofile --norc "$0"; fi
  main
fi
