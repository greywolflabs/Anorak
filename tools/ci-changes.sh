#!/bin/bash
# Decides which parts of ci.yml a run needs: code, unless a pull request changes only docs/ or website/ or a push merges exactly the
# tree a green pull request run already tested and deployed, and docs, when the docs site changed since the branch's last
# green run of the same event. Measuring from the last green run, not the previous push, keeps the changes of a run a
# newer push cancelled; the diff is of trees, so a rebase or force push compares content.
# Writes code= and docs= to GITHUB_OUTPUT. Needs a checkout, GH_TOKEN, GITHUB_REPOSITORY, EVENT, BRANCH, HEAD (the
# commit tested) and, for pull requests, MERGE (refs/pull/<n>/merge).
set -euo pipefail

report() {
  printf 'code=%s\ndocs=%s\n' "$1" "$2" | tee -a "${GITHUB_OUTPUT:-/dev/null}"
  exit 0
}

[[ $EVENT == workflow_dispatch ]] && report true true

# a green pull request run names the merge it tested and deployed in its deploy-test job's tested-<sha> artifact
pr_tested() {
  local tree head run sha
  read -r tree head < <(gh api "repos/$GITHUB_REPOSITORY/git/commits/$HEAD" -q '"\(.tree.sha) \(.parents[1].sha // "")"')
  [[ -n $head ]] || return 1 # only a merge commit's second parent is the pull request's head
  for run in $(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?event=pull_request&head_sha=$head&status=success&per_page=5" \
    -q '.workflow_runs[].id'); do
    for sha in $(gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run/artifacts" \
      -q '.artifacts[] | select(.expired | not) | .name | select(test("^tested-[0-9a-f]{40}$")) | ltrimstr("tested-")'); do
      if [[ $(gh api "repos/$GITHUB_REPOSITORY/git/commits/$sha" -q '.tree.sha' 2>/dev/null) == "$tree" ]]; then
        echo "the same tree passed in $GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$run"
        return 0
      fi
    done
  done
  return 1
}

code=true # tools/release-check.sh releases only a commit whose push run passed, so a push skips only what a PR run passed
if [[ $EVENT == push ]] && pr_tested; then
  code=false
elif [[ $EVENT == pull_request ]]; then
  git fetch -q --depth=2 origin "$MERGE"
  pr=$(git diff --name-only "$MERGE^1" "$MERGE") # the merge commit's first parent is the base, so this is the whole PR
  grep -qvE '^(docs|website)/' <<<"$pr" || code=false
fi

read -r base since < <(gh run list -R "$GITHUB_REPOSITORY" -w ci.yml -b "$BRANCH" -e "$EVENT" -s success -L 1 \
  --json headSha,createdAt -q '.[] | "\(.headSha) \(.createdAt)"') || true
if [[ -n $base ]] && git fetch -q --depth=1 origin "$base" "$HEAD" 2>/dev/null &&
  git show "$base:.github/workflows/ci.yml" | grep -q ci-changes.sh; then # older ci.yml runs didn't build the docs
  files=$(git diff --name-only "$base" "$HEAD")
  if [[ $EVENT == pull_request ]]; then # the run builds the merge with the base, whose docs may have moved since
    moved=$(gh api "repos/$GITHUB_REPOSITORY/commits?sha=$(git rev-parse "$MERGE^1")&path=docs/site&since=$since&per_page=1" --jq length)
    ((moved == 0)) || files+=$'\ndocs/site/'
  fi
elif [[ $EVENT == pull_request ]]; then
  files=$pr
else
  report "$code" true
fi

docs=false
grep -qE '^(docs/site/|\.github/workflows/ci\.yml$|\.github/actions/node-setup/)' <<<"$files" && docs=true
report "$code" "$docs"
