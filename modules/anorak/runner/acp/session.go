// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// exitGrace is how long the agent has to exit once its turn ended and its input closed.
var exitGrace = 10 * time.Second

var errUnknownRequest = errors.New("no such approval request waits in this session")

// session is one turn of an ACP agent. Its loop is the only goroutine that emits, so the runner gets events in the
// order the agent wrote them; requests and the prompt's end reach the loop through requests, after the notifications
// before them.
type session struct {
	spec           agent.Engine
	mode           agent.Phase
	modelServer    bool // the turn runs on a model server
	version        string
	checkedVersion string // the connection check's, for an agent that says none
	images         bool   // the agent takes images in a prompt
	proc           *runner.Process
	conn           *jsonrpc.Conn
	out            chan runner.Output
	requests       chan func()
	loopDone       chan struct{}
	stopped        chan struct{}
	stop           sync.Once
	waitErr        error // how the program ended, once out closed

	signInPrompt *regexp.Regexp // the engine list's SignInPrompt
	answered     atomic.Bool    // the agent answered initialize
	signingIn    atomic.Bool    // it waits for a sign-in instead

	stMu  sync.Mutex
	st    state
	saved []byte                              // st as the spool has it
	store interface{ Save(json.Value) error } // the attempt's spool

	keep    bool // the turn's session is kept at its end, on a version checked to continue
	records bool // the turn sends the record of its session's context
	log     *slog.Logger
	had     []string // the reference blocks a continued session had, which its turn didn't give again

	mu          sync.Mutex
	sessionID   string
	options     []ConfigOption
	modes       []string // the older modes' IDs, without config options
	models      []string // the older models' IDs, without config options
	model       string
	effort      string
	queued      []string // instructions sent while a prompt runs, for the prompts after it
	ended       bool     // the turn is over
	interrupted bool
	refused     bool              // Anorak refused a call in the running prompt
	denied      map[string]bool   // tool calls Anorak or the person refused
	kinds       map[string]string // the kinds of goose's own tool calls by their own IDs, from their first sight's _meta
	replaying   bool              // session/load replays the session's history, which is no news
	asked       string            // the approval the agent waits for an answer to
	askedCtx    context.Context   // its call's, which ends when the agent gives the call up
	askedTool   string
	askedInput  json.Value
	offered     []agent.ApprovalDecision // the answers it takes
	answer      chan agent.ApprovalDecision
	abort       chan struct{} // closes when an interrupt cancels it
	settled     map[string]bool
	grants      conversation.Grants
	never       bool                     // the task's commands group is Never
	decisions   []agent.ApprovalDecision // the lease's
	withdraws   bool                     // the server takes a runner's approval.voided

	// the agent takes one approval at a time from Anorak: a request holds the slot until the person answers it
	slot chan struct{}

	tools  []runner.Tool
	bridge *runner.Bridge // nil without tools, or in a sandbox without the bridge

	// the loop's
	text         strings.Builder // the open stream's text
	textKind     agent.Kind      // the open stream's delta kind, empty when none is open
	lastMessage  string          // the prompt's last message since its last tool call
	called       map[string]bool
	resulted     map[string]bool
	outputs      map[string]*strings.Builder // tool calls' streamed output
	usage        agent.Usage
	cacheWrite   int64 // the prompts' cached input written, which agent.Usage doesn't carry
	prompted     int   // the turn's prompts answered
	prompting    bool  // the turn's prompt was sent: what the agent says before it, as at a resume, measures no drop
	known        int64 // the context a drop is measured from: the kept session's, then the prompts' latest
	context      agent.ContextWindow
	planNumber   int
	planID       string
	planRevision string
	exit         *time.Timer
	held         map[string]*SessionUpdate // the agent's reports of what may be bridge calls, merged
	heldOrder    []string
	dropped      map[string]bool // reports a bridge call matched
	own          map[string]bool // calls the agent asked about, never held
	bridged      []bridged
}

