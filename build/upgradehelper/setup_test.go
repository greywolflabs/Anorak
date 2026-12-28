// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgradehelper

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	buildrelease "gitea.dev/build/release"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// installFuncs are the install script's functions that set the upgrade helper up, cut whole out of a release's copy of
// tools/install.sh, run with stand-ins for what needs root
var installFuncs = []string{
	"state_get", "state_set", "plist", "progress", "install_origin", "root_path", "save_proxy", "put_file",
	"setup_helper", "mac_helper_job", "remove_helper", "clear_hold", "record_origin",
}

// setup is a scratch root for the install script's helper functions
type setup struct {
	t        *testing.T
	root     string
	stamped  bool   // a release's install.sh, carrying the helper, or the repository's copy
	vars     string // more shell run before the commands
	helper   []byte
	launched bool // launchctl print finds the job
}

func newSetup(t *testing.T) *setup {
	s := &setup{t: t, root: t.TempDir(), stamped: true}
	for _, d := range []string{"units", "daemons", "lib", "etc", "out"} {
		require.NoError(t, os.Mkdir(filepath.Join(s.root, d), 0o755))
	}
	var err error
	s.helper, err = os.ReadFile("../../tools/upgrade-helper.sh")
	require.NoError(t, err)
	return s
}

func (s *setup) script() string {
	src, err := os.ReadFile("../../tools/install.sh")
	require.NoError(s.t, err)
	if s.stamped {
		src, err = buildrelease.StampInstaller(src, s.helper, "v0.3.0")
		require.NoError(s.t, err)
	}
	var funcs strings.Builder
	for _, name := range installFuncs {
		f := regexp.MustCompile(`(?ms)^` + name + `\(\) \{(?:[^\n]*\}|[^\n]*\n.*?^\})\n`).Find(src) // one line, or to its "}" line
		require.NotNil(s.t, f, name)
		funcs.Write(f)
	}
	// its heredoc holds the helper, whose own functions end in a "}" line too
	f := regexp.MustCompile(`(?ms)^helper_script\(\) \{\n.*?^ANORAK_UPGRADE_HELPER\n\}\n`).Find(src)
	require.NotNil(s.t, f)
	funcs.Write(f)
	loaded := 1
	if s.launched {
		loaded = 0
	}
	return fmt.Sprintf(`set -euo pipefail
r=%[1]q
etc=$r/etc state=$r/etc/install.state origin_file=$r/etc/install-source units=$r/units daemons=$r/daemons
upgrade_dir=$r/upgrade helper=$r/lib/anorak-upgrade-helper repo=greywolflabs/Anorak production=greywolflabs/Anorak
root_uid=$(id -u) rootgroup=$(id -gn) user=$(id -un) gid=$(id -g) macos=false
local_binary='' token_file='' proxy='' proxy_given=false progress_file=''
proxy_re='^(https?|socks5h?)://[^[:space:]]+$'
say() { echo "say: $*"; }
fail() { echo "fail: $*" >&2; exit 1; }
calls() { echo "$*" >>"$r/out/calls"; }
systemctl() { calls systemctl "$@"; }
plutil() { calls plutil "$@"; }
chown() { calls chown "$@"; }
chmod() { case $1 in -N | +a) calls chmod "$@" ;; *) command chmod "$@" ;; esac; }
launchctl() {
  calls launchctl "$@"
  if [[ $1 == print ]]; then return %[3]d; fi
}
install() {
  local a=()
  while (($#)); do case $1 in -o | -g) shift 2 ;; *) a+=("$1"); shift ;; esac; done
  command install "${a[@]}"
}
%[2]s
%[4]s
`, s.root, funcs.String(), loaded, s.vars)
}

// run runs the commands with the install script's functions and returns what they said
func (s *setup) run(commands string, env ...string) string {
	out, err := s.runErr(commands, env...)
	require.NoError(s.t, err, out)
	return out
}

func (s *setup) runErr(commands string, env ...string) (string, error) {
	cmd := exec.CommandContext(s.t.Context(), "bash", "-c", s.script()+commands) //nolint:gosec // the test's own script, of install.sh's functions
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *setup) calls() []string {
	content, err := os.ReadFile(s.root + "/out/calls")
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(s.t, err)
	require.NoError(s.t, os.Remove(s.root+"/out/calls"))
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}

func (s *setup) read(path string) string {
	content, err := os.ReadFile(filepath.Join(s.root, path))
	require.NoError(s.t, err)
	return string(content)
}

func (s *setup) mode(path string) os.FileMode {
	info, err := os.Lstat(filepath.Join(s.root, path))
	require.NoError(s.t, err)
	return info.Mode().Perm()
}

func (s *setup) state(key string) (string, bool) {
	content, err := os.ReadFile(s.root + "/etc/install.state")
	require.NoError(s.t, err)
	value, found := "", false
	for line := range strings.SplitSeq(string(content), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			value, found = v, true
		}
	}
	return value, found
}

