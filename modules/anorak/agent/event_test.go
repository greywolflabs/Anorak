// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	id1 = "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b"
	id2 = "0193a8f2-5a00-7c11-8e22-334455667788"
	id3 = "0193a8f2-5b00-7d22-9f33-445566778899"

	digest = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
)

const docExample = `{
  "v": 1,
  "id": "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b",
  "task": 42,
  "seq": 17,
  "time": "2026-11-14T15:04:05.123Z",
  "kind": "tool.call",
  "turn": "0193a8f2-5a00-7c11-8e22-334455667788",
  "attempt": "0193a8f2-5b00-7d22-9f33-445566778899",
  "gen": 3,
  "actor": {"type": "agent"},
  "received": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
  "data": {"call_id": "toolu_01", "tool": "Bash", "title": "Run the tests", "input": {"command": "make test"}}
}`

func TestEnvelopeDocExample(t *testing.T) {
	var e Envelope
	require.NoError(t, json.Unmarshal([]byte(docExample), &e))
	require.NoError(t, e.Validate())
	var d ToolCall
	require.NoError(t, json.Unmarshal(e.Data, &d))
	assert.Equal(t, "Bash", d.Tool)
	assert.JSONEq(t, `{"command": "make test"}`, string(d.Input))
}

func TestValidID(t *testing.T) {
	assert.True(t, ValidID(id1))
	for _, id := range []string{
		"", "0193A8F2-6C1E-7B3A-9F10-2D4C5E6F7A8B", "0193a8f2-6c1e-4b3a-9f10-2d4c5e6f7a8b", // upper case, version 4
		"0193a8f2-6c1e-7b3a-7f10-2d4c5e6f7a8b", "0193a8f26c1e7b3a9f102d4c5e6f7a8b", "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8g",
	} {
		assert.False(t, ValidID(id), id)
	}
}

func TestValidate(t *testing.T) {
	now := time.Date(2026, 11, 14, 15, 4, 5, 0, time.UTC)
	durable := func() Envelope {
		return Envelope{V: 1, ID: id1, Task: 1, Seq: 1, Time: now, Kind: KindComment, Actor: Actor{Type: ActorUser, UserID: 7}}
	}
	fromRunner := func() Envelope {
		return Envelope{V: 1, ID: id1, Task: 1, Seq: 2, Time: now, Kind: KindToolCall, Turn: id2, Attempt: id3, Gen: 1, Actor: Actor{Type: ActorAgent}, Received: digest}
	}
	live := func() Envelope {
		return Envelope{V: 1, Task: 1, Time: now, Kind: KindDeltaMessage, Turn: id2, Attempt: id3, Gen: 1, Actor: Actor{Type: ActorAgent}, Stream: id3, Offset: 3, After: 9}
	}
	completed := fromRunner()
	completed.Kind, completed.Actor = KindTurnCompleted, Actor{Type: ActorRunner, RunnerID: 3}
	failedBeforeDispatch := durable()
	failedBeforeDispatch.Kind, failedBeforeDispatch.Actor, failedBeforeDispatch.Turn = KindTurnFailed, Actor{Type: ActorSystem}, id2
	for name, e := range map[string]Envelope{
		"durable": durable(), "from a runner": fromRunner(), "live": live(),
		"runner's turn.completed": completed, "server's turn.failed": failedBeforeDispatch,
	} {
		assert.NoError(t, e.Validate(), name)
	}
	ext := durable()
	ext.Kind = "x.lint.report"
	assert.NoError(t, ext.Validate(), "extension kinds are kept")

	for name, c := range map[string]struct {
		base   func() Envelope
		change func(*Envelope)
	}{
		"unknown version":        {durable, func(e *Envelope) { e.V = 2 }},
		"unknown core kind":      {durable, func(e *Envelope) { e.Kind = "task.unheard_of" }},
		"two-part extension":     {durable, func(e *Envelope) { e.Kind = "x.lint" }},
		"no task":                {durable, func(e *Envelope) { e.Task = 0 }},
		"no time":                {durable, func(e *Envelope) { e.Time = time.Time{} }},
		"no actor":               {durable, func(e *Envelope) { e.Actor = Actor{} }},
		"user without id":        {durable, func(e *Envelope) { e.Actor.UserID = 0 }},
		"unknown actor":          {durable, func(e *Envelope) { e.Actor.Type = "bot" }},
		"durable without seq":    {durable, func(e *Envelope) { e.Seq = 0 }},
		"durable with a bad id":  {durable, func(e *Envelope) { e.ID = "42" }},
		"durable with stream":    {durable, func(e *Envelope) { e.Stream = id3 }},
		"runner without attempt": {fromRunner, func(e *Envelope) { e.Attempt = "" }},
		"runner without gen":     {fromRunner, func(e *Envelope) { e.Gen = 0 }},
		"runner without digest":  {fromRunner, func(e *Envelope) { e.Received = "" }},
		"user with a digest":     {durable, func(e *Envelope) { e.Received = digest }},
		"user with garbage":      {durable, func(e *Envelope) { e.Received = "garbage" }},
		"runner with garbage":    {fromRunner, func(e *Envelope) { e.Received = "garbage" }},
		"runner upper-case":      {fromRunner, func(e *Envelope) { e.Received = strings.ToUpper(digest) }},
		"live with a seq":        {live, func(e *Envelope) { e.Seq = 1 }},
		"live with an id":        {live, func(e *Envelope) { e.ID = id1 }},
		"live without stream":    {live, func(e *Envelope) { e.Stream = "" }},
		"live with a bad offset": {live, func(e *Envelope) { e.Offset = -1 }},
	} {
		e := c.base()
		c.change(&e)
		assert.ErrorIs(t, e.Validate(), ErrDamaged, name)
	}
}