func newSession(spec agent.Engine, turn *runner.Turn, h *conversation.History, proc *runner.Process, bridge *runner.Bridge) *session {
	return &session{
		tools: turn.Tools, bridge: bridge, held: map[string]*SessionUpdate{}, dropped: map[string]bool{}, own: map[string]bool{},
		spec: spec, mode: turn.Lease.Mode, proc: proc, store: turn.State,
		out: make(chan runner.Output), requests: make(chan func()), loopDone: make(chan struct{}), stopped: make(chan struct{}),
		denied: map[string]bool{}, kinds: map[string]string{}, called: map[string]bool{}, resulted: map[string]bool{}, outputs: map[string]*strings.Builder{},
		planNumber: h.PlanNumber, planID: h.PlanID, slot: make(chan struct{}, 1), settled: map[string]bool{}, grants: h.Grants,
		never: h.Never, decisions: turn.Lease.Decisions, withdraws: turn.Lease.WithdrawApprovals, modelServer: turn.Lease.ModelServer != nil,
		records: turn.Lease.KeptSessions && !turn.MemoryReview, log: cmp.Or(turn.Log, slog.New(slog.DiscardHandler)),
	}
}

// stray sees a line the agent wrote that isn't a message: before its initialize answer, one asking for a sign-in stops
// it, as it would read what Anorak sends next as the sign-in's code.
func (s *session) stray(line []byte) {
	if s.signInPrompt != nil && !s.answered.Load() && s.signInPrompt.Match(ansiRe.ReplaceAll(line, nil)) {
		s.signingIn.Store(true)
		_ = s.Stop()
	}
}

func (s *session) session() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// update keeps the state in the spool, changed by f, before it returns.
func (s *session) update(f func(*state)) error {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	next := s.st
	next.Told = maps.Clone(s.st.Told)
	f(&next)
	raw, err := json.Marshal(next)
	if err != nil || bytes.Equal(raw, s.saved) {
		return err
	}
	if err := s.store.Save(raw); err != nil {
		return err
	}
	s.st, s.saved = next, raw
	return nil
}

// submitted reports whether the spool has that the agent took the turn's prompt.
func (s *session) submitted() bool {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.st.Submitted && s.saved != nil
}

func (s *session) Output() <-chan runner.Output { return s.out }

// Send queues an instruction for a prompt after the running one: ACP takes no input during a prompt.
func (s *session) Send(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return errors.New("the turn is over")
	}
	s.queued = append(s.queued, text)
	return nil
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
	switch decision { // before the next request may check it
	case agent.AllowTask:
		s.grants.Add(s.askedTool, s.askedInput)
	case agent.AllowAll:
		s.grants.AddAll()
	}
	s.settle(requestID)
	s.answer <- decision // buffered
	return nil
}

// settle ends the approval the agent waits for. s.mu is held.
func (s *session) settle(requestID string) {
	s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered, s.abort = "", nil, "", nil, nil, nil
	s.settled[requestID] = true
}

// givenUp settles the card of a call the agent gave up, and takes it off the person's screen where the server takes
// that, before the turn's end. On the loop, with s.mu held.
func (s *session) givenUp() {
	id := s.asked
	s.settle(id)
	if s.withdraws && s.exit == nil {
		s.emit(agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: id, Reason: agent.VoidGivenUp})
	}
}

// giveUp is givenUp for the card id, from its call.
func (s *session) giveUp(id string) {
	s.inOrder(context.Background(), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.asked == id {
			s.givenUp()
		}
	})
}

// Interrupt cancels the prompt, and then the approval it waits for, as ACP asks.
func (s *session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	s.interrupted = true
	abort, sessionID := s.abort, s.sessionID
	if s.asked != "" {
		s.settle(s.asked)
	}
	s.mu.Unlock()
	err := s.conn.Notify(ctx, MethodSessionCancel, &SessionRef{SessionID: sessionID})
	if abort != nil {
		close(abort)
	}
	return err
}

