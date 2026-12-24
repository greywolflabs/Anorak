// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// History summaries of docs/anorak/agents.md ("Start and resume"): at the start of a main or fix turn whose replay
// would leave earlier turns out, the host summarizes them in a one-shot call of the turn's engine, as its driver, and
// the turn's replay gives the summary in their place, as every later turn's does until it no longer fits.

// historySummaryTimeout bounds a summary call, after which the turn goes without one.
var historySummaryTimeout = 2 * time.Minute

// maxSummaryAnswer bounds what a summary call may answer, which is then cut to agent.MaxHistorySummary.
const maxSummaryAnswer = 48 * 1024

// SummaryCut is what a new summary of a turn's earlier turns covers: the events from FromSeq to ToSeq, folding in
// Previous, the newest summary there is.
type SummaryCut struct {
	FromSeq  int64
	ToSeq    int64
	Previous *agent.HistorySummarized
}

// HistoryRules are the conversation package's rules for a turn's replay, which the runner can't import.
type HistoryRules interface {
	// NeedsSummary is what a new summary should cover for the turn's replay to fit, nil when it fits without one.
	NeedsSummary(conv []agent.Envelope) *SummaryCut
	// SummaryRequest is the summary call's message for the cut, from the conversation as the journal keeps it, with
	// what the summary covers; false when nothing is left to summarize.
	SummaryRequest(public []agent.Envelope, cut *SummaryCut) (string, agent.HistorySummarized, bool)
	// ReplayItems are the context items of what the turn's replay gives in place of earlier turns: the history_summary
	// item of its summary, and history_left_out items of the turns it leaves out without one.
	ReplayItems(conv []agent.Envelope) []agent.ContextItem
	// Unfit names what in the conversation keeps turn from continuing the session that ended the turn kept, or, with
	// none kept, the last turn of mode, by the journal's codes of agent.SessionReasons; nil when what happened in
	// between can be told as text.
	Unfit(conv []agent.Envelope, mode agent.Phase, kept, turn string) []string
}

// WithHistory gives the runner the rules of its engines' replays, so it writes history summaries.
func (r *Runner) WithHistory(rules HistoryRules) *Runner {
	r.history = rules
	return r
}

// historySummaries reports whether the host writes history summaries: it has the rules, its sandbox starts engines
// outside a workspace, and one of its engines makes one-shot calls.
func (r *Runner) historySummaries() bool {
	if r.history == nil || !r.reviews() {
		return false
	}
	for _, e := range r.engineMap() {
		if _, ok := e.(OneShotCaller); ok {
			return true
		}
	}
	return false
}

// lacksModel reports whether the engine's program listed its models without the model.
func (r *Runner) lacksModel(engine, model string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.models[engine]
	return m != nil && len(m.list) > 0 && !slices.ContainsFunc(m.list, func(i agent.ModelInfo) bool { return i.ID == model })
}

// summarize writes the summary the turn's replay needs before its engine starts, and returns the conversation with it.
// Any failure leaves the turn to start without one, and the next turn tries again; false is the attempt ending, as when
// the lease is lost.
func (a *attempt) summarize(conv []agent.Envelope) ([]agent.Envelope, bool) {
	sum := a.lease.HistorySummary
	if sum == nil || a.lease.Mode != agent.PhasePlan && a.lease.Mode != agent.PhaseBuild || !a.r.historySummaries() {
		return conv, true
	}
	cut := a.r.history.NeedsSummary(conv)
	if cut == nil {
		return conv, true
	}
	caller, _ := a.r.engineMap()[a.lease.Engine].(OneShotCaller)
	sb, ok := a.r.sandbox.(ReviewSandbox)
	if caller == nil || !ok {
		return conv, true
	}
	if a.r.lacksModel(a.lease.Engine, sum.Model) {
		a.log.Warn("the summary's model isn't one the engine offers; the turn goes without a summary", "model", sum.Model)
		return conv, true
	}
	public, err := a.conversationPages(true)
	if err != nil {
		if IsFenced(err) {
			a.failed(err, "read the conversation for a summary")
			return nil, false
		}
		a.log.Warn("read the conversation for a summary; the turn goes without one", "err", err)
		return conv, true
	}
	request, d, ok := a.r.history.SummaryRequest(public, cut)
	if !ok {
		return conv, true
	}
	ctx, cancel := context.WithTimeout(a.ctx, historySummaryTimeout)
	text, err := caller.OneShot(ctx, reviewWorkspace{sb: sb, person: a.lease.CredentialOwner}, &OneShot{
		Repo: a.lease.Repo.ID, Task: a.lease.Task, Engine: a.lease.Engine, Model: sum.Model, Effort: sum.Effort,
		System: agent.HistorySummaryPrompt, Text: request, Limit: maxSummaryAnswer,
	})
	cancel()
	if a.ctx.Err() != nil {
		return nil, false
	}
	if text = strings.TrimSpace(text); err != nil || text == "" {
		a.log.Warn("summarize the earlier turns; the turn goes without a summary", "err", err, "empty", err == nil)
		return conv, true
	}
	d.Text, d.Engine, d.Model = cutSummary(text), a.lease.Engine, sum.Model
	e, err := a.sendSummary(&d)
	switch {
	case err == nil:
		return append(conv, *e), true
	case IsFenced(err):
		a.failed(err, "send the summary")
		return nil, false
	case isExists(err):
		if e, err = a.storedSummary(agent.HistorySummaryID(a.lease.Task, d.ToSeq)); err == nil {
			return append(conv, *e), true
		}
	}
	if a.ctx.Err() != nil {
		return nil, false
	}
	a.log.Warn("send the summary; the turn goes without one", "err", err)
	return conv, true
}

