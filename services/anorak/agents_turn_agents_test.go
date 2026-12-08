// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentHost is the fixture's host with extensions, and how to finish its next turn with events.
type agentHost struct {
	f     *agentsFixture
	host  *anorak_model.AgentRunner
	index int64
}

func newAgentHost(t *testing.T, f *agentsFixture, ext ...string) *agentHost {
	h := &agentHost{f: f, host: fixtureRunner(t, f)}
	h.host.Capabilities.Extensions = ext
	_, err := db.GetEngine(f.ctx).ID(h.host.ID).Cols("capabilities").Update(h.host)
	require.NoError(t, err)
	return h
}

func (h *agentHost) dispatch() *agent.Lease {
	h.f.t.Helper()
	lease, err := DispatchAgentTurn(h.f.ctx, h.host)
	require.NoError(h.f.t, err)
	require.NotNil(h.f.t, lease, "a turn to run")
	return lease
}

func (h *agentHost) finish(lease *agent.Lease, events ...RunnerEvent) {
	h.f.t.Helper()
	turn := h.f.task(h.index).TurnID
	for i := range events {
		events[i].Turn = turn
	}
	_, err := IngestRunnerBatch(h.f.ctx, h.f.repo, h.index, h.host.ID, lease.Attempt, lease.Gen, append(events, runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{})))
	require.NoError(h.f.t, err)
}

// lastOf decodes the task's latest event of the kind into v.
func (h *agentHost) lastOf(kind agent.Kind, v any) {
	h.f.t.Helper()
	task := h.f.task(h.index)
	events, _, err := listAgentEventsUntil(h.f.ctx, h.f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(h.f.t, err)
	reflect.ValueOf(v).Elem().SetZero()
	for _, e := range slices.Backward(events) {
		if e.Kind == kind {
			require.NoError(h.f.t, json.Unmarshal(e.Data, v))
			return
		}
	}
	require.Fail(h.f.t, "no "+string(kind))
}

// TestTurnAgentCopyAtQueue: each turn copies its agent when it's queued, so an edit while a turn waits or runs reaches
// only the next turn; a host without agent instructions gets no turn that has them; and deleting the agent leaves the
// open task on the copy it has.
func TestTurnAgentCopyAtQueue(t *testing.T) {
	f := newAgentsFixture(t)
	h := newAgentHost(t, f)
	coder := f.agentProfile(f.user.ID, "Coder", "claude", "opus", "", "First.")
	h.index = f.must(0, AgentCommand{Op: OpCreate, Title: "Copy", BaseBranch: "master", Agent: coder.ID, Text: "plan it"}).Index
	edit := func(model, instructions string) {
		_, err := EditAgentProfile(f.ctx, f.user.ID, coder.ID, &AgentProfileEdit{Model: &model, Instructions: &instructions})
		require.NoError(t, err)
	}

	edit("sonnet", "Second.") // while the turn is queued
	_, err := DispatchAgentTurn(f.ctx, h.host)
	require.ErrorIs(t, err, ErrNoAgentWork, "a host that can't give the engine instructions runs no turn that has them")
	index := h.index
	h = newAgentHost(t, f, agent.ExtensionAgentInstructions)
	h.index = index
	lease := h.dispatch()
	assert.Equal(t, []string{"opus", "First."}, []string{lease.Model, lease.Instructions}, "the queued turn keeps its copy")
	edit("sonnet", "Third.") // while it runs
	h.finish(lease)
	task := f.task(h.index)
	assert.Equal(t, agent.Copy{ID: coder.ID, Name: "Coder", AIModel: agent.AIModel{Engine: "claude", Model: "opus"}, Instructions: "First."}, task.Agent, "the task holds the copy its latest turn took")

	f.must(h.index, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "go on", AfterSeq: task.HeadSeq})
	var started agent.TurnStarted
	h.lastOf(agent.KindTurnStarted, &started)
	assert.Equal(t, &agent.Copy{ID: coder.ID, Name: "Coder", AIModel: agent.AIModel{Engine: "claude", Model: "sonnet"}, Instructions: "Third."}, started.Identity.Agent, "the next turn takes the agent as it is")
	assert.Equal(t, "sonnet", started.Identity.ModelRequested)
	lease = h.dispatch()
	assert.Equal(t, []string{"sonnet", "Third."}, []string{lease.Model, lease.Instructions})
	h.finish(lease)

	uses, err := GetAgentProfileUses(f.ctx, f.user.ID, coder.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, uses.Tasks, "the open task runs as it")
	_, err = DeleteAgentProfile(f.ctx, f.user.ID, coder.ID)
	require.NoError(t, err)
	task = f.task(h.index)
	live, err := LiveAgents(f.ctx, task)
	require.NoError(t, err)
	assert.False(t, live.Contains(coder.ID), "shown as deleted")
	f.must(h.index, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "and on", AfterSeq: task.HeadSeq})
	lease = h.dispatch()
	assert.Equal(t, []string{"sonnet", "Third."}, []string{lease.Model, lease.Instructions}, "a deleted agent's task runs on the copy it has")

	other := f.agentProfile(f.user.ID, "Other", "claude", "", "", "")
	switched := f.must(0, AgentCommand{Op: OpCreate, Title: "Switch", BaseBranch: "master", Agent: other.ID, Text: "x"}).Index
	engine := "codex"
	_, err = EditAgentProfile(f.ctx, f.user.ID, other.ID, &AgentProfileEdit{Engine: &engine})
	require.NoError(t, err)
	f.must(switched, AgentCommand{Op: OpStop})
	f.must(switched, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "y", AfterSeq: f.task(switched).HeadSeq})
	assert.Equal(t, "codex", f.task(switched).Engine, "an engine edit reaches the next turn too")
}