func (s *session) Stop() error {
	var err error
	s.stop.Do(func() {
		close(s.stopped)
		_ = s.conn.Close()
		err = s.proc.Stop()
		if s.bridge != nil {
			_ = s.bridge.Close()
		}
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
	defer close(s.loopDone)
	defer func() {
		_ = s.conn.Close()
		if s.exit == nil {
			_ = s.proc.Stop() // the output ended before the turn did: nothing more can come from the agent
		}
		s.waitErr = s.proc.Wait()
		if s.exit != nil {
			s.exit.Stop()
		}
		if s.bridge != nil {
			_ = s.bridge.Close()
		}
	}()
	msgs := s.conn.Notifications()
	for {
		select {
		case n, ok := <-msgs:
			if !ok {
				s.closeText()
				return
			}
			s.handle(&n)
		case f := <-s.requests:
			for range len(msgs) { // what the agent wrote before the request or the prompt's answer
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

// inOrder runs f on the loop, after the notifications the agent wrote before, unless the loop is over.
func (s *session) inOrder(ctx context.Context, f func()) {
	done := make(chan struct{})
	select {
	case s.requests <- func() { f(); close(done) }:
	case <-s.loopDone:
		return
	case <-ctx.Done():
		return
	}
	<-done
}

func (s *session) handle(n *jsonrpc.Notification) {
	if n.Method != NotifySessionUpdate || s.exit != nil {
		return
	}
	var sn SessionNotification
	if json.Unmarshal(n.Params, &sn) != nil || sn.SessionID == "" || sn.SessionID != s.session() {
		return
	}
	s.mu.Lock()
	replaying := s.replaying
	s.mu.Unlock()
	if replaying {
		return
	}
	if !s.submitted() && s.update(func(st *state) { st.Submitted = true }) != nil { // the agent took the prompt
		_ = s.Stop()
		return
	}
	u := &sn.Update
	switch u.SessionUpdate {
	case UpdateMessageChunk:
		s.chunk(agent.KindDeltaMessage, u.Content)
	case UpdateThoughtChunk:
		s.chunk(agent.KindDeltaThinking, u.Content)
	case UpdateToolCall, UpdateToolCallUpdate:
		s.closeText()
		s.toolCall(u)
	case UpdateUsage:
		if u.Used > 0 {
			if s.prompting && s.spec.ACP.CompactionDrop && !s.spec.FromList {
				s.shrank(u.Used)
			}
			s.context = agent.ContextWindow{UsedTokens: u.Used, WindowTokens: max(u.Size, 0)}
			report := s.context
			s.send(runner.Output{Context: &report})
		}
	case UpdateConfigOptions:
		if u.ConfigOptions != nil {
			s.settings(&SessionResult{ConfigOptions: u.ConfigOptions})
		}
	case UpdateSessionInfo:
		if trigger, ok := s.compaction(u.Meta); ok {
			s.compacted(trigger, s.context.UsedTokens, 0)
		}
	}
}

// compaction is the trigger of a compaction the agent says it finished, in the _meta the engine list names.
func (s *session) compaction(meta json.Value) (string, bool) {
	key := s.spec.ACP.CompactionMeta
	if key == "" || s.spec.FromList {
		return "", false
	}
	var all map[string]json.Value
	var c struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(meta, &all) != nil || json.Unmarshal(all[key], &c) != nil || c.Status != "completed" {
		return "", false
	}
	return c.Reason, true
}

// shrank notes a compaction the agent doesn't announce: its context under half the latest one known.
func (s *session) shrank(used int64) {
	if used < s.known/2 {
		s.compacted("", s.known, used)
	}
	s.known = used
}

// compacted notes that the agent compacted its session, which drops the first prompt with Anorak's instructions, so a
// session that may be kept starts new at the folder's next turn. Kept at once, for a resume after a restart.
func (s *session) compacted(trigger string, before, after int64) {
	item := agent.ContextItem{Kind: agent.ContextCompaction, Trigger: trigger, BeforeTokens: before, AfterTokens: after} // from its usage_updates
	if !item.Valid() {
		item.Trigger = ""
	}
	s.log.Info("the engine compacted the session", "trigger", item.Trigger, "before", item.BeforeTokens)
	if s.records { // whatever the switch: it explains the context figure's drop
		s.emit(agent.KindContextLoaded, agent.ContextLoaded{Items: []agent.ContextItem{item}})
	}
	if !s.keep {
		return
	}
	s.stMu.Lock()
	s.st.Compacted = true // also when this save fails, so the turn's end keeps it
	s.stMu.Unlock()
	if err := s.update(func(*state) {}); err != nil {
		s.log.Warn("keep that the session compacted", "err", err)
	}
}

// KeptBlocks are the reference blocks the continued session had, which its turn didn't give again.
func (s *session) KeptBlocks() []string { return s.had }

// chunk streams a piece of a message or thought, closing a stream of the other kind first.
func (s *session) chunk(kind agent.Kind, content json.Value) {
	var b ContentBlock
	if json.Unmarshal(content, &b) != nil || b.Type != "text" || b.Text == "" {
		return
	}
	if s.textKind != kind {
		s.closeText()
		s.textKind = kind
		s.send(runner.Output{Delta: &runner.Delta{Kind: kind, Start: true}})
	}
	s.text.WriteString(b.Text)
	s.send(runner.Output{Delta: &runner.Delta{Kind: kind, Text: b.Text}})
}

// closeText ends the open stream, and makes its text an event.
func (s *session) closeText() {
	if s.textKind == "" {
		return
	}
	kind, text := s.textKind, s.text.String()
	s.textKind = ""
	s.text.Reset()
	s.send(runner.Output{Delta: &runner.Delta{Kind: kind, End: true}})
	if strings.TrimSpace(text) == "" {
		return
	}
	if kind == agent.KindDeltaMessage {
		s.lastMessage = text
		s.emit(agent.KindMessageAgent, agent.MessageAgent{Text: text})
	} else {
		s.emit(agent.KindAgentThinking, agent.Thinking{Text: text})
	}
}

// call is how a tool call shows: Anorak's tool name for its kind and its input; kind stands in for a call's that has
// none.
func call(u *SessionUpdate, kind string) (tool string, input json.Value) {
	input = object(u.RawInput)
	if u.Kind != "" && u.Kind != "other" {
		kind = u.Kind
	}
	switch kind {
	case "execute":
		command := cmp.Or(rawCommand(u.RawInput), u.Title)
		input, _ = json.Marshal(map[string]string{"command": command})
		return "Bash", input
	case "edit", "delete", "move":
		return "Edit", input
	case "read":
		return "Read", input
	case "search":
		return "Grep", input
	case "fetch":
		return "WebFetch", input
	}
	return safeName(cmp.Or(u.Title, u.Kind, "tool")), input
}

// gooseKind is the kind of a call of goose's own developer tools, which goose sends without one: the _meta of the
// call's first sight names the tool and its extension. Only goose's, and never from a title, which any tool may carry.
func gooseKind(spec agent.Engine, u *SessionUpdate) string {
	if spec.Name != "goose" || !spec.FromList {
		return ""
	}
	var meta struct {
		Goose struct {
			ToolCall struct {
				ToolName      string `json:"toolName"`
				ExtensionName string `json:"extensionName"`
			} `json:"toolCall"`
		} `json:"goose"`
	}
	if json.Unmarshal(u.Meta, &meta) != nil {
		return ""
	}
	name, ext := meta.Goose.ToolCall.ToolName, meta.Goose.ToolCall.ExtensionName
	if rest, ok := strings.CutPrefix(name, "developer__"); ok {
		name, ext = rest, cmp.Or(ext, "developer")
	}
	switch {
	case ext != "developer":
		return ""
	case name == "shell" && rawCommand(u.RawInput) != "":
		return "execute"
	case name == "write" || name == "edit":
		return "edit"
	}
	return ""
}

// kindOf is the kind goose's first sight of the call gave it, for a later report of it, such as its permission request,
// by the call's own ID, as two may share a safeName.
func (s *session) kindOf(callID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kinds[callID]
}

// toolCall shows a tool call at its first sight, its streamed output, and its result once it ends.
func (s *session) toolCall(u *SessionUpdate) {
	if u.ToolCallID == "" {
		return
	}
	id := safeName(u.ToolCallID)
	u, held := s.hold(id, u)
	if held {
		return
	}
	s.lastMessage = ""
	s.showCall(id, u)
	if s.resulted[id] {
		return
	}
	if text := contentText(u.Content); text != "" && u.Status != ToolCompleted && u.Status != ToolFailed {
		out := s.outputs[id]
		if out == nil {
			out = &strings.Builder{}
			s.outputs[id] = out
			s.send(runner.Output{Delta: &runner.Delta{Kind: agent.KindDeltaToolOutput, CallID: id, Start: true}})
		}
		out.WriteString(text)
		s.send(runner.Output{Delta: &runner.Delta{Kind: agent.KindDeltaToolOutput, CallID: id, Text: text}})
	}
	if u.Status != ToolCompleted && u.Status != ToolFailed {
		return
	}
	s.resulted[id] = true
	s.mu.Lock()
	delete(s.kinds, u.ToolCallID) // an ID used again later names another call
	s.mu.Unlock()
	output := contentText(u.Content)
	if out := s.outputs[id]; out != nil {
		delete(s.outputs, id)
		s.send(runner.Output{Delta: &runner.Delta{Kind: agent.KindDeltaToolOutput, CallID: id, End: true}})
		output = cmp.Or(output, out.String())
	}
	if output == "" {
		output = rawText(u.RawOutput)
	}
	status := agent.ToolOK
	s.mu.Lock()
	denied := s.denied[id]
	s.mu.Unlock()
	switch {
	case denied:
		status = agent.ToolDenied
	case u.Status == ToolFailed:
		status = agent.ToolError
	}
	s.emit(agent.KindToolResult, agent.ToolResult{CallID: id, Status: status, Output: output})
}

// showCall shows a tool call of the agent's at its first sight.
func (s *session) showCall(id string, u *SessionUpdate) {
	if s.called[id] {
		return
	}
	s.called[id] = true
	if k := gooseKind(s.spec, u); k != "" {
		s.mu.Lock()
		s.kinds[u.ToolCallID] = k
		s.mu.Unlock()
	}
	tool, input := call(u, s.kindOf(u.ToolCallID))
	title := cmp.Or(firstLine(u.Title), tool)
	if name, args := s.bridgeAsk(u); name != "" { // one that never reached the bridge
		t := s.tools[slices.IndexFunc(s.tools, func(t runner.Tool) bool { return t.Name == name })]
		tool, input, title = name, object(t.JournalInput(args)), name
	} else if tool == "Bash" {
		title = cmp.Or(rawCommand(u.RawInput), title)
	}
	s.emit(agent.KindToolCall, agent.ToolCall{CallID: id, Tool: tool, Title: conversation.Cut(firstLine(title), 200), Input: input})
}

// contentText is a tool call's content as text: its text blocks, and a line for each diff.
func contentText(raw json.Value) string {
	var items []ToolCallContent
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	var parts []string
	for _, c := range items {
		switch {
		case c.Type == "content" && c.Content != nil && c.Content.Text != "":
			parts = append(parts, c.Content.Text)
		case c.Type == "diff" && c.Path != "":
			parts = append(parts, "edit "+c.Path)
		}
	}
	return strings.Join(parts, "\n")
}

// rawText is a tool's raw output as text: a string as it is, anything else as JSON.
func rawText(raw json.Value) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// prompts sends the turn's prompt, then each instruction queued meanwhile, and ends the turn after the last.
func (s *session) prompts(first []ContentBlock) {
	s.inOrder(context.Background(), func() {
		s.stMu.Lock()
		s.known, s.prompting = s.st.Context, true
		s.stMu.Unlock()
	})
	blocks := first
	for {
		var res PromptResult
		err := s.conn.Call(context.Background(), MethodSessionPrompt, &PromptParams{SessionID: s.session(), Prompt: blocks}, &res)
		next := ""
		s.inOrder(context.Background(), func() {
			s.closeText()
			s.flushHeld()
			if res.Usage != nil {
				s.usage.InputTokens += res.Usage.InputTokens
				s.usage.OutputTokens += res.Usage.OutputTokens
				s.usage.CacheReadTokens += res.Usage.CachedReadTokens
				s.cacheWrite += res.Usage.CachedWriteTokens
			}
			s.prompted++
			s.mu.Lock()
			if err == nil && !s.interrupted && res.StopReason != StopCancelled && res.StopReason != StopRefusal && len(s.queued) > 0 {
				next, s.queued = s.queued[0], s.queued[1:]
				s.refused = false
			}
			s.mu.Unlock()
			if next == "" {
				s.result(&res, err)
			}
		})
		if next == "" {
			return
		}
		blocks = []ContentBlock{{Type: "text", Text: next}}
	}
}

// fail ends the turn with a failure before its prompt.
func (s *session) fail(reason string, retryable bool) {
	s.inOrder(context.Background(), func() {
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: reason, Retryable: retryable})
		s.end()
	})
}

// result ends the turn as its prompt's answer says, on the loop.
func (s *session) result(res *PromptResult, err error) {
	if s.exit != nil {
		return
	}
	s.mu.Lock()
	if s.withdraws && s.asked != "" && s.askedCtx.Err() != nil {
		s.givenUp()
	}
	interrupted, refused, model, effort, unanswered := s.interrupted, s.refused, s.model, s.effort, s.asked != ""
	s.mu.Unlock()
	switch {
	case errors.Is(err, jsonrpc.ErrClosed):
		return // the agent went: the runner reports the turn's end
	case unanswered:
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "approval_unanswered", Retryable: true})
	case err != nil && loginRefusal(err):
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "login_required"})
	case err != nil && s.modelServer && errorName(err) == "provider.transport":
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: agent.FailModelServerUnreachable, Retryable: true})
	case err != nil && errorName(err) == "provider.free-limit": // a node turn never has the tools they ask for
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: agent.FailFreeModelsRefused, Retryable: s.mode != agent.PhaseNode})
	case err != nil:
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "engine_error", Retryable: true})
	case res.StopReason == StopRefusal:
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "engine_error"})
	case res.StopReason == StopCancelled && !interrupted && !refused:
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "engine_error", Retryable: true})
	default:
		if s.mode == agent.PhasePlan && res.StopReason == StopEndTurn && !s.revisePlan(s.lastMessage) { // a plan cut short isn't proposed
			return // the session stopped before the plan went out
		}
		usage := s.usage
		s.log.Info("the turn's tokens", "input", usage.InputTokens, "cache_write", s.cacheWrite, "cache_read", usage.CacheReadTokens,
			"output", usage.OutputTokens, "prompts", s.prompted)
		if s.keep {
			if err := s.update(func(st *state) { st.Ended, st.At, st.Context = true, time.Now(), s.context.UsedTokens }); err != nil {
				s.log.Warn("keep the session's latest request; the folder's next turn starts a new session", "err", err)
			}
		}
		claims := &agent.RunnerClaims{ModelReported: model, EngineVersion: s.version, Usage: &usage}
		if agent.ValidEffort(effort) {
			claims.EffortReported = effort
		}
		if s.context.UsedTokens > 0 {
			window := s.context
			claims.ContextWindow = &window
		}
		s.emit(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: s.planRevision, Claims: claims})
	}
	s.end()
}

