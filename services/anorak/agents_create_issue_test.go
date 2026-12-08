// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentLeaseCreateIssue: a build turn's create_issue posts the issue as the driver with its marker, links it by an
// issue.created, answers a retried call with the same issue, and refuses past its limits, an unknown label and a repo
// the task doesn't link; reconciliation writes the event a crash left out, a rebuild restores the rows, and the marker
// outlives its task but not its issue.
func TestAgentLeaseCreateIssue(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentMadeIssue)))
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.False(t, lease.CreateIssue, "a planning turn")
	create := func(in agent.IssueCreate) (*agent.IssueCreatedAnswer, error) {
		return AgentLeaseCreateIssue(f.ctx, runner, lease.Attempt, lease.Gen, in)
	}
	_, err = create(agent.IssueCreate{Title: "Follow up", CallID: "c0"})
	assertAgentErr(t, err, "refused")

	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	offered, err := leaseCreateIssue(f.ctx, f.repo, turn)
	require.NoError(t, err)
	assert.True(t, offered)

	a, err := create(agent.IssueCreate{Title: "Follow up", Body: "Tidy the docs", CallID: "c1"})
	require.NoError(t, err)
	assert.Equal(t, "user2/repo1", a.Repo)
	assert.True(t, a.Linked)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: f.repo.ID, Index: a.Number})
	assert.Equal(t, f.user.ID, issue.PosterID, "posted as the driver")
	m, has, err := anorak_model.GetAgentMadeIssue(f.ctx, issue.ID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, agent.MadeIssueTool, m.Kind)
	assert.True(t, m.Noted)
	assert.Equal(t, map[int64]bool{issue.ID: true}, linkRows(t, f, index))

	again, err := create(agent.IssueCreate{Title: "Something else", Labels: []string{"label1"}, Repo: "user2/unlinked", CallID: "c1"})
	require.NoError(t, err)
	assert.Equal(t, a.Number, again.Number, "the same call answers the issue it made, whatever the links are now")
	assert.Empty(t, again.LabelsLeftOut, "the owner may set labels")
	assert.Len(t, madeIssueEvents(t, f, index), 1)
	_, err = db.GetEngine(f.ctx).ID(m.ID).Cols("issue_repo_id").Update(&anorak_model.AgentMadeIssue{IssueRepoID: 6}) // user10's private repo
	require.NoError(t, err)
	_, err = create(agent.IssueCreate{Title: "Follow up", CallID: "c1"})
	assertAgentErr(t, err, "refused") // a driver who lost access isn't told the issue
	_, err = db.GetEngine(f.ctx).ID(m.ID).Cols("issue_repo_id").Update(&anorak_model.AgentMadeIssue{IssueRepoID: 1})
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	_, err = create(agent.IssueCreate{Title: "x", CallID: "c9"})
	assertAgentErr(t, err, "fenced") // a driver who can't sign in ends the lease
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	require.NoError(t, err)

	b, err := create(agent.IssueCreate{Title: "Later", Labels: []string{"label1"}, Closes: new(false), CallID: "c2"})
	require.NoError(t, err)
	labelled := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: f.repo.ID, Index: b.Number})
	unittest.AssertExistsAndLoadBean(t, &issues_model.IssueLabel{IssueID: labelled.ID, LabelID: 1})
	assert.False(t, linkRows(t, f, index)[labelled.ID], "a follow-up stays open on merge")
	_, leftOut, err := issueLabels(f.ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), f.repo, []string{"label1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"label1"}, leftOut, "a reader can't set labels")

	_, err = create(agent.IssueCreate{Title: "x", Labels: []string{"nope"}, CallID: "c3"})
	assertAgentErr(t, err, "invalid")
	_, err = create(agent.IssueCreate{Title: "x", Repo: "user2/repo2", CallID: "c3"})
	assertAgentErr(t, err, "invalid")
	_, err = create(agent.IssueCreate{Title: "two\nlines", CallID: "c3"})
	assertAgentErr(t, err, "invalid")

	task := f.task(index)
	var fakes []*anorak_model.AgentMadeIssue
	for i := range agent.MaxToolIssues - 2 {
		fakes = append(fakes, &anorak_model.AgentMadeIssue{IssueID: 1000 + int64(i), TaskID: task.ID, TaskRepoID: f.repo.ID, Kind: agent.MadeIssueTool, CallKey: fmt.Sprint("fake", i), Noted: true})
	}
	require.NoError(t, db.Insert(f.ctx, fakes))
	_, err = create(agent.IssueCreate{Title: "x", CallID: "c3"})
	assertAgentErr(t, err, "too_many")
	_, err = db.GetEngine(f.ctx).Where(builder.Like{"call_key", "fake%"}).Delete(new(anorak_model.AgentMadeIssue))
	require.NoError(t, err)
	var links []*anorak_model.AgentIssueLink
	for i := range agent.MaxIssueLinks - 2 {
		links = append(links, &anorak_model.AgentIssueLink{OwnerID: 2, RepoID: 1, TaskID: task.ID, IssueID: 2000 + int64(i), IssueRepoID: 1})
	}
	require.NoError(t, db.Insert(f.ctx, links))
	_, err = create(agent.IssueCreate{Title: "x", CallID: "c3"})
	assertAgentErr(t, err, "too_many_links")
	_, err = db.GetEngine(f.ctx).Where("issue_id >= 2000").Delete(new(anorak_model.AgentIssueLink))
	require.NoError(t, err)

	// a crash after the issue's transaction leaves its marker without an event
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentMadeIssue{IssueID: 1, IssueRepoID: 1, TaskID: task.ID, TaskRepoID: f.repo.ID, TaskIndex: index, Kind: agent.MadeIssueTool, Closes: true, CallKey: "crashed"}))
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Len(t, madeIssueEvents(t, f, index), 3)
	assert.True(t, linkRows(t, f, index)[1])

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.Equal(t, map[int64]bool{issue.ID: true, labelled.ID: false, 1: true}, linkRows(t, f, index), "a rebuild from refs gives the same links")
	m, has, err = anorak_model.GetAgentMadeIssue(f.ctx, labelled.ID)
	require.NoError(t, err)
	require.True(t, has, "and the markers")
	assert.Equal(t, f.task(index).ID, m.TaskID)

	_, err = anorak_model.DeleteAgentTaskRows(f.ctx, f.task(index))
	require.NoError(t, err)
	m, _, err = anorak_model.GetAgentMadeIssue(f.ctx, labelled.ID)
	require.NoError(t, err)
	assert.Zero(t, m.TaskID, "the marker outlives its task, naming none")
	(&Notifier{}).DeleteIssue(f.ctx, f.user, labelled)
	unittest.AssertNotExistsBean(t, &anorak_model.AgentMadeIssue{IssueID: labelled.ID}) // but not its issue
}

