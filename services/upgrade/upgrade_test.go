// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitea.dev/modules/test"
	"gitea.dev/modules/updatechecker"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func helperFolder(t *testing.T) string {
	dir := t.TempDir()
	base := filepath.Join(dir, "helper")
	require.NoError(t, os.Mkdir(base, 0o755))
	require.NoError(t, os.Mkdir(filepath.Join(base, "requests"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(base, "status"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "install-source"), []byte("release\n"), 0o600))
	t.Cleanup(test.MockVariableValue(&Base, base))
	t.Cleanup(test.MockVariableValue(&SourceFile, filepath.Join(dir, "install-source")))
	t.Cleanup(test.MockVariableValue(&BaseOwner, os.Getuid()))
	return base
}

func TestButtonWorks(t *testing.T) {
	base := helperFolder(t)
	assert.True(t, ButtonWorks())

	for word, want := range map[string]string{"token": SourceToken, "local": SourceLocal, "release": SourceRelease, "other": SourceUnknown, "": SourceUnknown} {
		require.NoError(t, os.WriteFile(SourceFile, []byte(word), 0o600))
		assert.Equal(t, want, Source(), word)
	}
	require.NoError(t, os.Remove(SourceFile))
	assert.Equal(t, SourceUnknown, Source())
	require.NoError(t, os.Symlink(filepath.Join(filepath.Dir(base), "elsewhere"), SourceFile))
	assert.Equal(t, SourceUnknown, Source(), "a link isn't followed")
	require.NoError(t, os.Remove(SourceFile))
	require.NoError(t, os.WriteFile(SourceFile, []byte("release"), 0o600))

	requests := filepath.Join(base, "requests")
	require.NoError(t, os.Chmod(requests, 0o770))
	assert.False(t, ButtonWorks(), "requests/ writable by its group")
	require.NoError(t, os.Chmod(requests, 0o700))
	require.NoError(t, os.Rename(requests, requests+".real"))
	require.NoError(t, os.Symlink(requests+".real", requests))
	assert.False(t, ButtonWorks(), "requests/ a link")
	require.NoError(t, os.Remove(requests))
	assert.False(t, ButtonWorks(), "no requests/: the helper isn't set up")
	require.NoError(t, os.Rename(requests+".real", requests))
	require.NoError(t, os.Chmod(base, 0o777))
	assert.False(t, ButtonWorks(), "its folder writable by anyone")
	require.NoError(t, os.Chmod(base, 0o755))
	defer test.MockVariableValue(&BaseOwner, os.Getuid()+1)()
	assert.False(t, ButtonWorks(), "its folder someone else's")
}

func TestReadStatus(t *testing.T) {
	base := helperFolder(t)
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(base, "status", name), []byte(content), 0o600))
	}
	write("result", "id=100\nversion=0.3.0-beta.5\nfrom=0.3.0-beta.4\noutcome=restored\nreason=install\nsnapshot=/var/backups/anorak/upgrades/x.tar\nerror=migrate failed: a=b\nnoise\nstarted=100\nfinished=190\n")
	write("steps", "100 accepted\n101 downloaded\nbad\n102 upgrading\n")
	write("refused", "at=90 reason=too-soon version=0.3.0-beta.5 newest= retry_after=95\nat=x reason=held\n")
	st := ReadStatus()
	assert.Equal(t, &Result{ID: 100, Version: "0.3.0-beta.5", From: "0.3.0-beta.4", Outcome: OutcomeRestored, Reason: "install", Snapshot: "/var/backups/anorak/upgrades/x.tar", Error: "migrate failed: a=b", Started: 100, Finished: 190}, st.Result)
	assert.Equal(t, []string{"accepted", "downloaded", "upgrading"}, st.StepsOf(100))
	assert.Nil(t, st.StepsOf(99), "the steps of another upgrade")
	require.Len(t, st.Refused, 1)
	assert.Equal(t, int64(95), st.Refused[0].RetryAfter)
	assert.False(t, st.Hold)
	write("log", string(make([]byte, maxLog+1)))
	assert.Empty(t, ReadLog(), "a log past its size isn't read")
}

