#!/bin/bash
# The test node's half of a CI deploy (docs/anorak/install.md). tools/deploy-test.sh starts it as a unit of the node's
# own and only waits for it, so a cancelled CI job never leaves a deploy halfway: it installs or upgrades the build in
# DIR with the install.sh the build carries, checks the admin signs in, the page's embedded script loads and the
# sentinel repo is kept, puts back the backup this deploy took when anything fails after it changed something, and
# clears its secrets. It writes its log to DIR/deploy.log and 0 or 1 to DIR/status last.
#
#   deploy-node.sh DIR ADMIN_USER ROOT_URL
set -uo pipefail

dir=$1
admin_user=$2
root_url=$3
status=1
exec >"$dir/deploy.log" 2>&1
finish() {
  rm -f "$dir/admin-password" "$dir/auth" "$dir/kiwix-host"
  echo "$status" >"$dir/status"
}
trap finish EXIT

# one deploy at a time, the whole of it
install -d -m 0755 /run/anorak
exec 8>>/run/anorak/deploy.lock
flock -w 3600 8 || { echo "another deploy holds the node"; exit 1; }
# earlier deploys' folders, their secrets cleared already
find /var/tmp -maxdepth 1 -name 'anorak-deploy.*' -type d ! -path "$dir" -mtime +1 -exec rm -rf -- {} +

asset=$(find "$dir" -maxdepth 1 -type f -name 'anorak-*-linux-*' | head -n 1)
began=$(date +%s)
# Anorak runs as the node's deploy account, as it would as the person who installs it; a node installed before, with
# a git account, is moved aside once and installed afresh; piped, as `wget -qO- https://anorak.sh/install | sudo bash` runs it
cat "$dir/install.sh" | bash -s -- --local-binary "$asset" --release-json "$dir/release.json" --checksums "$dir/SHA256SUMS" \
  --non-interactive --allow-restart --full-backup --install-user deploy --reset-legacy --containers --opencode --gemini --antigravity --root-url "$root_url" --admin-user "$admin_user" \
  --admin-email "$admin_user@anorak.invalid" --admin-password-file "$dir/admin-password" --result-file "$dir/result"
installed=$?
outcome=$(sed -n 's/^outcome=//p' "$dir/result" 2>/dev/null)
snapshot=$(sed -n 's/^snapshot=//p' "$dir/result" 2>/dev/null)

# put_back restores the backup this deploy took, when it took one; a deploy that changed nothing, or a first install,
# has none to put back
put_back() {
  if [[ -z "$snapshot" ]]; then
    echo "nothing to put back: this deploy ${outcome:-failed} without a backup of its own"
    return
  fi
  echo "putting back $snapshot"
  bash "$dir/install.sh" --restore "$snapshot" --non-interactive || echo "putting it back failed: the node needs a look"
}

if ((installed != 0)); then
  put_back
  exit 1
fi
# a fresh install, the first or after an install from before was moved aside, has no sentinel repo yet
marker=/var/lib/anorak-ci/sentinel
if [[ "$outcome" == fresh && -f "$marker" ]]; then mv "$marker" "$marker.before-$(date -u +%Y%m%dT%H%M%SZ)"; fi

port=$(sed -n 's/^HTTP_PORT *= *//p' /etc/anorak/app.ini)
url=http://127.0.0.1:$port

