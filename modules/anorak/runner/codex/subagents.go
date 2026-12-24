// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

var (
	// holdFor is how long what a thread sends waits for the item that says who started it.
	holdFor = 5 * time.Second
	// askTimeout bounds what the session asks Codex about a sub-agent's thread, and its interrupts.
	askTimeout = 2 * time.Second
	// settleGrace is how long a turn whose agents all stopped waits for a sub-agent's missing end.
	settleGrace = 30 * time.Second
)

const (
	maxStrays     = 16 // threads nobody announced
	maxStrayNotes = 64 // notifications held of each
)

// subThread is a sub-agent's thread (docs/anorak/agents.md, "Sub-agents"): one that an item on the session's own thread,
// or on another sub-agent's, says was started. The loop's alone, but for placed, open and turnID, which it changes
// under mu.
type subThread struct {
	id   string
	from *subThread // the one that started it, nil for the main agent
	old  bool       // through Codex 0.152.1: its turn's end is its own

	spawn    *Item // the item that started it, once its place in the journal came
	read     bool  // Codex answered, or didn't in time, who it is
	nickname string
	role     string
	placed   bool     // its call went out
	held     []func() // what is about it, in order, until then

	call      string // the tool.call its events are under
	parent    string // the one that call is under
	turnID    string
	open      bool // a turn of it runs
	ran       bool
	status    string // its latest turn's
	failure   string
	final     string // its latest final answer
	said      string // its latest message
	waited    string // its answer as a wait told it
	tokens    int64
	durations int64
	ended     bool // Codex said it ended
	answered  bool // its result went out, or never will
}

func (t *subThread) answer() string { return cmp.Or(t.final, t.waited, t.said) }

// key is an item's in the session's maps: items of two threads may share an ID.
func (t *subThread) key(itemID string) string {
	if t == nil {
		return itemID
	}
	return t.id + "/" + itemID
}

// under is the call a thread's events are under, none for the main agent's.
func (t *subThread) under() string {
	if t == nil {
		return ""
	}
	return t.call
}

// stray is what a thread nobody announced sent.
type stray struct {
	since time.Time
	held  []Notification
}

// subThreads are the session's sub-agents.
type subThreads struct {
	byID    map[string]*subThread // changed under mu
	order   []*subThread
	changed chan struct{}     // closed when a thread is announced or placed, under mu
	strays  map[string]*stray // the loop's
	spawns  map[string]Item   // spawnAgent calls that haven't said their thread
	waiting *Turn             // the main agent's turn, over while sub-agents still run
	grace   *time.Timer
}

func newSubThreads() subThreads {
	return subThreads{byID: map[string]*subThread{}, changed: make(chan struct{}), strays: map[string]*stray{}, spawns: map[string]Item{}}
}

// followsSubs reports whether the session follows sub-agents: a one-shot call and a memory review follow none.
func (s *session) followsSubs() bool { return s.oneShot == 0 && !s.memoryReview }

func (s *session) subsChanged() {
	close(s.subs.changed)
	s.subs.changed = make(chan struct{})
}

// post runs f on the loop, unless it ended.
func (s *session) post(f func()) {
	select {
	case s.requests <- f:
	case <-s.loopDone:
	}
}