func TestProgressOf(t *testing.T) {
	now := time.Unix(1000, 0)
	ask := &AskState{Version: "0.3.0-beta.5", At: 1000, BaseResultID: 1000, BaseRefused: "at=1000 reason=too-soon version=0.3.0-beta.5 newest= retry_after=1500"}
	older := &Result{ID: 1000, Version: "0.3.0-beta.5", Outcome: OutcomeInterrupted, Finished: 1000} // the same second, before the ask
	base := Refusal{At: 1000, Reason: "too-soon", Version: "0.3.0-beta.5", line: ask.BaseRefused}

	p := progressOf(ask, &Status{Result: older, Refused: []Refusal{base}}, now)
	assert.Equal(t, StateWaiting, p.State, "neither the older result nor the older refusal is this ask's")
	assert.Equal(t, StateStuck, progressOf(ask, &Status{}, now.Add(stuckAfter)).State)

	sameSecond := Refusal{At: 1000, Reason: "not-newest", Version: "0.3.0-beta.5", Newest: "0.3.0-beta.6", line: "at=1000 reason=not-newest"}
	other := Refusal{At: 1001, Reason: "not-newer", Version: "0.2.0", line: "at=1001 reason=not-newer version=0.2.0"}
	p = progressOf(ask, &Status{Refused: []Refusal{base, sameSecond, other}}, now)
	assert.Equal(t, StateRefused, p.State)
	assert.Equal(t, "not-newest", p.Refusal.Reason, "a refusal of another version isn't this ask's")

	mine := &Result{ID: 1003, Version: "0.3.0-beta.5", Outcome: OutcomeRunning}
	p = progressOf(ask, &Status{Result: mine, Steps: []Step{{1003, "accepted"}, {1010, "stopping"}}}, now)
	assert.Equal(t, StateRunning, p.State)
	assert.False(t, p.Underway(), "the line goes as Anorak stops")
	p = progressOf(ask, &Status{Result: &Result{ID: 1003, Version: "0.3.0-beta.5", Outcome: OutcomeInterrupted, Finished: 1200}}, now)
	assert.Equal(t, StateEnded, p.State, "a boot run's interrupted keeps the upgrade's id")
	assert.Equal(t, StateWaiting, progressOf(ask, &Status{Result: &Result{ID: 1003, Version: "0.3.0-beta.6", Outcome: OutcomeRunning}}, now).State, "another version's upgrade")
}

func TestViewOf(t *testing.T) {
	defer test.MockVariableValue(&keptRelease, func(context.Context) *updatechecker.Release {
		return &updatechecker.Release{Version: "0.3.0-beta.5", Notes: "https://docs.anorak.sh/changelog/#030-beta5"}
	})()
	v := ViewOf(t.Context(), Result{Version: "0.3.0-beta.5", Outcome: OutcomeRestoreFailed, Snapshot: "/var/backups/anorak/upgrades/a b;rm", Started: 10, Finished: 70})
	assert.Empty(t, v.Restore, "a snapshot that isn't a plain path isn't put in a command")
	assert.Equal(t, int64(60), v.Took)
	v = ViewOf(t.Context(), Result{Version: "0.3.0-beta.5", Outcome: OutcomeRestoreFailed, Snapshot: "/var/backups/anorak/upgrades/2026.tar"})
	assert.Equal(t, "sudo bash "+filepath.Join(Base, "work", "install.sh")+" --restore /var/backups/anorak/upgrades/2026.tar", v.Restore)
	assert.Equal(t, "/var/backups/anorak/upgrades", v.BackupDir)
	assert.Equal(t, "https://docs.anorak.sh/changelog/#030-beta5", v.Notes)
}
