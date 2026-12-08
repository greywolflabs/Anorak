#!/bin/bash
# Decides whether a tag may be released (docs/anorak/releases.md): a release tag, on develop, whose commit passed the CI
# run of its push to develop, pushed or asked for by an admin of the repo. Writes version, prerelease and sha to
# GITHUB_OUTPUT. Needs a checkout with develop's history, and GH_TOKEN, ACTOR and GITHUB_REPOSITORY.
#
#   tools/release-check.sh v1.2.3
set -euo pipefail

tag=$1
repo=${GITHUB_REPOSITORY:?}
actor=${ACTOR:?}

fail() {
  echo "::error::$*" >&2
  exit 1
}

described=$(go run build/anorak-release.go -tag "$tag" -describe) || fail "$tag isn't a release tag"
sha=$(git rev-parse --verify --quiet "refs/tags/$tag^{commit}") || fail "there is no tag $tag"
git merge-base --is-ancestor "$sha" origin/develop || fail "$tag ($sha) isn't on develop"

permission=$(gh api "repos/$repo/collaborators/$actor/permission" --jq .permission) || fail "can't read $actor's permission"
[[ "$permission" == admin ]] || fail "only an admin releases, and $actor is $permission"

# the push run of develop, which runs every job unless a green PR run passed them on the same tree (tools/ci-changes.sh);
# other runs of a commit, like a closed PR's cleanup, run only some
passed=$(gh api "repos/$repo/actions/workflows/ci.yml/runs?head_sha=$sha&event=push&branch=develop&status=success&per_page=1" --jq .total_count) ||
  fail "can't read CI's runs"
((passed > 0)) || fail "CI of the push to develop hasn't passed for $sha: tag a commit that CI ran on once it was on develop"

{
  echo "$described"
  echo "sha=$sha"
} >>"${GITHUB_OUTPUT:-/dev/stdout}"