// TestKindCatalogue pins every core kind's trigger, durability and sender against docs/anorak/agents.md.
func TestKindCatalogue(t *testing.T) {
	type want struct {
		trigger      Trigger // with an agent actor and empty data
		live, runner bool
	}
	catalogue := map[Kind]want{
		KindTaskCreated:        {TriggerCreated, false, false},
		KindMessageUser:        {TriggerMessage, false, false},
		KindComment:            {"", false, false},
		KindTurnStarted:        {"", false, false},
		KindAttemptStarted:     {TriggerAttemptStarted, false, false},
		KindMessageAgent:       {"", false, true},
		KindAgentThinking:      {"", false, true},
		KindToolCall:           {"", false, true},
		KindToolResult:         {"", false, true},
		KindApprovalRequested:  {TriggerApprovalRequested, false, true},
		KindApprovalAnswered:   {TriggerApprovalAnswered, false, false},
		KindApprovalVoided:     {"", false, true},
		KindPlanRevised:        {"", false, true},
		KindPlanApproved:       {TriggerPlanApproved, false, false},
		KindCheckpoint:         {"", false, true},
		KindContextLoaded:      {"", false, true},
		KindTurnCompleted:      {TriggerTurnIdle, false, true},
		KindTurnFailed:         {TriggerTurnFailed, false, true},
		KindLeaseLost:          {TriggerLeaseLost, false, false},
		KindTaskStopped:        {TriggerStopped, false, false},
		KindTaskResumed:        {TriggerResumed, false, false},
		KindTaskTakeover:       {TriggerTakeover, false, false},
		KindPROpened:           {"", false, false},
		KindTaskClosed:         {TriggerClosed, false, false},
		KindTaskReopened:       {TriggerReopened, false, false},
		KindTaskSettings:       {"", false, false},
		KindTaskRenamed:        {"", false, false},
		KindCommandNoop:        {"", false, false},
		KindWorkspaceSaved:     {"", false, false},
		KindMemoryReviewed:     {"", false, false},
		KindReviewRequested:    {TriggerReviewRequested, false, false},
		KindReviewCompleted:    {"", false, true},
		KindReviewSkipped:      {"", false, false},
		KindReviewFixes:        {TriggerReviewFixes, false, false},
		KindReviewDisputed:     {"", false, true},
		KindReviewStalled:      {"", false, false},
		KindNodeCompleted:      {"", false, true},
		KindUpstreamSent:       {"", false, false},
		KindCIPullMerged:       {"", false, false},
		KindPipelineDraft:      {"", false, false},
		KindFleetDraft:         {"", false, false},
		KindIssueLinked:        {"", false, false},
		KindIssueUnlinked:      {"", false, false},
		KindIssueCreated:       {"", false, false},
		KindEpicCreated:        {"", false, false},
		KindEpicUnmade:         {"", false, false},
		KindAutopilotStopped:   {"", false, false},
		KindArtifactPublished:  {"", false, false},
		KindArtifactDeleted:    {"", false, false},
		KindHistorySummarized:  {"", false, true},
		KindRepoAdded:          {"", false, false},
		KindRepoRemoved:        {"", false, false},
		KindRepoBranchCreating: {"", false, false},
		KindRepoBranchMade:     {"", false, false},
		KindRepoUsed:           {"", false, false},
		KindRepoPROpened:       {"", false, false},
		KindRepoPRMerged:       {"", false, false},
		KindMergeOrdered:       {"", false, false},
		KindMergeAllStarted:    {"", false, false},
		KindMergeAllStopped:    {"", false, false},
		KindMergeAllFinished:   {"", false, false},
		KindPullReviewPosted:   {"", false, false},
		KindPullReviewDropped:  {"", false, false},
		KindPullReplyRequested: {TriggerPullReplyRequested, false, false},
		KindPullReplied:        {"", false, true},
		KindPullReplyPosted:    {"", false, false},
		KindPullFixLanding:     {"", false, false},
		KindPullFixLanded:      {"", false, false},
		KindPullFixHeld:        {"", false, false},
		KindPublishLanding:     {"", false, false},
		KindPublishEnded:       {"", false, false},
		KindDeltaMessage:       {"", true, true},
		KindDeltaThinking:      {"", true, true},
		KindDeltaToolOutput:    {"", true, true},
	}
	assert.Len(t, kinds, len(catalogue))
	for k, w := range catalogue {
		assert.True(t, k.IsCore(), k)
		assert.Equal(t, w.live, k.IsLive(), "%s live", k)
		assert.Equal(t, w.runner, k.FromRunner(), "%s from a runner", k)
		assert.Equal(t, w.trigger, triggerOf(t, k, ActorAgent, `{}`), "%s trigger", k)
	}
	assert.Empty(t, triggerOf(t, "x.lint.report", ActorAgent, `{}`), "extension kinds never change status")
}

