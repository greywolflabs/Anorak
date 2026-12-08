#!/bin/bash
# The test node's half of the container checks (.github/workflows/container-check.yml), started as a unit of the
# node's own running as the install account, so a cancelled CI job never cuts its cleanup short: under the deploys' lock
# it reports what the account's rootless containers run on, then, as ADMIN_USER, adds a runner container through the
# node's Anorak (services/anorak/runners), runs a workflow on it and deletes it, checking nothing of it is left,
# removing all it made. It writes its log to DIR/check.log and 0 or 1 to DIR/status last.
#
#   check-containers.sh DIR ADMIN_USER RUN
set -uo pipefail

dir=$1
admin_user=$2
run=$3
status=1
exec >"$dir/check.log" 2>&1

runner='' runner_id='' repo=container-check-$run made_repo=false
job_image=docker.io/library/alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
cli_image=docker.io/library/docker:28-cli@sha256:625d9431a9f54c5a2bc90f24f0e1c3d55b1349fd857dd85035f98c2c9acbdd4d
service_image=docker.io/library/nginx:1.29-alpine@sha256:5616878291a2eed594aee8db4dade5878cf7edcb475e59193904b198d9b830de
base_image=docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
port=$(sed -n 's/^HTTP_PORT *= *//p' /etc/anorak/app.ini)
root_url=$(sed -n 's/^ROOT_URL *= *//p' /etc/anorak/app.ini)