// end closes the agent's input once the turn is over: it exits then, or is stopped.
func (s *session) end() {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	_ = s.conn.Close()
	s.exit = time.AfterFunc(exitGrace, func() { _ = s.proc.Stop() })
}

// revisePlan adds the plan a planning turn's final message gave, and reports false when the session stopped instead.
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

// markPublished keeps in the spool, before a plan revision or an approval goes out, that a resumed session couldn't
// account for it. When it can't, nothing goes out and the session stops, which fails the turn.
func (s *session) markPublished() bool {
	if err := s.update(func(st *state) { st.Published = true }); err != nil {
		_ = s.Stop()
		return false
	}
	return true
}

// serve answers the agent's requests: a permission goes to the approval gate, and what Anorak doesn't offer, such as
// files and terminals, is refused.
func (s *session) serve(ctx context.Context, method string, params json.Value) (any, error) {
	if method != RequestPermission {
		return nil, fmt.Errorf("unsupported request %q", method)
	}
	var p PermissionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID != s.session() || p.ToolCall.ToolCallID == "" {
		return cancelled(), nil
	}
	allowOnce := slices.IndexFunc(p.Options, func(o PermissionOption) bool { return o.Kind == OptionAllowOnce })
	if tool, _ := s.bridgeAsk(&p.ToolCall); allowOnce >= 0 && tool != "" { // the bridge applies Anorak's gate and shows the call
		s.inOrder(ctx, func() { s.toolCall(&p.ToolCall) }) // held as the agent's report, which the bridge's call replaces
		return &PermissionResult{Outcome: PermissionOutcome{Outcome: OutcomeSelected, OptionID: p.Options[allowOnce].OptionID}}, nil
	}
	s.inOrder(ctx, func() { s.unhold(safeName(p.ToolCall.ToolCallID)) })
	return s.permission(ctx, &p), nil
}

