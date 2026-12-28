// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"slices"
	"strings"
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

// TestClaudeLimits reports the plan limits a turn's rate_limit_event said for the person whose sign-in ran it, each
// window with its age, only to a server that takes them, and forgets them once that person is found signed out.
func TestClaudeLimits(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(30 * time.Millisecond))
	t.Cleanup(runner.SetConnectionCheck(30 * time.Millisecond))
	f := newFakeServer(t)
	f.lease.CredentialOwner = 2
	f.holdLease.Store(true)
	var takes, signedIn atomic.Bool
	signedIn.Store(true)
	beats := make(chan agent.HeartbeatRequest, 256)
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		select {
		case beats <- req:
		default:
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1, PlanLimits: takes.Load()}
	}
	fake := &claudetest.Fake{SessionID: "s", Model: "m", Turn: func(turn *claudetest.Turn, _ string) {
		turn.Write(map[string]any{"type": "rate_limit_event", "session_id": "s", "rate_limit_info": map[string]any{
			"status": "allowed", "resetsAt": 2000000000, "rateLimitType": "seven_day", "overageStatus": "rejected",
			"unifiedWindows": map[string]any{
				"seven_day":                  map[string]any{"utilization": 0.69, "resetsAt": 2000000000, "status": "allowed"},
				"seven_day_overage_included": map[string]any{"utilization": 0.48, "resetsAt": 2000000000, "status": "allowed"}, // Fable's, as 2.1.345 gave it
				"seven_day_opus":             map[string]any{"utilization": 0.2, "resetsAt": 2000000000, "status": "allowed"},
				"five_hour":                  map[string]any{"utilization": 1.04, "resetsAt": 1900000000, "status": "rejected"},
				"8ed7bdf049d24a2d9c3c":       map[string]any{"utilization": 0.1, "resetsAt": 1900000000, "status": "allowed"},
			},
		}})
		turn.Text("Done.")
	}}
	runClaudeIn(t, f, nil, &fakeSandbox{
		start: func(a []string) (*runner.Process, error) {
			fake.Start(a)
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		},
		engineOut: func(person int64, args []string) ([]byte, error) {
			switch {
			case slices.Equal(args, []string{"--version"}):
				return []byte("2.1.345 (Claude Code)\n"), nil
			case person == 2 && signedIn.Load():
				return []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}`), nil
			}
			return []byte(`{"loggedIn":false}`), errors.New("exit status 1")
		},
	})
	signedInBeat := func(b agent.HeartbeatRequest) bool {
		return slices.ContainsFunc(b.Connections, func(c agent.ConnectionReport) bool { return c.Person == 2 && c.Connected })
	}
	waitBeat(t, beats, signedInBeat)
	f.holdLease.Store(false)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	for range 3 {
		assert.Empty(t, waitBeat(t, beats, signedInBeat).Limits, "an older server is sent none")
	}
	takes.Store(true)
	limits := waitBeat(t, beats, func(b agent.HeartbeatRequest) bool { return len(b.Limits) > 0 }).Limits
	require.Len(t, limits, 1)
	assert.Equal(t, int64(2), limits[0].Person)
	assert.Equal(t, "claude", limits[0].Engine)
	assert.False(t, limits[0].Limited, "the window limiting now still allows")
	require.Len(t, limits[0].Windows, 5)
	for i := range limits[0].Windows {
		assert.LessOrEqual(t, limits[0].Windows[i].Age, int64(5))
		limits[0].Windows[i].Age = 0
	}
	assert.Equal(t, []agent.LimitWindow{
		{Name: "five_hour", UsedPercent: 104, Minutes: 300, Resets: 1900000000, Limited: true},
		{Name: "other", UsedPercent: 10, Resets: 1900000000},
		{Name: "seven_day", UsedPercent: 69, Minutes: 7 * 24 * 60, Resets: 2000000000},
		{Name: "seven_day_opus", Label: "Opus", UsedPercent: 20, Minutes: 7 * 24 * 60, Resets: 2000000000},
		{Name: "seven_day_overage_included", Label: "Fable", UsedPercent: 48, Minutes: 7 * 24 * 60, Resets: 2000000000},
	}, limits[0].Windows)

	signedIn.Store(false)
	waitBeat(t, beats, func(b agent.HeartbeatRequest) bool { return !signedInBeat(b) && len(b.Limits) == 0 })
}

// waitBeat waits for a heartbeat ok says is the one.
func waitBeat(t *testing.T, beats chan agent.HeartbeatRequest, ok func(agent.HeartbeatRequest) bool) agent.HeartbeatRequest {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case b := <-beats:
			if ok(b) {
				return b
			}
		case <-timeout:
			require.FailNow(t, "no such heartbeat came")
		}
	}
}

// codexRateLimits is account/rateLimits/read's answer as Codex 0.167.2 gave it, with a second bucket whose id and name
// could be an account's.
func codexRateLimits(allowed bool, reached any) map[string]any {
	bucket := func(id, name any, used int) map[string]any {
		return map[string]any{
			"limitId": id, "limitName": name, "normalModelSlug": nil, "planType": "plus", "rateLimitReachedType": reached,
			"primary":   map[string]any{"usedPercent": used, "windowDurationMins": 300, "resetsAt": 1900000000},
			"secondary": map[string]any{"usedPercent": 3, "windowDurationMins": 10080, "resetsAt": 2000000000},
			"credits":   map[string]any{"hasCredits": false, "unlimited": false, "balance": "0"},
		}
	}
	codexBucket := bucket("codex", nil, 1)
	return map[string]any{
		"ordinaryUsageAllowed": allowed, "rateLimits": codexBucket, "accountId": "8ed7bdf0-49d2-4a2d-9c3c-61ff6f2dd232",
		"rateLimitsByLimitId": map[string]any{"codex": codexBucket, "8ed7bdf0-49d2-4a2d-9c3c-61ff6f2dd232": bucket("8ed7bdf0-49d2-4a2d-9c3c-61ff6f2dd232", "tj@example.com", 100)},
	}
}

// TestCodexReadLimits reads the plan's limits from an app-server outside a turn: every bucket's windows, none of an
// account's id or address, nothing for a sign-in that isn't on a plan, and an error, not a hang, when it never answers.
func TestCodexReadLimits(t *testing.T) {
	read := func(ctx context.Context, fake *codextest.Fake) (*runner.Limits, error) {
		return (&codex.Engine{ClientVersion: "1.2.3"}).ReadLimits(ctx, func(context.Context, ...string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		})
	}
	l, err := read(t.Context(), &codextest.Fake{RateLimits: codexRateLimits(false, nil)})
	require.NoError(t, err)
	require.NotNil(t, l.Limited)
	assert.True(t, *l.Limited, "ordinary usage not allowed")
	slices.SortFunc(l.Windows, func(a, b agent.LimitWindow) int { return strings.Compare(a.Name, b.Name) })
	assert.Equal(t, []agent.LimitWindow{
		{Name: "codex.primary", UsedPercent: 1, Minutes: 300, Resets: 1900000000},
		{Name: "codex.secondary", UsedPercent: 3, Minutes: 10080, Resets: 2000000000},
		{Name: "other.primary", UsedPercent: 100, Minutes: 300, Resets: 1900000000, Limited: true},
		{Name: "other.secondary", UsedPercent: 3, Minutes: 10080, Resets: 2000000000},
	}, l.Windows)

	l, err = read(t.Context(), &codextest.Fake{RateLimits: codexRateLimits(true, "rate_limit_reached")})
	require.NoError(t, err)
	assert.True(t, *l.Limited, "a bucket says it refuses work")

	spark := codexRateLimits(true, nil)
	byID, ok := spark["rateLimitsByLimitId"].(map[string]any)
	require.True(t, ok)
	byID["codex_spark"] = map[string]any{
		"limitId": "codex_spark", "limitName": "GPT-5.3-Codex-Spark", "rateLimitReachedType": "rate_limit_reached",
		"primary":   map[string]any{"usedPercent": 80, "windowDurationMins": 300, "resetsAt": 1900000000},
		"secondary": map[string]any{"usedPercent": 30, "windowDurationMins": 10080, "resetsAt": 2000000000},
	}
	l, err = read(t.Context(), &codextest.Fake{RateLimits: spark})
	require.NoError(t, err)
	assert.False(t, *l.Limited, "one model's bucket leaves the others running")
	assert.Contains(t, l.Windows, agent.LimitWindow{Name: "codex_spark.primary", Label: "GPT-5.3-Codex-Spark", UsedPercent: 80, Minutes: 300, Resets: 1900000000, Limited: true}, "its own refusal, on its fullest window")
	assert.Contains(t, l.Windows, agent.LimitWindow{Name: "codex_spark.secondary", Label: "GPT-5.3-Codex-Spark", UsedPercent: 30, Minutes: 10080, Resets: 2000000000})

	l, err = read(t.Context(), &codextest.Fake{})
	require.NoError(t, err)
	assert.Empty(t, l.Windows, "signed in with an API key")

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err = read(ctx, &codextest.Fake{HoldRateLimits: true})
	assert.Error(t, err)
	assert.Less(t, time.Since(began), 2*time.Second, "the ask ends with its time")
}

// TestCodexLimits asks a person signed in to Codex on a plan their limits when the host starts, not again within
// limitsEvery, and merges what a turn's account/rateLimits/updated says: the windows it names change, the others stay.
func TestCodexLimits(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(30 * time.Millisecond))
	t.Cleanup(runner.SetConnectionCheck(20 * time.Millisecond))
	f := newFakeServer(t)
	f.lease.CredentialOwner = 2
	f.holdLease.Store(true)
	beats := make(chan agent.HeartbeatRequest, 256)
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		select {
		case beats <- req:
		default:
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1, PlanLimits: true}
	}
	fake := &codextest.Fake{ThreadID: "thread-1", RateLimits: codexRateLimits(true, nil), Turn: func(turn *codextest.Turn, _ string) {
		turn.NotifyAccount(codex.NotifyRateLimits, map[string]any{"rateLimits": map[string]any{
			"limitId": "codex", "primary": map[string]any{"usedPercent": 7, "windowDurationMins": 300, "resetsAt": 1900000000}, "secondary": nil,
		}})
		turn.Message("msg_1", "final_answer", "Done.")
	}}
	pipe := func() (*runner.Process, error) {
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}
	sb := &probeSandbox{start: pipe, fakeSandbox: &fakeSandbox{
		start: func([]string) (*runner.Process, error) { return pipe() },
		engineOut: func(person int64, args []string) ([]byte, error) {
			switch {
			case slices.Equal(args, []string{"--version"}):
				return []byte("codex-cli 0.167.2\n"), nil
			case person == 2:
				return []byte("Logged in using ChatGPT\n"), nil
			}
			return []byte("Not logged in\n"), errors.New("exit status 1")
		},
	}}
	runCodexIn(t, f, nil, sb)
	windows := func(b agent.HeartbeatRequest) map[string]int {
		used := map[string]int{}
		for _, r := range b.Limits {
			if r.Person == 2 && r.Engine == codex.Name {
				for _, w := range r.Windows {
					used[w.Name] = w.UsedPercent
				}
			}
		}
		return used
	}
	b := waitBeat(t, beats, func(b agent.HeartbeatRequest) bool { return len(windows(b)) > 0 })
	assert.Equal(t, map[string]int{"codex.primary": 1, "codex.secondary": 3, "other.primary": 100, "other.secondary": 3}, windows(b), "asked at the start")
	assert.Len(t, b.Limits, 1, "only the person signed in")

	f.holdLease.Store(false)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	b = waitBeat(t, beats, func(b agent.HeartbeatRequest) bool { return windows(b)["codex.primary"] == 7 })
	assert.Equal(t, map[string]int{"codex.primary": 7, "codex.secondary": 3, "other.primary": 100, "other.secondary": 3}, windows(b))
	assert.Equal(t, []int64{2, 2}, sb.Probes(), "the model list and one ask of the limits, as the person, however many checks ran since")
}
