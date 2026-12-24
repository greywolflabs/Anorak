#!/bin/bash
# The agent host container's start, as the container's root (docs/anorak/agents.md, A person's container): it checks the
# host's credentials, readies the volume, installs the engines asked for that are missing, writes the runner's file
# and the sandbox's root-owned config, then runs the host as agent with no capabilities. Nothing the volume holds ever
# runs as root: every lookup, check and installer runs as agent, as the host itself does.
set -euo pipefail

bin=/usr/local/bin/anorak
secret=${ANORAK_AGENT_HOST_SECRET:-/run/secrets/anorak-host}
install_engines=${ANORAK_AGENT_HOST_INSTALL:-claude codex}
user=agent uid=1000 home=/home/agent
hostdir=/home/agent/.anorak-host
# root's, in the container's own tmpfs (Podman, Docker and Kubernetes alike), made before anything runs as agent, which
# may write to /dev/shm: the runner's file, and the start's logs and outputs
rundir=/dev/shm/anorak-host logdir=/dev/shm/anorak-host/start
sandbox_conf=/etc/anorak/agent-runner-sandbox.json
base_path=$home/.local/bin:/usr/local/bin:/usr/bin:/bin

say() { echo "anorak agent host: $*" >&2; }
fail() {
  say "$*"
  exit 1
}

# as_agent runs a command as agent, with the host's restrictions and a clean environment, for at most $1 seconds
as_agent() {
  local seconds=$1
  shift
  (cd "$home" && timeout -k 5 "$seconds" setpriv --reuid "$uid" --regid "$uid" --init-groups --no-new-privs --inh-caps=-all --bounding-set=-all -- \
    env -i HOME="$home" USER="$user" LOGNAME="$user" SHELL=/bin/bash PATH="$base_path" LANG=C.UTF-8 "$@")
}

# output runs as_agent with its output in a file of root's, which it prints the start of and removes: a process it
# leaves behind can't hold a pipe open and keep the start waiting
output() {
  local file rc=0
  file=$(mktemp "$logdir/output.XXXXXX")
  as_agent "$@" </dev/null >"$file" 2>&1 || rc=$?
  head -c 65536 "$file"
  rm -f "$file"
  return $rc
}

# login_path is where agent's login shell finds a program, as its terminal does
login_path() {
  output 30 /bin/bash -l -c "echo anorak-path-begin; command -v $1; echo anorak-path-end" |
    awk '/^anorak-path-begin$/ { on = 1; next } /^anorak-path-end$/ { if (on) print p; exit } on { p = $0 }' || true
}

