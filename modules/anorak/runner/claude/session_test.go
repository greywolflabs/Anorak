// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"io"
	"slices"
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

// TestRequestsAfterTheTurn publishes nothing for a permission request or a hook that reaches the loop after the turn
// ended, as when the CLI gave the request up and wrote its result while the request waited.
func TestRequestsAfterTheTurn(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, inR) }()
	proc := runner.NewProcess(inW, outR, func() error { return nil }, func() error { _ = outW.Close(); return inR.Close() })
	store := &memStore{}
	s := &session{
		mode: agent.PhasePlan, proc: proc, state: store, id: "s",
		out: make(chan runner.Output), requests: make(chan func()), loopDone: make(chan struct{}), stopped: make(chan struct{}), slot: make(chan struct{}, 1),
		settled: map[string]bool{}, grants: conversation.Grants{}, denied: map[string]bool{}, blocks: map[int]agent.Kind{}, own: map[string]runner.Tool{},
	}
	s.conn = NewConn(proc.Stdin, proc.Stdout, Handler{CanUseTool: s.canUseTool, HookCallback: s.hook})
	go s.run()
	var kinds []agent.Kind
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for o := range s.out {
			if o.Event != nil {
				kinds = append(kinds, o.Event.Kind)
			}
		}
	}()
	require.NoError(t, s.inOrder(t.Context(), func() { s.exit = time.AfterFunc(time.Hour, func() {}) }))

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second) // what it would wait for, were it published
	defer cancel()
	_, err := s.canUseTool(ctx, &CanUseTool{ToolName: "Edit", ToolUseID: "toolu_1", Input: json.Value(`{"file_path":"a.go"}`)})
	require.Error(t, err)
	out, err := s.hook(ctx, &HookCallback{CallbackID: hookID, Input: HookInput{HookEventName: "PreToolUse", ToolName: "ExitPlanMode", ToolInput: json.Value(`{"plan":"1. Late"}`), ToolUseID: "toolu_2"}})
	require.NoError(t, err)
	assert.Equal(t, Deny, out.HookSpecificOutput.PermissionDecision)

	_ = s.Stop()
	<-drained
	assert.Empty(t, kinds, "neither an approval nor a plan revision")
	assert.Nil(t, store.last, "nothing marked as published")
	assert.Empty(t, s.slot, "the slot is free")
}

// TestPlanFile allows only a Markdown file right in the CLI's plans folder, and none while that folder is in the
// repository.
func TestPlanFile(t *testing.T) {
	in := func(path, cwd string) *HookInput {
		raw, _ := json.Marshal(map[string]string{"file_path": path})
		return &HookInput{ToolInput: raw, TranscriptPath: "/home/u/.claude/projects/p/s.jsonl", Cwd: cwd}
	}
	assert.Equal(t, "/home/u/.claude/plans/a.md", planFile(in("/home/u/.claude/plans/a.md", "/work/repo")))
	assert.Equal(t, "/home/u/.claude/plans/a.md", planFile(in("/home/u/.claude/plans/a.md", "/home/u/.claude/plans/deeper")), "the repo isn't in it")
	for name, c := range map[string]*HookInput{
		"another folder":      in("/home/u/.claude/a.md", "/work/repo"),
		"not Markdown":        in("/home/u/.claude/plans/a.go", "/work/repo"),
		"relative path":       in("plans/a.md", "/work/repo"),
		"cwd is the folder":   in("/home/u/.claude/plans/a.md", "/home/u/.claude/plans"),
		"folder in the repo":  in("/home/u/.claude/plans/a.md", "/home/u"),
		"relative cwd":        in("/home/u/.claude/plans/a.md", "repo"),
		"no transcript":       {ToolInput: in("/home/u/.claude/plans/a.md", "/work/repo").ToolInput, Cwd: "/work/repo"},
		"subagent transcript": {ToolInput: in("/home/u/.claude/plans/a.md", "/work/repo").ToolInput, Cwd: "/work/repo", TranscriptPath: "/home/u/.claude/projects/p/s/subagents/x.jsonl"},
	} {
		assert.Empty(t, planFile(c), name)
	}
}

// TestAnswerNotOffered refuses an answer the request didn't offer, before it keeps a grant or lets the call run.
func TestAnswerNotOffered(t *testing.T) {
	wait := make(chan agent.ApprovalDecision, 1)
	s := &session{
		slot: make(chan struct{}, 1), settled: map[string]bool{}, grants: conversation.Grants{},
		asked: "r1", askedReq: &CanUseTool{ToolName: toolName("remove_pipeline_trigger"), Input: json.Value(`{}`)},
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
