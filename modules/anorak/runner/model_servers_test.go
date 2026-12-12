// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkSandbox checks model servers as a person by answering a fixed result.
type checkSandbox struct {
	*fakeSandbox
	mu   sync.Mutex
	reqs map[int64]runner.ModelCheckRequest
}

func (s *checkSandbox) CheckModelServer(_ context.Context, person int64, req *runner.ModelCheckRequest) (*agent.ModelServerCheckResult, error) {
	s.mu.Lock()
	s.reqs[person] = *req
	s.mu.Unlock()
	return &agent.ModelServerCheckResult{Answered: true, Models: []agent.ModelInfo{{ID: "qwen3:8b"}}}, nil
}

// TestRunnerModelServerCheck: a host whose sandbox checks model servers lists the extension and its room; it checks a
// person's server through the sandbox, as them, and the admin's itself, and sends each result with its claim.
func TestRunnerModelServerCheck(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"llama3.2:3b"}]}`)
	}))
	t.Cleanup(server.Close)
	f := newFakeServer(t)
	f.holdLease.Store(true)
	var once sync.Once
	var rooms []int
	var mu sync.Mutex
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		mu.Lock()
		rooms = append(rooms, req.ModelCheckRoom)
		mu.Unlock()
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if slices.Contains(req.Capabilities.Extensions, agent.ExtensionModelServers) {
			once.Do(func() {
				cfg.ModelServerChecks = []agent.ModelServerCheck{
					{ID: 3, ClaimGen: 2, ServerID: 9, Revision: 4, Person: 2, URL: "http://gpu.lan:11434", Key: "sk-local-0123456789", Full: true, Model: "qwen3:8b", ExpiresAt: time.Now().Add(time.Minute)},
					{ID: 4, ClaimGen: 5, URL: server.URL, ExpiresAt: time.Now().Add(time.Minute)},
				}
			})
		}
		return 200, cfg
	}
	results := make(chan map[string]agent.ModelServerCheckResult, 2)
	f.modelChecks = func(path string, b []byte) (int, any) {
		var res agent.ModelServerCheckResult
		_ = json.Unmarshal(b, &res)
		results <- map[string]agent.ModelServerCheckResult{path: res}
		return http.StatusNoContent, nil
	}
	sb := &checkSandbox{fakeSandbox: &fakeSandbox{}, reqs: map[int64]runner.ModelCheckRequest{}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription}}, io.Discard).WithSandbox(sb).Run(ctx)
	}()
	got := map[string]agent.ModelServerCheckResult{}
	for range 2 {
		select {
		case r := <-results:
			maps.Copy(got, r)
		case <-time.After(10 * time.Second):
			require.Fail(t, "no check result")
		}
	}
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, map[string]agent.ModelServerCheckResult{
		"/model-servers/checks/3": {ClaimGen: 2, Answered: true, Models: []agent.ModelInfo{{ID: "qwen3:8b"}}},
		"/model-servers/checks/4": {ClaimGen: 5, Answered: true, Millis: got["/model-servers/checks/4"].Millis, Models: []agent.ModelInfo{{ID: "llama3.2:3b"}}},
	}, got)
	assert.Equal(t, map[int64]runner.ModelCheckRequest{2: {URL: "http://gpu.lan:11434", Key: "sk-local-0123456789", Full: true, Model: "qwen3:8b"}}, sb.reqs,
		"the person's through the sandbox, the admin's (person 0) by the host itself")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, agent.MaxModelChecks, rooms[0])
}
