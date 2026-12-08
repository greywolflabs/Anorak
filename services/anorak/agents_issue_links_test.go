// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeLinks writes one event to a task, or for index 0 to a new one.
func writeLinks(t *testing.T, f *agentsFixture, index int64, actor agent.Actor, kind agent.Kind, data any) (int64, error) {
	t.Helper()
	if index == 0 {
		var err error
		index, err = anorak_model.NextAgentTaskIndex(f.ctx, f.repo.ID)
		require.NoError(t, err)
	}
	b, _ := json.Marshal(data)
	_, err := appendAgentTask(f.ctx, f.repo, index, func(*anorak_model.AgentTask) (*writePlan, error) {
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: actor, Data: b}}}, nil
	})
	return index, err
}

// linkRows are a task's link rows, marked ones too, as issue: closes.
func linkRows(t *testing.T, f *agentsFixture, index int64) map[int64]bool {
	t.Helper()
	var links []*anorak_model.AgentIssueLink
	require.NoError(t, db.GetEngine(f.ctx).Where("task_id = ?", f.task(index).ID).Find(&links))
	rows := map[int64]bool{}
	for _, l := range links {
		rows[l.IssueID] = l.Closes
	}
	return rows
}

func TestAgentIssueLinkProjection(t *testing.T) {
	f := newAgentsFixture(t)
	user := agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}
	created := agent.TaskCreated{Title: "T", BaseBranch: "master", Engine: "claude", DriverID: f.user.ID, Issues: []agent.IssueLink{{IssueID: 1, Closes: true}, {IssueID: 999999, Closes: true}}}
	index, err := writeLinks(t, f, 0, user, agent.KindTaskCreated, created)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{1: true}, linkRows(t, f, index), "a link to a missing issue is skipped, never damage")

	_, err = writeLinks(t, f, index, user, agent.KindIssueLinked, agent.IssueLink{IssueID: 4, Closes: true})
	require.NoError(t, err)
	_, err = writeLinks(t, f, index, user, agent.KindIssueLinked, agent.IssueLink{IssueID: 1})
	require.NoError(t, err)
	links, err := anorak_model.AgentIssueLinks(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	require.Len(t, links, 2)
	links[0].ID = 0
	assert.Equal(t, anorak_model.AgentIssueLink{OwnerID: 2, RepoID: 1, TaskID: links[0].TaskID, IssueID: 1, IssueRepoID: 1, Seq: 1}, *links[0], "a closes change keeps the link's place")
	assert.EqualValues(t, 2, links[1].IssueRepoID)

	_, err = writeLinks(t, f, index, user, agent.KindIssueUnlinked, agent.IssueUnlinked{IssueID: 4})
	require.NoError(t, err)
	_, err = writeLinks(t, f, index, user, agent.KindIssueUnlinked, agent.IssueUnlinked{IssueID: 5})
	require.NoError(t, err, "unlinking an issue without a link changes nothing")
	assert.Equal(t, map[int64]bool{1: false}, linkRows(t, f, index))
	_, err = writeLinks(t, f, index, user, agent.KindIssueLinked, agent.IssueLink{IssueID: 4})
	require.NoError(t, err)
	links, err = anorak_model.AgentIssueLinks(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	assert.Equal(t, f.task(index).HeadSeq, links[1].Seq, "a link added again takes the place of a new one")

	system := agent.Actor{Type: agent.ActorSystem}
	for name, w := range map[string]struct {
		actor agent.Actor
		kind  agent.Kind
		data  any
	}{
		"a link from the system":           {system, agent.KindIssueLinked, agent.IssueLink{IssueID: 5}},
		"an unlink from the system no why": {system, agent.KindIssueUnlinked, agent.IssueUnlinked{IssueID: 1}},
		"a person's unlink with a reason":  {user, agent.KindIssueUnlinked, agent.IssueUnlinked{IssueID: 1, Reason: agent.IssueUnlinkTransferred}},
		"no issue":                         {user, agent.KindIssueLinked, agent.IssueLink{}},
	} {
		_, err := writeLinks(t, f, index, w.actor, w.kind, w.data)
		assert.ErrorIs(t, err, agent.ErrDamaged, name)
	}
	twice := created
	twice.Issues = []agent.IssueLink{{IssueID: 1}, {IssueID: 1}}
	_, err = writeLinks(t, f, 0, user, agent.KindTaskCreated, twice)
	assert.ErrorIs(t, err, agent.ErrDamaged, "an issue twice")
	eleven := created
	eleven.Issues = make([]agent.IssueLink, agent.MaxIssueLinks+1)
	for i := range eleven.Issues {
		eleven.Issues[i].IssueID = int64(i + 1)
	}
	_, err = writeLinks(t, f, 0, user, agent.KindTaskCreated, eleven)
	assert.ErrorIs(t, err, agent.ErrDamaged, "more than the limit")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.Equal(t, map[int64]bool{1: false, 4: false}, linkRows(t, f, index), "a rebuild from refs gives the same rows")
}

func TestAgentIssueLinkCleanup(t *testing.T) {
	f := newAgentsFixture(t)
	user := agent.Actor{Type: agent.ActorUser, UserID: f.user.ID}
	start := func(issues ...int64) int64 {
		created := agent.TaskCreated{Title: "T", BaseBranch: "master", Engine: "claude", DriverID: f.user.ID}
		for _, issue := range issues {
			created.Issues = append(created.Issues, agent.IssueLink{IssueID: issue, Closes: true})
		}
		index, err := writeLinks(t, f, 0, user, agent.KindTaskCreated, created)
		require.NoError(t, err)
		return index
	}

	deleted := start(1, 4)
	_, err := anorak_model.DeleteAgentTaskRows(f.ctx, f.task(deleted))
	require.NoError(t, err)
	n, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Count(new(anorak_model.AgentIssueLink))
	require.NoError(t, err)
	assert.Zero(t, n, "a deleted task's links go")

	index := start(1, 4, 5)
	(&Notifier{}).DeleteIssue(f.ctx, f.user, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5}))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 2)) // the issue's repo, not the task's
	assert.Equal(t, map[int64]bool{1: true}, linkRows(t, f, index), "links to a deleted issue and into a deleted repo go")
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentIssueLink{OwnerID: 2, RepoID: 1, TaskID: f.task(index).ID, IssueID: 999999, IssueRepoID: 1}))
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, map[int64]bool{1: true}, linkRows(t, f, index), "reconciliation removes a link whose issue is gone")

	moved := start(7)
	require.NoError(t, anorak_model.MoveAgentRowsToOwner(f.ctx, f.repo.ID, f.repo.OwnerID))
	links, err := anorak_model.AgentIssueLinks(f.ctx, f.task(moved).ID)
	require.NoError(t, err)
	assert.Empty(t, links, "a transfer hides the links at once")
	assert.Equal(t, map[int64]bool{7: true}, linkRows(t, f, moved), "and reconciliation unlinks them")
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Empty(t, linkRows(t, f, moved))
	assert.Equal(t, 1, countKind(t, f, moved, agent.KindIssueUnlinked), "as the system, so a rebuild doesn't bring them back")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.Empty(t, linkRows(t, f, moved))
}
