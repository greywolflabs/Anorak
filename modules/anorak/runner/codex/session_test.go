// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memStore struct {
	mu   sync.Mutex
	last json.Value
}

func (m *memStore) Save(v json.Value) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last = slices.Clone(v)
	return nil
}

// idleSession is a build turn's session whose loop runs against a server that says nothing, and the events it emits.
func idleSession(t *testing.T) (*session, *memStore, func() []agent.Kind) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, inR) }()
	stop := func() error { _ = outW.Close(); return inR.Close() }
	proc := runner.NewProcess(inW, outR, func() error { return nil }, stop)
	turn := &runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseBuild}}
	s := newSession(turn, &conversation.History{Grants: conversation.Grants{}}, proc, "")
	store := &memStore{}
	s.store, s.threadID = store, "thread-1"
	s.conn = NewConn(proc.Stdin, proc.Stdout, s.serve)
	go s.run()
	var mu sync.Mutex
	var kinds []agent.Kind
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for o := range s.out {
			if o.Event != nil {
				mu.Lock()
				kinds = append(kinds, o.Event.Kind)
				mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() {
		_ = s.Stop()
		<-drained
	})
	return s, store, func() []agent.Kind {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(kinds)
	}
}

// TestModelServerDown ends a model server turn only once Codex has failed to reach the server for serverDownAfter with
// no progress between its tries: a stream that dropped once and came back goes on, and a sign-in turn never ends so.
func TestModelServerDown(t *testing.T) {
	disconnected := &Notification{Method: NotifyError, Params: json.Value(`{"threadId":"thread-1","willRetry":true,` +
		`"error":{"message":"Reconnecting... waiting for network","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}}}}`)}
	withStatus := &Notification{Method: NotifyError, Params: json.Value(`{"threadId":"thread-1","willRetry":true,` +
		`"error":{"codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":502}}}}`)}
	delta := &Notification{Method: NotifyMessageDelta, Params: json.Value(`{"threadId":"thread-1","itemId":"msg_1","delta":"back"}`)}
	run := func(t *testing.T, server bool, steps ...any) func() []agent.Kind {
		s, _, kinds := idleSession(t)
		clock := time.Unix(1_800_000_000, 0)
		s.modelServer, s.now = server, func() time.Time { return clock }
		for _, step := range steps {
			require.NoError(t, s.inOrder(t.Context(), func() {
				switch st := step.(type) {
				case time.Duration:
					clock = clock.Add(st)
				case *Notification:
					s.handle(st)
				}
			}))
		}
		return func() []agent.Kind {
			return slices.DeleteFunc(kinds(), func(k agent.Kind) bool { return k != agent.KindTurnFailed })
		}
	}
	failed := run(t, true, disconnected, 38*time.Second, disconnected)
	assert.Eventually(t, func() bool { return slices.Equal(failed(), []agent.Kind{agent.KindTurnFailed}) }, 5*time.Second, 10*time.Millisecond, "a server that's gone")
	// handled on the loop, so a failure would already be out; none is
	assert.Empty(t, run(t, true, disconnected, 38*time.Second, delta, disconnected, 20*time.Second, delta)(), "a drop it came back from")
	assert.Empty(t, run(t, true, disconnected, 29*time.Second, disconnected)(), "within the window")
	assert.Empty(t, run(t, true, withStatus, time.Minute, withStatus)(), "the server answered, with an error")
	assert.Empty(t, run(t, false, disconnected, time.Minute, disconnected)(), "a sign-in turn is Codex's own to end")
	reason, retryable := failure(&TurnError{CodexErrorInfo: json.Value(`"modelServerUnreachable"`)})
	assert.Equal(t, agent.FailModelServerUnreachable, reason)
	assert.True(t, retryable)
}

// TestStateKeepsPublication keeps a publication the loop marked while the turn started: the turn reaching the thread
// must not clear it, or a restart would resume past it.
func TestStateKeepsPublication(t *testing.T) {
	s, store, _ := idleSession(t)
	require.NoError(t, s.update(func(st *state) { st.ThreadID = "thread-1" }))
	var marked bool
	require.NoError(t, s.inOrder(t.Context(), func() { marked = s.markPublished() }))
	require.True(t, marked)
	require.NoError(t, s.reachedThread())
	assert.JSONEq(t, `{"thread_id":"thread-1","submitted":true,"published":true}`, string(store.last))
}