// ask calls the server and waits at most askTimeout, or until ctx ends. The call itself has no deadline, which could cut
// a line short and end the connection.
func (s *session) ask(ctx context.Context, method string, params, result any) error {
	done := make(chan error, 1)
	go func() { done <- s.conn.Call(context.WithoutCancel(ctx), method, params, result) }()
	select {
	case err := <-done:
		return err
	case <-time.After(askTimeout):
		return context.DeadlineExceeded
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// heldMethods are the notifications of a sub-agent's thread that wait until its call is out.
var heldMethods = []string{NotifyTurnStarted, NotifyTurnCompleted, NotifyItemStarted, NotifyItemCompleted, NotifyTokenUsage}

// handleOther takes a notification about a thread that isn't the session's own.
func (s *session) handleOther(id string, n *Notification) {
	if id == "" || !s.followsSubs() {
		return
	}
	t := s.subs.byID[id]
	switch {
	case t != nil && t.placed:
		s.handleSub(t, n)
	case !slices.Contains(heldMethods, n.Method):
	case t != nil:
		s.hold(t, n)
	default:
		s.holdStray(id, n)
	}
}

// hold keeps what a sub-agent's thread sent until its call is out.
func (s *session) hold(t *subThread, n *Notification) {
	note := *n
	t.held = append(t.held, func() { s.handleSub(t, &note) })
	s.registerFrom(t, n)
}

// about runs f, which is about a sub-agent, after what its thread sent before it.
func (s *session) about(t *subThread, f func()) {
	if t.placed {
		f()
	} else {
		t.held = append(t.held, f)
	}
}

// holdStray keeps a little of what a thread sends before the item that announces it. A thread's own word proves nothing.
func (s *session) holdStray(id string, n *Notification) {
	now := s.now()
	for other, st := range s.subs.strays {
		if now.Sub(st.since) > holdFor {
			delete(s.subs.strays, other)
		}
	}
	st := s.subs.strays[id]
	if st == nil {
		if len(s.subs.strays) >= maxStrays {
			return
		}
		st = &stray{since: now}
		s.subs.strays[id] = st
	}
	if len(st.held) < maxStrayNotes {
		st.held = append(st.held, *n)
	}
}

// spawned is the thread an item says was started, and whether that is how Codex through 0.152.1 says it.
func spawned(it *Item) (id string, old bool) {
	switch {
	case it.Type == "subAgentActivity" && it.Kind == "started":
		return it.AgentThreadID, false
	case it.Type == "collabAgentToolCall" && it.Tool == "spawnAgent" && len(it.ReceiverThreadIDs) > 0:
		return it.ReceiverThreadIDs[0], true
	}
	return "", false
}

// registerFrom registers the sub-agent a held item starts, so its own events and requests aren't a stray's meanwhile.
func (s *session) registerFrom(from *subThread, n *Notification) {
	if n.Method != NotifyItemStarted && n.Method != NotifyItemCompleted {
		return
	}
	var it ItemNotification
	if json.Unmarshal(n.Params, &it) == nil {
		s.register(from, &it.Item)
	}
}

// register follows the thread an item on the thread from says was started, and answers it; nil when the item starts none.
func (s *session) register(from *subThread, it *Item) *subThread {
	id, old := spawned(it)
	if id == "" || id == s.thread() {
		return nil
	}
	if t := s.subs.byID[id]; t != nil {
		return t
	}
	t, st := &subThread{id: id, from: from, old: old}, s.subs.strays[id]
	delete(s.subs.strays, id)
	s.mu.Lock()
	s.subs.byID[id] = t
	s.subs.order = append(s.subs.order, t)
	s.subsChanged()
	s.mu.Unlock()
	go func() {
		var r ThreadReadResult
		err := s.ask(context.Background(), MethodThreadRead, &ThreadReadParams{ThreadID: id}, &r)
		s.post(func() {
			if err == nil {
				t.nickname, t.role = r.Thread.AgentNickname, r.Thread.AgentRole
			}
			t.read = true
			s.place(t)
			s.settle()
		})
	}()
	if st != nil && s.now().Sub(st.since) <= holdFor {
		for i := range st.held {
			s.hold(t, &st.held[i])
		}
	}
	return t
}

// agentItem takes an item about sub-agents on a followed thread, in the journal's order.
func (s *session) agentItem(from *subThread, it *Item, completed bool) {
	if !s.followsSubs() {
		return
	}
	switch {
	case it.Type == "subAgentActivity" && it.Kind == "completed":
		if t := s.subs.byID[it.AgentThreadID]; t != nil {
			s.about(t, func() {
				t.ended = true
				s.finish(t)
			})
		}
	case it.Type == "collabAgentToolCall" && it.Tool == "wait":
		for id, st := range it.AgentsStates {
			if t := s.subs.byID[id]; t != nil && st.Status == "completed" && st.Message != "" {
				s.about(t, func() {
					t.waited = st.Message
					s.finish(t)
				})
			}
		}
	case it.Type == "subAgentActivity" && it.Kind == "started", it.Type == "collabAgentToolCall" && it.Tool == "spawnAgent":
		key := from.key(it.ID)
		if first, ok := s.subs.spawns[key]; ok { // the end may leave out what the start said
			it.Prompt, it.Model, it.ReasoningEffort = cmp.Or(it.Prompt, first.Prompt), cmp.Or(it.Model, first.Model), cmp.Or(it.ReasoningEffort, first.ReasoningEffort)
		}
		if t := s.register(from, it); t != nil {
			delete(s.subs.spawns, key)
			if t.from == from && t.spawn == nil {
				t.spawn = it
				s.place(t)
			}
			return
		}
		if it.Type != "collabAgentToolCall" {
			return
		}
		if !completed {
			s.subs.spawns[key] = *it
			return
		}
		delete(s.subs.spawns, key) // it started nobody
		call := s.callID(from, it.ID)
		s.emitSub(call, from.under(), it, "", "")
		if !s.stopping() {
			s.emit(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolError, Output: "Codex couldn't start this sub-agent."})
		}
	}
}

// emitSub sends the tool.call that is a sub-agent.
func (s *session) emitSub(call, parent string, it *Item, nickname, role string) {
	name := ""
	if last := path.Base(it.AgentPath); last != "." && last != "/" {
		name = strings.ReplaceAll(last, "_", " ")
	}
	sub := &agent.SubAgentCall{Name: cmp.Or(name, nickname), Type: role, Model: it.Model, Effort: it.ReasoningEffort, Background: true}
	sub.Fit(it.Prompt)
	input := json.Value(`{}`) // from 0.153.0 on Codex doesn't say what it asked
	if it.Prompt != "" {
		input = must(json.Marshal(map[string]string{"prompt": it.Prompt}))
	}
	s.emit(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "Agent", Title: cmp.Or(sub.Name, "Sub-agent"), Input: input, Parent: parent, SubAgent: sub})
}