func triggerOf(t *testing.T, kind Kind, actor ActorType, data string) Trigger {
	tr, changes, err := TriggerOf(&Envelope{Kind: kind, Actor: Actor{Type: actor}, Data: json.Value(data)})
	require.NoError(t, err)
	assert.Equal(t, changes, tr != "")
	return tr
}

func TestTriggerOfPayload(t *testing.T) {
	assert.Equal(t, TriggerTurnPlanReady, triggerOf(t, KindTurnCompleted, ActorSystem, `{"plan_revision":"r"}`))
	assert.Equal(t, TriggerLeaseLost, triggerOf(t, KindLeaseLost, ActorSystem, `{"losses":2}`))
	assert.Equal(t, TriggerLeaseLostFinal, triggerOf(t, KindLeaseLost, ActorSystem, `{"losses":3}`))
	assert.Equal(t, TriggerPlanEdited, triggerOf(t, KindPlanRevised, ActorUser, `{}`), "the driver's edit; the agent's counts at turn.completed")
	assert.Equal(t, TriggerApprovalWithdrawn, triggerOf(t, KindApprovalVoided, ActorRunner, `{"request_id":"r","reason":"given_up"}`))
	assert.Empty(t, triggerOf(t, KindApprovalVoided, ActorSystem, `{"request_id":"r","reason":"stopped"}`), "the server's void rides on the change that voids it")

	_, _, err := TriggerOf(&Envelope{Kind: KindLeaseLost, Data: json.Value(`[`)})
	assert.ErrorIs(t, err, ErrDamaged)
}

