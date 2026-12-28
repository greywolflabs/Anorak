// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// exitGrace is how long the CLI has to exit once its turn ended and its input closed.
var exitGrace = 10 * time.Second

var errUnknownRequest = errors.New("no such approval request waits in this session")

// edits are the tools a planning turn never runs, whatever the person allowed: files don't change while planning.
var edits = map[string]bool{"Edit": true, "MultiEdit": true, "Write": true, "NotebookEdit": true}

// planTools are the file-editing tools a planning turn may use on its plan file, all naming it file_path.
var planTools = map[string]bool{"Edit": true, "MultiEdit": true, "Write": true}

// planReads are the tools a planning turn runs by the CLI's own rules; it asks the person about any other, as the
// account's permission rules or the CLI's own classifier may run a command without asking
//. A subagent's calls pass the same hook.
var planReads = map[string]bool{
	"Read": true, "Grep": true, "Glob": true, "LS": true, "NotebookRead": true, "WebSearch": true, "TodoWrite": true,
	"BashOutput": true, "Task": true, "Agent": true,
	"ToolSearch": true, // loads deferred tools' definitions, Anorak's own among them; their calls pass the hook
}

// session is one turn of the CLI. Its loop is the only goroutine that emits, so the runner gets events in the order
// the CLI wrote them; control requests reach the loop through requests, after what the CLI wrote before them.
type session struct {
	mode         agent.Phase
	memoryReview bool // a background memory review: only the runner's own tools run
	pull         bool // a pull request turn: only the runner's own tools run, as in a node turn
	modelServer  bool // the turn runs on a model server
	version      string
	proc         *runner.Process
	conn         *Conn
	out          chan runner.Output
	requests     chan func()
	loopDone     chan struct{}
	stopped      chan struct{}
	stop         sync.Once

	// the server takes one approval at a time: a request holds the slot until the person answers it, also after the
	// CLI cancelled it unless the server takes its withdrawal, since it waits for the answer all the same
	slot    chan struct{}
	state   interface{ Save(json.Value) error } // the attempt's spool
	stMu    sync.Mutex                          // guards st
	st      state                               // what the spool holds of the CLI's session
	log     *slog.Logger                        // the attempt's, nil for none
	keep    bool                                // the session may be kept for the folder's next turn
	records bool                                // the server takes the record of a turn's session, which a compaction goes in
	had     []string                            // the reference blocks a continued session already has, which its turn didn't send again
	base    float64                             // the session's running total as the attempt started
	baseBy  map[string]tokens                   // its totals by model then
	own     map[string]runner.Tool              // the runner's tools, as the CLI names them
	calls   *callIDs                            // the IDs of their calls the gate let through

	mu          sync.Mutex
	asked       string          // the approval the server waits for an answer to
	askedCtx    context.Context // its request's, which ends when the CLI gives it up
	askedReq    *CanUseTool
	offered     []agent.ApprovalDecision // the answers it takes
	answer      chan agent.ApprovalDecision
	settled     map[string]bool // approvals answered or over, which a late answer leaves alone
	grants      conversation.Grants
	never       bool                     // the task's commands group is Never
	decisions   []agent.ApprovalDecision // the lease's
	withdraws   bool                     // the server takes a runner's approval.voided
	denied      map[string]bool          // tool calls Anorak or the person refused
	interrupted bool

	// the loop's
	published    bool               // a plan revision or an approval went out, which a resumed session can't account for
	blocks       map[int]agent.Kind // stream block index → the delta kind it streams
	model        string
	contextUsed  int64     // the input of the main chain's latest request, cache included
	cache        string    // the kind of the main chain's cache writes, as cacheKind keeps it
	at           time.Time // when the main chain's latest request that said its size was answered
	unsized      bool      // the main chain's latest request didn't say its size
	requestCount int       // the main chain's requests in the turn
	lastRequest  string    // the latest one's message ID, which each of its content blocks' lines repeats
	planNumber   int
	planID       string
	planRevision string
	planPath     string // a planning turn's plan file, and what it wrote there, for an ExitPlanMode that passes no plan
	planDraft    string
	exit         *time.Timer
	context      *contextState // nil unless the lease says context_items
	sub          *subAgents
	waiting      *Result           // the main agent's result, while the turn waits for its sub-agents
	used         Usage             // the turn's results', summed
	total        float64           // the session's running total, as the last result that said one says
	totals       map[string]tokens // the session's totals by model, as the last result that said them says
}

func (s *session) Output() <-chan runner.Output { return s.out }

