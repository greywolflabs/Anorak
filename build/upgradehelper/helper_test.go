// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package upgradehelper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type release struct {
	Tag     string
	Draft   bool
	Script  []byte // its install.sh, nil for a release the test never upgrades to
	BadSums bool   // SHA256SUMS lists another digest for install.sh
}

// github stands in for GitHub's release API: the list in pages of 100, and each asset by id, through a redirect
type github struct {
	srv      *httptest.Server
	releases []release
	pages    atomic.Int32
	later    string  // a file whose being there publishes release last
	last     release // the release published later
}

func newGitHub(t *testing.T, releases ...release) *github {
	g := &github{releases: releases}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *github) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/repos/o/r/releases":
		g.pages.Add(1)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		releases := g.releases
		if _, err := os.Stat(g.later); g.later != "" && err == nil {
			releases = append(slices.Clip(releases), g.last)
		}
		list := []map[string]any{}
		for i := (page - 1) * 100; i < page*100 && i < len(releases); i++ {
			rel := releases[i]
			list = append(list, map[string]any{"tag_name": rel.Tag, "draft": rel.Draft, "assets": []map[string]any{
				{"id": 2*i + 1, "name": "install.sh"}, {"id": 2*i + 2, "name": "SHA256SUMS"},
			}})
		}
		b, _ := json.Marshal(list)
		_, _ = w.Write(b)
	case strings.HasPrefix(r.URL.Path, "/repos/o/r/releases/assets/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/o/r/releases/assets/"))
		http.Redirect(w, r, "/download/"+strconv.Itoa(id), http.StatusFound)
	case strings.HasPrefix(r.URL.Path, "/download/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/download/"))
		rel := g.releases[(id-1)/2]
		if id%2 == 1 {
			_, _ = w.Write(rel.Script)
			return
		}
		sum := sha256.Sum256(rel.Script)
		if rel.BadSums {
			sum = sha256.Sum256([]byte("another script"))
		}
		fmt.Fprintf(w, "%s  anorak-%s-linux-amd64\n%s  install.sh\n", strings.Repeat("0", 64), rel.Tag, hex.EncodeToString(sum[:]))
	default:
		http.NotFound(w, r)
	}
}

// box is an install for the helper: its folders in a scratch folder, owned by the test's account as if it were root
type box struct {
	t      *testing.T
	dir    string // the helper's base
	out    string // where the fake install script records its calls, outside the base
	gh     *github
	uid    int // the account install.state names
	clock  int64
	shell  string // more shell run before main, such as a seam replaced
	ca     string
	helper string
}

func newBox(t *testing.T, installed string, gh *github) *box {
	root := t.TempDir()
	b := &box{t: t, dir: filepath.Join(root, "base"), out: filepath.Join(root, "out"), gh: gh, uid: os.Getuid()}
	for _, d := range []string{b.dir, b.dir + "/requests", b.dir + "/status", b.dir + "/work", b.out} {
		require.NoError(t, os.Mkdir(d, 0o700))
	}
	b.writeState(installed)
	b.ca = filepath.Join(root, "ca.pem")
	require.NoError(t, os.WriteFile(b.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gh.srv.Certificate().Raw}), 0o600))
	var err error
	b.helper, err = filepath.Abs("../../tools/upgrade-helper.sh")
	require.NoError(t, err)
	return b
}

func (b *box) writeState(installed string) {
	state := fmt.Sprintf("user=someone\nuid=%d\nmode=single\nversion=%s\n", b.uid, installed)
	require.NoError(b.t, os.WriteFile(b.dir+"/install.state", []byte(state), 0o600))
}

