#!/bin/bash
# Deploys a build's release assets to the test node (docs/anorak/install.md). Over SSH as deploy it copies the build,
# with the install.sh it carries, and tools/deploy-node.sh to the node and starts deploy-node.sh there as a unit of the
# node's own, which installs or upgrades, checks and if need be puts the node back on its own, so a cancelled CI job
# never leaves a deploy halfway. This script waits for it, shows its log, and then checks from here, over the network,
# that the node answers healthy as this build's version: people reach it the same way.
#
#   ANORAK_TEST_HOST=<address> ADMIN_USER=... ADMIN_PASSWORD=... tools/deploy-test.sh dist/anorak
set -euo pipefail

dist=$1
node=${ANORAK_TEST_HOST:-}
[[ -n "$node" ]] || { echo "::error::set the ANORAK_TEST_HOST secret to the test node's address" >&2; exit 1; }
target=deploy@$node
admin_user=${ADMIN_USER:?}
admin_password=${ADMIN_PASSWORD:?}
url=http://$node:3000
ssh_opts=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=15)
unit=anorak-deploy-${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-1}

fail() {
  echo "::error::$*" >&2
  exit 1
}

on_node() {
  # shellcheck disable=SC2029 # the command is built here on purpose, from paths and quoted values
  ssh "${ssh_opts[@]}" "$target" "$@"
}

asset=$(find "$dist" -maxdepth 1 -name "anorak-*-linux-amd64" | head -n 1)
[[ -n "$asset" ]] || fail "$dist holds no amd64 binary"
[[ -f "$dist/install.sh" ]] || fail "$dist holds no install.sh"
version=$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$dist/release.json")
[[ -n "$version" ]] || fail "$dist/release.json names no version"
on_node 'grep -E "^(PRETTY_NAME|VERSION_ID)=" /etc/os-release; dpkg --print-architecture' | sed 's/^/test node: /'

remote=$(on_node 'mktemp -d /var/tmp/anorak-deploy.XXXXXX')
scp -q "${ssh_opts[@]}" "$asset" "$dist/release.json" "$dist/SHA256SUMS" "$dist/install.sh" tools/deploy-node.sh "$target:$remote/"
printf '%s' "$admin_password" | on_node "umask 077 && cat >$remote/admin-password"
if [[ -n "${KIWIX_URL:-}" ]]; then # real-cli-check's Kiwix library: the node may reach its host, which stays out of logs
  kiwix_host=${KIWIX_URL#*://}
  printf '%s' "${kiwix_host%%/*}" | on_node "umask 077 && cat >$remote/kiwix-host"
fi
on_node "sudo systemd-run --quiet --collect --unit=$unit --property=TasksMax=1024 /bin/bash $remote/deploy-node.sh" \
  "$remote" "$(printf '%q' "$admin_user")" "$(printf '%q' "$url/")"

deadline=$((SECONDS + 2700))
until on_node "test -f $remote/status"; do
  ((SECONDS < deadline)) || fail "the deploy on the node took over 45 minutes; it goes on there as $unit"
  sleep 10
done
on_node "cat $remote/deploy.log" | sed "s/${node//./\\.}/<node>/g" # its address stays out of the logs, masked or not
[[ "$(on_node "cat $remote/status")" == 0 ]] || fail "the deploy on the test node failed"

# from outside the node, as people reach it
if ! curl -fsS --max-time 15 "$url/api/healthz" | grep -q '"status": *"pass"' ||
  [[ "$(curl -fsS --max-time 15 "$url/api/v1/version")" != "{\"version\":\"$version\"}" ]]; then
  fail "the test node works but doesn't answer as $version from the runners: is port 3000 reachable?"
fi
echo "deployed $version ($(sha256sum "$asset" | cut -c1-12)) to the test node"