func (s *session) Send(ctx context.Context, text string) error { return s.conn.SendUser(ctx, text) }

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
	switch decision { // before the next request may check it, and also when the CLI gave this one up
	case agent.AllowTask:
		s.grants.Add(s.askedReq.ToolName, s.askedReq.Input)
	case agent.AllowAll:
		s.grants.AddAll()
	}
	s.asked, s.askedCtx, s.askedReq, s.offered = "", nil, nil, nil
	s.settled[requestID] = true
	s.answer <- decision // buffered, and nobody may wait for it anymore when the CLI gave the request up
	<-s.slot
	return nil
}

// givenUp settles the card of a request the CLI gave up and frees the slot, and takes the card off the person's
// screen, before the turn's end; without the server taking that, the card waits for the person as before. On the
// loop.
func (s *session) givenUp() {
	s.mu.Lock()
	if !s.withdraws || s.asked == "" || s.askedCtx.Err() == nil || s.exit != nil {
		s.mu.Unlock()
		return
	}
	id := s.asked
	s.asked, s.askedCtx, s.askedReq, s.offered = "", nil, nil, nil
	s.settled[id] = true
	<-s.slot
	s.mu.Unlock()
	s.emit(agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: id, Reason: agent.VoidGivenUp})
}

func (s *session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	s.interrupted = true
	s.mu.Unlock()
	if err := s.conn.Interrupt(ctx); err != nil {
		return err
	}
	done := make(chan struct{})
	select { // the CLI may have no turn of its own to end while the turn waits for sub-agents
	case s.requests <- func() {
		if s.waiting != nil && s.exit == nil {
			s.endTurn(s.waiting)
		}
		close(done)
	}:
		<-done
	case <-s.loopDone:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	return nil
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

// send hands the runner an output, unless the session stopped: a stopped session sends nothing more, and select
// alone would pick either case when both are ready.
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
			_ = s.proc.Stop() // the output ended without a result: nothing more can come from the CLI
		}
		_ = s.proc.Wait()
		if s.exit != nil {
			s.exit.Stop()
		}
	}()
	msgs := s.conn.Messages()
	for {
		select {
		case m, ok := <-msgs:
			if !ok {
				s.endStreams()
				return
			}
			s.handle(&m)
		case f := <-s.requests:
			for range len(msgs) { // what the CLI wrote before the request
				m, ok := <-msgs
				if !ok {
					break
				}
				s.handle(&m)
			}
			f()
		}
	}
}

// inOrder runs f on the loop, after the messages the CLI wrote before the control request that asks for it.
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

func (s *session) handle(m *Message) {
	if s.exit != nil { // the turn ended while the CLI went on, as an interrupt's while it waited for sub-agents
		return
	}
	switch m.Type {
	case TypeSystem:
		if t, err := m.TaskStarted(); err == nil {
			s.taskStarted(t)
		}
		if n, err := m.TaskNotification(); err == nil {
			s.taskEnded(n)
		}
		if c, err := m.Compacted(); err == nil && c.ParentToolUseID == "" {
			s.compacted(c)
		}
		if init, err := m.SystemInit(); err == nil {
			if init.Model != "" {
				s.model = init.Model
			}
			s.adopt(init.SessionID)
			if s.context != nil && !s.context.sent {
				s.emitContext(s.context.startItems(init))
			}
		}
	case TypeStreamEvent:
		s.stream(m)
	case TypeAssistant:
		s.assistant(m)
	case TypeUser:
		s.user(m)
	case TypeResult:
		s.result(m)
	case TypeRateLimit:
		if l := limits(m); l != nil {
			s.send(runner.Output{Limits: l})
		}
	}
}

// stream streams the main agent's texts and thinking as deltas; a subagent's stay out of the chat.
func (s *session) stream(m *Message) {
	ev, err := m.StreamEvent()
	if err != nil || ev.ParentToolUseID != "" {
		return
	}
	e := &ev.Event
	switch e.Type {
	case "message_start":
		s.endStreams()
	case "content_block_start":
		kind := map[string]agent.Kind{"text": agent.KindDeltaMessage, "thinking": agent.KindDeltaThinking}[blockType(e.ContentBlock)]
		if kind != "" {
			s.blocks[e.Index] = kind
			s.send(runner.Output{Delta: &runner.Delta{Kind: kind, Start: true}})
		}
	case "content_block_delta":
		if kind := s.blocks[e.Index]; kind != "" && e.Delta != nil && e.Delta.Text+e.Delta.Thinking != "" {
			s.send(runner.Output{Delta: &runner.Delta{Kind: kind, Text: e.Delta.Text + e.Delta.Thinking}})
		}
	case "content_block_stop":
		if kind := s.blocks[e.Index]; kind != "" {
			delete(s.blocks, e.Index)
			s.send(runner.Output{Delta: &runner.Delta{Kind: kind, End: true}})
		}
	}
}

