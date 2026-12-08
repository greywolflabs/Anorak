// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunnerRetirement keeps the server's word that the host is retiring, synced in its spool, and polls no more, also
// after a restart, when it resumes no engine either.
func TestRunnerRetirement(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcf7"
	var retiring atomic.Bool
	var beats, polls, renews atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix); {
		case path == "/heartbeat":
			beats.Add(1)
			cfg := agent.RunnerConfig{ID: 1, Protocol: 3}
			if retiring.Load() {
				cfg.Retirement = id
			}
			_ = json.NewEncoder(w).Encode(cfg)
		case path == "/poll":
			polls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(path, "/renew"):
			renews.Add(1)
			_ = json.NewEncoder(w).Encode(agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	dir := filepath.Join(t.TempDir(), "spool")
	cfg := &Config{URL: srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: dir}
	r := New(cfg, nil, io.Discard)
	require.NoError(t, r.heartbeat(t.Context()))
	r.poll(t.Context())
	require.EqualValues(t, 1, polls.Load())

	retiring.Store(true)
	require.NoError(t, r.heartbeat(t.Context()))
	b, err := os.ReadFile(filepath.Join(dir, retirementFile))
	require.NoError(t, err)
	assert.Equal(t, id, string(b))
	r.poll(t.Context())
	assert.EqualValues(t, 1, polls.Load(), "no work once retiring")

	// a restart, with an attempt a previous run left, and a server that no longer says so: the kept word holds
	retiring.Store(false)
	lease := agent.Lease{Attempt: "01a1eb52-d2a5-71c2-82d5-86848515dcf8", Gen: 1, Task: 1, Engine: "claude", GitToken: "anorak-push-test"}
	require.NoError(t, (&spool{dir: dir}).save(&spoolFile{Lease: lease}))
	logged := &syncBuffer{}
	again := New(cfg, nil, logged)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- again.Run(ctx) }()
	require.Eventually(t, func() bool { return beats.Load() >= 3 && renews.Load() >= 1 }, 10*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	assert.EqualValues(t, 1, polls.Load(), "a restart polls no more")
	assert.NotContains(t, logged.String(), "running a turn", "nor resumes an engine")
}

// TestRunnerRetirementKeptLater stops taking work the moment the server says the host is retiring, also when the spool
// can't keep it yet, and keeps it on a later heartbeat.
func TestRunnerRetirementKeptLater(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcf9"
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix) {
		case "/heartbeat":
			_ = json.NewEncoder(w).Encode(agent.RunnerConfig{ID: 1, Protocol: 3, Retirement: id})
		case "/poll":
			polls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	parent := t.TempDir()
	dir := filepath.Join(parent, "spool")
	require.NoError(t, os.Chmod(parent, 0o500)) // the spool can't be made yet
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	r := New(&Config{URL: srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: dir}, nil, io.Discard)
	require.Error(t, r.heartbeat(t.Context()), "the spool couldn't keep it")
	r.poll(t.Context())
	assert.Zero(t, polls.Load(), "no work all the same")

	require.NoError(t, os.Chmod(parent, 0o700))
	require.NoError(t, r.heartbeat(t.Context()))
	b, err := os.ReadFile(filepath.Join(dir, retirementFile))
	require.NoError(t, err)
	assert.Equal(t, id, string(b), "kept on the next heartbeat")
}
