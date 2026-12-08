// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// longConversation is a task whose earlier turns are past the replay's limit, its current build turn started last.
func longConversation(answer string) []agent.Envelope {
	conv := []agent.Envelope{
		envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Cache", Text: "Build a cache"}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
		envelope(agent.KindMessageAgent, agent.ActorAgent, agent.MessageAgent{Text: answer + strings.Repeat("x", 150*1024)}),
		envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "more", Mode: agent.PhaseBuild}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
		envelope(agent.KindMessageAgent, agent.ActorAgent, agent.MessageAgent{Text: strings.Repeat("y", 120*1024)}),
		envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "go on", Mode: agent.PhaseBuild}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
	}
	for i := range conv {
		conv[i].Seq, conv[i].Turn = int64(i+1), "t"+string(rune('1'+i/3))
	}
	return conv
}

// summaryRun is what a build turn of a long task did about its summary.
type summaryRun struct {
	calls   []runner.OneShot
	started []agent.Envelope // the conversation the engine started with
	before  []agent.Kind     // what the server held when it started
	f       *fakeServer
	sb      *reviewSandbox
}

func runSummary(t *testing.T, setup func(*fakeServer), answer func() (string, error)) *summaryRun {
	f := newFakeServer(t)
	f.lease.Mode, f.lease.CredentialOwner, f.lease.Repo.ID = agent.PhaseBuild, 2, 7
	f.lease.HistorySummary = &agent.HistorySummaryLease{Model: "sum-model", Effort: "medium"}
	f.conversation, f.public = longConversation("private "), longConversation("public ")
	f.lease.Head, f.seq = 8, 8
	setup(f)
	run := &summaryRun{f: f, sb: &reviewSandbox{fakeSandbox: &fakeSandbox{}}}
	var mu sync.Mutex
	started := make(chan struct{}, 1)
	engine := &runnertest.TitleEngine{Engine: &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
		mu.Lock()
		run.started, run.before = s.Turn.Conversation, f.kinds()
		mu.Unlock()
		started <- struct{}{}
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	}}, Title: func(ctx context.Context, ws runner.Workspace, call *runner.OneShot) (string, error) {
		p, err := ws.Start(ctx, io.Discard, "claude")
		if err != nil {
			return "", err
		}
		_ = p.Wait()
		mu.Lock()
		run.calls = append(run.calls, *call)
		mu.Unlock()
		return answer()
	}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(run.sb).WithHistory(conversation.Rules{}).Run(ctx)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the turn didn't start")
	}
	require.Eventually(t, func() bool { return slices.Contains(f.kinds(), agent.KindTurnCompleted) }, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	return run
}

func (r *summaryRun) item(kind string) *agent.ContextItem {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	for _, e := range r.f.events {
		var d agent.ContextLoaded
		if e.Kind == agent.KindContextLoaded && json.Unmarshal(e.Data, &d) == nil {
			for _, item := range d.Items {
				if item.Kind == kind {
					return &item
				}
			}
		}
	}
	return nil
}

// TestRunnerHistorySummary: a build turn whose replay would leave turns out first summarizes them on the lease's model,
// as the turn's person, from the conversation as the journal keeps it; the summary is acknowledged before the engine
// starts, which gets it in its conversation, and the turn records using it. A later turn reuses it; a summary the
// server already holds for the cut is read back after its 409; a failed call starts the turn without one.
func TestRunnerHistorySummary(t *testing.T) {
	t.Run("Written", func(t *testing.T) {
		run := runSummary(t, func(*fakeServer) {}, func() (string, error) { return "THE SUMMARY", nil })
		require.Len(t, run.calls, 1)
		call := run.calls[0]
		assert.Equal(t, agent.HistorySummaryPrompt, call.System)
		assert.Equal(t, "sum-model", call.Model)
		assert.Equal(t, "medium", call.Effort)
		assert.Contains(t, call.Text, "[the agent] public ")
		assert.NotContains(t, call.Text, "private")
		assert.EqualValues(t, 2, run.sb.reviewed.Load(), "as the turn's person")
		assert.Contains(t, run.f.bodies.String(), agent.ExtensionHistorySummary)

		assert.Equal(t, agent.KindHistorySummarized, run.before[0], "acknowledged before the engine started")
		last := run.started[len(run.started)-1]
		require.Equal(t, agent.KindHistorySummarized, last.Kind)
		var d agent.HistorySummarized
		require.NoError(t, json.Unmarshal(last.Data, &d))
		assert.Equal(t, agent.HistorySummarized{Text: "THE SUMMARY", FromSeq: 3, ToSeq: 3, FromTurn: 1, ToTurn: 1, Engine: "claude", Model: "sum-model"}, d)
		run.f.mu.Lock()
		assert.Equal(t, agent.HistorySummaryID(1, 3), run.f.events[0].ID)
		run.f.mu.Unlock()
		assert.Equal(t, &agent.ContextItem{Kind: agent.ContextHistorySummary, FromSeq: 3, ToSeq: 3, FromTurn: 1, ToTurn: 1, SummarySeq: 9}, run.item(agent.ContextHistorySummary))
	})
	t.Run("Reused", func(t *testing.T) {
		run := runSummary(t, func(f *fakeServer) {
			e := envelope(agent.KindHistorySummarized, agent.ActorRunner, agent.HistorySummarized{Text: "AN EARLIER ONE", FromSeq: 3, ToSeq: 3, FromTurn: 1, ToTurn: 1, Model: "m"})
			e.Seq = 9
			f.conversation = append(f.conversation, e)
		}, func() (string, error) { return "", errors.New("never called") })
		assert.Empty(t, run.calls)
		assert.NotContains(t, run.f.kinds(), agent.KindHistorySummarized)
		assert.Equal(t, int64(9), run.item(agent.ContextHistorySummary).SummarySeq)
	})
	t.Run("Exists", func(t *testing.T) {
		run := runSummary(t, func(f *fakeServer) {
			refused := false
			f.refuseEvents = func() (int, any) {
				if refused {
					return 0, nil
				}
				refused = true
				return http.StatusConflict, agent.ProtocolError{Code: "exists", Message: "the task has a summary through this event already"}
			}
			e := envelope(agent.KindHistorySummarized, agent.ActorRunner, agent.HistorySummarized{Text: "STORED", FromSeq: 3, ToSeq: 3, FromTurn: 1, ToTurn: 1, Model: "m"})
			e.ID, e.Seq = agent.HistorySummaryID(1, 3), 9
			f.ownTask = []agent.Envelope{e}
		}, func() (string, error) { return "ANOTHER", nil })
		assert.Len(t, run.calls, 1)
		assert.NotContains(t, run.f.kinds(), agent.KindHistorySummarized)
		assert.Contains(t, string(run.started[len(run.started)-1].Data), "STORED")
		assert.Equal(t, int64(9), run.item(agent.ContextHistorySummary).SummarySeq)
	})
	t.Run("Failed", func(t *testing.T) {
		run := runSummary(t, func(*fakeServer) {}, func() (string, error) { return "", errors.New("the CLI failed") })
		assert.Len(t, run.calls, 1)
		assert.NotContains(t, run.f.kinds(), agent.KindHistorySummarized)
		assert.NotEqual(t, agent.KindHistorySummarized, run.started[len(run.started)-1].Kind)
		assert.Nil(t, run.item(agent.ContextHistorySummary))
		assert.Equal(t, &agent.ContextItem{Kind: agent.ContextHistoryLeftOut, FromSeq: 3, ToSeq: 3, FromTurn: 1, ToTurn: 1}, run.item(agent.ContextHistoryLeftOut), "the turn records the turns its replay left out")
	})
}