func blockType(b *ContentBlock) string {
	if b == nil {
		return ""
	}
	return b.Type
}

// endStreams ends the texts a message left open.
func (s *session) endStreams() {
	for i, kind := range s.blocks {
		delete(s.blocks, i)
		s.send(runner.Output{Delta: &runner.Delta{Kind: kind, End: true}})
	}
}

func (s *session) assistant(m *Message) {
	a, err := m.Assistant()
	if err != nil {
		return
	}
	parent := a.ParentToolUseID
	sub := parent != ""
	for _, b := range a.Message.Content {
		switch {
		case b.Type == "text" && sub && strings.TrimSpace(b.Text) != "":
			if sa := s.subs().byCall[parent]; sa != nil {
				sa.lastText = b.Text // a background one's answer; never sent as a message
			}
		case b.Type == "text" && !sub && strings.TrimSpace(b.Text) != "":
			s.emit(agent.KindMessageAgent, agent.MessageAgent{Text: b.Text})
		case b.Type == "thinking" && !sub && strings.TrimSpace(b.Thinking) != "":
			s.emit(agent.KindAgentThinking, agent.Thinking{Text: b.Thinking})
		case b.Type == "tool_use":
			input := b.Input
			if t, own := s.own[b.Name]; own {
				input = t.JournalInput(input)
			}
			call := agent.ToolCall{CallID: safeName(b.ID), Tool: safeName(b.Name), Title: toolTitle(b.Name, input), Input: object(input)}
			if sub {
				call.Parent = safeName(parent)
			}
			if subAgentTools[b.Name] && call.Input != nil {
				call.SubAgent, call.Input = subAgentCall(call.Input)
				s.holdCall(parent, b.ID, call)
			} else {
				s.emitUnder(parent, "", agent.KindToolCall, call)
			}
			if b.Name == "Skill" && !sub && s.context != nil && s.context.sent {
				s.emitContext(s.context.skillCall(b.Input))
			}
		}
	}
	if sub || a.Message.Model == syntheticModel {
		return
	}
	if a.Message.Model != "" {
		s.model = a.Message.Model
	}
	if id := a.Message.ID; id == "" || id != s.lastRequest {
		s.lastRequest = id
		s.requestCount++
	}
	u := a.Message.Usage
	s.cache = cacheKind(s.cache, u.CacheCreation)
	used := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	if s.unsized = used <= 0; used > 0 {
		s.at = time.Now()
		if used != s.contextUsed {
			s.contextUsed = used
			s.send(runner.Output{Context: &agent.ContextWindow{UsedTokens: used}})
		}
	}
}

// tokens are what a session used of one model, or a turn of all.
type tokens struct {
	Input      int64 `json:"input,omitzero"`
	CacheWrite int64 `json:"cache_write,omitzero"`
	CacheRead  int64 `json:"cache_read,omitzero"`
	Output     int64 `json:"output,omitzero"`
}

func (t tokens) add(u tokens, sign int64) tokens {
	return tokens{Input: t.Input + sign*u.Input, CacheWrite: t.CacheWrite + sign*u.CacheWrite, CacheRead: t.CacheRead + sign*u.CacheRead, Output: t.Output + sign*u.Output}
}

func byModel(usage map[string]ModelUsage) map[string]tokens {
	by := make(map[string]tokens, len(usage))
	for name, u := range usage {
		by[name] = tokens{Input: u.InputTokens, CacheWrite: u.CacheCreationInputTokens, CacheRead: u.CacheReadInputTokens, Output: u.OutputTokens}
	}
	return by
}

// turnTokens is what a turn used: what it added to the session's totals by model, which count the requests that write
// no message, such as a compaction's. It is the turn's results' usage summed when no result said the totals, or when
// they add less than that, as after a CLI killed before it kept them, which a resume carries on from.
func turnTokens(base, totals map[string]tokens, used Usage) tokens {
	fromUsage := tokens{Input: used.InputTokens, CacheWrite: used.CacheCreationInputTokens, CacheRead: used.CacheReadInputTokens, Output: used.OutputTokens}
	if totals == nil {
		return fromUsage
	}
	var t tokens
	for _, now := range totals {
		t = t.add(now, 1)
	}
	for _, was := range base {
		t = t.add(was, -1)
	}
	if t.Input < fromUsage.Input || t.CacheWrite < fromUsage.CacheWrite || t.CacheRead < fromUsage.CacheRead || t.Output < fromUsage.Output {
		return fromUsage
	}
	return t
}

