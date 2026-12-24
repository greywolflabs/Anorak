// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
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
	fail bool
}

func (m *memStore) Save(v json.Value) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("the spool is full")
	}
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
		mode: agent.PhasePlan, proc: proc, state: store, st: state{SessionID: "s"},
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

// TestSessionState keeps what a session that may be kept was told when a plan revision marks it published, and takes
// the session ID the CLI says it runs in place of the one it was started with.
func TestSessionState(t *testing.T) {
	const id, forked = "9bfa6957-4c5f-4643-8aad-ccb54671cf00", "9bfa6957-4c5f-4643-8aad-ccb54671cf01"
	store := &memStore{}
	s := &session{state: store, st: state{SessionID: id, Told: map[string]string{"rules.task": "d"}}}
	require.True(t, s.markPublished())
	assert.JSONEq(t, `{"session_id":"`+id+`","published":true,"told":{"rules.task":"d"}}`, string(store.last))
	store.last = nil
	s.adopt(id)
	s.adopt("not an ID")
	assert.Nil(t, store.last)
	s.adopt(forked)
	assert.JSONEq(t, `{"session_id":"`+forked+`","published":true,"told":{"rules.task":"d"}}`, string(store.last))
}

// TestCompacted logs a compaction of the main chain once and keeps it for the folder's next turn, a sub-agent's not;
// the live context follows the requests across it, and the turn's requests count the main chain's message IDs.
func TestCompacted(t *testing.T) {
	var log strings.Builder
	store := &memStore{}
	s := &session{
		keep: true, state: store, st: state{SessionID: "s"}, log: slog.New(slog.NewTextHandler(&log, nil)),
		out: make(chan runner.Output, 16), stopped: make(chan struct{}), blocks: map[int]agent.Kind{}, denied: map[string]bool{},
	}
	assistant := func(id, model, parent string, size int) string {
		return `{"type":"assistant","message":{"id":"` + id + `","model":"` + model + `","content":[],"usage":{"input_tokens":2,"cache_read_input_tokens":` +
			strconv.Itoa(size-2) + `,"cache_creation_input_tokens":0}},"parent_tool_use_id":` + cmp.Or(parent, "null") + `}`
	}
	compacted := `{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto","pre_tokens":125932,"post_tokens":26184}`
	for _, line := range []string{
		assistant("msg_1", "m", "", 100_000),
		assistant("msg_1", "m", "", 100_000), // the request's next content block
		assistant("msg_2", "m", `"toolu_1"`, 5000),
		assistant("msg_3", syntheticModel, "", 2),
		compacted + `,"parent_tool_use_id":"toolu_1"}`,
		compacted + `}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"This session is being continued from a previous conversation that ran out of context."}]},"parent_tool_use_id":null,"isSynthetic":true}`,
		assistant("msg_4", "m", "", 30_000),
	} {
		var head struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &head))
		s.handle(&Message{Type: head.Type, Subtype: head.Subtype, Raw: json.Value(line)})
	}
	close(s.out)
	var outs []runner.Output
	for o := range s.out {
		outs = append(outs, o)
	}
	assert.Equal(t, []runner.Output{{Context: &agent.ContextWindow{UsedTokens: 100_000}}, {Context: &agent.ContextWindow{UsedTokens: 30_000}}}, outs, "nothing for the summary")
	assert.Equal(t, 2, s.requestCount)
	assert.Equal(t, 1, strings.Count(log.String(), "the engine compacted the session"))
	assert.Contains(t, log.String(), `msg="the engine compacted the session" trigger=auto before=125932 after=26184`)
	assert.JSONEq(t, `{"session_id":"s","compacted":true}`, string(store.last))

	store.last, store.fail = nil, true
	s.st = state{SessionID: "s"}
	s.compacted(&Compacted{})
	assert.Nil(t, store.last)
	store.fail = false
	require.NoError(t, s.saveState(func(st *state) { st.Ended = true }))
	assert.JSONEq(t, `{"session_id":"s","ended":true,"compacted":true}`, string(store.last), "a save that failed at the compaction leaves it for the turn's end")
}