// script is a release's install.sh that records how it was run, reports its milestones and writes outcome, or restored
// for --restore
func (b *box) script(tag, outcome, restored, extra string) []byte {
	return []byte(fmt.Sprintf(`#!/bin/bash
release_tag='%[1]s'
printf '%%s\n' "$*" >>%[2]q/calls
env >%[2]q/env
result='' restore='' progress=/dev/null
while (($#)); do case $1 in --result-file) result=$2; shift 2 ;; --restore) restore=$2; shift 2 ;; --progress-file) progress=$2; shift 2 ;; *) shift ;; esac; done
%[5]s
if [[ -n "$restore" ]]; then
  printf 'outcome=%[4]s\nsnapshot=%%s\n' "$restore" >"$result"
  echo "anorak install: restore said %[4]s"
  exit 0
fi
printf '1 stopping\n2 backed-up\n' >>"$progress"
if [[ %[3]s == upgraded ]]; then printf '3 switched\n4 started\n' >>"$progress"; fi
printf 'outcome=%[3]s\nsnapshot=/var/backups/anorak/upgrades/before.tar.gz\n' >"$result"
echo "anorak install: done %[3]s"
`, tag, b.out, outcome, restored, extra))
}

// recordPause makes a run write the pause it ends with instead of waiting it out
func (b *box) recordPause() {
	b.shell += fmt.Sprintf("\npause=10; sleep() { echo \"$1\" >%q; }", b.out+"/paused")
}

func (b *box) paused() bool {
	_, err := os.Stat(b.out + "/paused")
	return err == nil
}

func (b *box) request(name string) {
	require.NoError(b.t, os.WriteFile(b.dir+"/requests/"+name, nil, 0o600))
}

func (b *box) run(env ...string) {
	out, err := b.runIn(b.t.Context(), env...)
	require.NoError(b.t, err, out)
}

func (b *box) runIn(ctx context.Context, env ...string) (string, error) {
	clock := ""
	if b.clock != 0 {
		clock = fmt.Sprintf("now() { echo %d; }", b.clock)
	}
	script := fmt.Sprintf(`source %q
base=%[2]q requests=%[2]q/requests status=%[2]q/status work=%[2]q/work proxy_file=%[2]q/proxy lock=%[2]q/lock hold=%[2]q/hold
last_start=%[2]q/last-start state=%[2]q/install.state api=%[3]q repo=o/r root_uid=%[4]d tls=(--cacert %[5]q) pause=0
as_account() { "$@"; }
%[6]s
%[7]s
main`, b.helper, b.dir, b.gh.srv.URL, os.Getuid(), b.ca, clock, b.shell)
	cmd := exec.CommandContext(ctx, "bash", "-c", script)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// file reads one of the helper's files as key=value pairs, or nil when it isn't there
func (b *box) file(name string) map[string]string {
	content, err := os.ReadFile(b.dir + "/status/" + name)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(b.t, err)
	kv := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(content)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		kv[k] = v
	}
	return kv
}

// refusal is the last line of the helper's refused file, as key=value pairs
func (b *box) refusal() map[string]string {
	content, err := os.ReadFile(b.dir + "/status/refused")
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(b.t, err)
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	kv := map[string]string{}
	for field := range strings.FieldsSeq(lines[len(lines)-1]) {
		k, v, _ := strings.Cut(field, "=")
		kv[k] = v
	}
	return kv
}

func (b *box) calls() []string {
	content, err := os.ReadFile(b.out + "/calls")
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(b.t, err)
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}

func (b *box) requestsLeft() []string {
	entries, err := os.ReadDir(b.dir + "/requests")
	require.NoError(b.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (b *box) steps() []string {
	content, err := os.ReadFile(b.dir + "/status/steps")
	require.NoError(b.t, err)
	var steps []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(content)), "\n") {
		_, step, _ := strings.Cut(line, " ")
		steps = append(steps, step)
	}
	return steps
}

func TestUpgradesToTheNewest(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.4"}, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[1].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	b.request("upgrade-v0.3.0-beta.5")
	b.recordPause()
	b.run()

	result := b.file("result")
	assert.Equal(t, "0.3.0-beta.5", result["version"])
	assert.Equal(t, "0.3.0-beta.4", result["from"])
	assert.Equal(t, "upgraded", result["outcome"])
	assert.Equal(t, "/var/backups/anorak/upgrades/before.tar.gz", result["snapshot"])
	assert.NotEmpty(t, result["finished"])
	assert.Equal(t, []string{"--non-interactive --allow-restart --result-file " + b.dir + "/work/install.result --progress-file " + b.dir + "/status/steps"}, b.calls())
	assert.Equal(t, []string{"accepted", "downloaded", "upgrading", "stopping", "backed-up", "switched", "started", "finished"}, b.steps())
	assert.Nil(t, b.refusal())
	assert.Empty(t, b.requestsLeft())
	assert.False(t, b.paused(), "nothing left to start it again for")
	assert.NoFileExists(t, b.dir+"/hold")
	log, err := os.ReadFile(b.dir + "/status/log")
	require.NoError(t, err)
	assert.Contains(t, string(log), "anorak install: done upgraded")
}