// mainWindow is the context window of the turn's main model in a result's usage by model: its own entry, the one entry
// there is, or one named after it (as with a variant's suffix); 0 when none fits, rather than a helper model's.
func mainWindow(usage map[string]ModelUsage, model string) int64 {
	if u, ok := usage[model]; ok {
		return u.ContextWindow
	}
	var found int64
	n := 0
	for name, u := range usage {
		if len(usage) == 1 || model != "" && (strings.HasPrefix(name, model) || strings.HasPrefix(model, name)) {
			found = u.ContextWindow
			n++
		}
	}
	if n != 1 {
		return 0
	}
	return found
}

// cacheKind is the kind of the cache writes so far after a request wrote c: "5m" once any was the 5-minute kind, as
// a read refreshes an entry for its own life, else "1h" once one was the 1-hour kind.
func cacheKind(kind string, c CacheCreation) string {
	switch {
	case c.Ephemeral5m > 0:
		return "5m"
	case c.Ephemeral1h > 0 && kind == "":
		return "1h"
	}
	return kind
}

// keepRequest keeps in st the main chain's latest request: when it was answered and its context, none when it didn't
// say (so the session starts new), and the session's cache kind. A turn that made none keeps the kept session's.
func (s *session) keepRequest(st *state) {
	st.Cache = shorterCache(st.Cache, s.cache)
	switch {
	case s.unsized:
		st.Context = 0
	case !s.at.IsZero():
		st.At, st.Context = s.at, s.contextUsed
	}
}

// shorterCache is the kind of the two whose writes live the shorter time, as cacheKind keeps a session's.
func shorterCache(a, b string) string {
	if a == "5m" || b == "5m" {
		return "5m"
	}
	return cmp.Or(a, b)
}

// compacted notes that the CLI compacted the session: the summary it goes on with may lack what Anorak told it, so a
// session that may be kept starts new at the folder's next turn. Kept at once, for a resume after a restart.
func (s *session) compacted(c *Compacted) {
	if s.log != nil {
		s.log.Info("the engine compacted the session", "trigger", c.Metadata.Trigger, "before", c.Metadata.Pre, "after", c.Metadata.Post)
	}
	item := agent.ContextItem{Kind: agent.ContextCompaction, Trigger: c.Metadata.Trigger, BeforeTokens: c.Metadata.Pre, AfterTokens: c.Metadata.Post}
	if !item.Valid() {
		item.Trigger = "" // a word the server wouldn't take is left out
	}
	if s.records && item.Valid() { // whatever the switch: it explains the context figure's drop
		s.emit(agent.KindContextLoaded, agent.ContextLoaded{Items: []agent.ContextItem{item}})
	}
	if !s.keep {
		return
	}
	s.stMu.Lock()
	s.st.Compacted = true // also when this save fails, so the turn's end keeps it
	s.stMu.Unlock()
	if err := s.saveState(nil); err != nil && s.log != nil {
		s.log.Warn("keep that the session compacted", "err", err)
	}
}

// KeptBlocks are the reference blocks a continued session has as they are, which its turn didn't give again.
func (s *session) KeptBlocks() []string { return s.had }

// syntheticModel names the messages the CLI writes itself, which report no request.
const syntheticModel = "<synthetic>"

func (s *session) user(m *Message) {
	u, err := m.User()
	if err != nil {
		return
	}
	blocks, err := u.Blocks()
	if err != nil {
		return
	}
	use := agentResult(u.ToolUseResult)
	results := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		}
	}
	if results != 1 { // the CLI's account is of a message's one result
		use = nil
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		status := agent.ToolOK
		s.mu.Lock()
		denied := s.denied[b.ToolUseID]
		s.mu.Unlock()
		switch {
		case denied:
			status = agent.ToolDenied
		case b.IsError:
			status = agent.ToolError
		}
		if !s.subAgentEnd(u.ParentToolUseID, &b, status, use) {
			s.emitUnder(u.ParentToolUseID, "", agent.KindToolResult, agent.ToolResult{CallID: safeName(b.ToolUseID), Status: status, Output: resultText(b.Content)})
		}
		for _, t := range s.own {
			if t.Asks {
				t.Ended(b.ToolUseID) // an allowed call the CLI dropped approves nothing more
				break
			}
		}
	}
}

