// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeaseEpic: a step task's lease carries its epic, kept with the attempt, with the steps' states and the body
// without the checklist; a step task makes no issue of its own and isn't offered set_steps; the first step link with
// closes on wins; an epic not made or whose issue is gone gives none, and one some reader of the task can't read gives
// only its ID.
func TestAgentLeaseEpic(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	maker, revision := plannedTask(t, f, epicSteps)
	f.must(maker, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, maker)
	epicIssue := issueByID(t, epic.IssueID)
	require.Contains(t, epicIssue.Content, "<!-- anorak:steps -->")

	made, err := buildLeaseEpic(f.ctx, f.repo, f.task(maker))
	require.NoError(t, err)
	require.NotNil(t, made)
	assert.Equal(t, 1, made.Step, "the maker does step 1")
	assert.NotContains(t, made.Body, "anorak:steps")
	assert.Contains(t, made.Body, "Made by Anorak task")

	index := f.create()
	user := agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}
	linkIssue := func(id int64, closes bool) {
		_, err := writeLinks(t, f, index, user, agent.KindIssueLinked, agent.IssueLink{IssueID: id, Closes: closes})
		require.NoError(t, err)
	}
	link := func(closes bool) { linkIssue(steps[1].IssueID, closes) }
	linkIssue(1, true) // an issue that is no step comes first
	built := func(repo *repo_model.Repository) *agent.LeaseEpic {
		e, err := buildLeaseEpic(f.ctx, repo, f.task(index))
		require.NoError(t, err)
		return e
	}
	link(true)
	linkIssue(steps[2].IssueID, true) // a later step link doesn't win
	stepIssue := func(i int) *agent.EpicStep {
		issue := issueByID(t, steps[i].IssueID)
		return &agent.EpicStep{Number: i + 1, Issue: issue.Index, Title: issue.Title}
	}
	want := []agent.EpicStep{*stepIssue(0), *stepIssue(1), *stepIssue(2)}
	want[0].State, want[1].State, want[2].State = StepDoing, StepDoing, StepDoing
	attempt, gen := f.lease(index)
	keepAttemptContext(f.ctx, f.repo, attempt)
	lease, err := leaseOf(f.ctx, f.repo, attempt, gen, time.Now().Add(time.Minute), nil)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseEpic{Issue: epicIssue.ID, Repo: f.repo.FullName(), Number: epicIssue.Index, Title: epicIssue.Title, Body: made.Body, Step: 2, Steps: want}, lease.Epic,
		"the attempt keeps it for its lease")

	has, err := hasTaskIssue(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	assert.True(t, has, "the step is its issue, so it makes none")
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	offered, err := leaseSetSteps(f.ctx, f.repo, f.task(index), turn)
	require.NoError(t, err)
	assert.False(t, offered, "a step task makes no epic")

	link(false)
	assert.Equal(t, 3, built(f.repo).Step, "a Refs link isn't the task's step")
	link(true)

	other := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // as if the task were in another repo
	assert.NotNil(t, built(other), "the epic's repo is public")
	_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseEpic{Issue: epicIssue.ID, Private: true}, built(other))
	assert.NotNil(t, built(f.repo), "the task's own repo's readers read it")

	_, err = db.GetEngine(f.ctx).Where(builder.Eq{"id": epic.ID}).Cols("state").Update(&anorak_model.AgentEpic{State: anorak_model.EpicSingle})
	require.NoError(t, err)
	assert.Nil(t, built(f.repo), "no longer an epic")
	_, err = db.GetEngine(f.ctx).Where(builder.Eq{"id": epic.ID}).Cols("state").Update(&anorak_model.AgentEpic{State: anorak_model.EpicReady})
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).ID(epicIssue.ID).Delete(new(issues_model.Issue)) // its rows left behind
	require.NoError(t, err)
	assert.Nil(t, built(f.repo), "its issue is gone")
}