// cutSummary is a summary's text within agent.MaxHistorySummary, cut on a line where it can be.
func cutSummary(text string) string {
	if len(text) <= agent.MaxHistorySummary {
		return text
	}
	const mark = "\n[cut]"
	text = text[:agent.MaxHistorySummary-len(mark)]
	if i := strings.LastIndexByte(text, '\n'); i > len(text)/2 {
		text = text[:i]
	}
	return strings.ToValidUTF8(text, "") + mark
}

func isExists(err error) bool {
	e, ok := errors.AsType[*APIError](err)
	return ok && e.Status == http.StatusConflict && e.Code == "exists"
}

// sendSummary sends the summary on its own and waits for its acknowledgement, so the engine starts only with what the
// journal holds; it returns the event as the turn's conversation gets it.
func (a *attempt) sendSummary(d *agent.HistorySummarized) (*agent.Envelope, error) {
	a.mu.Lock()
	a.refreshSanitizer()
	raw, err := json.Marshal(d)
	if err == nil {
		raw, _, err = a.san.SanitizeData(raw, true)
	}
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ev := agent.RunnerEvent{ID: agent.HistorySummaryID(a.lease.Task, d.ToSeq), Kind: agent.KindHistorySummarized, Turn: a.lease.Turn, Data: raw}
	a.sendMu.Lock() // no batch of the send loop goes in between
	defer a.sendMu.Unlock()
	var acks *agent.EventAcks
	for try := range 3 {
		if acks, err = a.r.client.Events(a.ctx, a.lease.Attempt, &agent.EventBatch{Gen: a.lease.Gen, Events: []agent.RunnerEvent{ev}}); err == nil || IsFenced(err) || permanent(err) || try == 2 {
			break
		}
		select {
		case <-a.ctx.Done():
			return nil, a.ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return nil, err
	}
	for _, ack := range acks.Acks {
		if ack.ID == ev.ID {
			return &agent.Envelope{
				V: agent.EnvelopeVersion, ID: ev.ID, Task: a.lease.Task, Seq: ack.Seq, Time: time.Now(), Kind: ev.Kind, Turn: ev.Turn,
				Attempt: a.lease.Attempt, Gen: a.lease.Gen, Actor: agent.Actor{Type: agent.ActorRunner}, Data: raw,
			}, nil
		}
	}
	return nil, errors.New("the server didn't acknowledge the summary")
}

// errNoStoredSummary is a 409 exists whose summary the task's own conversation doesn't show.
var errNoStoredSummary = errors.New("the server's summary for the cut isn't in the task's conversation")

// storedSummary reads the summary the journal took for the event ID, which an earlier run of the attempt wrote after
// its start, so its conversation doesn't hold it.
func (a *attempt) storedSummary(id string) (*agent.Envelope, error) {
	for after := a.lease.Head; ; {
		page, err := a.r.client.TaskConversation(a.ctx, a.lease.Attempt, a.lease.Gen, a.lease.Task, 0, after, 0)
		if err != nil {
			return nil, err
		}
		for i := range page.Events {
			if page.Events[i].ID == id && page.Events[i].Kind == agent.KindHistorySummarized {
				return &page.Events[i], nil
			}
		}
		if after = page.Next; after == 0 {
			return nil, errNoStoredSummary
		}
	}
}
