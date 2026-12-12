// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// The background memory review of docs/anorak/agents.md ("Memory"): after a turn of a person with memory that did real work and
// saved nothing, the server grants its attempt a review with the turn.completed ack, and the host runs a short session
// with only the memory tool through the review calls below, which take the grant in place of the ended lease.

const (
	settingMemoryReview = "anorak.memory.review" // "false" turns it off
	memoryReviewTTL     = 10 * time.Minute
	maxReviewPages      = 40 // of the turn's events, looked through for its tool calls
)

var memoryReviewDefaults = enginePicks(func(e agent.Engine) agent.ModelPick { return e.Review })

// enginePicks are the engines' picks of one kind, by engine name, for those that have one.
func enginePicks(pick func(agent.Engine) agent.ModelPick) map[string]MemoryReviewModel {
	out := map[string]MemoryReviewModel{}
	for _, e := range agent.Engines() {
		if p := pick(e); p.Model != "" {
			out[e.Name] = MemoryReviewModel(p)
		}
	}
	return out
}

// MemoryReviewEngines are the engines with a memory review, in the engine list's order.
func MemoryReviewEngines() []string {
	var out []string
	for _, e := range agent.Engines() {
		if e.Review.Model != "" {
			out = append(out, e.Name)
		}
	}
	return out
}

// WithReviewDefault adds the engine's default review model to its choices, so the default never reads as unlisted.
func WithReviewDefault(c EngineChoices) EngineChoices {
	d, ok := memoryReviewDefaults[c.Name]
	if !ok || slices.ContainsFunc(c.Models, func(m ModelChoice) bool { return m.ID == d.Model }) {
		return c
	}
	efforts := slices.Clone(c.Efforts)
	if !slices.Contains(efforts, d.Effort) {
		efforts = append(efforts, d.Effort)
	}
	c.Models = append(slices.Clone(c.Models), ModelChoice{ID: d.Model, Name: d.Model, Efforts: efforts})
	return c
}

// errNoReview is a turn the server doesn't review.
var errNoReview = errors.New("no review")

// MemoryReviewModel is the model a review runs on, for one engine.
type MemoryReviewModel struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitzero"`
}

// MemoryReviewSettings are the owner's: whether turns are reviewed, and on which model per engine.
type MemoryReviewSettings struct {
	On     bool                         `json:"on"`
	Models map[string]MemoryReviewModel `json:"models"`
}

func settingMemoryReviewModel(engine string) string { return settingMemoryReview + "_model." + engine }

// GetMemoryReviewSettings reads the user's settings, with the defaults for what they never set.
func GetMemoryReviewSettings(ctx context.Context, userID int64) (*MemoryReviewSettings, error) {
	on, err := user_model.GetUserSetting(ctx, userID, settingMemoryReview)
	if err != nil {
		return nil, err
	}
	s := &MemoryReviewSettings{On: on != "false", Models: map[string]MemoryReviewModel{}}
	for engine, def := range memoryReviewDefaults {
		v, err := user_model.GetUserSetting(ctx, userID, settingMemoryReviewModel(engine))
		if err != nil {
			return nil, err
		}
		var m MemoryReviewModel
		if v == "" || json.Unmarshal([]byte(v), &m) != nil {
			m = def
		}
		s.Models[engine] = m
	}
	return s, nil
}

// SetMemoryReviewSettings saves the user's settings; an engine left out keeps its model.
func SetMemoryReviewSettings(ctx context.Context, userID int64, s *MemoryReviewSettings) error {
	for engine, m := range s.Models {
		if _, ok := memoryReviewDefaults[engine]; !ok {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "unknown engine %q", engine)
		}
		if m.Model == "" || !agent.ValidModel(m.Model) || !agent.ValidEffort(m.Effort) {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "a model is a name of at most 128 characters, and an effort a lowercase word")
		}
	}
	if err := user_model.SetUserSetting(ctx, userID, settingMemoryReview, strconv.FormatBool(s.On)); err != nil {
		return err
	}
	for engine, m := range s.Models {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if err := user_model.SetUserSetting(ctx, userID, settingMemoryReviewModel(engine), string(b)); err != nil {
			return err
		}
	}
	return nil
}

