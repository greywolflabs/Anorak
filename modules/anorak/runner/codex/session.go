// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
)

// exitGrace is how long the app-server has to exit once its turn ended and its input closed.
var exitGrace = 10 * time.Second

var errUnknownRequest = errors.New("no such approval request waits in this session")

// session is one turn of the app-server. Its loop is the only goroutine that emits, so the runner gets events in the
// order the server wrote them; requests reach the loop through requests, after the notifications before them.
type session struct {
	mode          agent.Phase
	memoryReview  bool // a background memory review: read-only, nothing approved, only the runner's own tools
	modelServer   bool // the turn runs on a model server
	now           func() time.Time
	downSince     time.Time       // the loop's: when Codex began failing to reach the model server, with no progress since
	oneShot       int             // a one-shot call's answer limit: only final answers count, and asking for any tool or approval spoils it
	oneShotAnswer strings.Builder // a one-shot call's final answers, under mu
	oneShotLong   bool            // they went past its limit, under mu
	oneShotSpoilt bool            // the model asked for a tool or an approval, under mu
	version       string
	proc          *runner.Process
	conn          *Conn
	out           chan runner.Output
	requests      chan func()
	stopped       chan struct{}
	stop          sync.Once
	tools         map[string]runner.Tool

	// the server takes one approval at a time: a request holds the slot until the person answers it
	slot chan struct{}

	stMu  sync.Mutex
	st    state
	store interface{ Save(json.Value) error } // the attempt's spool

	mu          sync.Mutex
	threadID    string
	turnID      string
	model       string          // the thread's, as Codex reports it
	effort      string          // the turn's, asked for or the thread's
	asked       string          // the approval the server waits for an answer to
	askedCtx    context.Context // its request's, which ends when Codex resolves it itself
	askedTool   string
	askedInput  json.Value
	offered     []agent.ApprovalDecision // the answers it takes
	answer      chan agent.ApprovalDecision
	settled     map[string]bool
	grants      conversation.Grants
	never       bool                     // the task's commands group is Never
	decisions   []agent.ApprovalDecision // the lease's
	withdraws   bool                     // the server takes a runner's approval.voided
	denied      map[string]bool          // tool calls Anorak or the person refused
	interrupted bool
	// context items begin found, for the loop to send before the turn's first output
	pendingContext []agent.ContextItem

	// the loop's
	streams      map[string]agent.Kind // item ID → the delta kind it streams
	called       map[string]bool       // items shown as tool calls
	usage        agent.Usage
	context      agent.ContextWindow // as this turn's latest request left it
	plan         string              // the plan item's text
	planNumber   int
	planID       string
	planRevision string
	exit         *time.Timer
}

func newSession(turn *runner.Turn, h *conversation.History, proc *runner.Process, version string) *session {
	s := &session{
		mode: turn.Lease.Mode, memoryReview: turn.MemoryReview, modelServer: turn.Lease.ModelServer != nil, now: time.Now, version: version, proc: proc, store: turn.State,
		out: make(chan runner.Output), requests: make(chan func()), stopped: make(chan struct{}), slot: make(chan struct{}, 1),
		tools: map[string]runner.Tool{}, settled: map[string]bool{}, grants: h.Grants, never: h.Never, decisions: turn.Lease.Decisions, withdraws: turn.Lease.WithdrawApprovals, denied: map[string]bool{},
		streams: map[string]agent.Kind{}, called: map[string]bool{}, planNumber: h.PlanNumber, planID: h.PlanID,
	}
	if turn.OneShot != nil {
		s.oneShot = turn.OneShot.Limit
	}
	for _, t := range turn.Tools {
		s.tools[t.Name] = t
	}
	return s
}

func (s *session) thread() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadID
}

// update keeps the state in the spool, changed by f, before it returns. Each change sets only its own fields: the loop
// may mark a publication while the turn starts.
func (s *session) update(f func(*state)) error {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	next := s.st
	f(&next)
	raw, err := json.Marshal(next)
	if err == nil {
		err = s.store.Save(raw)
	}
	if err == nil {
		s.st = next
	}
	return err
}

func (s *session) Output() <-chan runner.Output { return s.out }

// Send adds an instruction to the running turn.
func (s *session) Send(ctx context.Context, text string) error {
	s.mu.Lock()
	thread, turn := s.threadID, s.turnID
	s.mu.Unlock()
	return s.conn.Call(ctx, MethodTurnSteer, &TurnSteerParams{ThreadID: thread, ExpectedTurnID: turn, Input: []UserInput{{Type: "text", Text: text}}}, nil)
}

