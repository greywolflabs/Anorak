#!/bin/bash
# Every job runs on the self-hosted runners, never a GitHub-hosted one (AGENTS.md): this fails on any other runs-on.
set -euo pipefail
allowed='pmox-runner'
bad=$(grep -rnE '^[[:space:]]*runs-on:' .github/workflows | grep -vE "runs-on:[[:space:]]*${allowed}[[:space:]]*(#.*)?$" || true)
if [ -n "$bad" ]; then
  echo "Jobs must run on the self-hosted runners (runs-on: ${allowed}), never a GitHub-hosted one:" >&2
  echo "$bad" >&2
  exit 1
fi
