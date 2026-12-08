#!/bin/bash
# The test node's half of the shared-login check (.github/workflows/shared-login-check.yml), started as a unit of the
# node's own running as the install account, so a cancelled CI job never leaves the host stopped: under the deploys'
# lock it stops the built-in agent host, so its own sign-in checks, model lists and reviews stay out of the refreshes,
# runs tools/shared-login-check.go's build in DIR, then starts the host again and waits for it to report in. It clears
# DIR's secrets, writes its log to DIR/check.log and 0 or 1 to DIR/status last.
#
#   shared-login-check.sh DIR ADMIN_USER [expiry]
#
# With expiry it only says when the stored access tokens expire, leaving the host running.
set -uo pipefail

dir=$1
admin_user=$2
mode=${3:-check}
status=1
stopping=false
stopped=0
exec >"$dir/check.log" 2>&1

host_up() {
  local seen
  seen=$(curl -fsS --max-time 15 -H @"$dir/auth" "$url/api/v1/admin/agents/hosts" | jq -r --argjson id "${host_id:-0}" --argjson engines "$engines" \
    '.[] | . as $h | select(.id == $id and .protocol > 0 and .state == "active" and all($engines[]; . as $e | any($h.engines[]?; .name == $e))) | .last_online_at') || return 1
  [[ -n "$seen" ]] && (($(date -d "$seen" +%s) > stopped))
}

finish() {
  if $stopping; then
    sudo systemctl start anorak-agent-host || status=1
    local deadline=$((SECONDS + 120))
    until host_up; do
      if ((SECONDS >= deadline)); then
        echo "the built-in agent host never reported in again"
        status=1
        break
      fi
      sleep 3
    done
  fi
  rm -f "$dir/admin-password" "$dir/auth"
  echo "$status" >"$dir/status.new" && mv "$dir/status.new" "$dir/status"
}
trap finish EXIT
trap 'exit 1' TERM INT HUP

case "$mode" in
expiry) # nothing stops, so the admin's login isn't needed either
  "$dir/shared-login-check" -expiry /etc/anorak/agent-runner-sandbox.json && status=0
  exit
  ;;
check) ;;
*)
  echo "unknown mode: $mode"
  exit 1
  ;;
esac

port=$(sed -n 's/^HTTP_PORT *= *//p' /etc/anorak/app.ini)
url=http://127.0.0.1:$port
printf 'Authorization: Basic %s\n' "$(printf '%s:%s' "$admin_user" "$(cat "$dir/admin-password")" | base64 -w 0)" >"$dir/auth"
chmod 0600 "$dir/auth"
rm -f "$dir/admin-password"
host_id=$(sudo sed -n 's/^host_id=//p' /etc/anorak/install.state | tail -n 1)
engines=$(jq -c '.engines // {} | keys' /etc/anorak/agent-runner-sandbox.json) || exit 1

# never beside a deploy, nor another check, also one a cancelled CI job left running
sudo install -d -m 0755 /run/anorak && sudo touch /run/anorak/deploy.lock || exit 1
exec 8</run/anorak/deploy.lock
flock -w 1800 8 || { echo "a deploy holds the node"; exit 1; } # within the unit's 50 minutes

stopping=true
sudo systemctl stop anorak-agent-host || exit 1
stopped=$(date +%s)
"$dir/shared-login-check" /etc/anorak/agent-runner-sandbox.json
status=$?
((status == 0)) || status=1 # the workflow reads 0 or 1