func TestInstallScriptWithoutProgress(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = bytes.ReplaceAll(b.script("v0.3.0-beta.5", "upgraded", "", ""), []byte("--progress-file)"), []byte("--other)"))
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	assert.Equal(t, []string{"--non-interactive --allow-restart --result-file " + b.dir + "/work/install.result"}, b.calls())
	assert.Equal(t, []string{"accepted", "downloaded", "upgrading", "finished"}, b.steps())
}

func TestRefusals(t *testing.T) {
	now := time.Now().Unix()
	for _, c := range []struct {
		name, installed, request, reason, version, newest string
		releases                                          []release
		lastStart                                         int64
	}{
		{name: "not a tag", installed: "0.3.0-beta.4", request: "upgrade-v0.3", reason: "not-a-request"},
		{name: "not an upgrade", installed: "0.3.0-beta.4", request: "install-v0.3.0-beta.5", reason: "not-a-request"},
		{name: "older", installed: "0.3.0-beta.5", request: "upgrade-v0.3.0-beta.4", reason: "not-newer", version: "0.3.0-beta.4"},
		{name: "equal", installed: "0.3.0-beta.5", request: "upgrade-v0.3.0-beta.5", reason: "not-newer", version: "0.3.0-beta.5"},
		{
			name: "unpublished", installed: "0.3.0-beta.4", request: "upgrade-v0.3.0-beta.6", reason: "not-published",
			version: "0.3.0-beta.6", newest: "0.3.0-beta.5", releases: []release{{Tag: "v0.3.0-beta.5"}, {Tag: "v0.3.0-beta.6", Draft: true}},
		},
		{
			name: "no longer the newest", installed: "0.3.0-beta.4", request: "upgrade-v0.3.0-beta.5", reason: "not-newest",
			version: "0.3.0-beta.5", newest: "0.3.0-beta.6", releases: []release{{Tag: "v0.3.0-beta.5"}, {Tag: "v0.3.0-beta.6"}},
		},
		{
			name: "within 10 minutes", installed: "0.3.0-beta.4", request: "upgrade-v0.3.0-beta.5", reason: "too-soon",
			version: "0.3.0-beta.5", releases: []release{{Tag: "v0.3.0-beta.5"}}, lastStart: now - 9*60,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			gh := newGitHub(t, c.releases...)
			b := newBox(t, c.installed, gh)
			b.clock = now
			if c.lastStart != 0 {
				require.NoError(t, os.WriteFile(b.dir+"/last-start", []byte(strconv.FormatInt(c.lastStart, 10)), 0o600))
			}
			b.request(c.request)
			b.run()

			refused := b.refusal()
			assert.Equal(t, c.reason, refused["reason"])
			assert.Equal(t, c.version, refused["version"])
			assert.Equal(t, c.newest, refused["newest"])
			if c.lastStart != 0 {
				assert.Equal(t, strconv.FormatInt(c.lastStart+600, 10), refused["retry_after"])
			}
			assert.Nil(t, b.file("result"))
			assert.Nil(t, b.calls())
			assert.Empty(t, b.requestsLeft())
		})
	}
}

func TestTenMinutesLater(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	b.clock = time.Now().Unix()
	require.NoError(t, os.WriteFile(b.dir+"/last-start", []byte(strconv.FormatInt(b.clock-600, 10)), 0o600))
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	last, err := os.ReadFile(b.dir + "/last-start")
	require.NoError(t, err)
	assert.Equal(t, strconv.FormatInt(b.clock, 10), strings.TrimSpace(string(last)))
}