// gone fails for any of the helper's paths that is still there
func (s *setup) gone() {
	for _, p := range []string{"upgrade", "lib/anorak-upgrade-helper", "units/anorak-upgrade.path", "units/anorak-upgrade.service", "daemons/sh.anorak.upgrade.plist"} {
		_, err := os.Lstat(filepath.Join(s.root, p))
		assert.True(s.t, os.IsNotExist(err), "%s is still there", p)
	}
}

func TestHelperSetUpOnLinux(t *testing.T) {
	s := newSetup(t)
	out := s.run("record_origin")
	assert.NotContains(t, out, "fail")

	source, _ := s.state("source")
	assert.Equal(t, "release", source)
	assert.Equal(t, "release\n", s.read("etc/install-source"))
	assert.Equal(t, os.FileMode(0o644), s.mode("etc/install-source"))
	for path, mode := range map[string]os.FileMode{"upgrade": 0o755, "upgrade/requests": 0o700, "upgrade/status": 0o750, "upgrade/work": 0o700, "lib/anorak-upgrade-helper": 0o755} {
		assert.Equal(t, mode, s.mode(path), path)
	}
	assert.Equal(t, string(s.helper), s.read("lib/anorak-upgrade-helper"))
	assert.NoFileExists(t, s.root+"/upgrade/proxy")
	assert.Equal(t, fmt.Sprintf(`[Unit]
Description=Anorak upgrade helper
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=oneshot
ExecStart=/usr/bin/env -i /bin/bash --noprofile --norc %s/lib/anorak-upgrade-helper
TimeoutStartSec=infinity
KillMode=process

[Install]
WantedBy=multi-user.target
`, s.root), s.read("units/anorak-upgrade.service"))
	assert.Equal(t, fmt.Sprintf(`[Unit]
Description=Anorak upgrade requests

[Path]
DirectoryNotEmpty=%s/upgrade/requests

[Install]
WantedBy=paths.target
`, s.root), s.read("units/anorak-upgrade.path"))
	calls := s.calls()
	assert.Contains(t, calls, "systemctl daemon-reload")
	assert.Contains(t, calls, "systemctl enable -q anorak-upgrade.path anorak-upgrade.service")
	assert.Contains(t, calls, "systemctl restart anorak-upgrade.path")
	for _, c := range calls {
		assert.NotRegexp(t, `systemctl (stop|restart|start|kill).*anorak-upgrade\.service`, c, "it never stops the helper, which may be running this install")
	}

	s.run(`chmod 0666 "$r/lib/anorak-upgrade-helper" "$r/units/anorak-upgrade.path"; record_origin`)
	assert.Contains(t, s.calls(), "systemctl start anorak-upgrade.path", "nothing changed, so the path unit isn't restarted")
	assert.Equal(t, os.FileMode(0o755), s.mode("lib/anorak-upgrade-helper"), "an unchanged file gets its mode back")
	assert.Equal(t, os.FileMode(0o644), s.mode("units/anorak-upgrade.path"))

	t.Run("a link in place of a root folder", func(t *testing.T) {
		require.NoError(t, os.RemoveAll(s.root+"/upgrade/status"))
		require.NoError(t, os.Symlink(s.root+"/out", s.root+"/upgrade/status"))
		out, err := s.runErr("record_origin")
		require.Error(t, err)
		assert.Contains(t, out, "isn't a folder only root writes to")
	})
}