func toAgentMemoryReview(r *anorak_model.MemoryReview) *agent.MemoryReview {
	return &agent.MemoryReview{Model: r.Model, Effort: r.Effort, ExpiresAt: r.ExpiresAt}
}

// grantMemoryReview is the review an attempt gets once its turn completed, or errNoReview: for a host that runs reviews, a
// turn of a person with memory, who has reviews on, that made at least agent.MemoryReviewMinTools tool calls besides
// the memory tool and saved nothing to memory. A retried ack gets the grant it got before.
func grantMemoryReview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string) (*agent.MemoryReview, error) {
	if !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionMemoryReview) {
		return nil, errNoReview
	}
	if had, has, err := anorak_model.GetMemoryReview(ctx, attemptID); err != nil {
		return nil, err
	} else if has && (had.Done || had.ExpiresAt <= time.Now().UnixMilli()) {
		return nil, errNoReview
	} else if has {
		return toAgentMemoryReview(had), nil
	}
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil {
		return nil, err
	}
	def, ok := memoryReviewDefaults[turn.Identity.Engine]
	if !has || !ok || turn.Mode == agent.PhaseReview || turn.Mode == agent.PhaseNode { // a reviewer's or a pipeline's reading teaches nothing about the person
		return nil, errNoReview
	}
	if turn.Identity.Login == agent.LoginModelServer { // the review runs on the engine's sign-in, which a model server's turn may not have
		signedIn, err := db.Exist[anorak_model.AgentConnection](ctx, builder.Eq{
			"owner_id": turn.Identity.CredentialOwnerID, "runner_id": runner.ID, "engine": turn.Identity.Engine, "status": anorak_model.ConnectionConnected, "model_server_id": 0,
		})
		if err != nil || !signedIn {
			return nil, cmp.Or(err, errNoReview)
		}
	}
	owner, err := user_model.GetUserByID(ctx, turn.Identity.CredentialOwnerID)
	if user_model.IsErrUserNotExist(err) {
		return nil, errNoReview
	} else if err != nil {
		return nil, err
	}
	if ok, err := HasMemory(ctx, owner); err != nil {
		return nil, err
	} else if !ok {
		return nil, errNoReview
	}
	settings, err := GetMemoryReviewSettings(ctx, owner.ID)
	if err != nil {
		return nil, err
	} else if !settings.On {
		return nil, errNoReview
	}
	if worth, err := turnWorthReview(ctx, repo, index, turn); err != nil {
		return nil, err
	} else if !worth {
		return nil, errNoReview
	}
	m := def
	if set, ok := settings.Models[turn.Identity.Engine]; ok {
		m = set
	}
	r, err := anorak_model.InsertMemoryReview(ctx, &anorak_model.MemoryReview{
		OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: attempt.TaskID, AttemptID: attemptID, RunnerID: runner.ID, UserID: owner.ID,
		Engine: turn.Identity.Engine, Model: m.Model, Effort: m.Effort, ExpiresAt: time.Now().Add(memoryReviewTTL).UnixMilli(),
	})
	if err != nil {
		return nil, err
	}
	if r.Done || r.ExpiresAt <= time.Now().UnixMilli() {
		return nil, errNoReview // another ack's, already over
	}
	return toAgentMemoryReview(r), nil
}

