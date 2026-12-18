// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
)

// gitConfig is the git configuration of every sandbox. It is the sandbox's global config file, so the agent's own git
// commands have it too, and every git command the launcher runs passes it as well. No hooks or templates run, only
// HTTPS and HTTP reach other repositories, submodules aren't fetched, and the only credential is the lease's token,
// through the sandbox's askpass. The host's system config is never read (GIT_CONFIG_NOSYSTEM), and with no system or
// global LFS filter configured, LFS content is never fetched.
func (l layout) gitConfig() [][2]string {
	return [][2]string{
		{"core.hooksPath", "/dev/null"}, // a directory no one can put a hook in
		{"core.fsmonitor", "false"},
		{"core.askPass", l.askpass()},
		{"credential.helper", ""},
		{"init.templateDir", ""},
		{"http.followRedirects", "false"}, // a redirect would take the lease's token wherever it leads
		{"protocol.allow", "never"},
		{"protocol.https.allow", "always"},
		{"protocol.http.allow", "always"},
		{"submodule.recurse", "false"},
		{"fetch.recurseSubmodules", "false"},
		{"advice.detachedHead", "false"},
	}
}

// gitConfigFile is the git config the sandbox's own runs and engines get, which git the sandbox runs itself also has on
// its command line. It names no askpass: one would answer any host's prompt with the lease's token.
func (l layout) gitConfigFile() []byte {
	var b bytes.Buffer
	for _, kv := range l.gitConfig() {
		if kv[0] == "core.askPass" {
			continue
		}
		section, rest, _ := strings.Cut(kv[0], ".")
		if sub, key, ok := strings.Cut(rest, "."); ok { // section.subsection.key
			fmt.Fprintf(&b, "[%s %q]\n\t%s = %q\n", section, sub, key, kv[1])
		} else {
			fmt.Fprintf(&b, "[%s]\n\t%s = %q\n", section, rest, kv[1])
		}
	}
	return b.Bytes()
}