// TestCantPostIssue: who may post an issue as by hand, the rule create_issue and its lease flag follow.
func TestCantPostIssue(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	repo1 := func() *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	}
	archived, noIssues := repo1(), repo1()
	archived.IsArchived = true
	noIssues.Units = []*repo_model.RepoUnit{{RepoID: 1, Type: unit_model.TypeCode}}
	for name, c := range map[string]struct {
		user *user_model.User
		repo *repo_model.Repository
		why  string
	}{
		"the owner":            {user2, repo1(), ""},
		"a reader":             {user4, repo1(), ""},
		"archived":             {user2, archived, "user2/repo1 is archived"},
		"issues off":           {user2, noIssues, "user2/repo1 has no issues here"},
		"a private repo":       {user4, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}), "user4 can't read the issues of user2/repo2"},
		"blocked by the owner": {unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 29}), repo1(), "user29 is blocked by the owner of user2/repo1"},
	} {
		bar, err := cantPostIssue(ctx, c.user, c.repo)
		require.NoError(t, err)
		assert.Equal(t, c.why, bar.why, name)
		assert.Equal(t, c.why == "", bar.code == "", name)
	}
}

// madeIssueEvents are the issue.created events of a task.
func madeIssueEvents(t *testing.T, f *agentsFixture, index int64) []agent.IssueCreated {
	t.Helper()
	task := f.task(index)
	events, _, err := listAgentEventsUntil(f.ctx, f.resolved(), task, 0, task.HeadSeq, 0)
	require.NoError(t, err)
	var out []agent.IssueCreated
	for _, e := range events {
		if e.Kind == agent.KindIssueCreated {
			var d agent.IssueCreated
			require.NoError(t, json.Unmarshal(e.Data, &d))
			out = append(out, d)
		}
	}
	return out
}

func TestAgentIssueCreatedDamage(t *testing.T) {
	f := newAgentsFixture(t)
	user := agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}
	system := agent.Actor{Type: agent.ActorSystem}
	index, err := writeLinks(t, f, 0, user, agent.KindTaskCreated, agent.TaskCreated{Title: "T", BaseBranch: "master", Engine: "claude", DriverID: f.user.ID})
	require.NoError(t, err)
	for name, w := range map[string]struct {
		actor agent.Actor
		data  agent.IssueCreated
	}{
		"from a person": {user, agent.IssueCreated{IssueID: 1, Kind: agent.MadeIssueTool}},
		"no issue":      {system, agent.IssueCreated{Kind: agent.MadeIssueTool}},
		"unknown kind":  {system, agent.IssueCreated{IssueID: 1, Kind: "label"}},
	} {
		_, err := writeLinks(t, f, index, w.actor, agent.KindIssueCreated, w.data)
		assert.ErrorIs(t, err, agent.ErrDamaged, name)
	}
}