# gone is true when the API answers 404 for PATH: only that means a failed delete had nothing to do
gone() {
  [[ "$(curl -s -o /dev/null -w '%{http_code}' --connect-timeout 5 --max-time 60 -H @"$dir/auth" \
    "http://127.0.0.1:$port/api/v1$1")" == 404 ]]
}

# by_hand removes the runner container's pieces without the server, when its delete failed
by_hand() {
  systemctl --user stop "$runner.service" 2>/dev/null
  podman rm --force --ignore "$runner" >/dev/null 2>&1
  podman volume rm --force "$runner-docker" >/dev/null 2>&1
  rm -rf "$HOME/.local/share/anorak/runners/$runner" "$HOME/.config/containers/systemd/$runner.container"
  systemctl --user daemon-reload
}

finish() {
  local left=()
  if $made_repo && ! api "/repos/$admin_user/$repo" -X DELETE >/dev/null && ! gone "/repos/$admin_user/$repo"; then
    left+=("perhaps the repo $repo")
  fi
  if [[ -n "$runner_id" ]] && ! api "/admin/actions/runners/$runner_id" -X DELETE >/dev/null && ! gone "/admin/actions/runners/$runner_id"; then
    by_hand
    left+=("the runner $runner, whose container, unit and files were removed by hand")
  fi
  rm -f "$dir/admin-password" "$dir/auth"
  if ((${#left[@]})); then
    echo "cleanup: FAILED, left behind: ${left[*]}"
    status=1
  fi
  echo "$status" >"$dir/status.new" && mv "$dir/status.new" "$dir/status"
}
trap finish EXIT
trap 'exit 1' TERM INT HUP

# never beside a deploy, nor another check
sudo install -d -m 0755 /run/anorak && sudo touch /run/anorak/deploy.lock || exit 1
exec 8</run/anorak/deploy.lock
flock -w 600 8 || { echo "a deploy holds the node"; exit 1; }

# the credential goes to curl as a header file, never on a command line
(umask 077 && printf 'Authorization: Basic %s\n' "$(printf '%s:%s' "$admin_user" "$(cat "$dir/admin-password")" | base64 -w 0)" >"$dir/auth")
rm -f "$dir/admin-password"
api() {
  local path=$1
  shift
  curl -fsS --connect-timeout 5 --max-time 60 -H @"$dir/auth" -H 'Content-Type: application/json' "$@" \
    "http://127.0.0.1:$port/api/v1$path"
}

# the report never shows the node's names or addresses, which stay out of the logs
hidden=("$(sed -E 's#^[a-z]+://##; s#[:/].*##' <<<"$root_url")" "$(hostname)" "$(hostname -f 2>/dev/null)")
read -ra addresses <<<"$(hostname -I 2>/dev/null)"
hidden+=("${addresses[@]}")
hide() {
  local h args=()
  for h in "${hidden[@]}"; do [[ -n "$h" ]] && args+=(-e "s#${h//./\\.}#<node>#g"); done
  sed "${args[@]}"
}

uid=$(id -u) name=$(id -un) failed=0
export XDG_RUNTIME_DIR=/run/user/$uid DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus

# fact prints what a probe answers; a probe that fails is printed as such and fails the check
fact() {
  local label=$1 out
  shift
  if out=$("$@" 2>&1); then
    printf '%-24s %s\n' "$label:" "$out"
  else
    printf '%-24s FAILED: %s\n' "$label:" "$out"
    failed=1
  fi
}
os() {
  local kernel arch
  # shellcheck disable=SC1091 # the system's own file
  . /etc/os-release && kernel=$(uname -r) && arch=$(dpkg --print-architecture) && echo "$PRETTY_NAME, kernel $kernel, $arch"
}
one_line() { "$@" | paste -sd ' '; }
apparmor() {
  if [[ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]]; then
    sysctl -n kernel.apparmor_restrict_unprivileged_userns
  else
    echo "none (not Ubuntu)"
  fi
}
disk() { df -h --output=avail,pcent "$HOME" | tail -n 1 | xargs; }

fact os os
fact install one_line sudo grep -E '^(mode|containers|engine)=' /etc/anorak/install.state
fact podman podman --version
fact podman.info podman info --format 'cgroups {{.Host.CgroupsVersion}} via {{.Host.CgroupManager}}, network {{.Host.NetworkBackend}}, runtime {{.Host.OCIRuntime.Name}}, storage {{.Store.GraphDriverName}}, rootless {{.Host.Security.Rootless}}'
fact controllers cat "/sys/fs/cgroup/user.slice/user-$uid.slice/user@$uid.service/cgroup.controllers"
fact subuid one_line grep -E "^($name|$uid):" /etc/subuid
fact subgid one_line grep -E "^($name|$uid):" /etc/subgid
fact userns.apparmor apparmor
fact userns.max sysctl -n user.max_user_namespaces
fact devices one_line stat -c '%A %n' /dev/fuse /dev/net/tun
fact linger loginctl show-user "$name" -p Linger --value
fact podman.socket systemctl --user is-active podman.socket
fact images one_line podman images --format '{{.Repository}}:{{.Tag}}'
fact disk disk
((failed)) && exit 1

# --- a runner container, added and deleted through the server, which runs it as a Quadlet unit
echo
added=$(api /admin/actions/runners/containers -X POST -d "$(jq -n --arg l "check:docker://$job_image" '{labels: [$l]}')") ||
  { echo "runner: FAILED, the server didn't add one"; exit 1; }
runner_id=$(jq -r .id <<<"$added") runner=$(jq -r .name <<<"$added")
echo "runner: $runner added, $(grep -E '^(Image|PodmanArgs)=' "$HOME/.config/containers/systemd/$runner.container" | paste -sd ' ')"
online=false
for ((i = 0; i < 120; i++)); do # its first start downloads the image
  if [[ "$(api "/admin/actions/runners/$runner_id" | jq -r .status)" == online ]]; then
    online=true
    break
  fi
  sleep 5
done
if ! $online; then
  echo "runner: FAILED to come online in 10 minutes; its unit and log:"
  systemctl --user status --no-pager "$runner.service" 2>&1 | hide
  journalctl --user --no-pager -n 60 -u "$runner.service" 2>&1 | hide
  exit 1
fi
echo "runner: online, its own credentials from the server, no registration token"

made_repo=true # from the attempt on, as a create whose answer is lost still makes the repo
api /user/repos -X POST -d "$(jq -n --arg n "$repo" '{name: $n, private: true, auto_init: true}')" >/dev/null || exit 1
api "/repos/$admin_user/$repo" -X PATCH -d '{"has_actions": true}' >/dev/null || exit 1
workflow=$(
  cat <<YAML
name: check
on:
  push:
    paths: [.gitea/workflows/check.yml]
defaults:
  run:
    shell: sh
jobs:
  container:
    runs-on: check
    steps:
      - run: |
          cat /etc/alpine-release
          wget -qO /dev/null ${root_url}api/healthz
          echo "Anorak answers a job at its ROOT_URL"
  service:
    runs-on: check
    services:
      web:
        image: $service_image
    steps:
      - run: |
          wget -qO- http://web/ | grep -q nginx
          echo "the service answers"
  no-docker:
    runs-on: check
    container:
      image: $cli_image
    steps:
      - run: |
          # the runner's Docker would reach its token, so its jobs get none
          test ! -e /var/run/docker.sock && ! docker info >/dev/null 2>&1
          echo "a job gets no Docker"
YAML
)
api "/repos/$admin_user/$repo/contents/.gitea/workflows/check.yml" -X POST \
  -d "$(jq -n --arg c "$(base64 -w 0 <<<"$workflow")" '{content: $c, message: "the container check"}')" >/dev/null || exit 1

# run_of prints the id and status of the newest run of a workflow file
run_of() {
  api "/repos/$admin_user/$repo/actions/runs" | jq -r --arg f "$1" \
    '[.workflow_runs[] | select(.path | startswith($f + "@"))][0] // empty | "\(.id) \(.status) \(.conclusion // "")"'
}
# wait_run waits up to SECONDS for a workflow file's newest run to reach a status, printing "id conclusion"
wait_run() {
  local file=$1 want=$2 limit=$3 id st concl
  for ((i = 0; i < limit / 5; i++)); do
    read -r id st concl <<<"$(run_of "$file")"
    if [[ -n "$id" && "$st" == "$want" ]]; then
      echo "$id $concl"
      return 0
    fi
    sleep 5
  done
  echo "${id:-none} timeout"
  return 1
}
show_jobs() {
  api "/repos/$admin_user/$repo/actions/runs/$1/jobs" | jq -r '.jobs[] | "job \(.name): \(.status) \(.conclusion // "")"' | hide
}

read -r run_id conclusion <<<"$(wait_run check.yml completed 900)"
[[ "$run_id" != none ]] || { echo "workflow: FAILED, no run started"; exit 1; }
show_jobs "$run_id"
if [[ "$conclusion" != success ]]; then
  echo "workflow: ${conclusion/timeout/did not finish in 15 minutes}; the runner's log:"
  podman logs --tail 80 "$runner" 2>&1 | hide
  exit 1
fi
echo "workflow: success"

# the runner's own Docker builds and runs privileged containers, and reaches the runner's files, none of the account's
if ! out=$(podman exec -i "$runner" sh -s 2>&1 <<SH
set -e
cd "\$(mktemp -d)"
printf 'FROM $base_image\nRUN echo built\n' >Dockerfile
docker build -q -t check-build . >/dev/null
docker run --rm --privileged $base_image sh -c 'id -u' | grep -qx 0
docker run --rm --privileged -v /:/host $base_image sh -c \
  'test -s /host/etc/os-release && test ! -e /host$HOME && test ! -e /host$XDG_RUNTIME_DIR && test ! -e /host/var/lib/anorak'
SH
); then
  echo "docker: FAILED in the runner:"
  printf '%s\n' "$out" | tail -20 | hide
  exit 1
fi
echo "docker: the runner's Docker builds and runs privileged containers; the account's files are out of reach"

# a job cancelled while it runs ends, and leaves no container in the runner
slow=$(printf 'name: slow\non:\n  push:\n    paths: [.gitea/workflows/slow.yml]\njobs:\n  slow:\n    runs-on: check\n    steps:\n      - run: sleep 600\n        shell: sh\n')
api "/repos/$admin_user/$repo/contents/.gitea/workflows/slow.yml" -X POST \
  -d "$(jq -n --arg c "$(base64 -w 0 <<<"$slow")" '{content: $c, message: "a slow job"}')" >/dev/null || exit 1
if ! out=$(wait_run slow.yml in_progress 300); then
  echo "cancel: FAILED, the slow job never ran"
  exit 1
fi
read -r slow_id _ <<<"$out"
# job_containers counts the runner's Docker containers, running or not, with ARGS as docker ps filters
job_containers() {
  local list
  list=$(podman exec "$runner" docker ps -aq "$@") || { echo "cancel: FAILED, the runner's containers can't be listed" >&2; return 1; }
  printf '%s' "$list" | grep -c . || true
}
# a run claimed by the runner is in progress before its container exists, so the cancel waits for the slow job's own
# container (act names it GITEA-ACTIONS-TASK-<n>-WORKFLOW-slow-JOB-slow-<hash>) to run
for ((i = 0; i < 60; i++)); do
  n=$(job_containers --filter status=running --filter name=WORKFLOW-slow) || exit 1
  ((n > 0)) && break
  sleep 1
done
((n > 0)) || { echo "cancel: FAILED, the slow job's container never ran"; exit 1; }
api "/repos/$admin_user/$repo/actions/runs/$slow_id/cancel" -X POST >/dev/null || exit 1
if ! out=$(wait_run slow.yml completed 120); then
  echo "cancel: FAILED, the run didn't end in 2 minutes"
  exit 1
fi
read -r _ conclusion <<<"$out"
for ((i = 0; i < 60; i++)); do
  n=$(job_containers) || exit 1
  ((n == 0)) && break
  sleep 1
done
echo "cancel: the run ended ${conclusion:-without a conclusion}, $n job containers left in the runner"
[[ "$conclusion" == cancelled && "$n" == 0 ]] || exit 1

# deleting the runner takes all of it away
api "/admin/actions/runners/$runner_id" -X DELETE >/dev/null || { echo "delete: FAILED"; exit 1; }
deleted=$runner_id runner_id=''
pieces=()
gone "/admin/actions/runners/$deleted" || pieces+=("the runner")
[[ ! -e "$HOME/.config/containers/systemd/$runner.container" ]] || pieces+=("its unit file")
[[ ! -e "$HOME/.local/share/anorak/runners/$runner" ]] || pieces+=("its state folder")
! podman container exists "$runner" || pieces+=("its container")
! podman volume exists "$runner-docker" || pieces+=("its volume")
[[ "$(systemctl --user is-active "$runner.service")" != active ]] || pieces+=("its running unit")
if ((${#pieces[@]})); then
  echo "delete: FAILED, left: ${pieces[*]}"
  by_hand
  exit 1
fi
echo "delete: the runner, its container, volume, unit and files are gone"
status=0