// TestTurnAgentReviewers: two reviewers on one model review in turn, each with its own instructions and named in the
// review events, and an engine edit reaches a reviewer's next review.
func TestTurnAgentReviewers(t *testing.T) {
	f := newAgentsFixture(t)
	h := newAgentHost(t, f, agent.ExtensionReviewTurns, agent.ExtensionReviewFixes, agent.ExtensionAgentInstructions)
	task := approvedTask(t, f)
	h.index = task.Index
	defer setBranch(t, f, task.Branch, "")
	security := f.agentProfile(f.user.ID, "Security", "claude", "claude-sonnet-5-5", "", "Look for injection.")
	docs := f.agentProfile(f.user.ID, "Docs", "claude", "claude-sonnet-5-5", "", "Check the docs.")
	f.must(h.index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{security.ID, docs.ID}, Reviews: new(true)})
	signOff := func() RunnerEvent {
		return runnerEvent(agent.KindReviewCompleted, "", agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine."})
	}

	build := h.dispatch()
	setBranch(t, f, task.Branch, "985f0301dba5e7b34be866819cd15ad3d8f508ee")
	h.finish(build)
	var requested agent.ReviewRequested
	h.lastOf(agent.KindReviewRequested, &requested)
	assert.Equal(t, copyOf(security).Named(), requested.Reviewer)
	lease := h.dispatch()
	assert.Equal(t, []any{agent.PhaseReview, "claude-sonnet-5-5", "Look for injection."}, []any{lease.Mode, lease.Model, lease.Instructions})
	h.finish(lease, signOff())
	h.lastOf(agent.KindReviewRequested, &requested)
	assert.Equal(t, copyOf(docs).Named(), requested.Reviewer, "the other agent on the same model")
	assert.Equal(t, 1, requested.Index)
	lease = h.dispatch()
	assert.Equal(t, []any{"claude-sonnet-5-5", "Check the docs."}, []any{lease.Model, lease.Instructions})
	h.finish(lease, signOff())
	assert.Equal(t, agent.StatusIdle, f.task(h.index).Status)

	engine := "codex"
	_, err := EditAgentProfile(f.ctx, f.user.ID, security.ID, &AgentProfileEdit{Engine: &engine})
	require.NoError(t, err)
	f.must(h.index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(h.index).HeadSeq})
	build = h.dispatch()
	setBranch(t, f, task.Branch, "62fb502a7172d4453f0322a2cc85bddffa57f07a")
	h.finish(build)
	var skipped agent.ReviewSkipped
	h.lastOf(agent.KindReviewSkipped, &skipped)
	edited, err := anorak_model.GetAgentProfile(f.ctx, f.user.ID, security.ID)
	require.NoError(t, err)
	assert.Equal(t, agent.ReviewSkipped{Reviewer: copyOf(edited).Named(), Reason: agent.ReviewNotConnected}, skipped, "its next review runs on the edited engine")
	h.lastOf(agent.KindReviewRequested, &requested)
	assert.Equal(t, docs.ID, requested.Reviewer.ID)
}

