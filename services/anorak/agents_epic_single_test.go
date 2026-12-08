// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// collaborator makes user 4 a write collaborator of the fixture's repo, who can't make projects for its owner.
func collaborator(t *testing.T, f *agentsFixture) (*user_model.User, access_model.Permission) {
	u := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: u.ID, Mode: perm.AccessModeWrite}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, u.ID))
	p, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, u)
	require.NoError(t, err)
	return u, p
}

func issueGone(t *testing.T, id int64) bool {
	_, err := issues_model.GetIssueByID(t.Context(), id)
	return issues_model.IsErrIssueNotExist(err)
}

func commitCount(t *testing.T, f *agentsFixture, index int64) int {
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	return len(commits)
}

// TestAgentEpicSingle: the maker's driver makes an epic single: untouched step issues are deleted, a touched one closed
// with a comment, the board goes, the checklist is removed and the epic links with closes on again; others may not, a
// retry answers the same, and a started step refuses it.
func TestAgentEpicSingle(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	epicIssue := issueByID(t, epic.IssueID)
	other, otherPerm := collaborator(t, f)
	touched := issueByID(t, steps[2].IssueID)
	_, err := issue_service.CreateIssueComment(f.ctx, other, f.repo, touched, "I'll take this one", nil)
	require.NoError(t, err)

	assertAgentErr(t, MakeEpicSingle(f.ctx, other, otherPerm, f.repo, epicIssue, "k0"), "forbidden")
	epic.State = anorak_model.EpicUnmaking
	require.NoError(t, anorak_model.UpdateAgentEpicCols(f.ctx, epic, "state"))
	assertAgentErr(t, MakeEpicSingle(f.ctx, other, otherPerm, f.repo, epicIssue, "k0"), "forbidden")
	assert.False(t, issueGone(t, steps[1].IssueID), "nobody else carries a half-done one on")
	may, err := MayMakeEpicSingle(f.ctx, f.user, f.perm, epic)
	require.NoError(t, err)
	assert.True(t, may)

	require.NoError(t, MakeEpicSingle(f.ctx, f.user, f.perm, f.repo, epicIssue, "k1"))
	assert.True(t, issueGone(t, steps[0].IssueID), "step 1, linked to the maker alone")
	assert.True(t, issueGone(t, steps[1].IssueID))
	closed := issueByID(t, touched.ID)
	assert.True(t, closed.IsClosed)
	said, err := db.Exist[issues_model.Comment](f.ctx, builder.Eq{"issue_id": touched.ID, "content": fmt.Sprintf("Not needed: #%d is a single issue again", epicIssue.Index)})
	require.NoError(t, err)
	assert.True(t, said)
	_, err = project_model.GetProjectByID(f.ctx, epic.ProjectID)
	assert.True(t, project_model.IsErrProjectNotExist(err), "it held nothing but the epic's issues")
	assert.NotContains(t, issueByID(t, epicIssue.ID).Content, "anorak:steps")
	assert.Equal(t, map[int64]bool{epicIssue.ID: true}, linkRows(t, f, index))
	assert.Equal(t, []agent.Kind{agent.KindIssueUnlinked, agent.KindIssueLinked, agent.KindEpicUnmade}, lastCommitKinds(t, f, index))
	view, err := IssueEpic(f.ctx, f.user, epicIssue)
	require.NoError(t, err)
	assert.Nil(t, view)
	_, has, err := anorak_model.GetTaskEpic(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	assert.False(t, has, "the task may make an epic again")

	singleIssue, singleIndex := epicIssue, index
	commits := commitCount(t, f, index)
	require.NoError(t, MakeEpicSingle(f.ctx, f.user, f.perm, f.repo, epicIssue, "k1"))
	assert.Equal(t, commits, commitCount(t, f, index), "a retry answers the same")

	index, revision = plannedTask(t, f, epicSteps[:2])
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps = taskEpic(t, f, index)
	_, err = issues_model.CloseIssue(f.ctx, issueByID(t, steps[1].IssueID), f.user)
	require.NoError(t, err)
	assertAgentErr(t, MakeEpicSingle(f.ctx, f.user, f.perm, f.repo, issueByID(t, epic.IssueID), "k2"), "steps_started")
	may, err = MayMakeEpicSingle(f.ctx, f.user, f.perm, epic)
	require.NoError(t, err)
	assert.False(t, may)

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // last: it takes the repo's host too
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.Equal(t, map[int64]bool{singleIssue.ID: true}, linkRows(t, f, singleIndex), "a rebuild from refs gives the same link")
}

// TestAgentEpicMoveBoard: a board in the repo moves to the owner for someone who may make the owner's projects, with
// the same cards, and the repo's board goes; Gitea's org rule counts Projects write on one of the org's repos.
func TestAgentEpicMoveBoard(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	epicIssue := issueByID(t, epic.IssueID)
	require.NoError(t, project_model.DeleteProjectByID(f.ctx, epic.ProjectID))
	other, otherPerm := collaborator(t, f)
	epic.ProjectDecided, epic.ProjectID = false, 0
	require.NoError(t, makeEpicBoard(f.ctx, f.repo, epic, epicIssue, other, steps))
	require.Equal(t, anorak_model.EpicBoardRepo, epic.ProjectNote)
	repoBoard := epic.ProjectID

	assertAgentErr(t, MoveEpicBoard(f.ctx, other, otherPerm, f.repo, epicIssue), "forbidden")
	require.NoError(t, MoveEpicBoard(f.ctx, f.user, f.perm, f.repo, epicIssue))
	moved, _ := taskEpic(t, f, index)
	assert.Empty(t, moved.ProjectNote)
	p, err := project_model.GetProjectByID(f.ctx, moved.ProjectID)
	require.NoError(t, err)
	assert.Equal(t, f.user.ID, p.OwnerID)
	assert.Equal(t, f.user.ID, p.CreatorID, "whoever moved it")
	for issue, col := range map[int64]int64{epicIssue.ID: moved.ColDoing, steps[0].IssueID: moved.ColDoing, steps[1].IssueID: moved.ColTodo} {
		has, err := db.Exist[project_model.ProjectIssue](f.ctx, builder.Eq{"issue_id": issue, "project_id": p.ID, "project_board_id": col})
		require.NoError(t, err)
		assert.True(t, has, issue)
	}
	_, err = project_model.GetProjectByID(f.ctx, repoBoard)
	assert.True(t, project_model.IsErrProjectNotExist(err))
	require.NoError(t, MoveEpicBoard(f.ctx, f.user, f.perm, f.repo, epicIssue))
	again, _ := taskEpic(t, f, index)
	assert.Equal(t, moved.ProjectID, again.ProjectID, "moving the owner's board changes nothing")

	org := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
	for id, want := range map[int64]bool{2: true, 4: true, 5: false} { // owner, team1 with Projects write, not a member
		ok, err := mayMakeOwnerProject(f.ctx, org, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}))
		require.NoError(t, err)
		assert.Equal(t, want, ok, id)
	}
}