// TestApprovalAfterTheTurn publishes nothing for an approval request that reaches the loop after the turn ended, as
// when Codex resolved it and completed the turn while the request waited.
func TestApprovalAfterTheTurn(t *testing.T) {
	s, store, kinds := idleSession(t)
	require.NoError(t, s.inOrder(t.Context(), func() { s.exit = time.AfterFunc(time.Hour, func() {}) }))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second) // what it would wait for, were it published
	defer cancel()
	_, err := s.approve(ctx, RequestCommandApproval, &ApprovalParams{ThreadID: "thread-1", ItemID: "exec-1", Command: "rm -rf build"})
	require.Error(t, err)
	assert.Empty(t, kinds())
	assert.Nil(t, store.last, "nothing marked as published")
	assert.Empty(t, s.slot, "the slot is free")
}

// TestAnswerNotOffered refuses an answer the request didn't offer, before it keeps a grant or lets the call run.
func TestAnswerNotOffered(t *testing.T) {
	wait := make(chan agent.ApprovalDecision, 1)
	s := &session{
		slot: make(chan struct{}, 1), settled: map[string]bool{}, grants: conversation.Grants{},
		asked: "r1", askedTool: "remove_pipeline_trigger", askedInput: json.Value(`{}`),
		offered: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, answer: wait,
	}
	s.slot <- struct{}{}
	for _, d := range []agent.ApprovalDecision{agent.AllowAll, agent.AllowTask} {
		require.Error(t, s.Answer(t.Context(), "r1", d), d)
	}
	assert.Empty(t, s.grants, "no grant kept")
	assert.Empty(t, wait, "the call doesn't run")
	require.NoError(t, s.Answer(t.Context(), "r1", agent.AllowOnce))
	assert.Equal(t, agent.AllowOnce, <-wait)
	assert.Empty(t, s.slot)
}

// TestDeveloperInstructions: a turn's developer instructions are Anorak's rules, then the person's instructions of its
// agent; a title or memory review job gets its own and none of the person's.
func TestDeveloperInstructions(t *testing.T) {
	turn := &runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseReview, Instructions: "Look for injection."}}
	got := (&session{}).developerInstructions(turn)
	rules := strings.Index(got, "submit_review")
	frame := strings.Index(got, "The person's instructions for this agent follow.")
	require.Positive(t, rules)
	assert.Less(t, rules, frame)
	assert.True(t, strings.HasSuffix(got, "\n\nLook for injection."))
	assert.Equal(t, conversation.ReviewSystemPrompt, (&session{memoryReview: true}).developerInstructions(turn))
	turn.OneShot = &runner.OneShot{System: agent.HistorySummaryPrompt}
	assert.Equal(t, agent.HistorySummaryPrompt, (&session{}).developerInstructions(turn))
}

// TestCallToolAnswers: a runner tool asks only while its group's answer makes it ask; under Do it or Never Codex's call
// runs it straight, and Never's call answers the refusal.
func TestCallToolAnswers(t *testing.T) {
	never := errors.New(agent.PermissionNeverMessage(agent.GroupPipelines))
	s := &session{threadID: "th", denied: map[string]bool{}, tools: map[string]runner.Tool{
		"update_pipeline": {Name: "update_pipeline", Call: func(context.Context, json.Value) (string, error) { return "changed", nil }},
		"run_pipeline":    {Name: "run_pipeline", Call: func(context.Context, json.Value) (string, error) { return "", never }},
		"create_pipeline": {Name: "create_pipeline", Asks: true, Call: func(context.Context, json.Value) (string, error) { return "created", nil }},
	}}
	call := func(tool string) *ToolCallResult {
		return s.callTool(t.Context(), &ToolCallParams{ThreadID: "th", CallID: "c-" + tool, Tool: tool})
	}
	r := call("update_pipeline")
	assert.True(t, r.Success)
	assert.Equal(t, "changed", r.ContentItems[0].Text, "Do it: no card")
	r = call("run_pipeline")
	assert.False(t, r.Success)
	assert.Equal(t, `"Pipelines and Actions" is set to Never: agents don't do this for you.`, r.ContentItems[0].Text)
	r = call("create_pipeline")
	assert.False(t, r.Success, "Ask me: refused without a card the driver allowed")
}