func cancelled() *PermissionResult {
	return &PermissionResult{Outcome: PermissionOutcome{Outcome: OutcomeCancelled}}
}

// permission asks the person about a tool call the agent asks to run, unless the turn refuses it outright or a grant
// covers it, and answers with the agent's allow-once option or refuses. Allow always never goes to the agent, which
// may keep it in its own settings past Anorak's: a grant stays in Anorak's gate.
func (s *session) permission(ctx context.Context, p *PermissionParams) *PermissionResult {
	allowOnce := slices.IndexFunc(p.Options, func(o PermissionOption) bool { return o.Kind == OptionAllowOnce })
	id := safeName(p.ToolCall.ToolCallID)
	tool, input := call(&p.ToolCall, s.kindOf(p.ToolCall.ToolCallID))
	granted := tool == "Bash" || tool == "Edit" // other kinds go by a title the agent picks, which no grant may stand for
	options := agent.Offered(s.decisions)
	if !granted {
		options = slices.DeleteFunc(slices.Clone(options), func(d agent.ApprovalDecision) bool { return d == agent.AllowTask || d == agent.AllowAll })
	}
	if s.mode.ReadOnly() || s.never || allowOnce < 0 {
		s.endDenied(ctx, &p.ToolCall, "Anorak refused this call.")
		return s.refuse(id, p.Options)
	}
	allowed, err := s.request(ctx, &p.ToolCall, tool, input, granted, options)
	switch {
	case allowed:
		return &PermissionResult{Outcome: PermissionOutcome{Outcome: OutcomeSelected, OptionID: p.Options[allowOnce].OptionID}}
	case errors.Is(err, errInterrupted) || ctx.Err() != nil:
		s.mu.Lock()
		s.denied[id] = true
		s.mu.Unlock()
		s.endDenied(ctx, &p.ToolCall, "Cancelled with the prompt.")
		return cancelled()
	}
	s.endDenied(ctx, &p.ToolCall, "The person denied this.")
	return s.refuse(id, p.Options)
}