// env is the environment of everything the sandbox runs: nothing from the runner's. In ModeAccount the engines find
// the account's own logins in its home; git still runs with the sandbox's config.
func (l layout) env(c *AdminConfig, osUser, token string) []string {
	env := []string{"HOME=" + l.home(), "USER=" + osUser, "LOGNAME=" + osUser, "PATH=" + c.Path, utf8Env()}
	if !l.account {
		env = append(env, l.engineHomes()...)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+l.gitconfig(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="+l.askpass(),
		"GIT_LFS_SKIP_SMUDGE=1", "ANORAK_GIT_TOKEN="+token)
}

// engineHomes point each engine at its folder in the sandbox's home.
func (l layout) engineHomes() []string {
	var env []string
	for _, e := range agent.Engines() {
		for _, h := range e.Homes {
			env = append(env, h.Env+"="+filepath.Join(l.home(), h.Dir))
		}
	}
	return env
}

// engineEnv is the environment of a turn's engines: env without its askpass, or in ModeAccount the account's own, with
// its git config. Either way their git gets the lease's tokens from the sandbox's credential helper only.
func (l layout) engineEnv(c *AdminConfig, osUser string, h *ExecHeader) []string {
	env := []string{"HOME=" + l.home(), "USER=" + osUser, "LOGNAME=" + osUser, "PATH=" + c.Path, utf8Env(), "GIT_TERMINAL_PROMPT=0"}
	if !l.account {
		env = slices.DeleteFunc(l.env(c, osUser, ""), func(kv string) bool {
			return strings.HasPrefix(kv, "GIT_ASKPASS=") || strings.HasPrefix(kv, "ANORAK_GIT_TOKEN=")
		})
	} else {
		for _, key := range slices.Sorted(maps.Keys(c.EngineEnv)) {
			env = append(env, key+"="+c.EngineEnv[key])
		}
	}
	return append(append(env, l.credentialEnv(h)...), authorEnv(h.Author)...)
}

// acpEnv is an ACP engine's own environment for a run in the workspace dir, "" outside one, last so it wins.
func acpEnv(engine, dir string, node bool) []string {
	if e, ok := agent.EngineByName(engine); ok && e.ACP != nil && e.ACP.Env != nil {
		return e.ACP.Env(dir, node)
	}
	return nil
}

// authorEnv names the turn's driver as the default author and committer of its commits. Git takes these over any user.*
// setting, `-c` included, while a command's own --author or variables still win. An author git can't take sets none,
// so a lease the server should never send leaves the engine to find its own, as before.
func authorEnv(a *agent.LeaseAuthor) []string {
	if a == nil {
		return nil
	}
	if !a.Usable() {
		fmt.Fprintln(os.Stderr, "the lease's author isn't one git takes, so commits get no default identity")
		return nil
	}
	return []string{"GIT_AUTHOR_NAME=" + a.Name, "GIT_AUTHOR_EMAIL=" + a.Email, "GIT_COMMITTER_NAME=" + a.Name, "GIT_COMMITTER_EMAIL=" + a.Email}
}

// credentialEnv hands the lease's tokens to the sandbox's credential helper, for the instance's URL only: the task's
// repository and the CI repositories it links to get the push token, the instance's other repositories the read
// token, and any other host or path nothing. The helper replaces every other helper under the instance's URL alone, so the account's own keep working
// for the rest, and git follows no redirect there, which would take a token out of it.
func (l layout) credentialEnv(h *ExecHeader) []string {
	u, err := url.Parse(h.CloneURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	origin := u.Scheme + "://" + u.Host
	prefix := strings.TrimSuffix(path.Dir(path.Dir(u.Path)), "/") + "/" // the instance's subpath, under which its repositories are
	instance := origin + prefix
	pushFile := ""
	if h.Attempt != "" {
		pushFile = l.pushList(h.Attempt)
	}
	return []string{
		"ANORAK_GIT_TOKEN=" + h.Token, "ANORAK_GIT_READ_TOKEN=" + h.ReadToken,
		"ANORAK_GIT_ORIGIN=" + origin, "ANORAK_GIT_REPO=" + u.Path, "ANORAK_GIT_PREFIX=" + prefix, "ANORAK_GIT_PUSH_REPOS=" + pushRepos(h.PushRepos),
		"ANORAK_GIT_PUSH_FILE=" + pushFile,
		"GIT_CONFIG_COUNT=4",
		"GIT_CONFIG_KEY_0=credential." + origin + ".useHttpPath", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=credential." + instance + ".helper", "GIT_CONFIG_VALUE_1=",
		"GIT_CONFIG_KEY_2=credential." + instance + ".helper", "GIT_CONFIG_VALUE_2=!" + shellQuote(l.credentialHelper()),
		"GIT_CONFIG_KEY_3=http." + instance + ".followRedirects", "GIT_CONFIG_VALUE_3=false",
		"GITEA_INSTANCE_URL=" + strings.TrimSuffix(instance, "/"), "GITEA_TOKEN=" + h.Token, // tea's login
	}
}

// pushRepos lists the linked CI repositories for the helper, space separated, leaving out any name that isn't a plain
// owner/name, which the server never sends.
func pushRepos(names []string) string {
	plain := make([]string, 0, len(names))
	for _, n := range names {
		owner, name, ok := strings.Cut(n, "/")
		if ok && owner != "" && name != "" && !strings.ContainsAny(n, " \t\n*?[]'\"\\$`") && !strings.Contains(name, "/") {
			plain = append(plain, n)
		}
	}
	return strings.Join(plain, " ")
}

// shellQuote quotes s for the shell git runs a credential helper through.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (l layout) credentialHelper() string { return filepath.Join(l.root, "run", "credential") }

// git runs one git command with the sandbox's config and environment.
func (l layout) git(ctx context.Context, env []string, dir string, args ...string) error {
	_, err := l.gitOut(ctx, env, dir, args...)
	return err
}

// gitOut runs one git command with the sandbox's config and environment, and returns its output, trimmed.
func (l layout) gitOut(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	full := make([]string, 0, 2*len(l.gitConfig())+len(args))
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env = dir, env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// gitIn runs one git command with stdin as its standard input, and returns its output, trimmed.
func (l layout) gitIn(ctx context.Context, env []string, dir, stdin string, args ...string) (string, error) {
	out, err := l.gitRaw(ctx, env, dir, stdin, args...)
	return strings.TrimSpace(out), err
}

// gitRaw is gitIn without trimming, for output such as NUL-separated paths, where spaces belong to the names.
func (l layout) gitRaw(ctx context.Context, env []string, dir, stdin string, args ...string) (string, error) {
	full := make([]string, 0, 2*len(l.gitConfig())+len(args))
	for _, kv := range l.gitConfig() {
		full = append(full, "-c", kv[0]+"="+kv[1])
	}
	cmd := exec.CommandContext(ctx, "git", append(full, args...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// gitVerb is the git command's name, after the options naming its directories and setting its config.
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c":
			i++
		case !strings.HasPrefix(a, "--git-dir=") && !strings.HasPrefix(a, "--work-tree="):
			return a
		}
	}
	return ""
}

// mirrorConfig is the whole config of a mirror. Prepare writes it before each use, so nothing an agent added there,
// such as a filter, a URL rewrite, an include or a protocol, takes effect.
const mirrorConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = true\n"

// preparedMirrorConfig is mirrorConfig with the server's repository as origin, for the agent's git push and tea.
func preparedMirrorConfig(cloneURL string) string {
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(cloneURL)
	return mirrorConfig + "[remote \"origin\"]\n\turl = \"" + quoted + "\"\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
}

// keptMirrorConfig is the mirror's config for the writers that have no clone URL: mirrorConfig, keeping the origin
// prepare wrote, since other tasks' agents may be using the mirror meanwhile.
func keptMirrorConfig(mirror string) string {
	cmd := exec.Command("git", "config", "--file", filepath.Join(mirror, "config"), "--no-includes", "--get", "remote.origin.url")
	cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		return mirrorConfig
	}
	origin := strings.TrimSpace(string(out))
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return mirrorConfig
	}
	return preparedMirrorConfig(origin)
}

// credentialHelperScript answers git's request for credentials for the server's own URL only, as credentialEnv sets it.
const credentialHelperScript = `#!/bin/sh
[ "$1" = get ] || exit 0
protocol= host= path=
while IFS= read -r line && [ -n "$line" ]; do
	case "$line" in
	protocol=*) protocol=${line#protocol=} ;;
	host=*) host=${line#host=} ;;
	path=*) path=${line#path=} ;;
	esac
done
[ -n "$ANORAK_GIT_ORIGIN" ] && [ "$protocol://$host" = "$ANORAK_GIT_ORIGIN" ] || exit 0
case "/$path" in
"$ANORAK_GIT_REPO" | "${ANORAK_GIT_REPO%.git}") token=$ANORAK_GIT_TOKEN ;;
"$ANORAK_GIT_PREFIX"*)
	token=$ANORAK_GIT_READ_TOKEN
	push=$ANORAK_GIT_PUSH_REPOS
	if [ -n "$ANORAK_GIT_PUSH_FILE" ]; then
		push=
		[ -f "$ANORAK_GIT_PUSH_FILE" ] && [ ! -L "$ANORAK_GIT_PUSH_FILE" ] && [ "$(wc -c < "$ANORAK_GIT_PUSH_FILE")" -le 65536 ] &&
			push=$(head -c 65536 -- "$ANORAK_GIT_PUSH_FILE")
	fi
	set -f
	for r in $push; do
		case "/$path" in
		"$ANORAK_GIT_PREFIX$r.git" | "$ANORAK_GIT_PREFIX$r") token=$ANORAK_GIT_TOKEN ;;
		esac
	done ;;
*) exit 0 ;;
esac
[ -n "$token" ] || exit 0
printf 'username=anorak\npassword=%s\n' "$token"
`

const askpassScript = `#!/bin/sh
case "$1" in
Username*) echo anorak ;;
*) printf '%s\n' "$ANORAK_GIT_TOKEN" ;;
esac
`