func TestPullReviewTriggers(t *testing.T) {
	created := triggerOf(t, KindTaskCreated, ActorUser, `{"origin":{"pull":{"id":3,"index":7}}}`)
	assert.Equal(t, TriggerCreatedIdle, created)
	status, err := Next("", created)
	require.NoError(t, err)
	assert.Equal(t, StatusIdle, status, "a pull request's task starts idle")
	assert.False(t, created.StartsTurn(""), "and without a turn")
	assert.Equal(t, TriggerCreated, triggerOf(t, KindTaskCreated, ActorUser, `{"origin":{"run_id":1,"job_id":2}}`))

	review := triggerOf(t, KindReviewRequested, ActorSystem, `{"pull":{"number":7}}`)
	assert.Equal(t, TriggerPullReviewRequested, review)
	for _, from := range []Status{StatusIdle, StatusStopped, StatusFailed} {
		status, err := Next(from, review)
		require.NoError(t, err, from)
		assert.Equal(t, StatusQueued, status)
	}
	_, err = Next(StatusStopped, triggerOf(t, KindReviewRequested, ActorSystem, `{}`))
	assert.Error(t, err, "a task's own review queues only right after its build turn")

	both := NodeOrigin{RunID: 1, JobID: 2, Pull: &PullOrigin{ID: 3, Index: 7}}
	assert.Error(t, both.Check())
	assert.NoError(t, (&NodeOrigin{Pull: &PullOrigin{ID: 3, Index: 7}}).Check())
}

func TestRequestIDs(t *testing.T) {
	ids := make([]string, MaxRequestIDs+1)
	for i := range ids {
		ids[i] = "comment:" + strconv.Itoa(i+1)
	}
	require.NoError(t, CheckRequestIDs(ids[:MaxRequestIDs]))
	assert.Error(t, CheckRequestIDs(ids), "51 requests")
	require.NoError(t, CheckRequestIDs([]string{"key:" + digest, "auto:" + strings.Repeat("a", 40) + ":3"}))
	assert.Error(t, CheckRequestIDs([]string{"comment:" + strings.Repeat("1", 101)}), "over 100 bytes")
	assert.Error(t, CheckRequestIDs([]string{"comment:1", "comment:1"}), "twice")
}

func TestAttemptStartedExpiry(t *testing.T) {
	expires := time.Date(2026, 11, 14, 15, 4, 35, 123_000_000, time.UTC)
	b, err := json.Marshal(AttemptStarted{RunnerID: 3, ConnectionID: 9, Gen: 4, ExpiresAt: expires, BaseSHA: "abc"})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"expires_at":"2026-11-14T15:04:35.123Z"`)
	var back AttemptStarted
	require.NoError(t, json.Unmarshal(b, &back))
	assert.True(t, expires.Equal(back.ExpiresAt))
}

func TestLiveEnvelopeHasNoSeq(t *testing.T) {
	b, err := json.Marshal(Envelope{V: 1, Task: 1, Kind: KindDeltaMessage, Stream: id3, Data: json.Value(`{"text":"hi"}`)})
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"seq"`)
	assert.NotContains(t, string(b), `"offset"`)
	assert.Contains(t, string(b), `"data":{"text":"hi"}`)
}

// TestOffered: a host offers what its server takes, the first three for an older server's lease, and nothing it
// doesn't know.
func TestOffered(t *testing.T) {
	assert.Equal(t, []ApprovalDecision{AllowOnce, AllowTask, Deny}, Offered(nil))
	assert.Equal(t, ApprovalOptions(), Offered(ApprovalOptions()))
	assert.Equal(t, []ApprovalDecision{AllowOnce, Deny}, Offered([]ApprovalDecision{Deny, "allow_forever", AllowOnce}))
	assert.Equal(t, Offered(nil), Offered([]ApprovalDecision{"allow_forever"}))
	assert.True(t, AllowAll.Allows())
	assert.False(t, ApprovalDecision("allow_forever").Valid())
}