// bridgeAsk is the turn's own tool, and its arguments, of a call on the tools bridge that an engine asking before each
// of them reports and asks about, "" when none: its input names the bridge's server and a tool it serves, a name the
// engine's sandbox makes sure nothing else holds.
func (s *session) bridgeAsk(u *SessionUpdate) (string, json.Value) {
	if !s.spec.ACP.BridgeAsks || s.bridge == nil {
		return "", nil
	}
	var in struct {
		ServerName, ToolName string
		Arguments            json.Value
	}
	if json.Unmarshal(u.RawInput, &in) != nil || in.ServerName != runner.BridgeServerName ||
		!slices.ContainsFunc(s.tools, func(t runner.Tool) bool { return t.Name == in.ToolName }) {
		return "", nil
	}
	return in.ToolName, in.Arguments
}

// endDenied shows a call the agent asked about, if it didn't yet, and ends it as denied.
func (s *session) endDenied(ctx context.Context, u *SessionUpdate, output string) {
	s.inOrder(ctx, func() {
		s.closeText()
		s.toolCall(u)
		s.deniedResult(safeName(u.ToolCallID), output)
	})
}

// request shows the call and asks the person about it once the agent takes another approval, and waits for their
// answer; a grant that covers it answers for them. An interrupt answers it as cancelled.
func (s *session) request(ctx context.Context, u *SessionUpdate, tool string, input json.Value, granted bool, options []agent.ApprovalDecision) (bool, error) {
	callID := safeName(u.ToolCallID)
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
	defer func() { <-s.slot }()
	var id string
	var wait chan agent.ApprovalDecision
	var abort chan struct{}
	covered, over := false, false
	s.inOrder(ctx, func() {
		s.closeText()
		s.toolCall(u)
		s.mu.Lock() // to the card, so an interrupt comes either before the decision or after the card and cancels it
		defer s.mu.Unlock()
		if ctx.Err() != nil || s.exit != nil || s.interrupted {
			over = true
			return
		}
		covered = granted && s.grants.Covers(tool, input)
		if covered || !s.markPublished() {
			return
		}
		id = uuid.Must(uuid.NewV7()).String()
		wait, abort = make(chan agent.ApprovalDecision, 1), make(chan struct{})
		s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered, s.answer, s.abort = id, ctx, tool, input, options, wait, abort
		s.emit(agent.KindApprovalRequested, agent.ApprovalRequested{
			RequestID: id, CallID: callID, Tool: tool, Summary: conversation.Cut(cmp.Or(summary(tool, u), tool), 1024), Options: options,
		})
	})
	switch {
	case covered:
		return true, nil
	case over:
		return false, errInterrupted
	case wait == nil:
		return false, errors.New("the session is stopping")
	}
	select {
	case d := <-wait:
		return d.Allows(), nil
	case <-abort:
		return false, errInterrupted
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
}

var errInterrupted = errors.New("the prompt was cancelled")

// summary is what an approval card says of a call: the command, or the agent's title.
func summary(tool string, u *SessionUpdate) string {
	if tool == "Bash" {
		if c := rawCommand(u.RawInput); c != "" {
			return c
		}
	}
	return firstLine(u.Title)
}

// deniedResult ends a refused call at once: an agent may end its prompt without saying the call ended. A later
// update of the call changes nothing.
func (s *session) deniedResult(id, output string) {
	if id == "" || s.resulted[id] {
		return
	}
	s.resulted[id] = true
	if s.outputs[id] != nil {
		delete(s.outputs, id)
		s.send(runner.Output{Delta: &runner.Delta{Kind: agent.KindDeltaToolOutput, CallID: id, End: true}})
	}
	s.emit(agent.KindToolResult, agent.ToolResult{CallID: id, Status: agent.ToolDenied, Output: output})
}

// refuse refuses a permission request with the agent's reject-once option, or as cancelled when it has none: a
// reject-always could stay in the agent's own settings.
func (s *session) refuse(callID string, options []PermissionOption) *PermissionResult {
	s.mu.Lock()
	s.refused = true
	s.denied[callID] = true
	s.mu.Unlock()
	for _, o := range options {
		if o.Kind == OptionRejectOnce {
			return &PermissionResult{Outcome: PermissionOutcome{Outcome: OutcomeSelected, OptionID: o.OptionID}}
		}
	}
	return cancelled()
}

var nameRe = regexp.MustCompile(`[^A-Za-z0-9_.:\-]`)

// safeName is a call ID or tool name as the server takes it: at most 128 of letters, digits and _.:-.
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