func TestSecondRequestWhileOneRuns(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	lock, err := os.OpenFile(b.dir+"/lock", os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer lock.Close()
	require.NoError(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	b.request("upgrade-v0.3.0-beta.5")
	b.recordPause()
	b.run()
	assert.Nil(t, b.refusal())
	assert.Nil(t, b.calls())
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, b.requestsLeft(), "left to the run that holds the lock")
	assert.True(t, b.paused(), "started again for them, not at once")
}

func TestRequestDuringAnUpgrade(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", ": >"+b.dir+"/requests/upgrade-v0.3.0-beta.5")
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	assert.Equal(t, "too-soon", b.refusal()["reason"])
	assert.Len(t, b.calls(), 1)
	assert.Empty(t, b.requestsLeft())
}

func TestOddRequestsAreOnlyRemoved(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	outside := b.out + "/outside"
	require.NoError(t, os.WriteFile(outside, []byte("keep"), 0o600))
	require.NoError(t, os.Mkdir(b.out+"/folder", 0o700))
	require.NoError(t, os.WriteFile(b.out+"/folder/inside", []byte("keep"), 0o600))
	req := b.dir + "/requests/"
	require.NoError(t, os.Symlink(outside, req+"upgrade-v0.3.0-beta.5"))
	require.NoError(t, os.Symlink(b.out+"/folder", req+"upgrade-v0.3.0-beta.6"))
	require.NoError(t, os.Mkdir(req+"upgrade-v0.3.0-beta.7", 0o700))
	require.NoError(t, os.WriteFile(req+"upgrade-v0.3.0-beta.7/x", nil, 0o600))
	require.NoError(t, os.Link(outside, req+"upgrade-v0.3.0-beta.8"))
	require.NoError(t, syscall.Mkfifo(req+"upgrade-v0.3.0-beta.9", 0o600))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // a FIFO opened would hang
	defer cancel()
	out, err := b.runIn(ctx)
	require.NoError(t, err, out)

	assert.Empty(t, b.requestsLeft())
	assert.Equal(t, "not-a-request", b.refusal()["reason"])
	assert.Empty(t, b.refusal()["version"])
	assert.Nil(t, b.calls())
	for _, f := range []string{outside, b.out + "/folder/inside"} {
		content, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.Equal(t, "keep", string(content))
	}
}

func TestUnsafeRequestFolder(t *testing.T) {
	t.Run("a link", func(t *testing.T) {
		b := newBox(t, "0.3.0-beta.4", newGitHub(t))
		require.NoError(t, os.Rename(b.dir+"/requests", b.out+"/requests"))
		require.NoError(t, os.Symlink(b.out+"/requests", b.dir+"/requests"))
		b.request("upgrade-v0.3.0-beta.5")
		b.run()
		assert.Equal(t, "request-folder-unsafe", b.refusal()["reason"])
		assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, b.requestsLeft())
	})
	t.Run("not the account's", func(t *testing.T) {
		b := newBox(t, "0.3.0-beta.4", newGitHub(t))
		b.uid = os.Getuid() + 1
		b.writeState("0.3.0-beta.4")
		b.request("upgrade-v0.3.0-beta.5")
		b.recordPause()
		b.run()
		assert.Equal(t, "request-folder-unsafe", b.refusal()["reason"])
		assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, b.requestsLeft())
		assert.True(t, b.paused())
	})
}

func TestScriptNotMatchingItsChecksums(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5", BadSums: true})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	result := b.file("result")
	assert.Equal(t, "failed-before-change", result["outcome"])
	assert.Equal(t, "checksum", result["reason"])
	assert.Nil(t, b.calls())
}

func TestNewestAcrossPages(t *testing.T) {
	var releases []release
	for i := 1; i < 250; i++ {
		releases = append(releases, release{Tag: fmt.Sprintf("v0.0.%d", i)})
	}
	releases = append(releases, release{Tag: "v1.0.0"})
	gh := newGitHub(t, releases...)
	b := newBox(t, "0.0.5", gh)
	gh.releases[249].Script = b.script("v1.0.0", "upgraded", "", "")
	b.request("upgrade-v1.0.0")
	b.run()
	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	assert.EqualValues(t, 3, gh.pages.Load())
}