func TestHelperSetUpOnMacOS(t *testing.T) {
	s := newSetup(t)
	s.vars = "macos=true"
	s.run("record_origin")
	assert.Equal(t, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>sh.anorak.upgrade</string>
  <key>ProgramArguments</key>
  <array><string>/usr/bin/env</string><string>-i</string><string>/bin/bash</string><string>--noprofile</string><string>--norc</string><string>%[1]s/lib/anorak-upgrade-helper</string></array>
  <key>QueueDirectories</key><array><string>%[1]s/upgrade/requests</string></array>
  <key>RunAtLoad</key><true/>
  <key>AbandonProcessGroup</key><true/>
  <key>StandardOutPath</key><string>%[1]s/upgrade/work/helper.log</string>
  <key>StandardErrorPath</key><string>%[1]s/upgrade/work/helper.log</string>
</dict>
</plist>
`, s.root), s.read("daemons/sh.anorak.upgrade.plist"))
	user := strings.TrimSpace(s.run("id -un"))
	calls := s.calls()
	assert.Contains(t, calls, "plutil -lint -s "+s.root+"/daemons/sh.anorak.upgrade.plist.new")
	assert.Contains(t, calls, "chmod -N "+s.root+"/upgrade/status")
	assert.Contains(t, calls, "chmod +a user:"+user+" allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit "+s.root+"/upgrade/status")
	assert.Contains(t, calls, "launchctl enable system/sh.anorak.upgrade")
	assert.Contains(t, calls, "launchctl bootstrap system "+s.root+"/daemons/sh.anorak.upgrade.plist")
	assert.NotContains(t, calls, "launchctl bootout system/sh.anorak.upgrade")

	s.launched = true
	s.run("record_origin")
	assert.NotContains(t, s.calls(), "launchctl bootstrap system "+s.root+"/daemons/sh.anorak.upgrade.plist", "loaded and unchanged")
}

func TestHelperOnlyForProductionReleases(t *testing.T) {
	for _, c := range []struct {
		name, vars, source string
		stamped, helper    bool
	}{
		{"a release's own install.sh", "", "release", true, true},
		{"the repository's copy", "", "release", false, false},
		{"a local binary, as the test node deploys", "local_binary=anorak-0.3.0-linux-amd64", "local", true, false},
		{"a token", "token_file=token", "token", true, false},
		{"another repository", "repo=greywolflabs/Anorak", "token", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSetup(t)
			s.run("record_origin") // set up by a release's install.sh first
			s.calls()
			require.NoError(t, os.WriteFile(s.root+"/upgrade/hold", []byte("interrupted\n"), 0o600))
			s.stamped, s.vars = c.stamped, c.vars
			out := s.run("record_origin")
			source, _ := s.state("source")
			assert.Equal(t, c.source, source)
			assert.Equal(t, c.source+"\n", s.read("etc/install-source"))
			if c.helper {
				assert.DirExists(t, s.root+"/upgrade/requests")
				assert.NoFileExists(t, s.root+"/upgrade/hold", "a run that leaves Anorak answering lets upgrades run again")
				return
			}
			assert.Contains(t, out, "removed the upgrade helper")
			s.gone()
			assert.Contains(t, s.calls(), "systemctl disable -q --now anorak-upgrade.path")
		})
	}
}

func TestHelperRemoved(t *testing.T) {
	s := newSetup(t)
	s.run("record_origin")
	outside := s.root + "/out/outside"
	require.NoError(t, os.WriteFile(outside, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(outside, s.root+"/upgrade/requests/upgrade-v0.3.1"))
	require.NoError(t, os.Symlink(s.root+"/out", s.root+"/upgrade/requests/folder"))

	s.stamped, s.vars = false, "progress_file="+s.root+"/upgrade/status/steps"
	out := s.run("record_origin")
	assert.Contains(t, out, "carries no upgrade helper")
	assert.DirExists(t, s.root+"/upgrade", "the helper's own run of a release's install.sh keeps it")

	s.run("remove_helper") // as --uninstall does, also given --progress-file
	s.gone()
	assert.Equal(t, "keep", s.read("out/outside"))

	s.stamped, s.vars = true, "macos=true"
	s.run("record_origin")
	s.launched = true
	s.run("remove_helper")
	s.gone()
	assert.Contains(t, s.calls(), "launchctl bootout system/sh.anorak.upgrade")
}

func TestHelperProxy(t *testing.T) {
	s := newSetup(t)
	s.vars = "proxy=http://user:secret@proxy.example:3128 proxy_given=true"
	s.run("record_origin")
	proxy, _ := s.state("proxy")
	assert.Equal(t, "http://user:secret@proxy.example:3128", proxy)
	assert.Equal(t, proxy+"\n", s.read("upgrade/proxy"))
	assert.Equal(t, os.FileMode(0o600), s.mode("upgrade/proxy"))

	s.vars = ""
	s.run("record_origin", "https_proxy=http://other.example:3128")
	assert.Equal(t, proxy+"\n", s.read("upgrade/proxy"), "the saved one stays")

	s.vars = "proxy='' proxy_given=true"
	s.run("record_origin")
	assert.NoFileExists(t, s.root+"/upgrade/proxy")
	s.vars = ""
	s.run("record_origin", "https_proxy=http://other.example:3128")
	assert.NoFileExists(t, s.root+"/upgrade/proxy", "--no-proxy is kept too")

	s = newSetup(t)
	s.run("record_origin", "HTTPS_PROXY=socks5h://proxy.example:1080")
	assert.Equal(t, "socks5h://proxy.example:1080\n", s.read("upgrade/proxy"), "none saved: the environment's")
	s = newSetup(t)
	out := s.run("record_origin", "https_proxy=proxy.example:3128")
	assert.Contains(t, out, "isn't a URL the upgrade helper takes")
	assert.NoFileExists(t, s.root+"/upgrade/proxy")
}

func TestPutFileFails(t *testing.T) {
	s := newSetup(t)
	out, err := s.runErr(`put_file "$r/missing/install-source" 0644 <<<release || true; echo "went on"`)
	require.Error(t, err, "a failed write stops the run, also where the caller tolerates a failure")
	assert.Contains(t, out, "can't write")
	assert.NotContains(t, out, "went on")

	out, err = s.runErr(`plist "$r/missing/sh.anorak.upgrade.plist" <<<plist && echo changed; echo "went on"`)
	require.Error(t, err)
	assert.Contains(t, out, "can't write")
	assert.NotContains(t, out, "went on")
}

func TestProgress(t *testing.T) {
	s := newSetup(t)
	s.run("progress stopping")
	s.vars = "progress_file=" + s.root + "/out/steps"
	s.run("progress stopping; progress backed-up")
	assert.Regexp(t, `^[0-9]+ stopping\n[0-9]+ backed-up\n$`, s.read("out/steps"))
}
