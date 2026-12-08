// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f *agentsFixture) repoDefault(repoID int64) *anorak_model.AgentRepoDefault {
	f.t.Helper()
	r, err := anorak_model.GetAgentRepoDefault(f.ctx, f.user.ID, repoID)
	require.NoError(f.t, err)
	return r
}

// TestRepoDefaults: a person sets their own row for a repo they may start tasks in, field by field; a new task there
// runs as its agent while its engine can run, with its reviewers; deleting an agent falls rows back, with warnings, also
// rows on repos the person no longer sees; the tick adds the row and unticking removes it when nothing else is left.
func TestRepoDefaults(t *testing.T) {
	f := newAgentsFixture(t)
	goAgent := f.agentProfile(f.user.ID, "Go", "claude", "opus", "", "")
	sec := f.agentProfile(f.user.ID, "Sec", "claude", "", "", "")
	docs := f.agentProfile(f.user.ID, "Docs", "claude", "", "", "")
	quick := f.agentProfile(f.user.ID, "Quick", "codex", "", "", "") // the host has no codex
	foreign := f.agentProfile(4, "Theirs", "claude", "", "", "")
	require.NoError(t, SetAgentLists(f.ctx, f.user.ID, &AgentLists{Coding: []int64{goAgent.ID}, Reviewers: []int64{sec.ID, docs.ID}}))
	id := func(v int64) *int64 { return &v }
	save := func(changes ...*RepoDefaultChange) error {
		return SaveRepoDefaults(f.ctx, f.user, &RepoDefaultsSave{Rows: changes})
	}

	for _, c := range []*RepoDefaultChange{
		{RepoID: 1, CodingAgent: id(foreign.ID)},
		{RepoID: 1, SetReviewers: true, Reviewers: []int64{}},
		{RepoID: 1, SetReviewers: true, Reviewers: []int64{sec.ID, sec.ID}},
		{RepoID: 2, CodingAgent: id(goAgent.ID)}, // user2/repo2 runs no agents
		{RepoID: 6, CodingAgent: id(goAgent.ID)}, // user10's private repo
		{RepoID: 9999, CodingAgent: id(goAgent.ID)},
	} {
		err := save(c)
		assertAgentErr(t, err, "invalid")
		if ae, ok := errors.AsType[*AgentError](err); ok {
			assert.Equal(t, c.RepoID, ae.Current["repo"], "the refusal names the repo")
			if c.RepoID != 1 {
				assert.Equal(t, "you can't start tasks in that repository", ae.Msg, "the same for a repo that's missing or private, naming neither")
			}
		}
	}
	assert.Nil(t, f.repoDefault(1), "a refusal saves nothing")

	require.NoError(t, save(&RepoDefaultChange{RepoID: 1, CodingAgent: id(docs.ID), SetReviewers: true, Reviewers: []int64{sec.ID}}))
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, goAgent.ID))
	require.NoError(t, save(&RepoDefaultChange{RepoID: 1, SetReviewers: true, Reviewers: []int64{docs.ID}})) // a stale card changed only the reviewers
	row := f.repoDefault(1)
	assert.Equal(t, []any{goAgent.ID, true, []int64{docs.ID}}, []any{row.CodingAgent, row.OnlyReviewers, row.Reviewers}, "the tick's agent stays")

	task := f.task(f.must(0, AgentCommand{Op: OpCreate, Title: "Row", BaseBranch: "master", Text: "x"}).Index)
	assert.Equal(t, goAgent.ID, task.Agent.ID, "the row's agent")
	if assert.Len(t, task.Reviewers, 1) {
		assert.Equal(t, docs.ID, task.Reviewers[0].ID, "the row's reviewers")
	}
	task = f.task(f.must(0, AgentCommand{Op: OpCreate, Title: "Pick", BaseBranch: "master", Text: "x", Agent: sec.ID}).Index)
	assert.Equal(t, sec.ID, task.Agent.ID, "the composer's pick wins")
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, quick.ID))
	task = f.task(f.must(0, AgentCommand{Op: OpCreate, Title: "Codex", BaseBranch: "master", Text: "x"}).Index)
	assert.Equal(t, goAgent.ID, task.Agent.ID, "an agent the host can't run gives way to the first Coding agent that it can")

	require.NoError(t, save(&RepoDefaultChange{RepoID: 1, CodingAgent: id(docs.ID), SetReviewers: true, Reviewers: []int64{sec.ID, docs.ID}}))
	hidden := &anorak_model.AgentRepoDefault{OwnerID: f.user.ID, RepoID: 2, CodingAgent: docs.ID} // a repo they no longer start tasks in
	require.NoError(t, anorak_model.SaveAgentRepoDefault(f.ctx, hidden))
	uses, err := GetAgentProfileUses(f.ctx, f.user.ID, docs.ID)
	require.NoError(t, err)
	assert.Len(t, uses.Repos, 2)
	named, _, err := NamedRepoUses(f.ctx, f.user, uses.Repos)
	require.NoError(t, err)
	assert.Equal(t, []RepoUse{{RepoID: 1, Coding: true, Reviewer: true, ReviewersLeft: []int64{sec.ID}}}, named, "only repos they still start tasks in are named")
	rows, err := ListRepoDefaults(f.ctx, f.user)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "nor listed")

	_, err = DeleteAgentProfile(f.ctx, f.user.ID, docs.ID)
	require.NoError(t, err)
	row = f.repoDefault(1)
	assert.Equal(t, []any{int64(0), "Docs", true, []int64{sec.ID}, ""}, []any{row.CodingAgent, row.CodingGone, row.OnlyReviewers, row.Reviewers, row.ReviewersGone})
	assert.Equal(t, int64(0), f.repoDefault(2).CodingAgent, "the hidden row falls back too")
	_, err = DeleteAgentProfile(f.ctx, f.user.ID, sec.ID)
	require.NoError(t, err)
	row = f.repoDefault(1)
	assert.Equal(t, []any{false, "Sec"}, []any{row.OnlyReviewers, row.ReviewersGone}, "an emptied list goes back to their Reviewers")

	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, goAgent.ID))
	assert.Equal(t, []string{"", "Sec"}, []string{f.repoDefault(1).CodingGone, f.repoDefault(1).ReviewersGone}, "the tick clears only its own warning")
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, 0))
	assert.NotNil(t, f.repoDefault(1), "unticking keeps a row with a warning to show")
	require.NoError(t, save(&RepoDefaultChange{RepoID: 1, SetReviewers: true}))
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, goAgent.ID))
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, 0))
	assert.Nil(t, f.repoDefault(1), "unticking removes a row left with nothing")

	// a row written while its repo was deleted is pruned by the next write
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentRepoDefault{OwnerID: f.user.ID, RepoID: 999}))
	require.NoError(t, SetRepoDefaultAgent(f.ctx, f.user, f.repo, goAgent.ID))
	assert.Nil(t, f.repoDefault(999))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	assert.Nil(t, f.repoDefault(1), "deleting the repo deletes its rows")
}

func TestDefaultEngines(t *testing.T) {
	profiles := []*anorak_model.AgentProfile{{ID: 1, Engine: "claude"}, {ID: 2, Engine: "codex"}}
	defaults := []*anorak_model.AgentRepoDefault{{RepoID: 10, CodingAgent: 2}, {RepoID: 11, CodingAgent: 9}, {RepoID: 12}}
	perRepo, fallback := defaultEngines(profiles, []int64{1, 2}, defaults)
	assert.Equal(t, map[int64]string{10: "codex"}, perRepo) // a deleted agent or none leaves the repo on the fallback
	assert.Equal(t, "claude", fallback)
	_, fallback = defaultEngines(profiles, nil, nil)
	assert.Empty(t, fallback)
}