# find_engine sets found to an engine's program, the one agent's login shell finds or else the one in its installer's
# folder, when it runs; with install, its official installer puts it there first when there is none
find_engine() { # program, name, install, installer[, folder in the home[, a folder it needs on its PATH]]
  local program=$1 name=$2 install=$3 installer=$4 dir=${5:-.local/bin} needs=${6:+$6:} path
  found=''
  path=$(login_path "$program")
  [[ "$path" == /* ]] || path=$home/$dir/$program
  if [[ ! -x "$path" && "$install" == true ]]; then
    say "installing $name"
    if ! as_agent 600 /bin/bash -o pipefail -c "$installer" </dev/null >"$logdir/$program-install.log" 2>&1; then
      say "installing $name failed, so agents can't use it until the next start: $(tail -n 3 "$logdir/$program-install.log" | tr '\n' ' ')"
    fi
  fi
  [[ -x "$path" ]] || return 0
  if ! as_agent 60 env PATH="$(dirname "$path"):$needs$base_path" "$path" --version </dev/null >/dev/null 2>&1; then
    say "$name at $path doesn't run, so agents can't use it"
    return 0
  fi
  found=$path
}

wants() { if [[ " $install_engines " == *" $1 "* ]]; then echo true; else echo false; fi; }

[[ "$(id -u)" == 0 ]] || fail "the container must start as its root, which runs the host as $user"
for e in $install_engines; do
  [[ "$e" == claude || "$e" == codex || "$e" == none ]] || fail "ANORAK_AGENT_HOST_INSTALL takes claude, codex or none, not $e"
done
"$bin" --version >/dev/null 2>&1 || fail "$bin, the server's own binary, isn't mounted or doesn't run"
[[ "$(stat -f -c %T /dev/shm 2>/dev/null)" == tmpfs ]] || fail "/dev/shm isn't a tmpfs, so the host's token would outlive the container"
[[ -f "$secret" && -r "$secret" ]] || fail "$secret, the host's credentials, isn't mounted"
url=$(jq -er '.url | strings | select(. != "")' "$secret") || fail "$secret has no url"
uuid=$(jq -er '.uuid | strings | select(. != "")' "$secret") || fail "$secret has no uuid"
jq -e '.token | strings | select(. != "")' "$secret" >/dev/null || fail "$secret has no token"
owner=$(jq -er '.owner_id | numbers | select(. > 0 and . == floor) | tostring' "$secret") || fail "$secret has no owner_id, the person's Anorak user ID"

# the volume: Podman copies the image's agent-owned home into a new one; one made otherwise starts as root's and empty,
# and only then is it given to agent. Its contents are never chowned: a volume that holds files of someone else's came
# from elsewhere, such as a restore that didn't keep owners, and needs fixing by whoever moved it.
[[ -d "$home" && ! -L "$home" ]] || fail "$home must be the person's volume, a directory"
if [[ "$(stat -c %u "$home")" != "$uid" ]]; then
  [[ -z "$(find "$home" -mindepth 1 -maxdepth 1 ! -name lost+found -print -quit)" ]] ||
    fail "$home holds files but isn't $user's (uid $uid in the container): give the volume back to it, such as with podman unshare chown -R, or start from an empty one"
  chown "$uid:$uid" "$home"
fi
chmod 0700 "$home"

rm -rf "$rundir"
install -d -o root -g root -m 0755 "$rundir"
install -d -o root -g root -m 0700 "$logdir"
# the runner's file holds the token: in the tmpfs, out of the volume, written before anything runs as agent and given
# to agent only once nothing it started is left
(umask 077 && jq --arg spool "$hostdir/spool" --arg acp "$hostdir/acp-agents" \
  '{url, uuid, token, name: (.name // "Agent host"), spool_dir: $spool, acp_agents_dir: $acp}' "$secret" >"$rundir/runner.json")
as_agent 30 /usr/bin/mkdir -p -m 0700 "$hostdir" "$hostdir/acp-agents"
# the spool is one host's, named in spool.uuid: signing in again after Remove makes a new host, which mustn't take the
# old one's finished retirement for its own, so another host's spool is set aside as spool.<its uuid>. One from before
# spool.uuid is this host's, unless its retirement finished, which ends a host for good.
as_agent 30 /bin/bash -c 'cd "$1" || exit 1
  if ! old=$(cat spool.uuid 2>/dev/null); then
    old=$2 id=$(cat spool/retirement 2>/dev/null) || id=""
    if [[ "$id" =~ ^[0-9a-f-]{36}$ ]] && jq -e ".finalized == true" "spool/retirements/$id/state.json" >/dev/null 2>&1; then old=finished-$(date +%s); fi
  fi
  if [[ "$old" != "$2" && -d spool ]]; then
    [[ "$old" =~ ^([0-9a-f-]{36}|finished-[0-9]+)$ ]] || old=unknown-$(date +%s)
    mv -T spool "spool.$old" || exit 1
  fi
  mkdir -p -m 0700 spool && { [[ "$old" == "$2" && -f spool.uuid ]] || printf "%s\n" "$2" >spool.uuid; }' _ "$hostdir" "$uuid" ||
  fail "can't ready the host's spool in $hostdir"

find_engine claude "Claude Code" "$(wants claude)" 'curl -fsSL https://claude.ai/install.sh | bash -s stable'
claude=$found
find_engine codex Codex "$(wants codex)" 'curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh'
codex=$found
find_engine opencode OpenCode false '' .opencode/bin
opencode=$found
find_engine agy "Antigravity CLI" false ''
antigravity=$found

# Gemini CLI runs on the Node.js agent's login shell finds, 20 or later, whose folder the agents' PATH gets
gemini='' node_dir='' node=$(login_path node)
if [[ "$node" == /* ]]; then
  major=$(output 30 "$node" --version) || major=''
  major=${major#v} major=${major%%.*}
  if [[ "$major" =~ ^[0-9]+$ ]] && ((major >= 20)); then
    node_dir=$(dirname "$node")
    find_engine gemini "Gemini CLI" false '' .local/bin "$node_dir"
    gemini=$found
  fi
fi
if [[ -n "$gemini" ]] && ! "$bin" agent-runner gemini-setup </dev/null >"$logdir/gemini-setup.log" 2>&1; then
  say "Gemini CLI's settings weren't written, so agents can't use it: $(tail -n 1 "$logdir/gemini-setup.log")"
  gemini=''
fi

path=$base_path
for program in "$node_dir/node" "$antigravity" "$gemini" "$opencode" "$codex" "$claude"; do
  dir=$(dirname "$program")
  if [[ "$program" == /* && ":$path:" != *":$dir:"* ]]; then path=$dir:$path; fi
done

# engine_env is where agent's login shell keeps the engines' config when it says so, as the shell its terminal runs in
# tmux does, so the agents use the logins signed in there (install.sh's find_engine_env)
engine_env='{}'
out=$(output 30 env TMUX=/nonexistent/anorak-start,0,0 TMUX_PANE=%0 /usr/bin/setsid -w /bin/bash -l -i -c 'echo anorak-env-begin; env; echo anorak-env-end') || true
out=$(sed -n '/^anorak-env-begin$/,/^anorak-env-end$/p' <<<"$out")
if [[ "$out" != *$'\n'anorak-env-end* ]]; then
  say "agent's login shell didn't say where it keeps the engines' config, so the agents use their defaults"
else
  for key in CLAUDE_CONFIG_DIR CODEX_HOME GEMINI_CLI_HOME; do
    value=$(sed -n "s/^$key=//p" <<<"$out" | tail -n 1)
    [[ "$value" == /* ]] || continue
    engine_env=$(jq -c --arg k "$key" --arg v "$(realpath -ms -- "$value")" '. + {($k): $v}' <<<"$engine_env")
  done
fi
mapfile -t env_args < <(jq -r 'to_entries[] | "\(.key)=\(.value)"' <<<"$engine_env")

if [[ -n "$codex" ]] && ! out=$(output 60 env PATH="$path" "${env_args[@]}" "$codex" sandbox -c sandbox_mode=read-only -- true); then
  say "warning: Codex's sandbox doesn't start here ($(head -n 1 <<<"${out:-no output}")), so a Codex build turn asks before every command and a planning turn can't run any"
fi

# nothing the checks above started as agent outlives them
pkill -KILL -u "$uid" || true
for _ in $(seq 50); do pgrep -u "$uid" >/dev/null || break; sleep 0.1; done
! pgrep -u "$uid" >/dev/null || fail "programs the start ran as $user don't end"

chown "$uid:$uid" "$rundir/runner.json"

jq -n --arg owner "$owner" --arg user "$user" --arg path "$path" --arg claude "$claude" --arg codex "$codex" \
  --arg opencode "$opencode" --arg gemini "$gemini" --arg antigravity "$antigravity" --argjson env "$engine_env" \
  '{mode: "account", users: {($owner): $user}, path: $path, tmux: "/usr/bin/tmux", acp_agents: true, previews: true,
    engines: ({claude: $claude, codex: $codex, opencode: $opencode, gemini: $gemini, antigravity: $antigravity}
      | with_entries(select(.value != "")))} + (if $env == {} then {} else {engine_env: $env} end)' >"$sandbox_conf.new"
chmod 0644 "$sandbox_conf.new"
mv "$sandbox_conf.new" "$sandbox_conf"

say "starting the host for Anorak user $owner at $url ($uuid), with $(jq -r '.engines | keys | if . == [] then "no engines" else join(", ") end' "$sandbox_conf")"
cd "$hostdir"
exec setpriv --reuid "$uid" --regid "$uid" --init-groups --no-new-privs --inh-caps=-all --bounding-set=-all -- \
  env -i HOME="$home" USER="$user" LOGNAME="$user" SHELL=/bin/bash PATH="$path" LANG=C.UTF-8 \
  "$bin" agent-runner run --runner-config "$rundir/runner.json" --sandbox-config "$sandbox_conf"
