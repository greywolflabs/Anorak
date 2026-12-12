#!/bin/bash
# Publishes a release's assets (docs/anorak/releases.md) to the tag's GitHub release: a draft first, holding exactly
# the assets in DIR, downloaded again and checked against its SHA256SUMS, and only then published. A draft is never
# seen by an install, so a draft from an earlier try gets this try's assets; a published release is never changed, and
# running again only checks that it is complete. Whoever started this attempt (ACTOR) must be an admin, also when only
# this job runs again. Needs GH_TOKEN with contents: write, ACTOR and GITHUB_REPOSITORY, and Go for the checksums.
#
#   tools/release-publish.sh v1.2.3 1.2.3 false dist/anorak
set -euo pipefail

tag=$1
version=$2
prerelease=$3
dir=$4
repo=${GITHUB_REPOSITORY:?}
actor=${ACTOR:?}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() {
  echo "::error::$*" >&2
  exit 1
}

# names lists the files in a directory, one per line, sorted
names() {
  (cd "$1" && printf '%s\n' *)
}

permission=$(gh api "repos/$repo/collaborators/$actor/permission" --jq .permission) || fail "can't read $actor's permission"
[[ "$permission" == admin ]] || fail "only an admin releases, and $actor is $permission"

# verify checks a directory holds exactly SHA256SUMS and the files it lists, once each, matching, and that release.json
# describes its binaries
verify() {
  go run build/anorak-release.go -verify "$1"
}

expected=$(names "$dir")
verify "$dir" || fail "$dir doesn't match its SHA256SUMS"

# check_release downloads the release's assets and checks they are exactly the expected ones, matching SHA256SUMS
check_release() {
  rm -rf "$work/check"
  gh release download "$tag" --repo "$repo" --dir "$work/check" || fail "can't download $tag's assets"
  local got
  got=$(names "$work/check")
  [[ "$got" == "$expected" ]] || fail "$tag holds ${got//$'\n'/ }, not ${expected//$'\n'/ }"
  verify "$work/check" || fail "$tag's assets don't match its SHA256SUMS"
}

if ! draft=$(gh release view "$tag" --repo "$repo" --json isDraft --jq .isDraft 2>/dev/null); then
  args=(--repo "$repo" --draft --verify-tag --title "Anorak $version" --generate-notes)
  if [[ "$prerelease" == true ]]; then args+=(--prerelease); fi
  gh release create "$tag" "${args[@]}"
  draft=true
fi

if [[ "$draft" != true ]]; then
  check_release
  echo "$tag is published already and complete"
  exit 0
fi

gh release view "$tag" --repo "$repo" --json assets --jq '.assets[].name' | while read -r asset; do
  gh release delete-asset "$tag" "$asset" --repo "$repo" --yes
done
(cd "$dir" && gh release upload "$tag" --repo "$repo" -- *)
check_release

latest=false
if [[ "$prerelease" != true ]]; then
  stable=$(gh api --paginate "repos/$repo/releases?per_page=100" --jq '.[] | select(.draft == false and .prerelease == false) | .tag_name') ||
    fail "can't list the releases"
  # the highest stable version is the latest, so a maintenance release of an older line never takes it
  if [[ "$({ echo "$stable"; echo "$tag"; } | grep . | sort -V | tail -n 1)" == "$tag" ]]; then latest=true; fi
fi
gh release edit "$tag" --repo "$repo" --draft=false --prerelease="$prerelease" --latest="$latest"
echo "published $tag (latest: $latest)"