func TestNewestAsPromotePicksIt(t *testing.T) {
	t.Run("a stable release before a newer beta", func(t *testing.T) {
		gh := newGitHub(t, release{Tag: "v0.3.0-beta.1"}, release{Tag: "v0.2.0"})
		b := newBox(t, "0.1.0", gh)
		gh.releases[1].Script = b.script("v0.2.0", "upgraded", "", "")
		b.request("upgrade-v0.3.0-beta.1")
		b.run()
		assert.Equal(t, "not-newest", b.refusal()["reason"])
		assert.Equal(t, "0.2.0", b.refusal()["newest"])
		b.request("upgrade-v0.2.0")
		b.run()
		assert.Equal(t, "upgraded", b.file("result")["outcome"])
	})
	t.Run("only pre-releases", func(t *testing.T) {
		gh := newGitHub(t, release{Tag: "v0.3.0-beta.2"}, release{Tag: "v0.3.0-beta.10"}, release{Tag: "v0.3.0-alpha.11"})
		b := newBox(t, "0.2.0", gh)
		b.request("upgrade-v0.3.0-beta.2")
		b.run()
		assert.Equal(t, "not-newest", b.refusal()["reason"])
		assert.Equal(t, "0.3.0-beta.10", b.refusal()["newest"])
	})
}

func TestFailedAfterChangeRestores(t *testing.T) {
	for _, c := range []struct{ restored, outcome string }{{"restored", "restored"}, {"failed-after-change", "restore-failed"}} {
		t.Run(c.outcome, func(t *testing.T) {
			gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
			b := newBox(t, "0.3.0-beta.4", gh)
			gh.releases[0].Script = b.script("v0.3.0-beta.5", "failed-after-change", c.restored, "")
			b.request("upgrade-v0.3.0-beta.5")
			b.run()

			result := b.file("result")
			assert.Equal(t, c.outcome, result["outcome"])
			assert.Equal(t, "/var/backups/anorak/upgrades/before.tar.gz", result["snapshot"])
			assert.Equal(t, "done failed-after-change", result["error"])
			assert.Equal(t, []string{
				"--non-interactive --allow-restart --result-file " + b.dir + "/work/install.result --progress-file " + b.dir + "/status/steps",
				"--non-interactive --restore /var/backups/anorak/upgrades/before.tar.gz --result-file " + b.dir + "/work/restore.result",
			}, b.calls())
			assert.Equal(t, []string{"accepted", "downloaded", "upgrading", "stopping", "backed-up", "restoring", "finished"}, b.steps())
			log, err := os.ReadFile(b.dir + "/status/log")
			require.NoError(t, err)
			if c.outcome == "restored" {
				assert.NoFileExists(t, b.dir+"/hold")
				return
			}
			assert.Equal(t, "restore said failed-after-change", result["restore_error"])
			assert.Contains(t, string(log), "sudo bash "+b.dir+"/work/install.sh --restore /var/backups/anorak/upgrades/before.tar.gz\n")
			assert.FileExists(t, b.dir+"/work/install.sh", "kept for the restore by hand")

			b.clock = time.Now().Unix() + 3600 // nothing runs until root removes the hold, however late
			b.request("upgrade-v0.3.0-beta.5")
			b.run()
			assert.Equal(t, "held", b.refusal()["reason"])
			assert.Len(t, b.calls(), 2)
			assert.Equal(t, "restore-failed", b.file("result")["outcome"])
		})
	}
}

func TestInstallScriptSaysNothing(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "echo 'anorak install: killed'; exit 9")
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	result := b.file("result")
	assert.Equal(t, "unknown", result["outcome"])
	assert.Equal(t, "killed", result["error"])
	assert.FileExists(t, b.dir+"/hold")
	assert.Len(t, b.calls(), 1, "no restore without a backup named")
}

func TestOversizedDownload(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = append(b.script("v0.3.0-beta.5", "upgraded", "", ""), make([]byte, 3*1024*1024)...)
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	result := b.file("result")
	assert.Equal(t, "failed-before-change", result["outcome"])
	assert.Equal(t, "download", result["reason"])
	assert.Nil(t, b.calls())
	assert.NoFileExists(t, b.dir+"/hold")
}

