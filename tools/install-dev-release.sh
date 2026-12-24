#!/usr/bin/env bash
# Installs, or upgrades to, the newest release of this development repository, pre-releases included, so it can be
# tried on a test machine before it's promoted to production (docs/anorak/release-checks.md). It runs that release's own
# install.sh with --version and the token, and passes every other option on to it. Linux, WSL2 and macOS (bash 3.2).
#
#   bash install-dev-release.sh [--token-file FILE] [install.sh options, like --mode multi or --non-interactive]
#
# The token reads this private repository: --token-file, else GH_TOKEN or GITHUB_TOKEN, else gh's own sign-in.
set -euo pipefail

repo=greywolflabs/Anorak
api=https://api.github.com/repos/$repo

say() { echo "anorak dev release: $*"; }
fail() {
  echo "anorak dev release: $*" >&2
  exit 1
}

token_file='' pass=()
while (($#)); do
  case $1 in
  --token-file) token_file=${2:?--token-file needs a file}; shift 2 ;;
  --version | --local-binary) fail "$1 isn't for this script, which installs the newest release: for another, run its own install.sh" ;;
  -h | --help) sed -n '2,8s/^# \{0,1\}//p' "$0"; exit 0 ;;
  *) pass+=("$1"); shift ;;
  esac
done

missing='' # a string: bash 3.2 counts an empty array as unset under set -u
for tool in curl jq; do command -v "$tool" >/dev/null || missing+=" $tool"; done
if [[ -n "$missing" ]]; then
  command -v apt-get >/dev/null || fail "needs$missing: brew install$missing"
  say "installing$missing"
  # shellcheck disable=SC2086 # the tool names split on purpose
  sudo apt-get update -qq || fail "apt-get update failed"
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $missing >/dev/null || fail "can't install$missing"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/anorak-dev-release.XXXXXX")
trap 'rm -rf "$work"' EXIT
(umask 077 && touch "$work/token")
if [[ -n "$token_file" ]]; then
  tr -d '[:space:]' <"$token_file" >"$work/token"
elif [[ -n "${GH_TOKEN:-${GITHUB_TOKEN:-}}" ]]; then
  printf '%s' "${GH_TOKEN:-$GITHUB_TOKEN}" >"$work/token"
elif command -v gh >/dev/null && gh auth token >"$work/token" 2>/dev/null; then
  :
fi
[[ -s "$work/token" ]] || fail "needs a token that reads $repo: --token-file FILE, GH_TOKEN, or gh auth login"
printf 'Authorization: Bearer %s\n' "$(cat "$work/token")" >"$work/auth" # in a header file, never on a command line

gh_api() { # path, accept header, output file
  curl -fsSL --proto '=https' -H @"$work/auth" -H "Accept: $2" "$api/$1" -o "$3"
}

# every page, as GitHub lists releases newest first by creation, not by version
page=0
while :; do
  page=$((page + 1))
  gh_api "releases?per_page=100&page=$page" application/vnd.github+json "$work/page-$page.json" ||
    fail "can't list $repo's releases: does the token read the repository?"
  (($(jq length "$work/page-$page.json") == 100)) || break
done
# the highest version, a stable release above its own pre-releases, as releases.md orders them
jq -cs 'add | [.[] | select(.draft == false and (.tag_name | test("^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\\.(0|[1-9][0-9]*))?$")))]
  | max_by(.tag_name | ltrimstr("v") | split("-") as [$core, $pre]
      | ($core | split(".") | map(tonumber))
      + (if $pre then ($pre | split(".") as [$kind, $n] | [{alpha: 0, beta: 1, rc: 2}[$kind], ($n | tonumber)]) else [3, 0] end))
  // empty' "$work"/page-*.json >"$work/release.json"
[[ -s "$work/release.json" ]] || fail "$repo has no published release"

tag=$(jq -r .tag_name "$work/release.json")
kind=$(jq -r 'if .prerelease then "pre-release" else "release" end' "$work/release.json")
say "newest is $tag, a $kind published $(jq -r '.published_at[:10]' "$work/release.json"): $(jq -r .html_url "$work/release.json")"
id=$(jq -r '[.assets[] | select(.name == "install.sh") | .id] | if length == 1 then .[0] else empty end' "$work/release.json")
[[ -n "$id" ]] || fail "$tag doesn't hold exactly one install.sh"
gh_api "releases/assets/$id" application/octet-stream "$work/install.sh" || fail "can't download $tag's install.sh"

as_root=()
((EUID == 0)) || as_root=(sudo)
# not exec, so the trap removes the token once the install is done
${as_root[@]+"${as_root[@]}"} bash "$work/install.sh" --version "$tag" --token-file "$work/token" ${pass[@]+"${pass[@]}"}
