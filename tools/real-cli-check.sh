#!/bin/bash
# The test node's half of the real-CLI check (.github/workflows/real-cli-check.yml), started as a unit of the node's
# own running as the install account, so a cancelled CI job never cuts its cleanup short: under the deploys' lock it
# runs tools/real-cli-check.go's build in DIR against the node's Anorak as ADMIN_USER, leaving the built-in agent host
# running. It clears DIR's secrets, writes its log to DIR/check.log and 0 or 1 to DIR/status last.
#
#   real-cli-check.sh DIR ADMIN_USER RUN SCENARIOS
#
# DIR/kiwix-url, when the workflow wrote one, is a real Kiwix library's address the kiwix scenario also searches. The
# shares scenario's Samba server runs in a rootless container of this account, which the check removes, and this
# script's trap too when the check was killed. A kept-sessions scenario changes the built-in host's keep_sessions for
# its run and leaves a marker beside the host's file until it is back, which this script's trap sees to after a
# killed check, and the next check's start otherwise.
set -uo pipefail

dir=$1
admin_user=$2
run=$3
scenarios=$4
status=1 locked=false
exec >"$dir/check.log" 2>&1

# rootless podman for the shares scenario, as tools/check-containers.sh runs it
uid=$(id -u)
export XDG_RUNTIME_DIR=/run/user/$uid DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus

# sweep_shares removes the shares scenario's labelled containers and volumes, which the check removes itself unless killed
sweep_shares() {
  command -v podman >/dev/null || return 0
  podman ps -aq --filter label=anorak-real-cli-check | xargs -r podman rm --force --volumes --time 2 >/dev/null # their /data volumes too
  podman volume ls -q --filter label=anorak-real-cli-check | xargs -r podman volume rm --force >/dev/null
}

finish() {
  rm -f "$dir/admin-password" "$dir/auth" "$dir/kiwix-url"
  ! $locked || sweep_shares # never another check's, which holds the lock
  if $locked && [ -e /var/lib/anorak/agent-host/runner.json.kept-sessions-check ]; then
    "$dir/real-cli-check" -restore-kept-sessions || status=1
  fi
  echo "$status" >"$dir/status.new" && mv "$dir/status.new" "$dir/status"
}
trap finish EXIT
trap 'exit 1' TERM INT HUP # the unit's stop reaches the check too, which cleans up before this runs

port=$(sed -n 's/^HTTP_PORT *= *//p' /etc/anorak/app.ini)
printf 'Basic %s' "$(printf '%s:%s' "$admin_user" "$(cat "$dir/admin-password")" | base64 -w 0)" >"$dir/auth"
chmod 0600 "$dir/auth"
rm -f "$dir/admin-password"

# never beside a deploy, nor another check, also one a cancelled CI job left running
sudo install -d -m 0755 /run/anorak && sudo touch /run/anorak/deploy.lock || exit 1
exec 8</run/anorak/deploy.lock
flock -w 600 8 || { echo "a deploy holds the node"; exit 1; }
locked=true
# what a shares scenario of an earlier check left when its unit was killed outright
sweep_shares

# the report never shows the node's names or addresses, which stay out of the logs
root_host=$(sed -n 's/^ROOT_URL *= *//p' /etc/anorak/app.ini | sed -E 's#^[a-z]+://##; s#[:/].*##')
# shellcheck disable=SC2046 # one address per word
hide=$(printf '%s,' "$root_host" "$(hostname)" "$(hostname -f 2>/dev/null)" $(hostname -I 2>/dev/null))

kiwix=()
[ -s "$dir/kiwix-url" ] && kiwix=(-kiwix-url-file "$dir/kiwix-url")
root_url=$(sed -n 's/^ROOT_URL *= *//p' /etc/anorak/app.ini)
"$dir/real-cli-check" -url "http://127.0.0.1:$port" -auth "$dir/auth" -run "$run" -scenarios "$scenarios" -hide "$hide" -root-url "$root_url" "${kiwix[@]}"
status=$?
((status == 0)) || status=1 # the workflow reads 0 or 1
