// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/claude/claudetest"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/anorak/runner/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// probeSandbox is a fakeSandbox that starts engines outside a workspace, recording whom for and with what.
type probeSandbox struct {
	*fakeSandbox
	mu     sync.Mutex
	probes []int64
	args   []string
	start  func() (*runner.Process, error)
}

func (s *probeSandbox) StartReview(_ context.Context, person int64, _ io.Writer, _ string, args ...string) (*runner.Process, error) {
	s.mu.Lock()
	s.probes, s.args = append(s.probes, person), args
	s.mu.Unlock()
	return s.start()
}

func (s *probeSandbox) StartProbe(ctx context.Context, person int64, stderr io.Writer, engine string, args ...string) (*runner.Process, error) {
	if slices.Contains(args, "/usage") { // the limits' ask, not a model listing
		return nil, errors.New("no limits here")
	}
	return s.StartReview(ctx, person, stderr, engine, args...)
}

func (s *probeSandbox) Probes() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.probes)
}

func claudeProbe() (*runner.Process, error) {
	fake := &claudetest.Fake{}
	stdin, stdout, wait := fake.Pipe()
	return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
}

// TestEngineModels: the host lists an engine's models as its signed-in person with the lowest ID, with no hooks, and
// reports them with their efforts in its capabilities; it asks again only when the program's version changes. A
// failed ask keeps the sign-ins reported and isn't repeated at every check.
func TestEngineModels(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	t.Cleanup(runner.SetConnectionCheck(10 * time.Millisecond))
	run := func(t *testing.T, start func() (*runner.Process, error)) (*probeSandbox, *atomic.Pointer[string], chan agent.HeartbeatRequest) {
		f := newFakeServer(t)
		f.polled = true
		beats := make(chan agent.HeartbeatRequest, 1024)
		f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
			select {
			case beats <- req:
			default:
			}
			return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
		}
		var version atomic.Pointer[string]
		version.Store(new("2.1.323"))
		sb := &probeSandbox{start: start, fakeSandbox: &fakeSandbox{
			people: []agent.HostUser{{ID: 2, OSUser: "anorak-b"}, {ID: 3, OSUser: "anorak-c"}, {ID: 4, OSUser: "anorak-d"}},
			engineOut: func(person int64, args []string) ([]byte, error) {
				switch {
				case slices.Equal(args, []string{"--version"}):
					return []byte(*version.Load() + " (Claude Code)\n"), nil
				case person > 2:
					return []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}`), nil
				}
				return []byte(`{"loggedIn":false}`), errors.New("exit status 1")
			},
		}}
		runClaudeIn(t, f, nil, sb)
		return sb, &version, beats
	}
	waitFor := func(t *testing.T, beats chan agent.HeartbeatRequest, ok func(agent.HeartbeatRequest) bool) agent.HeartbeatRequest {
		timeout := time.After(10 * time.Second)
		for {
			select {
			case b := <-beats:
				if ok(b) {
					return b
				}
			case <-timeout:
				require.FailNow(t, "no such heartbeat")
			}
		}
	}

	t.Run("Listed", func(t *testing.T) {
		sb, version, beats := run(t, claudeProbe)
		b := waitFor(t, beats, func(b agent.HeartbeatRequest) bool { return len(b.Capabilities.Engines[0].Models) > 0 })
		e := b.Capabilities.Engines[0]
		assert.Equal(t, []agent.ModelInfo{
			{ID: "opus", Name: "Opus 5.5", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, Default: true},
			{ID: "claude-haiku-4-5", Name: "Haiku 4.5"},
		}, e.Models, `"default" is the model it resolves to`)
		assert.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, e.Efforts)
		assert.Equal(t, []int64{3}, sb.Probes(), "as the signed-in person with the lowest ID, once")
		sb.mu.Lock()
		assert.Contains(t, sb.args, `{"disableAllHooks":true}`)
		sb.mu.Unlock()
		version.Store(new("2.1.324"))
		require.Eventually(t, func() bool { return len(sb.Probes()) == 2 }, 10*time.Second, 10*time.Millisecond, "again on a new version")
	})
	t.Run("Failed", func(t *testing.T) {
		sb, _, beats := run(t, func() (*runner.Process, error) { return nil, errors.New("no program") })
		waitFor(t, beats, func(b agent.HeartbeatRequest) bool { return len(b.Connections) == 3 && len(sb.Probes()) == 2 })
		n := 0
		b := waitFor(t, beats, func(b agent.HeartbeatRequest) bool { n++; return n == 10 }) // checks went on meanwhile
		assert.Empty(t, b.Capabilities.Engines[0].Models)
		assert.Len(t, b.Connections, 3, "the sign-ins are reported all the same")
		assert.Equal(t, []int64{3, 4}, sb.Probes(), "each signed-in person once, then not before the retry")
	})
}

// TestCodexListModels: the app-server's models, all pages of them, without the hidden ones.
func TestCodexListModels(t *testing.T) {
	fake := &codextest.Fake{}
	var args []string
	models, err := (&codex.Engine{ClientVersion: "1.2.3"}).ListModels(t.Context(), func(_ context.Context, a ...string) (*runner.Process, error) {
		args = a
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"app-server"}, args)
	assert.Equal(t, []agent.ModelInfo{
		{ID: "gpt-fake-sol", Name: "GPT-Fake-Sol", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}, Default: true},
		{ID: "gpt-fake-luna", Name: "GPT-Fake-Luna", Efforts: []string{"low", "medium"}},
	}, models)
}
