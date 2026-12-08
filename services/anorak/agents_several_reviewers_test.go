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
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentSeveralReviewers: a round runs the task's reviewers one after another, skipping one that can't run, and
// sends what every review that wants changes found to one fix turn.
func TestAgentSeveralReviewers(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	setExtensions := func(ext ...string) {
		host.Capabilities.Extensions = ext
		_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
	}
	setExtensions(agent.ExtensionReviewTurns, agent.ExtensionReviewFixes, agent.ExtensionAgentInstructions)
	task := approvedTask(t, f)
	index := task.Index
	defer setBranch(t, f, task.Branch, "")
	named := func(name, engine, model string) (*anorak_model.AgentProfile, agent.Copy) {
		p := f.agentProfile(f.user.ID, name, engine, model, "", "Review for "+name+".")
		return p, copyOf(p).Named()
	}
	sonnetAgent, sonnet := named("Sonnet", "claude", "claude-sonnet-5-5")
	codexAgent, codex := named("Codex", "codex", "")
	haikuAgent, haiku := named("Haiku", "claude", "claude-haiku-5-5")
	f.must(index, AgentCommand{Op: OpSettings, Engine: "claude", Model: "opus", Reviewers: &[]int64{sonnetAgent.ID, codexAgent.ID, haikuAgent.ID}, Reviews: new(true)})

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
	const first = "985f0301dba5e7b34be866819cd15ad3d8f508ee"
	signOff := func() RunnerEvent {
		return runnerEvent(agent.KindReviewCompleted, "", agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine."})
	}

	require.NoError(t, finish(first))
	var requested agent.ReviewRequested
	lastData(agent.KindReviewRequested, &requested)
	assert.Equal(t, sonnet, requested.Reviewer)
	require.NoError(t, finish("", changes("nil map")))
	lastData(agent.KindReviewRequested, &requested)
	assert.Equal(t, haiku, requested.Reviewer, "the next reviewer that can run")
	assert.Equal(t, 2, requested.Index)
	var skipped agent.ReviewSkipped
	lastData(agent.KindReviewSkipped, &skipped)
	assert.Equal(t, agent.ReviewSkipped{Reviewer: codex, Reason: agent.ReviewNotConnected}, skipped)
	assert.Equal(t, agent.StatusQueued, f.task(index).Status)

	f.must(index, AgentCommand{Op: OpStop}) // a reviewer after an answered one resumes
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, finish("", changes("typo", "no test")))
	var fixes agent.ReviewFixes
	lastData(agent.KindReviewFixes, &fixes)
	assert.Equal(t, []agent.ReviewSummary{
		{Reviewer: sonnet, Verdict: agent.VerdictChangesNeeded, Summary: "Not yet."},
		{Reviewer: haiku, Verdict: agent.VerdictChangesNeeded, Summary: "Not yet."},
	}, fixes.Reviews)
	require.Len(t, fixes.Findings, 3)
	assert.Equal(t, []int{1, 2, 3}, []int{fixes.Findings[0].ID, fixes.Findings[1].ID, fixes.Findings[2].ID})
	assert.Equal(t, []int{0, 1, 1}, []int{fixes.Findings[0].Reviewer, fixes.Findings[1].Reviewer, fixes.Findings[2].Reviewer})
	assert.Equal(t, &agent.ReviewFix{Round: 1, Findings: 3}, func() *agent.ReviewFix {
		turn, _, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
		require.NoError(t, err)
		return turn.Fix
	}())

	require.NoError(t, finish("62fb502a7172d4453f0322a2cc85bddffa57f07a")) // the fix
	require.NoError(t, finish("", changes("still")))                       // sonnet's re-check
	require.NoError(t, finish("", signOff()))                              // haiku's
	lastData(agent.KindReviewFixes, &fixes)
	assert.Equal(t, 2, fixes.Round)
	assert.Equal(t, []agent.ReviewSummary{{Reviewer: sonnet, Verdict: agent.VerdictChangesNeeded, Summary: "Not yet."}}, fixes.Reviews, "only the reviews that want changes")
	require.NoError(t, finish("90c1019714259b24fb81711d4416ac0f18667dfa"))
	require.NoError(t, finish("", signOff()))
	require.NoError(t, finish("", signOff()))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "every reviewer signed off")
	assert.Empty(t, f.task(index).ReviewStalled)
}