func (s *session) result(m *Message) {
	r, err := m.Result()
	if err != nil {
		return
	}
	s.givenUp() // the cancel came before the result
	s.used.InputTokens += r.Usage.InputTokens
	s.used.OutputTokens += r.Usage.OutputTokens
	s.used.CacheReadInputTokens += r.Usage.CacheReadInputTokens
	s.used.CacheCreationInputTokens += r.Usage.CacheCreationInputTokens
	s.total = max(s.total, r.TotalCostUSD) // the session's running total, unlike usage: a result without one leaves it
	if len(r.ModelUsage) > 0 {
		s.totals = byModel(r.ModelUsage)
	}
	s.mu.Lock()
	interrupted, unanswered := s.interrupted, s.asked != ""
	s.mu.Unlock()
	if !interrupted && !unanswered && !r.IsError && s.runningSubAgents() > 0 {
		s.waiting = r // the CLI passes each sub-agent's answer on in a turn of its own, which is this turn's
		return
	}
	s.endTurn(r)
}

// endTurn ends the turn with its last result, on the loop.
func (s *session) endTurn(r *Result) {
	s.waiting = nil
	s.flushSubAgents()
	s.mu.Lock()
	interrupted, unanswered := s.interrupted, s.asked != ""
	s.mu.Unlock()
	switch {
	case unanswered:
		// the server waits for the person and takes no completion now; a failure voids the approval
		s.emit(agent.KindTurnFailed, agent.TurnFailed{Reason: "approval_unanswered", Retryable: true})
	case r.IsError && !interrupted:
		reason, retryable := failure(r, s.modelServer)
		failed := agent.TurnFailed{Reason: reason, Retryable: retryable}
		if s.contextUsed > 0 {
			failed.ContextWindow = &agent.ContextWindow{UsedTokens: s.contextUsed, WindowTokens: mainWindow(r.ModelUsage, s.model)}
		}
		s.emit(agent.KindTurnFailed, failed)
	default:
		model := s.model
		for name := range r.ModelUsage {
			model = cmp.Or(model, name)
		}
		used := turnTokens(s.baseBy, s.totals, s.used)
		usage := &agent.Usage{InputTokens: used.Input + used.CacheWrite, OutputTokens: used.Output, CacheReadTokens: used.CacheRead}
		if cost := s.total - s.base; cost > 0 { // none when the CLI carried on from less than the session had
			usage.CostUSD = &cost
		}
		if s.log != nil { // the journal's input adds the cache's writes, which a kept session's trial reads apart
			attrs := []any{"input", used.Input, "cache_write", used.CacheWrite, "cache_read", used.CacheRead, "output", used.Output, "requests", s.requestCount, "session_cost", s.total}
			if s.cache != "" {
				attrs = append(attrs, "cache", s.cache)
			}
			s.log.Info("the turn's tokens", attrs...)
		}
		if s.keep {
			if err := s.saveState(func(st *state) {
				st.Cost, st.Ended = s.total, true
				if s.totals != nil {
					st.Tokens = s.totals
				}
				s.keepRequest(st)
			}); err != nil && s.log != nil {
				s.log.Warn("keep the session's running cost; the folder's next turn starts a new session", "err", err)
			}
		}
		claims := &agent.RunnerClaims{ModelReported: model, EngineVersion: s.version, Usage: usage}
		if s.contextUsed > 0 {
			claims.ContextWindow = &agent.ContextWindow{UsedTokens: s.contextUsed, WindowTokens: mainWindow(r.ModelUsage, model)}
			s.send(runner.Output{Context: claims.ContextWindow})
		}
		s.emit(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: s.planRevision, Claims: claims})
	}
	// the turn is over: the CLI exits once its input closes, or is stopped
	_ = s.conn.Close()
	s.exit = time.AfterFunc(exitGrace, func() { _ = s.proc.Stop() })
}

// failure is why a turn failed, and whether trying it again may help. On a model server, an API error with no HTTP
// status is the server not answering: refused, not found, reset or timed out.
func failure(r *Result, modelServer bool) (string, bool) {
	text := strings.ToLower(r.Result + " " + strings.Join(r.Errors, " "))
	switch {
	case modelServer && r.TerminalReason == "api_error" && r.APIErrorStatus == 0:
		return agent.FailModelServerUnreachable, true
	case r.APIErrorStatus == 401 || r.APIErrorStatus == 403 || strings.Contains(text, "/login") ||
		strings.Contains(text, "not logged in") || strings.Contains(text, "invalid api key"):
		return "login_required", false
	case r.APIErrorStatus == 429 || strings.Contains(text, "rate limit") || strings.Contains(text, "usage limit"):
		return "rate_limited", true
	case r.Subtype == "error_max_turns":
		return "max_turns", false
	}
	return "engine_error", true
}

