// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentReviewTurns: a build turn that moved the task's branch is followed by a review turn on the first reviewer's
// model, which reads that change, changes nothing and answers once; otherwise a review.skipped says why there is none.
func TestAgentReviewTurns(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	setExtensions := func(ext ...string) {
		host.Capabilities.Extensions = ext
		_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
	}
	setExtensions(agent.ExtensionReviewTurns)
	task := approvedTask(t, f)
	index := task.Index
	defer setBranch(t, f, task.Branch, "") // the fixture's repo outlives the test
	sonnetAgent := f.agentProfile(f.user.ID, "Sonnet", "claude", "claude-sonnet-5-5", "high", "")
	sonnet := copyOf(sonnetAgent).Named()
	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviewers: &[]int64{sonnetAgent.ID}, Reviews: new(true)})

	// last returns the task's latest event of the kind, decoded into v
	last := func(kind agent.Kind, v any) bool {
		t.Helper()
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
		require.NoError(t, err)
		for _, e := range slices.Backward(events) {
			if e.Kind == kind {
				require.NoError(t, json.Unmarshal(e.Data, v))
				return true
			}
		}
		return false
	}
	// finish ends the current turn with the events, moving the branch to head first when set
	finish := func(head string, events ...RunnerEvent) error {
		t.Helper()
		lease, err := DispatchAgentTurn(f.ctx, host)
		require.NoError(t, err)
		if head != "" {
			setBranch(t, f, task.Branch, head)
		}
		turn := f.task(index).TurnID
		for i := range events {
			events[i].Turn = turn
		}
		_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, append(events, runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{})))
		return err
	}
	const first, second, third = "985f0301dba5e7b34be866819cd15ad3d8f508ee", "62fb502a7172d4453f0322a2cc85bddffa57f07a", "90c1019714259b24fb81711d4416ac0f18667dfa"

	require.NoError(t, finish(first))
	assert.Equal(t, agent.StatusQueued, f.task(index).Status, "a review turn follows")
	var requested agent.ReviewRequested
	require.True(t, last(agent.KindReviewRequested, &requested))
	assert.Equal(t, agent.ReviewRequested{Reviewer: sonnet, ReviewRange: agent.ReviewRange{BaseSHA: task.BranchSHA, HeadSHA: first}}, requested)

	setBranch(t, f, task.Branch, second) // the branch moves on before the review is dispatched
	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	assert.Equal(t, agent.PhaseReview, lease.Mode)
	assert.Equal(t, "claude-sonnet-5-5", lease.Model)
	assert.Equal(t, "high", lease.Effort)
	assert.Equal(t, &agent.ReviewRange{BaseSHA: task.BranchSHA, HeadSHA: first}, lease.Review)
	assert.Equal(t, first, lease.BaseSHA, "it reads the change it was asked to")
	assertAgentErr(t, CheckAgentAPIAccess(f.ctx, f.user, lease.Attempt, httptest.NewRequest(http.MethodPost, "/api/v1/repos/user2/repo1/issues", nil)), "push_refused")
	require.NoError(t, CheckAgentAPIAccess(f.ctx, f.user, lease.Attempt, httptest.NewRequest(http.MethodGet, "/api/v1/repos/user2/repo1", nil)), "it reads")
	require.NoError(t, CheckAgentAPIAccess(f.ctx, f.user, lease.Attempt, httptest.NewRequest(http.MethodPost, "/api/v1/markdown", nil)), "a read sent as POST")

	turn := f.task(index).TurnID
	ingest := func(events ...RunnerEvent) error {
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, events)
		return err
	}
	assertAgentErr(t, ingest(runnerEvent(agent.KindCheckpoint, turn, agent.Checkpoint{SHA: second, Branch: task.Branch})), "invalid")
	assertAgentErr(t, ingest(runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{Close: true})), "invalid")
	assertAgentErr(t, ingest(runnerEvent(agent.KindReviewCompleted, turn, agent.ReviewCompleted{Verdict: "maybe", Summary: "Fine."})), "invalid")
	assertAgentErr(t, ingest(runnerEvent(agent.KindReviewCompleted, turn, agent.ReviewCompleted{Verdict: agent.VerdictSignOff})), "invalid") // no summary
	answer := agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "One bug.", Findings: []agent.ReviewFinding{{Severity: "high", File: "a.go", Line: 3, Text: "nil map"}}}
	sent := answer // a task's review keeps no pull request fields, even malformed ones
	sent.Findings, sent.StillOpen = []agent.ReviewFinding{{Severity: "high", File: "a.go", Line: 3, EndLine: 900, Suggestion: new("x"), Text: "nil map"}}, []string{}
	require.NoError(t, ingest(runnerEvent(agent.KindReviewCompleted, turn, sent)))
	assertAgentErr(t, ingest(runnerEvent(agent.KindReviewCompleted, turn, answer)), "invalid") // once
	require.NoError(t, ingest(runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{})))
	got := f.task(index)
	assert.Equal(t, agent.StatusIdle, got.Status, "a review turn starts no review")
	assert.Equal(t, first, got.ReviewedHead)
	var completed agent.ReviewCompleted
	require.True(t, last(agent.KindReviewCompleted, &completed))
	assert.Equal(t, answer, completed)

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "think", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(third))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "a planning turn isn't reviewed")
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "nothing", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(""))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "nor a build turn that didn't move the branch")

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "fix it", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(second))
	require.NoError(t, finish("")) // the review turn ends without an answer
	var skipped agent.ReviewSkipped
	require.True(t, last(agent.KindReviewSkipped, &skipped))
	assert.Equal(t, agent.ReviewSkipped{Reviewer: sonnet, Reason: agent.ReviewNoVerdict}, skipped)
	assert.Equal(t, first, f.task(index).ReviewedHead, "what wasn't reviewed is reviewed next time")

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "again", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(third))
	require.True(t, last(agent.KindReviewRequested, &requested))
	assert.Equal(t, agent.ReviewRange{BaseSHA: first, HeadSHA: third}, requested.ReviewRange, "from the last reviewed head")
	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	resumed, has, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, agent.PhaseReview, resumed.Mode, "a stopped review resumes as one")
	assert.Equal(t, sonnet, reviewerOf(resumed))
	setExtensions()
	_, err = DispatchAgentTurn(f.ctx, host)
	require.ErrorIs(t, err, ErrNoAgentWork, "a review turn goes only to a host that runs them")
	setExtensions(agent.ExtensionReviewTurns)
	lease, err = DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	turn = f.task(index).TurnID
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{ // its answer may follow its end
		runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{}),
		runnerEvent(agent.KindReviewCompleted, turn, agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine."}),
	})
	require.NoError(t, err)
	got = f.task(index)
	assert.Equal(t, third, got.ReviewedHead)
	assert.Equal(t, 1, countKind(t, f, index, agent.KindReviewSkipped), "only the earlier no_verdict: this one answered")

	codexAgent := f.agentProfile(f.user.ID, "Codex", "codex", "", "", "")
	codex := copyOf(codexAgent).Named()
	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviewers: &[]int64{codexAgent.ID}})
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(first))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status)
	skipped = agent.ReviewSkipped{}
	require.True(t, last(agent.KindReviewSkipped, &skipped))
	assert.Equal(t, agent.ReviewSkipped{Reviewer: codex, Reason: agent.ReviewNotConnected}, skipped)

	setExtensions()
	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviewers: &[]int64{sonnetAgent.ID}})
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(second))
	skipped = agent.ReviewSkipped{}
	require.True(t, last(agent.KindReviewSkipped, &skipped))
	assert.Equal(t, agent.ReviewSkipped{Reviewer: sonnet, Reason: agent.ReviewHostUnsupported}, skipped)

	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviews: new(false)})
	setExtensions(agent.ExtensionReviewTurns)
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(third))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "reviews off")

	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviews: new(true)})
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(first))
	lease, err = DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{
		runnerEvent(agent.KindReviewCompleted, f.task(index).TurnID, agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine."}),
	})
	require.NoError(t, err)
	task = f.task(index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, task.HeadSeq-1, task.HeadSeq, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, agent.ActorAgent, events[0].Actor.Type, "the reviewer's own output")
	f.must(index, AgentCommand{Op: OpStop})
	_, err = f.run(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	assertAgentErr(t, err, "reviewed")

	assert.ErrorIs(t, applyEventState(&anorak_model.AgentTask{}, &agent.Envelope{Kind: agent.KindReviewCompleted, Data: json.Value(`{"verdict":"sign_off"}`)}), agent.ErrDamaged, "an answer to no review")
}

func countKind(t *testing.T, f *agentsFixture, index int64, kind agent.Kind) int {
	task := f.task(index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	n := 0
	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}