// TestTurnAgentLegacy: a journal from before agents replays to copies of its models, which the backfill gives the rows
// it finds, once.
func TestTurnAgentLegacy(t *testing.T) {
	ev := func(kind agent.Kind, data string) *agent.Envelope {
		return &agent.Envelope{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: json.Value(data)}
	}
	replayed := &anorak_model.AgentTask{}
	for _, e := range []*agent.Envelope{
		ev(agent.KindTaskCreated, `{"title":"t","base_branch":"main","engine":"claude","model":"opus","driver_id":2,"text":"x","reviewers":[{"engine":"claude","model":"sonnet"}]}`),
		ev(agent.KindTurnStarted, `{"mode":"plan","identity":{"engine":"claude","model_requested":"opus"}}`),
		ev(agent.KindTaskSettings, `{"engine":"codex","model":"gpt-6-luna","effort":"low","reviewers":[{"engine":"claude","model":"sonnet","effort":"high"},{"engine":"codex"}]}`),
		ev(agent.KindTurnStarted, `{"mode":"review","identity":{"engine":"claude","model_requested":"sonnet"},"review":{"base_sha":"a","head_sha":"b"}}`),
	} {
		require.NoError(t, applyEventState(replayed, e))
	}
	assert.Equal(t, agent.Copy{Name: "gpt-6-luna · low", AIModel: agent.AIModel{Engine: "codex", Model: "gpt-6-luna", Effort: "low"}}, replayed.Agent)
	assert.Equal(t, []agent.Copy{
		{Name: "sonnet · high", AIModel: agent.AIModel{Engine: "claude", Model: "sonnet", Effort: "high"}},
		{Name: "Codex", AIModel: agent.AIModel{Engine: "codex"}},
	}, replayed.Reviewers)
	require.NoError(t, applyEventState(replayed, ev(agent.KindTurnStarted, `{"mode":"review","identity":{"engine":"claude","agent":{"id":7,"engine":"claude"}},"review":{"base_sha":"a","head_sha":"b","index":-1}}`)),
		"a reviewer index out of range refreshes nothing")

	f := newAgentsFixture(t)
	index := f.create()
	task := f.task(index)
	_, err := db.GetEngine(f.ctx).Exec("UPDATE anorak_agent_task SET engine = ?, model = ?, effort = ?, agent = NULL, reviewers = ? WHERE id = ?",
		"codex", "gpt-6-luna", "low", `[{"engine":"claude","model":"sonnet","effort":"high"},{"engine":"codex"}]`, task.ID)
	require.NoError(t, err)
	require.NoError(t, BackfillTaskAgents(f.ctx))
	task = f.task(index)
	assert.Equal(t, replayed.Agent, task.Agent, "the backfill gives what a rebuild gives")
	assert.Equal(t, replayed.Reviewers, task.Reviewers)
	_, err = db.GetEngine(f.ctx).Exec("UPDATE anorak_agent_task SET model = ? WHERE id = ?", "changed", task.ID)
	require.NoError(t, err)
	require.NoError(t, BackfillTaskAgents(f.ctx))
	assert.Equal(t, replayed.Agent, f.task(index).Agent, "a row with a copy is left alone")
}

// TestTurnAgentLargestSettings: a settings event with an agent and 8 reviewers, each with the longest instructions in
// their longest JSON form, is written and read back whole.
func TestTurnAgentLargestSettings(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	long := strings.Repeat("<", agent.MaxAgentInstructions) // < in JSON, 6 bytes each
	coder := f.agentProfile(f.user.ID, "Coder", "claude", "opus", "", long)
	var reviewers []int64
	for i := range agent.MaxReviewers {
		reviewers = append(reviewers, f.agentProfile(f.user.ID, strings.Repeat("r", i+1), "claude", "", "", long).ID)
	}
	f.must(index, AgentCommand{Op: OpSettings, Agent: coder.ID, Reviewers: &reviewers})
	h := &agentHost{f: f, index: index}
	var settings agent.TaskSettings
	h.lastOf(agent.KindTaskSettings, &settings)
	require.Len(t, *settings.Reviewers, agent.MaxReviewers)
	assert.Equal(t, long, settings.Agent.Instructions)
	assert.Equal(t, long, (*settings.Reviewers)[agent.MaxReviewers-1].Instructions)
	assert.Equal(t, long, f.task(index).Reviewers[0].Instructions)
}