// planFile is the file a file-editing call writes when it is a Markdown file right in the CLI's plans folder, beside
// its projects folder in its config directory, where its plan mode keeps the plan; the folder mustn't be in the
// repository. Otherwise it is empty.
func planFile(in *HookInput) string {
	var f struct {
		Path string `json:"file_path"`
	}
	if json.Unmarshal(in.ToolInput, &f) != nil || !filepath.IsAbs(f.Path) || filepath.Ext(f.Path) != ".md" || !filepath.IsAbs(in.TranscriptPath) || !filepath.IsAbs(in.Cwd) {
		return ""
	}
	projects := filepath.Dir(filepath.Dir(in.TranscriptPath)) // <config>/projects/<project>/<session>.jsonl
	plans := filepath.Join(filepath.Dir(projects), "plans")
	if rel, err := filepath.Rel(filepath.Clean(in.Cwd), plans); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	path := filepath.Clean(f.Path)
	if filepath.Base(projects) != "projects" || filepath.Dir(path) != plans {
		return ""
	}
	return path
}

// draftPlan follows what a planning turn writes to its plan file, on the loop: a Write starts the draft, of that file
// only, and an edit applies to it only when the CLI would take it.
func (s *session) draftPlan(path string, in *HookInput) {
	type edit struct {
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	var e struct {
		Content    *string `json:"content"`
		OldString  string  `json:"old_string"`
		NewString  string  `json:"new_string"`
		ReplaceAll bool    `json:"replace_all"`
		Edits      []edit  `json:"edits"`
	}
	if json.Unmarshal(in.ToolInput, &e) != nil {
		return
	}
	if in.ToolName == "Write" {
		if e.Content != nil { // the CLI refuses a Write without one
			s.planPath, s.planDraft = path, *e.Content
		}
		return
	}
	changes := e.Edits
	if in.ToolName == "Edit" {
		changes = []edit{{e.OldString, e.NewString, e.ReplaceAll}}
	}
	if path != s.planPath || len(changes) == 0 {
		return
	}
	draft := s.planDraft
	for _, x := range changes {
		n := strings.Count(draft, x.OldString)
		if x.OldString == "" || n == 0 || n > 1 && !x.ReplaceAll {
			return // the CLI refuses the whole call
		}
		draft = strings.ReplaceAll(draft, x.OldString, x.NewString)
	}
	s.planDraft = draft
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

// markPublished keeps in the spool, before a plan revision or an approval goes out, that a resumed session couldn't
// account for it: the CLI would not know the revision's number or the approval's ID after a restart. When it can't,
// nothing goes out and the session stops, which fails the turn, so a restart never resumes past what was sent. On the
// loop.
func (s *session) markPublished() bool {
	if s.published {
		return true
	}
	if err := s.saveState(func(st *state) { st.Published = true }); err != nil {
		_ = s.Stop()
		return false
	}
	s.published = true
	return true
}

// saveState keeps the session's state in the attempt's spool, after change when one is given.
func (s *session) saveState(change func(*state)) error {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	st := s.st
	if change != nil {
		change(&st)
	}
	raw, err := json.Marshal(st)
	if err == nil {
		err = s.state.Save(raw)
	}
	if err == nil {
		s.st = st
	}
	return err
}

// adopt keeps the session ID the CLI says it runs when it isn't the one it was started with, as a resume that forked
// the session: the next turn must not continue one that lacks this turn. On the loop.
func (s *session) adopt(id string) {
	s.stMu.Lock()
	same := id == s.st.SessionID
	s.stMu.Unlock()
	if _, err := uuid.Parse(id); same || err != nil {
		return
	}
	if s.saveState(func(st *state) { st.SessionID = id }) != nil {
		_ = s.Stop()
	}
}

func (s *session) deny(callID string) {
	s.mu.Lock()
	s.denied[callID] = true
	s.mu.Unlock()
}

func (s *session) covered(tool string, input json.Value) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return conversation.Covered(s.grants, s.own, tool, input)
}

// hook is the PreToolUse gate, which every tool call passes before the CLI's own permission rules: a planning turn
// never uses the file-editing tools whatever the account's settings allow, and asks about anything but its reading
// tools; a grant for the task runs without asking. The rest is the CLI's.
func (s *session) hook(ctx context.Context, cb *HookCallback) (*HookOutput, error) {
	if cb.CallbackID == contextHookID && cb.Input.HookEventName == "InstructionsLoaded" {
		return &HookOutput{}, s.inOrder(ctx, func() {
			if s.context != nil && s.exit == nil {
				s.context.cwd = cmp.Or(s.context.cwd, cb.Input.Cwd)
			}
			if s.context != nil && s.exit == nil && !s.context.hostFile(cb.Input.FilePath) {
				s.emitContext(valid([]agent.ContextItem{s.context.instructions(cb.Input.FilePath, cb.Input.MemoryType, cb.Input.LoadReason)}))
			}
		})
	}
	if cb.CallbackID != hookID || cb.Input.HookEventName != "PreToolUse" {
		return &HookOutput{}, nil
	}
	var out *HookOutput
	err := s.inOrder(ctx, func() {
		if ctx.Err() != nil || s.exit != nil { // the CLI gave it up, or the turn ended, while it waited for the loop
			out = PreToolUse(Deny, "The turn is over.")
			return
		}
		out = s.gate(&cb.Input)
	})
	return out, err
}

const (
	reviewRefusal     = "This review only keeps the memory: use the memory tool, nothing else."
	nodeRefusal       = "This is a pipeline node: it changes nothing. Read with read_file, list_files and search_files, then give your outputs with submit_outputs."
	pullRefusal       = "This is a pull request review: it changes nothing and runs nothing. Read with read_diff, read_file, list_files and search_files, then give your answer once."
	reviewTurnRefusal = "This is a review turn: it changes nothing. Read with Read, Grep, Glob and read-only commands, then give your review with submit_review."
)

var neverRefusal = conversation.NeverRefusal("Read with Read, Grep and Glob, and tell the person what you'd run or change.")

// reviewTools are a review turn's CLI tools; plan mode asks before a Bash command that isn't read-only, which it refuses.
var reviewTools = map[string]bool{"Read": true, "Grep": true, "Glob": true, "Bash": true}

func (s *session) gate(in *HookInput) *HookOutput {
	own, isOwn := s.own[in.ToolName]
	if isOwn {
		s.calls.push(in.ToolName, in.ToolInput, in.ToolUseID)
	}
	switch {
	case own.Asks:
		return PreToolUse(Ask, "The driver approves each change Anorak makes.")
	case isOwn:
		return PreToolUse(Allow, "Anorak answers this lookup itself.")
	case s.memoryReview:
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, reviewRefusal)
	case s.pull:
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, pullRefusal)
	case s.mode == agent.PhaseNode:
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, nodeRefusal)
	case s.mode == agent.PhaseReview && reviewTools[in.ToolName]:
		return &HookOutput{} // plan mode's rules, never the person's grants
	case s.mode != agent.PhasePlan && s.mode != agent.PhaseBuild:
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, reviewTurnRefusal)
	case in.ToolName == "AskUserQuestion":
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, "Anorak can't show questions yet: ask in your reply instead, and end your turn.")
	case s.mode == agent.PhasePlan && in.ToolName == "ExitPlanMode":
		var p struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(in.ToolInput, &p)
		s.deny(in.ToolUseID)
		p.Plan = cmp.Or(strings.TrimSpace(p.Plan), strings.TrimSpace(s.planDraft))
		if p.Plan == "" {
			return PreToolUse(Deny, "Anorak got no plan: call ExitPlanMode again with the whole plan as plan.")
		}
		s.revisePlan(p.Plan)
		return PreToolUse(Deny, "Your plan is saved in Anorak, where the person approves it. Don't call ExitPlanMode again: end your turn with a short summary.")
	case s.mode == agent.PhasePlan && planTools[in.ToolName] && planFile(in) != "":
		s.draftPlan(planFile(in), in)
		return PreToolUse(Allow, "Your plan file is outside the repository.")
	case s.mode == agent.PhasePlan && edits[in.ToolName]:
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, "This is a planning turn: files don't change. Propose a plan with ExitPlanMode for the person to build, or answer in your reply.")
	case s.never && !planReads[in.ToolName] && !strings.HasPrefix(in.ToolName, "mcp__"): // before the account's own rules; its MCP servers keep them
		s.deny(in.ToolUseID)
		return PreToolUse(Deny, neverRefusal)
	case s.covered(in.ToolName, in.ToolInput):
		return PreToolUse(Allow, "The person allowed this for the task.")
	case s.mode == agent.PhasePlan && !planReads[in.ToolName]:
		return PreToolUse(Ask, "A planning turn asks the person before running this.")
	}
	return &HookOutput{} // the CLI's own permission rules decide
}

