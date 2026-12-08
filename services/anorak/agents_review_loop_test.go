// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"reflect"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentReviewLoop: a review that wants changes starts a fix turn on the coding model, whose change is re-checked,
// at most MaxReviewRounds times; the loop stops for the person when the reviews still want changes, the fix disputes a
// finding or changes nothing, or the host can't run fix turns, and a turn of the person's ends that stop.
func TestAgentReviewLoop(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	setExtensions := func(ext ...string) {
		host.Capabilities.Extensions = ext
		_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
	}
	setExtensions(agent.ExtensionReviewTurns, agent.ExtensionReviewFixes)
	task := approvedTask(t, f)
	index := task.Index
	defer setBranch(t, f, task.Branch, "")
	sonnet := f.agentProfile(f.user.ID, "Sonnet", "claude", "claude-sonnet-5-5", "", "")
	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviewers: &[]int64{sonnet.ID}, Reviews: new(true)})

	lastData := func(kind agent.Kind, v any) {
		t.Helper()
		task := f.task(index)
		events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
		require.NoError(t, err)
		reflect.ValueOf(v).Elem().SetZero()
		for _, e := range slices.Backward(events) {
			if e.Kind == kind {
				require.NoError(t, json.Unmarshal(e.Data, v))
				return
			}
		}
		require.Fail(t, "no "+string(kind))
	}
	var lease *agent.Lease
	finish := func(head string, events ...RunnerEvent) error {
		t.Helper()
		var err error
		lease, err = DispatchAgentTurn(f.ctx, host)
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
	changes := func(findings ...string) RunnerEvent {
		answer := agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "Not yet."}
		for _, text := range findings {
			answer.Findings = append(answer.Findings, agent.ReviewFinding{Severity: "high", File: "a.go", Line: 1, Text: text})
		}
		return runnerEvent(agent.KindReviewCompleted, "", answer)
	}
	const first, second, third = "985f0301dba5e7b34be866819cd15ad3d8f508ee", "62fb502a7172d4453f0322a2cc85bddffa57f07a", "90c1019714259b24fb81711d4416ac0f18667dfa"

	require.NoError(t, finish(first))                          // the build turn
	require.NoError(t, finish("", changes("nil map", "typo"))) // its review
	var fixes agent.ReviewFixes
	lastData(agent.KindReviewFixes, &fixes)
	assert.Equal(t, 1, fixes.Round)
	assert.Equal(t, []agent.ReviewSummary{{Reviewer: copyOf(sonnet).Named(), Verdict: agent.VerdictChangesNeeded, Summary: "Not yet."}}, fixes.Reviews)
	require.Len(t, fixes.Findings, 2)
	assert.Equal(t, agent.FixFinding{ID: 2, ReviewFinding: agent.ReviewFinding{Severity: "high", File: "a.go", Line: 1, Text: "typo"}}, fixes.Findings[1])
	assert.Equal(t, agent.StatusQueued, f.task(index).Status, "a fix turn follows")

	setExtensions(agent.ExtensionReviewTurns)
	_, err := DispatchAgentTurn(f.ctx, host)
	require.ErrorIs(t, err, ErrNoAgentWork, "a fix turn goes only to a host that runs them")
	setExtensions(agent.ExtensionReviewTurns, agent.ExtensionReviewFixes)
	assertAgentErr(t, finish(second, runnerEvent(agent.KindReviewDisputed, "", agent.ReviewDisputed{Finding: 3, Reason: "no such"})), "invalid")
	assert.Equal(t, agent.PhaseBuild, lease.Mode)
	assert.Equal(t, "opus", lease.Model, "on the coding model")
	assert.Equal(t, &agent.ReviewFix{Round: 1, Findings: 2}, lease.Fix)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{})})
	require.NoError(t, err) // the fix moved the branch
	var requested agent.ReviewRequested
	lastData(agent.KindReviewRequested, &requested)
	assert.Equal(t, agent.ReviewRange{BaseSHA: first, HeadSHA: second, Round: 1}, requested.ReviewRange, "the re-check reads the fix")

	require.NoError(t, finish("", changes("still a nil map")))
	lastData(agent.KindReviewFixes, &fixes)
	assert.Equal(t, 2, fixes.Round)
	require.NoError(t, finish(third))
	require.NoError(t, finish("", changes("and again")))
	var stalled agent.ReviewStalled
	lastData(agent.KindReviewStalled, &stalled)
	assert.Equal(t, agent.StalledRounds, stalled.Reason)
	got := f.task(index)
	assert.Equal(t, agent.StatusIdle, got.Status)
	assert.Equal(t, agent.StalledRounds, got.ReviewStalled)

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "do it my way", AfterSeq: f.task(index).HeadSeq})
	assert.Empty(t, f.task(index).ReviewStalled, "the person's turn ends the stop")
	assertAgentErr(t, finish(first, runnerEvent(agent.KindReviewDisputed, "", agent.ReviewDisputed{Finding: 1, Reason: "no"})), "invalid") // not a fix turn
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{})})
	require.NoError(t, err)
	lastData(agent.KindReviewRequested, &requested)
	assert.Zero(t, requested.Round, "a fresh loop")
	require.NoError(t, finish("", changes("one")))
	require.NoError(t, finish(second, runnerEvent(agent.KindReviewDisputed, "", agent.ReviewDisputed{Finding: 1, Reason: "That map is never nil."})))
	lastData(agent.KindReviewStalled, &stalled)
	assert.Equal(t, agent.StalledDisputed, stalled.Reason, "a dispute goes to the person, even with the branch moved")
	assert.Equal(t, agent.StatusIdle, f.task(index).Status)

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "again", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(third))
	require.NoError(t, finish("", changes("two")))
	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	resumed, has, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, &agent.ReviewFix{Round: 1, Findings: 1}, resumed.Fix, "a resumed fix keeps its place")
	require.NoError(t, finish(""))
	lastData(agent.KindReviewStalled, &stalled)
	assert.Equal(t, agent.StalledNoChange, stalled.Reason)

	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "more", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(first))
	setExtensions(agent.ExtensionReviewTurns)
	require.NoError(t, finish("", changes("three")))
	lastData(agent.KindReviewStalled, &stalled)
	assert.Equal(t, agent.StalledHostUnsupported, stalled.Reason)

	setExtensions(agent.ExtensionReviewTurns, agent.ExtensionReviewFixes)
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhaseBuild, Text: "with a secret", AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish(second))
	secret := agenttest.SecretFixtures[0].Secret
	require.NoError(t, finish("", changes("the token "+secret+" is in the code")))
	lastData(agent.KindReviewFixes, &fixes)
	assert.NotContains(t, fixes.Findings[0].Text, secret, "the fix turn gets the redacted finding")

	require.NoError(t, finish(third)) // pushes its fix, then the person stops it
	f.must(index, AgentCommand{Op: OpStop})
	_, err = db.GetEngine(f.ctx).Where("owner_id = ?", 2).Cols("status").Update(&anorak_model.AgentConnection{Status: anorak_model.ConnectionDisconnected})
	require.NoError(t, err)
	_, err = f.run(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	assertAgentErr(t, err, "not_connected")
}