func TestReleaseListUsedAgainForAMinute(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"}, release{Tag: "v0.3.0-beta.6"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[1].Script = b.script("v0.3.0-beta.6", "upgraded", "", "")
	b.clock = time.Now().Unix()
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	b.clock += 59
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "not-newest", b.refusal()["reason"])
	assert.EqualValues(t, 1, gh.pages.Load(), "a refusal within the minute reads no list")

	b.request("upgrade-v0.3.0-beta.6") // what the page offers after the refusal
	b.run()
	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	assert.EqualValues(t, 2, gh.pages.Load(), "an upgrade starts on a list read for it")
}

func TestNewerReleaseWithinTheMinute(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"}, release{Tag: "v0.3.0-beta.6"})
	b := newBox(t, "0.3.0-beta.4", gh)
	b.clock = time.Now().Unix()
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	gh.releases = append(gh.releases, release{Tag: "v0.3.0-beta.7"})
	b.clock += 30
	b.request("upgrade-v0.3.0-beta.6")
	b.run()
	assert.Equal(t, "not-newest", b.refusal()["reason"])
	assert.Equal(t, "0.3.0-beta.7", b.refusal()["newest"])
	assert.Nil(t, b.calls())
}

func TestProxyFileOnlyRootReads(t *testing.T) {
	b := newBox(t, "0.3.0-beta.4", newGitHub(t))
	require.NoError(t, os.WriteFile(b.dir+"/proxy", []byte("http://user:secret@127.0.0.1:1\n"), 0o600))
	require.NoError(t, os.Chmod(b.dir+"/proxy", 0o644))
	b.request("upgrade-v0.3.0-beta.5")
	out, err := b.runIn(t.Context())
	require.Error(t, err)
	assert.Contains(t, out, "isn't a file only root reads")
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, b.requestsLeft())
}

func TestLogStaysUnderItsLimit(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", `for i in $(seq 4000); do printf 'line %05d %050d\n' "$i" 0; done`)
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	log, err := os.ReadFile(b.dir + "/status/log")
	require.NoError(t, err)
	assert.LessOrEqual(t, len(log), 64*1024)
	assert.True(t, strings.HasPrefix(string(log), "line "))
	assert.True(t, strings.HasSuffix(string(log), "line 04000 "+strings.Repeat("0", 50)+"\nanorak install: done upgraded\n"))
}

// connectProxy is an HTTPS proxy to the stand-in only, which counts the connections it tunnels
func connectProxy(t *testing.T, gh *github) (string, *atomic.Int32) {
	target := gh.srv.Listener.Addr().String()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		if r.Host != target {
			http.Error(w, "only the stand-in", http.StatusForbidden)
			return
		}
		n.Add(1)
		dst, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			dst.Close()
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			dst.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(dst, buf)
			dst.Close()
		}()
		_, _ = io.Copy(conn, dst)
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

func TestAccountEnvironmentChangesNothing(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	fake := filepath.Join(t.TempDir(), "bin")
	require.NoError(t, os.Mkdir(fake, 0o700))
	for _, name := range []string{"curl", "jq", "env", "find", "flock"} {
		require.NoError(t, os.WriteFile(fake+"/"+name, []byte("#!/bin/sh\ntouch "+b.out+"/fake-ran\nexit 1\n"), 0o700)) //nolint:gosec // an executable stand-in
	}
	curlHome := t.TempDir()
	require.NoError(t, os.WriteFile(curlHome+"/.curlrc", []byte("proxy = http://127.0.0.1:1\n"), 0o600))
	dead := "http://127.0.0.1:1"
	b.request("upgrade-v0.3.0-beta.5")
	b.run("PATH="+fake+":/usr/bin:/bin", "https_proxy="+dead, "HTTPS_PROXY="+dead, "ALL_PROXY="+dead, "CURL_HOME="+curlHome, "HOME="+curlHome)

	assert.Equal(t, "upgraded", b.file("result")["outcome"])
	assert.NoFileExists(t, b.out+"/fake-ran")
	env, err := os.ReadFile(b.out + "/env")
	require.NoError(t, err)
	assert.NotContains(t, strings.ToLower(string(env)), "proxy")
	assert.NotContains(t, string(env), fake)

	t.Run("the proxy root set", func(t *testing.T) {
		proxy, tunnels := connectProxy(t, gh)
		require.NoError(t, os.WriteFile(b.dir+"/proxy", []byte(proxy+"\n"), 0o600))
		require.NoError(t, os.Remove(b.dir+"/last-start"))
		b.writeState("0.3.0-beta.4")
		b.request("upgrade-v0.3.0-beta.5")
		b.run("https_proxy=" + dead)
		assert.Equal(t, "upgraded", b.file("result")["outcome"])
		assert.Positive(t, tunnels.Load())
		env, err := os.ReadFile(b.out + "/env")
		require.NoError(t, err)
		assert.Contains(t, string(env), "https_proxy="+proxy+"\n")
	})
}