func (s *session) Answer(_ context.Context, requestID string, decision agent.ApprovalDecision) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.settled[requestID]:
		return nil // answered already
	case requestID != s.asked:
		return errUnknownRequest
	case !slices.Contains(s.offered, decision):
		return fmt.Errorf("the approval request doesn't offer %q", decision)
	}
	switch decision { // before the next request may check it, and also when Codex gave this one up
	case agent.AllowTask:
		s.grants.Add(s.askedTool, s.askedInput)
	case agent.AllowAll:
		s.grants.AddAll()
	}
	s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered = "", nil, "", nil, nil
	s.settled[requestID] = true
	s.answer <- decision // buffered, and nobody may wait for it anymore when Codex gave the request up
	<-s.slot
	return nil
}

// givenUp settles the card of a request Codex resolved itself and frees the slot, and takes the card off the person's
// screen, before the turn's end; without the server taking that, the card waits for the person as before. On the
// loop.
func (s *session) givenUp() {
	s.mu.Lock()
	if !s.withdraws || s.asked == "" || s.askedCtx.Err() == nil || s.exit != nil {
		s.mu.Unlock()
		return
	}
	id := s.asked
	s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered = "", nil, "", nil, nil
	s.settled[id] = true
	<-s.slot
	s.mu.Unlock()
	s.emit(agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: id, Reason: agent.VoidGivenUp})
}

func (s *session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	s.interrupted = true
	thread, turn := s.threadID, s.turnID
	s.mu.Unlock()
	return s.conn.Call(ctx, MethodTurnInterrupt, &TurnInterruptParams{ThreadID: thread, TurnID: turn}, nil)
}

func (s *session) Stop() error {
	var err error
	s.stop.Do(func() {
		close(s.stopped)
		_ = s.conn.Close()
		err = s.proc.Stop()
	})
	return err
}

func (s *session) emit(kind agent.Kind, data any) {
	s.send(runner.Output{Event: &runner.Event{Kind: kind, Data: data}})
}

// send hands the runner an output, unless the session stopped.
func (s *session) send(o runner.Output) {
	select {
	case <-s.stopped:
		return
	default:
	}
	select {
	case s.out <- o:
	case <-s.stopped:
	}
}

func (s *session) run() {
	defer close(s.out)
	defer func() {
		_ = s.conn.Close()
		if s.exit == nil {
			_ = s.proc.Stop() // the output ended before the turn did: nothing more can come from the server
		}
		_ = s.proc.Wait()
		if s.exit != nil {
			s.exit.Stop()
		}
	}()
	msgs := s.conn.Notifications()
	for {
		select {
		case n, ok := <-msgs:
			if !ok {
				s.endStreams()
				return
			}
			s.handle(&n)
		case f := <-s.requests:
			for range len(msgs) { // what the server wrote before the request
				n, ok := <-msgs
				if !ok {
					break
				}
				s.handle(&n)
			}
			f()
		}
	}
}