// turnWorthReview reports whether the turn completed after enough tool calls and with no save to memory, over all its
// attempts.
func turnWorthReview(ctx context.Context, repo *repo_model.Repository, index int64, turn *anorak_model.AgentTurn) (bool, error) {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return false, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return false, err
	}
	tools, completed := 0, false
	after := turn.Seq - 1
	for range maxReviewPages {
		events, next, err := listAgentEventsUntil(ctx, j, task, after, task.HeadSeq, maxAgentEventPage)
		if err != nil {
			return false, err
		}
		for _, e := range events {
			if e.Turn != turn.TurnID {
				continue
			}
			switch e.Kind {
			case agent.KindTurnCompleted:
				completed = true
			case agent.KindToolCall:
				var call agent.ToolCall
				if err := json.Unmarshal(e.Data, &call); err != nil {
					return false, err
				}
				if call.Tool != agent.MemoryTool && call.Tool != agent.MCPMemoryTool {
					tools++
					continue
				}
				var in struct {
					Action string `json:"action"`
				}
				if json.Unmarshal(call.Input, &in) != nil || in.Action != "read" {
					return false, nil // it saved, or may have
				}
			}
		}
		if next == 0 || len(events) == 0 {
			return completed && tools >= agent.MemoryReviewMinTools, nil
		}
		after = next
	}
	return false, nil // too long to look through, so a save may have gone unseen
}

// leaseReviewMemory is the attempt's repo, task and owner while its review is live: granted to this host, not ended,
// not expired, the owner still with memory and reviews on.
func leaseReviewMemory(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string) (*leaseMemory, error) {
	r, has, err := anorak_model.GetMemoryReview(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	if !has || r.RunnerID != runner.ID || r.Done || r.ExpiresAt <= time.Now().UnixMilli() {
		return nil, errFenced
	}
	repo, _, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	owner, err := user_model.GetUserByID(ctx, r.UserID)
	if user_model.IsErrUserNotExist(err) {
		return nil, errFenced
	} else if err != nil {
		return nil, err
	}
	if ok, err := HasMemory(ctx, owner); err != nil {
		return nil, err
	} else if !ok {
		return nil, errMemoryOff
	}
	if settings, err := GetMemoryReviewSettings(ctx, owner.ID); err != nil {
		return nil, err
	} else if !settings.On {
		return nil, errFenced
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, owner)
	if err != nil {
		return nil, err
	}
	return &leaseMemory{repo: repo, index: index, owner: owner, readable: perm.CanRead(unit_model.TypeCode), shared: hostKnowsSharedMemory(runner)}, nil
}

// AgentReviewMemory is the owner's notes as they stand, for the review's first message.
func AgentReviewMemory(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string) (*agent.MemorySnapshot, error) {
	l, err := leaseReviewMemory(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	return memorySnapshotOf(ctx, l)
}

// AgentReviewMemoryCall answers the review's memory tool as a turn's, and notes each change in the task's chat. It
// never writes the person's own note of a repo, which only they fill; a change of the shared note names the chat line
// of its review as its call.
func AgentReviewMemoryCall(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
	l, err := leaseReviewMemory(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	if req.Action != "read" && req.Key == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a review's change needs a key")
	}
	if l.shared && req.Note == string(memory.NoteMine) && req.Action != "read" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the background review never writes your own note")
	}
	req.Call = ""
	if l.shared && req.Note == string(memory.NoteRepo) {
		req.Call = memoryReviewedID(attemptID, req)
	}
	answer, err := memoryCallOf(ctx, l, attemptID, "review", req, fmt.Sprintf("review of task %s#%d", l.repo.FullName(), l.index))
	if err != nil || !answer.Changed {
		return answer, err
	}
	if err := noteMemoryReviewed(ctx, l, attemptID, req, answer.Commit); err != nil {
		log.Error("%s agents note a memory review on %s#%d: %v", logPrefix, l.repo.FullName(), l.index, err) // the note changed all the same
	}
	return answer, nil
}

// noteMemoryReviewed writes memory.reviewed to the task for a change its review made, once per key, which a review's
// change always has; the commit, as the entries, is only for the owner.
func noteMemoryReviewed(ctx context.Context, l *leaseMemory, attemptID string, req *agent.MemoryRequest, commit string) error {
	entry, match := req.Content, req.OldText
	switch memory.Action(req.Action) {
	case memory.ActionAdd:
		match = ""
	case memory.ActionRemove:
		entry = ""
	}
	data, err := json.Marshal(agent.MemoryReviewed{Note: req.Note, Action: req.Action, Entry: cutUTF8(entry, 500), Match: cutUTF8(match, 500), Commit: commit})
	if err != nil {
		return err
	}
	hidden, err := json.Marshal(agent.MemoryReviewed{Note: req.Note, Action: req.Action})
	if err != nil {
		return err
	}
	id := memoryReviewedID(attemptID, req)
	_, err = appendAgentTask(ctx, l.repo, l.index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
			return &writePlan{done: true}, err
		}
		return &writePlan{
			events:  []agent.Envelope{{ID: id, Kind: agent.KindMemoryReviewed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: hidden}},
			private: []*anorak_model.AgentPrivateEvent{{EventID: id, UserID: l.owner.ID, Data: string(data)}},
		}, nil
	})
	return err
}