func TestUpgradeCutShort(t *testing.T) {
	b := newBox(t, "0.3.0-beta.4", newGitHub(t))
	result := "version=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=running\nreason=\nsnapshot=\nerror=\nstarted=1\nfinished=\n"
	require.NoError(t, os.WriteFile(b.dir+"/status/result", []byte(result), 0o600))
	require.NoError(t, os.WriteFile(b.dir+"/status/steps", []byte("1 accepted\n2 downloaded\n3 upgrading\n"), 0o600))
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "interrupted", b.file("result")["outcome"])
	assert.FileExists(t, b.dir+"/hold")
	assert.Equal(t, "held", b.refusal()["reason"])
	assert.NotEmpty(t, b.file("result")["finished"])
	assert.Equal(t, []string{"accepted", "downloaded", "upgrading", "finished"}, b.steps())
}

func TestRequestNotRemoved(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "", "")
	b.shell = `as_account() { return 1; }`
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "not-removed", b.refusal()["reason"])
	assert.Nil(t, b.calls())
	assert.Nil(t, b.file("result"))
	assert.Equal(t, []string{"upgrade-v0.3.0-beta.5"}, b.requestsLeft())
}

func TestOutputPastItsLimitKeepsTheEnd(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "upgraded", "",
		`for i in $(seq 4000); do printf 'line %05d %050d\n' "$i" 0; done; echo 'anorak install: the real error'; exit 9`)
	b.shell = "output_max=100000"
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	result := b.file("result")
	assert.Equal(t, "unknown", result["outcome"])
	assert.Equal(t, "the real error", result["error"])
	work, err := os.ReadFile(b.dir + "/work/install.log")
	require.NoError(t, err)
	assert.Less(t, len(work), 100000+4096)
	assert.NotContains(t, string(work), "line 00001 ")
}

func TestNewerReleaseDuringALongUpgrade(t *testing.T) {
	gh := newGitHub(t, release{Tag: "v0.3.0-beta.5"})
	b := newBox(t, "0.3.0-beta.4", gh)
	clock := b.out + "/clock"
	start := time.Now().Unix()
	require.NoError(t, os.WriteFile(clock, []byte(strconv.FormatInt(start, 10)), 0o600))
	b.shell = "now() { cat " + clock + "; }"
	gh.later, gh.last = b.out+"/published", release{Tag: "v0.3.0-beta.6"}
	// eleven minutes go by, a newer release comes out, the upgrade fails, and the admin asks again meanwhile
	gh.releases[0].Script = b.script("v0.3.0-beta.5", "failed-before-change", "", fmt.Sprintf(
		"echo %d >%s; : >%s; : >%s/requests/upgrade-v0.3.0-beta.5", start+11*60, clock, gh.later, b.dir))
	b.request("upgrade-v0.3.0-beta.5")
	b.run()
	assert.Equal(t, "failed-before-change", b.file("result")["outcome"])
	assert.Equal(t, "not-newest", b.refusal()["reason"])
	assert.Equal(t, "0.3.0-beta.6", b.refusal()["newest"])
	assert.Len(t, b.calls(), 1)
}