# Test node only, never install.sh's: Anorak may call this machine's loopback, and trusts a CA made here once, limited
# to loopback names, besides the system's, so real-cli-check's personal-mcp scenario can serve an https MCP server on
# 127.0.0.1 (docs/anorak/install.md). The CA's key stays in $ca, readable by deploy only.
ca=/var/lib/anorak-ci-ca
test_node_trust() {
  local conf=/etc/anorak/app.ini dropin=/etc/systemd/system/anorak.service.d/test-node.conf changed=false want
  if [[ ! -f $ca/certs/ca.pem ]]; then
    install -d -o deploy -g deploy -m 0700 "$ca" "$ca/certs" || return 1
    runuser -u deploy -- openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
      -subj "/CN=Anorak test node CA" -keyout "$ca/ca.key" -out "$ca/certs/ca.pem.new" \
      -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
      -addext "nameConstraints=critical,permitted;IP:127.0.0.0/255.0.0.0,permitted;DNS:localhost" >/dev/null || return 1
    if ! chmod 0600 "$ca/ca.key" || ! mv "$ca/certs/ca.pem.new" "$ca/certs/ca.pem"; then
      return 1
    fi
    echo "made the test node's CA"
    changed=true
  fi
  # [security] ALLOWED_HOST_LIST gains loopback and real-cli-check's Kiwix host's addresses when CI gave one, keeping what
  # it lists; EGRESS_MODE as set, else lax
  want="loopback"
  if [[ -s "$dir/kiwix-host" ]]; then # an address on a private network needs an IP entry, so the host goes in resolved
    local kiwix name port ip
    kiwix=$(cat "$dir/kiwix-host")
    name=${kiwix%:*} port=""
    [[ "$kiwix" == *:* ]] && port=":${kiwix##*:}"
    for ip in $(getent ahostsv4 "$name" | awk '{print $1}' | sort -u); do want="$want,$ip$port"; done
  fi
  # [migrations] ALLOWED_HOST_LIST gains loopback too: git sources clone through the git proxy, which follows it
  allow_hosts() { # SECTION WANT: add WANT's entries to SECTION's ALLOWED_HOST_LIST, adding the section when missing
    awk -v section="$1" -v want="$2" '
      function finish() {
        if (!list) print "ALLOWED_HOST_LIST = " want
        if (!mode) print "EGRESS_MODE = lax"
      }
      /^\[/ { if (sec) finish(); sec = ($0 == section); if (sec) seen = 1; list = mode = 0 }
      sec && /^ALLOWED_HOST_LIST *=/ {
        list = 1
        v = $0; sub(/^[^=]*= */, "", v)
        n = split(want, w, ",")
        for (i = 1; i <= n; i++) {
          has = 0; m = split(v, cur, ","); for (j = 1; j <= m; j++) { e = cur[j]; gsub(/ /, "", e); if (e == w[i]) has = 1 }
          if (!has) v = (v == "" ? w[i] : v ", " w[i])
        }
        $0 = "ALLOWED_HOST_LIST = " v
      }
      sec && /^EGRESS_MODE *=/ { mode = 1 }
      { print }
      END { if (sec) finish(); if (!seen) { print ""; print section; finish() } }
    '
  }
  # no [anorak.agents] PREVIEWS, which the node had before Preview was on by default, so it runs the default
  #
  ini_drop() { # SECTION KEY: remove KEY from SECTION
    awk -v section="$1" -v key="$2" '
      /^\[/ { sec = ($0 == section) }
      sec && $0 ~ "^" key " *=" { next }
      { print }
    '
  }
  allow_hosts "[security]" "$want" <"$conf" | allow_hosts "[migrations]" "loopback" | ini_drop "[anorak.agents]" PREVIEWS >"$conf.new" || return 1
  if cmp -s "$conf" "$conf.new"; then
    rm -f "$conf.new"
  else
    if ! chown --reference="$conf" "$conf.new" || ! chmod --reference="$conf" "$conf.new" || ! mv "$conf.new" "$conf"; then
      return 1
    fi
    echo "app.ini: [security] allows loopback$([[ -s "$dir/kiwix-host" ]] && echo " and the Kiwix check's host"), [migrations] allows loopback, no [anorak.agents] PREVIEWS"
    changed=true
  fi
  want=$(printf '[Service]\nEnvironment=SSL_CERT_DIR=/etc/ssl/certs:%s/certs\n' "$ca")
  if [[ "$(cat "$dropin" 2>/dev/null)" != "$want" ]]; then
    if ! install -d -m 0755 "$(dirname "$dropin")" || ! printf '%s\n' "$want" >"$dropin" || ! systemctl daemon-reload; then
      return 1
    fi
    echo "anorak.service trusts the test node's CA"
    changed=true
  fi
  $changed || return 0
  systemctl restart anorak || return 1
  for _ in $(seq 60); do
    curl -fsS --max-time 5 "$url/api/healthz" 2>/dev/null | grep -q '"status": *"pass"' && return 0
    sleep 2
  done
  echo "Anorak doesn't answer healthy after the restart"
  return 1
}
if ! test_node_trust; then
  echo "can't set the test node's loopback allowance and CA"
  put_back
  exit 1
fi
printf 'Authorization: Basic %s\n' "$(printf '%s:%s' "$admin_user" "$(cat "$dir/admin-password")" | base64 -w 0)" >"$dir/auth"
chmod 0600 "$dir/auth"
call() {
  curl -fsS --max-time 15 -H @"$dir/auth" "$@"
}

check() {
  call "$url/api/v1/user" | jq -e --arg u "$admin_user" '.login == $u' >/dev/null || { echo "the admin can't sign in"; return 1; }
  local script
  script=$(curl -fsS --max-time 15 "$url/" | grep -o 'assets/js/index[^"]*\.js[^"]*' | head -n 1)
  if [[ -z "$script" ]] || ! curl -fsS --max-time 15 -o /dev/null "$url/$script"; then
    echo "the page's embedded script doesn't load"
    return 1
  fi
  # the sentinel is made once, and from then on must stay: a deploy that loses it lost data
  if [[ ! -f "$marker" ]]; then
    if ! call -o /dev/null "$url/api/v1/repos/$admin_user/deploy-sentinel"; then
      call -o /dev/null -X POST -H "Content-Type: application/json" -d '{"name":"deploy-sentinel","auto_init":true,"private":true}' \
        "$url/api/v1/user/repos" || { echo "can't make the sentinel repo"; return 1; }
    fi
    if ! install -d -m 0700 "$(dirname "$marker")" || ! touch "$marker"; then
      echo "can't save that the sentinel repo exists"
      return 1
    fi
  fi
  call -o /dev/null "$url/api/v1/repos/$admin_user/deploy-sentinel/contents/README.md" || { echo "the sentinel repo is gone"; return 1; }
  # a --local-binary install says so, and gets no upgrade helper (docs/anorak/install.md, The upgrade helper)
  local source p
  source=$(cat /etc/anorak/install-source 2>/dev/null) || source=''
  echo "install source: ${source:-none} (install.state: $(sed -n 's/^source=//p' /etc/anorak/install.state | tail -n 1))"
  [[ "$source" == local ]] || { echo "the install doesn't record that it came from a local binary"; return 1; }
  for p in /var/lib/anorak-upgrade /usr/local/lib/anorak/anorak-upgrade-helper /etc/systemd/system/anorak-upgrade.path /etc/systemd/system/anorak-upgrade.service; do
    if [[ -e "$p" || -L "$p" ]]; then
      echo "a --local-binary install has the upgrade helper's $p"
      return 1
    fi
  done
}

if ! check; then
  put_back
  exit 1
fi
# the test node runs with agents on, which its upgrades alone never turn on; last, as no check can undo it
if ! runuser -u deploy -- env HOME=/var/lib/anorak/home USER=deploy GITEA_WORK_DIR=/var/lib/anorak /usr/local/bin/anorak admin agents enable \
  --config /etc/anorak/app.ini --work-path /var/lib/anorak; then
  echo "can't turn agents on"
  put_back
  exit 1
fi
# the built-in agent host the install set up, by its ID, reports in after this deploy began, with its capabilities
host_id=$(sed -n 's/^host_id=//p' /etc/anorak/install.state | tail -n 1)
# and runs the engines the install found that run here
engines=$(jq -c '.engines // {} | keys' /etc/anorak/agent-runner-sandbox.json)
host_up() {
  local seen
  seen=$(call "$url/api/v1/admin/agents/hosts" | jq -r --argjson id "${host_id:-0}" --argjson engines "$engines" \
    '.[] | . as $h | select(.id == $id and .protocol > 0 and .state == "active" and all($engines[]; . as $e | any($h.engines[]?; .name == $e))) | .last_online_at') || return 1
  [[ -n "$seen" ]] && (($(date -d "$seen" +%s) >= began))
}
deadline=$((SECONDS + 120))
until host_up; do
  if ((SECONDS >= deadline)); then
    echo "the built-in agent host never reported in"
    systemctl status --no-pager anorak-agent-host || true
    put_back
    exit 1
  fi
  sleep 3
done
# once per node: its triggers move into their pipeline files (#835), the dry run and the run printed here
converted=$(dirname "$marker")/converted-triggers
as_deploy() {
  runuser -u deploy -- env HOME=/var/lib/anorak/home USER=deploy GITEA_WORK_DIR=/var/lib/anorak /usr/local/bin/anorak "$@" \
    --config /etc/anorak/app.ini --work-path /var/lib/anorak
}
if [[ ! -f "$converted" ]]; then
  if as_deploy admin pipelines convert-triggers && as_deploy admin pipelines convert-triggers --write --as "$admin_user"; then
    touch "$converted"
  else
    echo "::warning::convert-triggers failed; it runs again with the next deploy"
  fi
fi
echo "deploy done: $outcome"
status=0