// TestAgentEpicCleanup: a step issue deleted by hand leaves the checklist, an epic issue deleted by hand takes the epic's
// rows, and a board deleted by hand is forgotten on the next pass.
func TestAgentEpicCleanup(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	step3 := issueByID(t, steps[2].IssueID)
	require.NoError(t, issue_service.DeleteIssue(f.ctx, f.user, step3))
	(&Notifier{}).DeleteIssue(f.ctx, f.user, step3)
	require.NoError(t, syncEpicCards(f.ctx, epic.ID))
	_, left := taskEpic(t, f, index)
	assert.Len(t, left, 2)
	assert.NotContains(t, issueByID(t, epic.IssueID).Content, fmt.Sprintf("#%d\n", step3.Index))

	require.NoError(t, project_model.DeleteProjectByID(f.ctx, epic.ProjectID))
	require.NoError(t, ReconcileAgents(f.ctx))
	forgot, _ := taskEpic(t, f, index)
	assert.Zero(t, forgot.ProjectID)
	assert.Equal(t, anorak_model.EpicBoardDeleted, forgot.ProjectNote)

	epicIssue := issueByID(t, epic.IssueID)
	require.NoError(t, issue_service.DeleteIssue(f.ctx, f.user, epicIssue))
	(&Notifier{}).DeleteIssue(f.ctx, f.user, epicIssue)
	_, has, err := anorak_model.GetTaskEpic(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	assert.False(t, has)
	_, has, err = anorak_model.GetIssueEpicStep(f.ctx, steps[0].IssueID)
	require.NoError(t, err)
	assert.False(t, has, "its steps stay as plain issues")
	assert.False(t, issueGone(t, steps[0].IssueID))
}