// memoryReviewedID is the ID of the memory.reviewed line of a review's change.
func memoryReviewedID(attemptID string, req *agent.MemoryRequest) string {
	return digestID("memory.reviewed", attemptID, req.Key, req.Action, req.Note, req.Content, req.OldText)
}

// AgentReviewConversation pages through the attempt's turn for its review: what started it (the person's message, or
// task.created for a task's first turn) and the turn's own events, of every attempt; comments stay out.
func AgentReviewConversation(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, after int64, limit int) (*agent.ConversationPage, error) {
	l, err := leaseReviewMemory(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, attempt.TurnID)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errFenced)
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	task, _, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return nil, err
	}
	events, next, err := listAgentEventsUntil(ctx, j, task, max(after, turn.Seq-2), task.HeadSeq, limit)
	if err != nil {
		return nil, err
	}
	page := &agent.ConversationPage{Events: make([]agent.Envelope, 0, len(events)), Next: next}
	for _, e := range events {
		if e.Turn == turn.TurnID || e.Seq == turn.Seq-1 && e.Kind != agent.KindComment {
			page.Events = append(page.Events, e)
		}
	}
	hider, err := NewMemoryHider(ctx, repo.ID, l.owner) // the review runs as the turn's person, whose memory it is
	if err != nil {
		return nil, err
	}
	return page, hider.Events(ctx, page.Events)
}

// EndAgentReview ends the attempt's review: it takes no more calls.
func EndAgentReview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string) error {
	r, has, err := anorak_model.GetMemoryReview(ctx, attemptID)
	if err != nil {
		return err
	}
	if !has || r.RunnerID != runner.ID {
		return errFenced
	}
	return anorak_model.EndMemoryReview(ctx, attemptID)
}

// digestID is an event ID made from its parts, the same on every try, in the shape of the journal's IDs.
func digestID(parts ...string) string {
	b, _ := hex.DecodeString(serverDigest(parts...))
	b = b[:16]
	b[6] = 0x70 | b[6]&0x0f
	b[8] = 0x80 | b[8]&0x3f
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// cutUTF8 shortens s to at most n bytes on a UTF-8 boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// AgentMemoryReview is the review to send with the acks of a batch that holds the attempt's turn.completed, or nil. A
// failure to decide leaves the turn unreviewed rather than failing its acks.
func AgentMemoryReview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, batch *agent.EventBatch) *agent.MemoryReview {
	if !slices.ContainsFunc(batch.Events, func(e agent.RunnerEvent) bool { return e.Kind == agent.KindTurnCompleted }) {
		return nil
	}
	r, err := grantMemoryReview(ctx, runner, attemptID)
	if errors.Is(err, errNoReview) {
		return nil
	} else if err != nil {
		log.Error("%s agents memory review of attempt %s: %v", logPrefix, attemptID, err)
		return nil
	}
	return r
}