// canUseTool asks the person about a tool call the CLI's rules didn't allow, and waits for their answer.
func (s *session) canUseTool(ctx context.Context, req *CanUseTool) (*PermissionResult, error) {
	own, isOwn := s.own[req.ToolName]
	switch {
	case own.Asks: // offered in build turns only
		allowed, err := own.Ask(ctx, req.ToolUseID, req.Input, func(a runner.Asked) (string, bool, error) {
			return s.request(ctx, req, a, agent.ToolOptions(req.ToolName))
		})
		if err != nil || !allowed {
			s.deny(req.ToolUseID)
			msg := "The person denied this."
			if err != nil {
				msg = err.Error()
			}
			return &PermissionResult{Behavior: Deny, Message: msg}, nil
		}
		return &PermissionResult{Behavior: Allow}, nil
	case isOwn: // a planning turn's CLI asks about MCP tools even after the hook allowed them
		return &PermissionResult{Behavior: Allow}, nil
	case s.memoryReview:
		return &PermissionResult{Behavior: Deny, Message: reviewRefusal}, nil
	case s.pull:
		return &PermissionResult{Behavior: Deny, Message: pullRefusal}, nil
	case s.mode == agent.PhaseNode:
		return &PermissionResult{Behavior: Deny, Message: nodeRefusal}, nil
	case s.mode != agent.PhasePlan && s.mode != agent.PhaseBuild:
		return &PermissionResult{Behavior: Deny, Message: reviewTurnRefusal}, nil
	case s.never:
		s.deny(req.ToolUseID)
		return &PermissionResult{Behavior: Deny, Message: neverRefusal}, nil
	}
	_, allowed, err := s.request(ctx, req, runner.Asked{Summary: cmp.Or(req.Description, toolTitle(req.ToolName, req.Input))}, agent.Offered(s.decisions))
	if err != nil {
		return nil, err
	}
	if !allowed {
		return &PermissionResult{Behavior: Deny, Message: "The person denied this."}, nil
	}
	return &PermissionResult{Behavior: Allow}, nil
}

