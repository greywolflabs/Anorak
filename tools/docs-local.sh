#!/bin/bash
# Serves a built docs site on the local Docker host in DOCKER_HOST (ssh://user@host) as the nginx container
# anorak-docs on DOCS_LOCAL_PORT (default 4322). The new site replaces the old one only once it answers, else the old
# one comes back. The files are copied into the container, so nothing goes to GitHub's metered storage and no image is
# built that could fill the host's disk. Links the site in the run's summary, at DOCS_LOCAL_URL when set.
#
#   docs-local.sh DIST
set -euo pipefail

dist=$1
port=${DOCS_LOCAL_PORT:-4322}
name=anorak-docs
next=$name-next
old=$name-old
image=docker.io/library/nginx:1.29-alpine@sha256:5616878291a2eed594aee8db4dade5878cf7edcb475e59193904b198d9b830de

if [[ -z "${DOCKER_HOST:-}" ]]; then
  echo "::error::The CLOUD_DOCKER_HOST secret is not set, so there is no Docker host to serve the docs on. Add it under Settings > Secrets and variables > Actions, like ssh://user@host." >&2
  exit 1
fi
host=$(printf '%s' "$DOCKER_HOST" | sed -E 's#^[a-z0-9+]+://##; s#^[^@]*@##; s#[:/].*$##')
if ! err=$(docker version 2>&1 >/dev/null); then
  echo "::error::Cannot reach the Docker daemon at CLOUD_DOCKER_HOST. The runner user needs key auth and a known_hosts entry for that host." >&2
  printf '%s\n' "$err" >&2
  exit 1
fi

conf=$(mktemp)
had=false
swapped=false
# finish puts the last good site back when the swap didn't finish
finish() {
  rm -f "$conf"
  if ! $swapped; then
    docker rm -f "$next" >/dev/null 2>&1 || true
    if $had; then restore || true; fi
  fi
}
restore() {
  if ! docker container inspect "$name" >/dev/null 2>&1; then docker rename "$old" "$name"; fi
  docker start "$name" >/dev/null
}
trap finish EXIT
printf 'server {\n  listen 80;\n  root /usr/share/nginx/html;\n  error_page 404 /404.html;\n}\n' >"$conf"

# a swap that a cancelled run cut short left the last good site under the backup name
docker rm -f "$next" >/dev/null 2>&1 || true
if docker container inspect "$old" >/dev/null 2>&1; then restore; fi # on a failure the backup stays
docker rm -f "$old" >/dev/null 2>&1 || true
docker create -q --name "$next" --label anorak-docs=true --restart unless-stopped -p "$port:80" "$image" >/dev/null
docker cp -q "$conf" "$next:/etc/nginx/conf.d/default.conf"
docker cp -q "$dist/." "$next:/usr/share/nginx/html/"
if docker container inspect "$name" >/dev/null 2>&1; then
  had=true
  docker rename "$name" "$old"
  docker stop "$old" >/dev/null # frees the port
fi
docker start "$next" >/dev/null

for _ in $(seq 30); do
  if docker exec "$next" wget -q -O /dev/null http://127.0.0.1/ 2>/dev/null; then
    docker rename "$next" "$name"
    swapped=true
    docker rm -f "$old" >/dev/null 2>&1 || true
    echo "The docs are on the Docker host, port $port"
    url=${DOCS_LOCAL_URL:-http://$host:$port/}
    echo "**Docs preview:** <$url>" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
    exit 0
  fi
  sleep 1
done
docker logs "$next" >&2
exit 1
