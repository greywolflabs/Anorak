// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"cmp"
	"io"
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

// TestRunnerCheckpoints: a build turn records each move of its task branch on the server as a checkpoint, the last
// one before the turn's end, and a head it starts from but didn't push as adopted; nothing else records one.
func TestRunnerCheckpoints(t *testing.T) {
	const base, first, second = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"
	type step struct {
		head  string // where the branch moves before the engine's next event
		event agent.Kind
		wait  bool // until the server has a checkpoint
	}
	for name, tc := range map[string]struct {
		mode   agent.Phase
		start  string // the branch's head when the attempt starts
		status int    // the branch call's answer, 200 when 0
		fails  int    // calls answered 502 first
		steps  []step
		want   []agent.Checkpoint
	}{
		"pushes": {start: base, steps: []step{
			{event: agent.KindToolCall}, {head: first, event: agent.KindToolResult}, {wait: true, head: second, event: agent.KindTurnCompleted},
		}, want: []agent.Checkpoint{{SHA: first}, {SHA: second}}},
		"a head it didn't push": {start: first, steps: []step{{event: agent.KindTurnCompleted}}, want: []agent.Checkpoint{{SHA: first, Adopted: true}}},
		"no push":               {start: base, steps: []step{{event: agent.KindToolCall}, {event: agent.KindToolResult}, {event: agent.KindTurnCompleted}}},
		"a failed turn":         {start: base, steps: []step{{head: first, event: agent.KindTurnFailed}}, want: []agent.Checkpoint{{SHA: first}}},
		"a planning turn":       {mode: agent.PhasePlan, start: first, steps: []step{{event: agent.KindTurnCompleted}}},
		"an older server":       {start: first, status: 404, steps: []step{{event: agent.KindTurnCompleted}}},
		"a server error":        {start: first, status: 500, steps: []step{{event: agent.KindTurnCompleted}}},
		"a failed first look":   {start: first, fails: 1, steps: []step{{event: agent.KindTurnCompleted}}, want: []agent.Checkpoint{{SHA: first, Adopted: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
			f := newFakeServer(t)
			f.lease.Mode, f.lease.Branch = cmp.Or(tc.mode, agent.PhaseBuild), "task/1-dark-mode"
			var mu sync.Mutex
			head := tc.start
			f.branch = func() (int, any) {
				mu.Lock()
				tc.fails--
				failing := tc.fails >= 0
				mu.Unlock()
				if failing {
					return 502, nil
				}
				if tc.status != 0 {
					return tc.status, agent.ProtocolError{Code: "internal", Message: "no"}
				}
				mu.Lock()
				defer mu.Unlock()
				recorded := base
				if c := checkpoints(f); len(c) > 0 {
					recorded = c[len(c)-1].SHA
				}
				return 200, agent.LeaseBranch{Head: head, Checkpoint: recorded}
			}
			engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
				for _, st := range tc.steps {
					if st.wait {
						for deadline := time.Now().Add(5 * time.Second); len(checkpoints(f)) == 0 && time.Now().Before(deadline); {
							time.Sleep(10 * time.Millisecond)
						}
					}
					if st.head != "" {
						mu.Lock()
						head = st.head
						mu.Unlock()
					}
					switch st.event {
					case agent.KindToolCall:
						s.Event(st.event, agent.ToolCall{CallID: "c1", Tool: "bash"})
					case agent.KindToolResult:
						s.Event(st.event, agent.ToolResult{CallID: "c1", Status: agent.ToolOK})
					case agent.KindTurnFailed:
						s.Event(st.event, agent.TurnFailed{Reason: "engine_failed"})
					default:
						s.Event(st.event, agent.TurnCompleted{})
					}
				}
				<-s.Stopped()
			}}
			f.run(engine, io.Discard)
			last := tc.steps[len(tc.steps)-1].event
			require.Eventually(t, func() bool {
				kinds := f.kinds()
				return len(kinds) > 0 && kinds[len(kinds)-1] == last
			}, 10*time.Second, 10*time.Millisecond)

			for i := range tc.want {
				tc.want[i].Branch = f.lease.Branch
			}
			assert.Equal(t, tc.want, checkpoints(f))
			kinds := f.kinds()
			if len(tc.want) > 0 {
				assert.Equal(t, agent.KindCheckpoint, kinds[len(kinds)-2], "the last checkpoint comes before the turn's end")
			}
		})
	}
}

// checkpoints are the checkpoints the server received, in order.
func checkpoints(f *fakeServer) []agent.Checkpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []agent.Checkpoint
	for _, e := range f.events {
		if e.Kind == agent.KindCheckpoint {
			var c agent.Checkpoint
			_ = json.Unmarshal(e.Data, &c)
			out = append(out, c)
		}
	}
	return out
}