// inOrder runs f on the loop, after the notifications the server wrote before the request that asks for it.
func (s *session) inOrder(ctx context.Context, f func()) error {
	done := make(chan struct{})
	select {
	case s.requests <- func() { f(); close(done) }:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	<-done
	return nil
}

// ours reports whether a notification is about this session's thread, not a subagent's.
func (s *session) ours(params json.Value) bool {
	var n struct {
		ThreadID string `json:"threadId"`
	}
	return json.Unmarshal(params, &n) == nil && n.ThreadID != "" && n.ThreadID == s.thread()
}

func (s *session) handle(n *Notification) {
	if !s.ours(n.Params) || s.exit != nil {
		return
	}
	s.flushContext()
	if slices.Contains(streamProgress, n.Method) {
		s.downSince = time.Time{}
	}
	switch n.Method {
	case NotifyTurnStarted:
		var t TurnNotification
		if json.Unmarshal(n.Params, &t) == nil {
			s.mu.Lock()
			s.turnID = cmp.Or(s.turnID, t.Turn.ID)
			s.mu.Unlock()
		}
	case NotifySettings:
		var t SettingsNotification
		if json.Unmarshal(n.Params, &t) == nil {
			s.mu.Lock()
			s.model = cmp.Or(t.ThreadSettings.Model, s.model)
			s.effort = cmp.Or(t.ThreadSettings.Effort, s.effort) // what Codex uses, which may not be what was asked
			s.mu.Unlock()
		}
	case NotifyMessageDelta, NotifyPlanDelta:
		s.delta(n.Params, agent.KindDeltaMessage, false)
	case NotifyReasoningDelta, NotifySummaryDelta:
		s.delta(n.Params, agent.KindDeltaThinking, false)
	case NotifyCommandOutput:
		s.delta(n.Params, agent.KindDeltaToolOutput, true)
	case NotifyItemStarted:
		var it ItemNotification
		if json.Unmarshal(n.Params, &it) == nil {
			s.started(&it.Item)
		}
	case NotifyItemCompleted:
		var it ItemNotification
		if json.Unmarshal(n.Params, &it) == nil {
			s.completed(&it.Item)
		}
	case NotifyTokenUsage:
		var u TokenUsageNotification
		if json.Unmarshal(n.Params, &u) == nil {
			l := u.TokenUsage.Last
			s.usage.InputTokens += l.InputTokens - l.CachedInputTokens
			s.usage.CacheReadTokens += l.CachedInputTokens
			s.usage.OutputTokens += l.OutputTokens
			s.mu.Lock()
			current := u.TurnID != "" && u.TurnID == s.turnID // a resumed thread may report an older request first
			s.mu.Unlock()
			if w := u.TokenUsage.ModelContextWindow; current && w != nil && *w > 0 {
				s.context.WindowTokens = *w
			}
			if used := cmp.Or(l.TotalTokens, l.InputTokens+l.OutputTokens); current && used > 0 {
				s.context.UsedTokens = used
				report := s.context
				s.send(runner.Output{Context: &report})
			}
		}
	case NotifyTurnCompleted:
		var t TurnNotification
		if json.Unmarshal(n.Params, &t) == nil {
			s.result(&t.Turn)
		}
	case NotifyRequestResolved: // the request's context ended before this was queued
		s.givenUp()
	case NotifyError:
		if s.modelServer && unreachable(n.Params) && s.serverDown() {
			s.result(&Turn{Status: TurnFailed, Error: &TurnError{CodexErrorInfo: json.Value(`"modelServerUnreachable"`)}})
		}
	}
}

// serverDownAfter bounds a run of failures to reach a model server with no progress between them: Codex tries again
// about every 38 seconds, so a server that's gone fails the turn at its second try.
var serverDownAfter = 30 * time.Second

// streamProgress are notifications that show the turn moving, which end a run of failures to reach the server.
var streamProgress = []string{
	NotifyMessageDelta, NotifyPlanDelta, NotifyReasoningDelta, NotifySummaryDelta, NotifyCommandOutput,
	NotifyItemStarted, NotifyItemCompleted, NotifyTokenUsage,
}

// serverDown counts one more failure to reach the model server, and reports whether they have gone on for
// serverDownAfter.
func (s *session) serverDown() bool {
	now := s.now()
	if s.downSince.IsZero() {
		s.downSince = now
		return false
	}
	return now.Sub(s.downSince) >= serverDownAfter
}

// unreachable reports whether an error notification is Codex failing to reach the model server, which it would try
// again for as long as the turn runs.
func unreachable(params json.Value) bool {
	var n struct {
		Error struct {
			CodexErrorInfo struct {
				Disconnected *struct {
					HTTPStatusCode *int `json:"httpStatusCode"`
				} `json:"responseStreamDisconnected"`
			} `json:"codexErrorInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(params, &n) != nil {
		return false
	}
	d := n.Error.CodexErrorInfo.Disconnected
	return d != nil && d.HTTPStatusCode == nil
}

// delta streams a piece of an item's text, opening its stream at the first.
func (s *session) delta(params json.Value, kind agent.Kind, tool bool) {
	var d DeltaNotification
	if json.Unmarshal(params, &d) != nil || d.Delta == "" {
		return
	}
	callID := ""
	if tool {
		callID = safeName(d.ItemID)
	}
	if _, open := s.streams[d.ItemID]; !open {
		s.streams[d.ItemID] = kind
		s.send(runner.Output{Delta: &runner.Delta{Kind: kind, CallID: callID, Start: true}})
	}
	s.send(runner.Output{Delta: &runner.Delta{Kind: kind, CallID: callID, Text: d.Delta}})
}

func (s *session) endStream(id string) {
	if kind, open := s.streams[id]; open {
		delete(s.streams, id)
		callID := ""
		if kind == agent.KindDeltaToolOutput {
			callID = safeName(id)
		}
		s.send(runner.Output{Delta: &runner.Delta{Kind: kind, CallID: callID, End: true}})
	}
}

func (s *session) endStreams() {
	for id := range s.streams {
		s.endStream(id)
	}
}

// call is how a tool item shows as a call: its tool, a title and its input.
func call(it *Item) (tool, title string, input json.Value, ok bool) {
	switch it.Type {
	case "commandExecution":
		title = it.Command
		if len(it.CommandActions) == 1 && it.CommandActions[0].Command != "" {
			title = it.CommandActions[0].Command // without the shell wrapping it
		}
		input, _ = json.Marshal(map[string]string{"command": it.Command})
		return "Bash", title, input, true
	case "fileChange":
		paths := make([]string, 0, len(it.Changes))
		for _, c := range it.Changes {
			paths = append(paths, c.Path)
		}
		input, _ = json.Marshal(map[string]any{"changes": it.Changes})
		return "Edit", strings.Join(paths, ", "), input, true
	case "mcpToolCall":
		return "mcp__" + it.Server + "__" + it.Tool, it.Tool, object(it.Arguments), true
	case "dynamicToolCall":
		return it.Tool, it.Tool, object(it.Arguments), true
	case "webSearch":
		input, _ = json.Marshal(map[string]string{"query": it.Query})
		return "WebSearch", it.Query, input, true
	}
	return "", "", nil, false
}

func (s *session) started(it *Item) {
	tool, title, input, ok := call(it)
	if !ok || s.called[it.ID] {
		return
	}
	s.called[it.ID] = true
	if t, own := s.tools[tool]; own {
		input = t.JournalInput(input)
	}
	s.emit(agent.KindToolCall, agent.ToolCall{CallID: safeName(it.ID), Tool: safeName(tool), Title: conversation.Cut(cmp.Or(firstLine(title), tool), 200), Input: input})
}

func (s *session) completed(it *Item) {
	s.endStream(it.ID)
	switch it.Type {
	case "agentMessage":
		if s.oneShot > 0 && it.Phase != "commentary" {
			s.keepOneShotAnswer(it.Text)
		}
		if strings.TrimSpace(it.Text) != "" {
			s.emit(agent.KindMessageAgent, agent.MessageAgent{Text: it.Text})
		}
		return
	case "reasoning":
		text := strings.Join(it.Summary, "\n\n")
		if strings.TrimSpace(text) == "" {
			text = strings.Join(it.Content, "\n\n")
		}
		if strings.TrimSpace(text) != "" {
			s.emit(agent.KindAgentThinking, agent.Thinking{Text: text})
		}
		return
	case "plan":
		s.plan = it.Text
		return
	}
	if _, _, _, ok := call(it); !ok {
		return
	}
	s.started(it) // an item that never said it started
	status := agent.ToolOK
	s.mu.Lock()
	denied := s.denied[it.ID]
	s.mu.Unlock()
	switch {
	case denied || it.Status == "declined":
		status = agent.ToolDenied
	case it.Status == "failed" || it.Success != nil && !*it.Success || it.Error != nil:
		status = agent.ToolError
	}
	s.emit(agent.KindToolResult, agent.ToolResult{CallID: safeName(it.ID), Status: status, Output: output(it)})
}

// output is a tool item's output as text.
func output(it *Item) string {
	switch {
	case it.AggregatedOutput != nil:
		return *it.AggregatedOutput
	case it.Error != nil:
		return it.Error.Message
	case it.Result != nil:
		return texts(it.Result.Content)
	case it.ContentItems != nil:
		return texts(it.ContentItems)
	case it.Type == "fileChange":
		lines := make([]string, 0, len(it.Changes))
		for _, c := range it.Changes {
			lines = append(lines, c.Kind.Type+" "+c.Path)
		}
		return strings.Join(lines, "\n")
	}
	return ""
}

func texts(items []ContentItem) string {
	parts := make([]string, 0, len(items))
	for _, c := range items {
		if c.Text != "" {
			parts = append(parts, c.Text)
		} else {
			parts = append(parts, "["+c.Type+"]")
		}
	}
	return strings.Join(parts, "\n")
}

func (s *session) result(t *Turn) {
	s.endStreams()
	s.givenUp()
	s.mu.Lock()
	interrupted, unanswered, model := s.interrupted, s.asked != "", s.model
	s.mu.Unlock()
	switch {
	case unanswered:
		// the server waits for the person and takes no completion now; a failure voids the approval
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "approval_unanswered", Retryable: true})
	case t.Status == TurnFailed || t.Status == TurnInterrupted && !interrupted:
		reason, retryable := failure(t.Error)
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: reason, Retryable: retryable})
	default:
		if s.mode == agent.PhasePlan && t.Status == TurnCompleted && !s.revisePlan(s.plan) {
			return // the session stopped before the plan went out
		}
		usage := s.usage
		s.mu.Lock()
		effort := s.effort
		s.mu.Unlock()
		claims := &agent.RunnerClaims{ModelReported: model, EngineVersion: s.version, Usage: &usage}
		if agent.ValidEffort(effort) { // the server refuses claims it can't read
			claims.EffortReported = effort
		}
		if s.context.UsedTokens > 0 {
			window := s.context
			claims.ContextWindow = &window
		}
		s.emit(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: s.planRevision, Claims: claims})
	}
	// the turn is over: the server exits once its input closes, or is stopped
	_ = s.conn.Close()
	s.exit = time.AfterFunc(exitGrace, func() { _ = s.proc.Stop() })
}

// failure is why a turn failed, and whether trying it again may help.
func failure(e *TurnError) (string, bool) {
	if e == nil {
		return "engine_error", true
	}
	switch e.Kind() {
	case "unauthorized":
		return "login_required", false
	case "usageLimitExceeded", "rateLimitExceeded":
		return "rate_limited", true
	case "contextWindowExceeded":
		return "context_exceeded", false
	case "modelServerUnreachable": // the runner's own, for a model server Codex can't reach
		return agent.FailModelServerUnreachable, true
	}
	return "engine_error", true
}

// revisePlan adds a plan revision the agent wrote, on the loop, and reports false when the session stopped instead.
func (s *session) revisePlan(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return true
	}
	if !s.markPublished() {
		return false
	}
	id := uuid.Must(uuid.NewV7()).String()
	s.emit(agent.KindPlanRevised, agent.PlanRevised{RevisionID: id, Number: s.planNumber + 1, Text: text, BasedOn: s.planID})
	s.planNumber, s.planID, s.planRevision = s.planNumber+1, id, id
	return true
}

// markPublished keeps in the spool, before a plan revision or an approval goes out, that a resumed thread couldn't
// account for it. When it can't, nothing goes out and the session stops, which fails the turn.
func (s *session) markPublished() bool {
	if err := s.update(func(st *state) { st.Published = true }); err != nil {
		_ = s.Stop()
		return false
	}
	return true
}

// serve answers the server's requests: approvals, the runner's tools, and what Anorak can't show yet, refused.
func (s *session) serve(ctx context.Context, method string, params json.Value) (any, error) {
	switch method {
	case RequestToolCall:
		var p ToolCallParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return s.callTool(ctx, &p), nil
	case RequestCommandApproval, RequestFileApproval:
		var p ApprovalParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return s.approve(ctx, method, &p)
	case RequestPermissions:
		return map[string]any{"permissions": map[string]any{}, "scope": "turn"}, nil // grants nothing more
	case RequestUserInput:
		return map[string]any{"answers": map[string]any{}}, nil // Anorak can't show questions yet
	case RequestElicitation:
		return map[string]any{"action": "decline"}, nil
	}
	return nil, errors.New("unsupported request " + method)
}

// callTool answers a call of one of the runner's tools.
func (s *session) callTool(ctx context.Context, p *ToolCallParams) *ToolCallResult {
	failed := func(text string) *ToolCallResult {
		return &ToolCallResult{ContentItems: []ToolOutput{{Type: "inputText", Text: text}}}
	}
	if s.oneShot > 0 {
		s.spoilOneShot()
		return failed("no tools here")
	}
	t, ok := s.tools[p.Tool]
	switch {
	case p.ThreadID != s.thread():
		return failed("not this session's thread")
	case !ok || p.Namespace != nil && *p.Namespace != "":
		return failed("no such tool: " + p.Tool)
	}
	args := p.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.Value(`{}`)
	}
	if t.Asks {
		allowed, err := t.Ask(ctx, p.CallID, args, func(a runner.Asked) (string, bool, error) {
			return s.request(ctx, p.CallID, t.Name, args, a, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny})
		})
		if err != nil || !allowed {
			s.deny(p.CallID)
			if err != nil {
				return failed(err.Error())
			}
			return failed("The person denied this.")
		}
		defer t.Ended(p.CallID) // the ask and the call are one request: an allow it didn't use ends with it
	}
	text, err := t.Call(runner.WithCallID(ctx, p.CallID), args)
	if err != nil {
		return failed(err.Error())
	}
	return &ToolCallResult{ContentItems: []ToolOutput{{Type: "inputText", Text: text}}, Success: true}
}

// approve asks the person about a command or file change the account's rules didn't allow, and waits for their answer.
// A planning turn refuses it: nothing changes before the person approves the plan.
func (s *session) approve(ctx context.Context, method string, p *ApprovalParams) (*ApprovalResult, error) {
	if p.ThreadID != s.thread() {
		return nil, errors.New("not this session's thread")
	}
	tool, input := "Edit", json.Value(`{}`)
	if method == RequestCommandApproval {
		tool, input = "Bash", must(json.Marshal(map[string]string{"command": p.Command}))
	}
	if s.mode.ReadOnly() || s.memoryReview {
		if s.oneShot > 0 {
			s.spoilOneShot()
		}
		s.deny(p.ItemID)
		return &ApprovalResult{Decision: Decline}, nil
	}
	if s.never {
		s.deny(p.ItemID)
		return &ApprovalResult{Decision: Decline}, nil
	}
	_, allowed, err := s.request(ctx, p.ItemID, tool, input, runner.Asked{Summary: cmp.Or(p.Command, p.Reason, "Change files")}, agent.Offered(s.decisions))
	if err != nil {
		return nil, err
	}
	return &ApprovalResult{Decision: util.Iif(allowed, Accept, Decline)}, nil
}

// request asks the person about a call, once the server takes another approval, and waits for their answer; a grant
// that covers it answers for them. A denied call is reported as denied.
func (s *session) request(ctx context.Context, callID, tool string, input json.Value, a runner.Asked, options []agent.ApprovalDecision) (string, bool, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return "", false, context.Cause(ctx)
	}
	var id string
	var wait chan agent.ApprovalDecision
	unsaved, over, asks := false, false, false
	err := s.inOrder(ctx, func() {
		if ctx.Err() != nil || s.exit != nil { // Codex resolved it, or the turn ended, while it waited for the loop
			over = true
			return
		}
		if s.covered(tool, input) {
			asks = s.tools[tool].Asks // never: no grant covers a tool that asks
			return
		}
		if !s.markPublished() {
			unsaved = true
			return
		}
		id = uuid.Must(uuid.NewV7()).String()
		wait = make(chan agent.ApprovalDecision, 1)
		s.mu.Lock()
		s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered, s.answer = id, ctx, tool, input, options, wait
		s.mu.Unlock()
		s.emit(agent.KindApprovalRequested, agent.ApprovalRequested{
			RequestID: id, CallID: safeName(callID), Tool: tool, Summary: conversation.Cut(a.Summary, 1024),
			Options: options, Permission: a.Permission, PermissionPin: a.PermissionPin, Pin: a.Pin, Seal: a.Seal, Edit: a.Edit,
		})
	})
	if wait == nil { // nothing went out: the slot is free again
		<-s.slot
		switch {
		case err != nil:
			return "", false, err
		case unsaved:
			return "", false, errors.New("the session is stopping")
		case over:
			return "", false, errors.New("the request is over")
		case asks:
			return "", false, errors.New("a grant covered a tool that asks: refused")
		}
		return "", true, nil
	}
	select {
	case d := <-wait:
		if d.Allows() { // Answer keeps an allow_task's or allow_all's grant
			return id, true, nil
		}
		s.deny(callID)
		return id, false, nil
	case <-ctx.Done():
		return id, false, context.Cause(ctx)
	}
}

func (s *session) deny(itemID string) {
	s.mu.Lock()
	s.denied[itemID] = true
	s.mu.Unlock()
}

func (s *session) covered(tool string, input json.Value) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return conversation.Covered(s.grants, s.tools, tool, input)
}

func must(v []byte, _ error) json.Value { return v }

var nameRe = regexp.MustCompile(`[^A-Za-z0-9_.:\-]`)

// safeName is a call ID or tool name in the form the server takes: at most 128 of letters, digits and _.:-.
func safeName(s string) string {
	s = nameRe.ReplaceAllString(s, "_")
	if s == "" {
		return "unknown"
	}
	return s[:min(len(s), 128)]
}

// object is a tool's input as the server keeps it: a JSON object, or none.
func object(v json.Value) json.Value {
	if len(v) == 0 || v[0] != '{' {
		return nil
	}
	return v
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