// place sends a sub-agent's call, once its place in the journal came and Codex said who it is, then what its thread sent.
func (s *session) place(t *subThread) {
	if t.spawn == nil || !t.read || t.placed || s.exit != nil {
		return
	}
	t.call, t.parent = s.callID(t.from, t.spawn.ID), t.from.under()
	s.emitSub(t.call, t.parent, t.spawn, t.nickname, t.role)
	s.mu.Lock()
	t.placed = true
	s.subsChanged()
	s.mu.Unlock()
	held := t.held
	t.held = nil
	for _, f := range held {
		f()
	}
}

// handleSub takes a notification about a sub-agent's thread. What it says of its own turn, settings, plan, usage and
// messages never reaches the session's.
func (s *session) handleSub(t *subThread, n *Notification) {
	if slices.Contains(streamProgress, n.Method) {
		s.downSince = time.Time{}
	}
	switch n.Method {
	case NotifyTurnStarted:
		var turn TurnNotification
		if json.Unmarshal(n.Params, &turn) == nil {
			s.subStarted(t, turn.Turn.ID)
		}
	case NotifyTurnCompleted:
		var turn TurnNotification
		if json.Unmarshal(n.Params, &turn) == nil {
			s.subStopped(t, &turn.Turn)
		}
	case NotifyItemStarted, NotifyItemCompleted:
		var it ItemNotification
		if json.Unmarshal(n.Params, &it) != nil {
			return
		}
		s.agentItem(t, &it.Item, n.Method == NotifyItemCompleted)
		if n.Method == NotifyItemStarted {
			s.started(t, &it.Item)
		} else {
			s.completed(t, &it.Item)
		}
	case NotifyCommandOutput:
		s.delta(t, n.Params, agent.KindDeltaToolOutput, true)
	case NotifyTokenUsage:
		var u TokenUsageNotification
		if json.Unmarshal(n.Params, &u) == nil {
			l := u.TokenUsage.Last
			t.tokens += cmp.Or(l.TotalTokens, l.InputTokens+l.OutputTokens)
		}
	case NotifyRequestResolved:
		s.givenUp()
	case NotifyError: // the main agent may only be waiting for it
		s.modelServerError(n.Params)
	}
}

func (s *session) subStarted(t *subThread, turnID string) {
	if t.answered { // it was sent more after it answered: another run, whose answer is its own
		t.final, t.said, t.waited, t.tokens, t.durations, t.ended, t.answered = "", "", "", 0, 0, false, false
		again := *t.spawn
		again.Prompt = ""
		t.call = s.callID(t, turnID)
		s.emitSub(t.call, t.parent, &again, cmp.Or(t.nickname, agent.CleanLine(t.spawn.Prompt)), t.role)
	}
	t.ran, t.status, t.failure = true, "", ""
	s.mu.Lock()
	t.turnID, t.open = turnID, true
	stopping := s.interrupted
	s.mu.Unlock()
	if stopping { // it began after the person's Stop
		go func() {
			_ = s.ask(context.Background(), MethodTurnInterrupt, &TurnInterruptParams{ThreadID: t.id, TurnID: turnID}, nil)
		}()
	}
}

func (s *session) subStopped(t *subThread, turn *Turn) {
	if t.open && turn.ID != t.turnID || t.answered {
		return
	}
	t.ran, t.status = true, turn.Status
	if turn.Error != nil {
		t.failure = turn.Error.Message
	}
	t.durations += turn.DurationMS
	s.mu.Lock()
	t.open = false
	s.mu.Unlock()
	s.endStreams(t.key(""))
	s.voidSub(t)
	s.finish(t)
}

// finish sends a sub-agent's result once its end is known: a turn that failed; else, from Codex 0.153.0 on, both the end
// of its turn and Codex's word that it ended, which come in either order, and before that a turn that completed.
func (s *session) finish(t *subThread) {
	switch {
	case !t.placed || t.answered || t.open || !t.ran:
	case t.status == TurnFailed, t.ended, t.old && t.status == TurnCompleted && t.answer() != "":
		s.answerSub(t)
	}
}