// request asks the person about a call, once the server takes another approval, and waits for their answer; a grant
// that covers it answers for them. A denied call is reported as denied. It answers the approval's request_id.
func (s *session) request(ctx context.Context, req *CanUseTool, a runner.Asked, options []agent.ApprovalDecision) (string, bool, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return "", false, context.Cause(ctx)
	}
	var id string
	var wait chan agent.ApprovalDecision
	unsaved, over, asks := false, false, false
	err := s.inOrder(ctx, func() {
		if ctx.Err() != nil || s.exit != nil { // the CLI gave it up, or the turn ended, while it waited for the loop
			over = true
			return
		}
		if s.covered(req.ToolName, req.Input) {
			asks = s.own[req.ToolName].Asks // never: no grant covers a tool that asks
			return
		}
		if !s.markPublished() {
			unsaved = true
			return
		}
		id = uuid.Must(uuid.NewV7()).String()
		wait = make(chan agent.ApprovalDecision, 1)
		s.mu.Lock()
		s.asked, s.askedCtx, s.askedReq, s.offered, s.answer = id, ctx, req, options, wait
		s.mu.Unlock()
		s.release(req.ToolUseID) // a sub-agent's call goes out before what asks about it
		s.emit(agent.KindApprovalRequested, agent.ApprovalRequested{
			RequestID: id, CallID: safeName(req.ToolUseID), Tool: safeName(req.ToolName), Summary: conversation.Cut(a.Summary, 1024), Parent: s.parentOf(req.AgentID),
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
		s.deny(req.ToolUseID)
		return id, false, nil
	case <-ctx.Done():
		select { // so the next request needn't wait for an answer to this one
		case s.requests <- s.givenUp:
		case <-s.loopDone:
		}
		return id, false, context.Cause(ctx)
	}
}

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

// toolTitle is a short line saying what a tool call does, from its input.
func toolTitle(tool string, input json.Value) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	for _, k := range []string{"description", "file_path", "notebook_path", "path", "pattern", "url", "query", "command", "prompt"} {
		if v, ok := in[k].(string); ok && strings.TrimSpace(v) != "" {
			line, _, _ := strings.Cut(strings.TrimSpace(v), "\n")
			return conversation.Cut(line, 200)
		}
	}
	return tool
}

// resultText is a tool result's content as text: a string, or its blocks' texts.
func resultText(content json.Value) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []ContentBlock
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		} else {
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return strings.Join(parts, "\n")
}
