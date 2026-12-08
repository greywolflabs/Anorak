#!/bin/bash
# Tries a release binary out the way an install runs it (docs/anorak/releases.md): its version, the agent host's
# command, and the server on SQLite from an empty directory, started twice on the same database. A binary built for
# another architecture runs under the program in RELEASE_SMOKE_EMULATOR, with RELEASE_SMOKE_EMULATOR_ARGS before it.
#
#   tools/release-smoke.sh dist/anorak/anorak-1.2.3-linux-amd64 1.2.3
set -euo pipefail

bin=$(realpath "$1")
version=$2
wait_for=${RELEASE_SMOKE_WAIT:-120}
run=()
if [[ -n "${RELEASE_SMOKE_EMULATOR:-}" ]]; then
  read -r -a emulator_args <<<"${RELEASE_SMOKE_EMULATOR_ARGS:-}"
  run=("$RELEASE_SMOKE_EMULATOR" "${emulator_args[@]}")
fi
run+=("$bin")
work=$(mktemp -d)
pid=
# a name of this run's own, which the server reports, so an answer from any other server on the port never counts
name="release-smoke-$$-$RANDOM$RANDOM"

# stop gives the server 10 seconds to shut down, then kills it
stop() {
  [[ -n "$pid" ]] || return 0
  kill "$pid" 2>/dev/null || true
  for ((i = 0; i < 20; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.5
  done
  kill -9 "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  pid=
}
trap 'stop; rm -rf "$work"' EXIT
trap 'exit 130' INT TERM

fail() {
  echo "release smoke: $*" >&2
  if [[ -f "$work/web.log" ]]; then tail -n 50 "$work/web.log" >&2; fi
  exit 1
}

fetch() {
  curl -fsS --connect-timeout 2 --max-time 10 "$@"
}

free_port() {
  local port
  for ((i = 0; i < 50; i++)); do
    port=$((20000 + RANDOM % 20000))
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
      echo "$port"
      return
    fi
  done
  fail "no free port found"
}

port=${RELEASE_SMOKE_PORT:-$(free_port)}
url=http://127.0.0.1:$port

got=$("${run[@]}" --version) || fail "--version failed"
[[ "$got" == "anorak version $version" || "$got" == "anorak version $version "* ]] || fail "--version said: $got"
"${run[@]}" agent-runner --help >/dev/null || fail "agent-runner --help failed"

mkdir -p "$work/custom/conf"
cat >"$work/custom/conf/app.ini" <<EOF
APP_NAME = $name
RUN_USER = $(id -un)
WORK_PATH = $work
[database]
DB_TYPE = sqlite3
PATH = $work/data/anorak.db
[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $port
ROOT_URL = $url/
[security]
INSTALL_LOCK = true
[log]
MODE = file
ROOT_PATH = $work/log
EOF

# serve starts the server and checks that this one answers: healthy with its database, the release's version, and the
# page's script, which is embedded in the binary
serve() {
  (cd "$work" && exec "${run[@]}" web --config "$work/custom/conf/app.ini") >"$work/web.log" 2>&1 &
  pid=$!
  rm -f "$work/health.json"
  local deadline=$((SECONDS + wait_for))
  until fetch "$url/api/healthz" -o "$work/health.json" 2>/dev/null; do
    kill -0 "$pid" 2>/dev/null || fail "the server exited"
    ((SECONDS < deadline)) || fail "no answer from /api/healthz within ${wait_for}s"
    sleep 1
  done
  kill -0 "$pid" 2>/dev/null || fail "the server exited, and something else answers on port $port"
  grep -q "\"description\": *\"$name\"" "$work/health.json" || fail "another server answers on port $port"
  if ! grep -q '"database:ping"' "$work/health.json" || ! grep -q '"status": *"pass"' "$work/health.json"; then
    fail "unhealthy: $(cat "$work/health.json")"
  fi
  [[ "$(fetch "$url/api/v1/version")" == "{\"version\":\"$version\"}" ]] || fail "/api/v1/version isn't $version"
  script=$(fetch "$url/" | grep -o 'assets/js/index[^"]*\.js[^"]*' | head -n 1)
  [[ -n "$script" ]] || fail "the home page names no script"
  fetch -o /dev/null "$url/$script" || fail "$script doesn't load"
}

serve
stop
serve # again on the same database
stop
echo "release smoke: $(basename "$bin") works"