func (s *session) answerSub(t *subThread) {
	t.answered = true
	r := agent.ToolResult{CallID: t.call, Status: agent.ToolOK, Output: t.answer()}
	if t.status == TurnFailed || t.status == TurnInterrupted {
		r.Status, r.Output = agent.ToolError, cmp.Or(t.failure, r.Output)
		if s.stopping() { // cut off by Stop: it stays unanswered
			return
		}
		r.Output = cmp.Or(r.Output, "Codex ended this sub-agent before it answered.")
	}
	r.SubAgent = &agent.SubAgentResult{Model: t.spawn.Model, Tokens: t.tokens, DurationMS: t.durations}
	r.SubAgent.Fit()
	s.emit(agent.KindToolResult, r)
}

func (s *session) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.interrupted
}

// subsLeft reports whether a sub-agent still works, and else whether one's end is still to come. An interrupted one waits
// for more input, which nobody sends once the main agent's turn is over.
func (s *session) subsLeft() (working, ending bool) {
	for _, t := range s.subs.order {
		switch {
		case !t.placed || t.open:
			return true, false
		case !t.answered && t.status != TurnInterrupted:
			ending = true
		}
	}
	return false, ending
}

// settle ends the turn whose main agent is done, once its sub-agents are too.
func (s *session) settle() {
	if s.subs.waiting == nil || s.exit != nil {
		return
	}
	working, ending := s.subsLeft()
	if ending {
		if s.subs.grace == nil {
			var grace *time.Timer
			grace = time.AfterFunc(settleGrace, func() {
				s.post(func() {
					if s.subs.grace == grace && s.subs.waiting != nil && s.exit == nil {
						s.end(s.subs.waiting)
					}
				})
			})
			s.subs.grace = grace
		}
		return
	}
	s.stopGrace()
	if !working {
		s.end(s.subs.waiting)
	}
}

func (s *session) stopGrace() {
	if s.subs.grace != nil {
		s.subs.grace.Stop()
		s.subs.grace = nil
	}
}

// answerLeft sends, at the turn's end, the results of sub-agents whose turn completed but whose end Codex never told.
func (s *session) answerLeft() {
	for _, t := range s.subs.order {
		if t.placed && !t.answered && !t.open && (t.ended || t.status == TurnCompleted) {
			s.answerSub(t)
		}
	}
}

// voidSub takes a sub-agent's waiting approval back when its turn, or with nil the whole turn, ended without Codex
// resolving it, on the loop. Without the server taking that, the card waits for the person as before.
func (s *session) voidSub(t *subThread) {
	s.mu.Lock()
	if !s.withdraws || s.asked == "" || s.askedSub == nil || t != nil && s.askedSub != t {
		s.mu.Unlock()
		return
	}
	id, answer := s.asked, s.answer
	s.clearAsked()
	s.settled[id] = true
	<-s.slot
	s.mu.Unlock()
	answer <- agent.Deny // buffered: whoever waits for it stops
	s.emit(agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: id, Reason: agent.VoidGivenUp})
}

// followed answers the sub-agent's thread a request is from, once its call is out. One nobody announces within holdFor
// isn't the session's.
func (s *session) followed(ctx context.Context, id string) (*subThread, bool) {
	if id == "" || !s.followsSubs() {
		return nil, false
	}
	deadline := time.NewTimer(holdFor)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		t, changed := s.subs.byID[id], s.subs.changed
		placed := t != nil && t.placed
		s.mu.Unlock()
		if placed {
			return t, true
		}
		var over <-chan time.Time
		if t == nil {
			over = deadline.C
		}
		select {
		case <-changed:
		case <-over:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

// interruptSubs stops the turns of the sub-agents, which Codex leaves running when the main agent's stops.
func (s *session) interruptSubs(ctx context.Context) {
	s.mu.Lock()
	var open []TurnInterruptParams
	for _, t := range s.subs.byID {
		if t.open {
			open = append(open, TurnInterruptParams{ThreadID: t.id, TurnID: t.turnID})
		}
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range open {
		wg.Go(func() { _ = s.ask(ctx, MethodTurnInterrupt, &p, nil) })
	}
	wg.Wait()
}

// callID is an item's ID in the journal, its own unless another call of the turn has it. On the loop.
func (s *session) callID(t *subThread, itemID string) string {
	key := t.key(itemID)
	if id, ok := s.callIDs[key]; ok {
		return id
	}
	base := safeName(itemID)
	id := base
	for n := 2; s.usedIDs[id]; n++ {
		suffix := "." + strconv.Itoa(n)
		id = base[:min(len(base), 128-len(suffix))] + suffix
	}
	s.callIDs[key], s.usedIDs[id] = id, true
	return id
}