// TestAgentCopyReadsBareModels: a reviewer an older journal named by its model reads as a copy with no ID or name.
func TestAgentCopyReadsBareModels(t *testing.T) {
	var requested ReviewRequested
	require.NoError(t, json.Unmarshal([]byte(`{"reviewer":{"engine":"claude","model":"sonnet","effort":"high"},"base_sha":"a","head_sha":"b","index":1}`), &requested))
	assert.Equal(t, Copy{AIModel: AIModel{Engine: "claude", Model: "sonnet", Effort: "high"}}, requested.Reviewer)
	assert.Equal(t, 1, requested.Index)
	b, err := json.Marshal(Copy{ID: 3, Name: "Security", AIModel: AIModel{Engine: "codex"}, Instructions: "Look."}.Named())
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":3,"name":"Security","engine":"codex"}`, string(b))
	assert.False(t, Copy{AIModel: AIModel{Engine: "codex"}, Instructions: "a one-off pick has none"}.Valid())

	server := AIModel{Engine: "claude", Model: "qwen3-coder:30b", Server: "home-ollama", ServerSource: ServerOwn}
	b, err = json.Marshal(Copy{ID: 4, Name: "Local", AIModel: server})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":4,"name":"Local","engine":"claude","model":"qwen3-coder:30b","server":"home-ollama","server_source":"own"}`, string(b))
	assert.True(t, server.Valid())
	for _, m := range []AIModel{
		{Engine: "claude", Model: "qwen3", Server: "gpu"},
		{Engine: "claude", Model: "qwen3", Server: "gpu", ServerSource: "team"},
		{Engine: "claude", Model: "qwen3", ServerSource: ServerAdmin},
		{Engine: "claude", Server: "gpu", ServerSource: ServerOwn},
		{Engine: "claude", Model: "qwen3", Effort: "high", Server: "gpu", ServerSource: ServerOwn},
		{Engine: "claude", Model: "qwen3", Server: "a\nb", ServerSource: ServerOwn},
		{Engine: "claude", Model: "qwen3", Server: strings.Repeat("g", 65), ServerSource: ServerOwn},
	} {
		assert.False(t, m.Valid(), "%+v: a server with its source, a model of it and no effort", m)
	}
	assert.True(t, server.SameServer(AIModel{Server: "HOME-OLLAMA", ServerSource: ServerOwn}))
	assert.False(t, server.SameServer(AIModel{Server: "home-ollama", ServerSource: ServerAdmin}), "the admin's of that name is another")
	assert.False(t, AIModel{}.SameServer(AIModel{}))
}

func TestHistoryContextItems(t *testing.T) {
	assert.True(t, (&ContextItem{Kind: ContextHistorySummary, FromSeq: 3, ToSeq: 40, FromTurn: 1, ToTurn: 4, SummarySeq: 50}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextHistorySummary, FromSeq: 3, ToSeq: 40, FromTurn: 1, ToTurn: 4}).Valid(), "without the summary's seq")
	assert.True(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 3, ToSeq: 40, FromTurn: 1, ToTurn: 4}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 3, ToSeq: 3}).Valid(), "lines of no turn")
	assert.False(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 3, ToSeq: 40, SummarySeq: 50}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 40, ToSeq: 3}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 3, ToSeq: 40, FromTurn: 4, ToTurn: 1}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextHistoryLeftOut, FromSeq: 3, ToSeq: 40, Path: "x"}).Valid())
}

// TestSessionContextItems: a session item says continued, or new with known reasons; a compaction its trigger and
// figures; only task and issue items say kept; none of their fields goes on another kind.
func TestSessionContextItems(t *testing.T) {
	assert.True(t, (&ContextItem{Kind: ContextSession, Reason: SessionContinued}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextSession, Reason: SessionNew, Why: []string{"first"}}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextSession, Reason: SessionNew}).Valid(), "every code was a later host's")
	assert.False(t, (&ContextItem{Kind: ContextSession, Reason: SessionNew, Why: []string{"pause", "pause"}}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextSession, Reason: SessionNew, Why: []string{"later"}}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextSession, Reason: SessionContinued, Why: []string{"pause"}}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextSession, Reason: SessionContinued, Path: "x"}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextSession, Reason: SessionContinued, AfterTokens: 3}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextCompaction, Trigger: "auto", BeforeTokens: 967_000, AfterTokens: 31_000}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextCompaction}).Valid(), "an engine that says nothing more")
	assert.False(t, (&ContextItem{Kind: ContextCompaction, Trigger: "Auto"}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextCompaction, BeforeTokens: -1}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextCompaction, Reason: "compact"}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextTasksSnapshot, Count: 2, Reason: ContextKept}).Valid())
	assert.True(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Reason: ContextKept}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Reason: "nested"}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextTasksList, Reason: ContextKept}).Valid())
	assert.False(t, (&ContextItem{Kind: "instructions", Path: "AGENTS.md", Reason: ContextKept}).Valid())
	assert.False(t, (&ContextItem{Kind: ContextIssue, Issue: 4, Why: []string{"first"}}).Valid())
	assert.False(t, (&ContextItem{Kind: "skill", Name: "s", Scope: ContextScopeRepo, Trigger: "auto"}).Valid())
	assert.Equal(t, []string{"pause", "state"}, KnownSessionReasons([]string{"pause", "later", "state", "pause"}))
}
