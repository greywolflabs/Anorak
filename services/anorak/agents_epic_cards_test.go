// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	project_model "gitea.dev/models/project"
	user_model "gitea.dev/models/user"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func cardColumn(t *testing.T, f *agentsFixture, projectID, issueID int64) int64 {
	t.Helper()
	pi, has, err := db.Get[project_model.ProjectIssue](f.ctx, builder.Eq{"project_id": projectID, "issue_id": issueID})
	require.NoError(t, err)
	require.True(t, has)
	return pi.ProjectColumnID
}

func columnComments(t *testing.T, f *agentsFixture, issueID int64) int64 {
	t.Helper()
	n, err := db.GetEngine(f.ctx).Where(builder.Eq{"issue_id": issueID, "type": issues_model.CommentTypeProjectColumn}).Count(new(issues_model.Comment))
	require.NoError(t, err)
	return n
}

func epicByID(t *testing.T, f *agentsFixture, id int64) *anorak_model.AgentEpic {
	t.Helper()
	epic, has, err := anorak_model.GetAgentEpic(f.ctx, id)
	require.NoError(t, err)
	require.True(t, has)
	return epic
}

// setStepStatus closes or reopens a step issue as a person or a merge's Closes would, with the notice that follows.
func setStepStatus(t *testing.T, f *agentsFixture, issueID int64, closed bool, commitID string) {
	t.Helper()
	issue := issueByID(t, issueID)
	if closed {
		require.NoError(t, issue_service.CloseIssue(f.ctx, issue, f.user, commitID))
	} else {
		require.NoError(t, issue_service.ReopenIssue(f.ctx, issue, f.user, commitID))
	}
	(&Notifier{}).IssueChangeStatus(f.ctx, f.user, commitID, issueByID(t, issueID), nil, closed)
}

// TestAgentEpicCards: the step task's status and the step issues' closes move the cards quietly, a person's move holds
// until the state changes, the checklist ticks, and the epic and its project close once every step is closed, again
// only after a step is reopened and closed.
func TestAgentEpicCards(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	assert.Greater(t, epic.CardsSeq, epic.CardsDone, "linking step 1 made its cards due")
	s1, s2, s3 := steps[0].IssueID, steps[1].IssueID, steps[2].IssueID
	sync := func() *anorak_model.AgentEpic {
		t.Helper()
		require.NoError(t, syncEpicCards(f.ctx, epic.ID))
		return epicByID(t, f, epic.ID)
	}

	epic = sync()
	assert.Equal(t, epic.CardsSeq, epic.CardsDone)
	assert.Equal(t, epic.ColDoing, cardColumn(t, f, epic.ProjectID, s1))
	assert.Equal(t, epic.ColTodo, cardColumn(t, f, epic.ProjectID, s2))
	_, steps = taskEpic(t, f, index)
	assert.Equal(t, []string{StepDoing, StepTodo, StepTodo}, []string{steps[0].CardState, steps[1].CardState, steps[2].CardState})

	// a person's move holds while the state stays
	_, err := db.Exec(f.ctx, "UPDATE project_issue SET project_board_id = ? WHERE issue_id = ? AND project_id = ?", epic.ColDone, s2, epic.ProjectID)
	require.NoError(t, err)
	comments := columnComments(t, f, s1)
	f.must(index, AgentCommand{Op: OpClose}) // discarded
	assert.Greater(t, epicByID(t, f, epic.ID).CardsSeq, epic.CardsDone)
	epic = sync()
	assert.Equal(t, epic.ColTodo, cardColumn(t, f, epic.ProjectID, s1), "back to To do")
	assert.Equal(t, epic.ColDone, cardColumn(t, f, epic.ProjectID, s2), "where the person put it")
	assert.Equal(t, comments, columnComments(t, f, s1), "moved without a timeline comment")

	f.must(index, AgentCommand{Op: OpReopen})
	assert.Equal(t, epic.ColDoing, cardColumn(t, f, sync().ProjectID, s1))
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false))
	assert.Equal(t, epic.ColTodo, cardColumn(t, f, sync().ProjectID, s1), "its task deleted")

	// closed by a merge's Closes: Done and ticked
	setStepStatus(t, f, s1, true, "65f1bf27bc3bf70f64657658635e66094edbcb4d")
	epic = sync()
	assert.Equal(t, epic.ColDone, cardColumn(t, f, epic.ProjectID, s1))
	assert.Contains(t, issueByID(t, epic.IssueID).Content, "- [x] #"+issueRef(t, s1))
	assert.False(t, epic.StepsClosed)

	setStepStatus(t, f, s2, true, "")
	setStepStatus(t, f, s3, true, "")
	_, err = issue_service.CreateIssueComment(f.ctx, f.user, f.repo, issueByID(t, epic.IssueID), epicAllDone, nil) // a try whose close failed
	require.NoError(t, err)
	_, err = issue_service.CreateIssueComment(f.ctx, f.user, f.repo, issueByID(t, epic.IssueID), "a comment in between", nil)
	require.NoError(t, err)
	epic = sync()
	assert.True(t, epic.StepsClosed)
	epicIssue := issueByID(t, epic.IssueID)
	assert.True(t, epicIssue.IsClosed)
	assert.Equal(t, 1, allDoneComments(t, f, epicIssue.ID))
	p, err := project_model.GetProjectByID(f.ctx, epic.ProjectID)
	require.NoError(t, err)
	assert.True(t, p.IsClosed)
	assert.Equal(t, epic.ColDone, cardColumn(t, f, epic.ProjectID, epic.IssueID))

	// reopened by a person: a notice alone doesn't close it again; reopening and closing a step does
	require.NoError(t, issue_service.ReopenIssue(f.ctx, epicIssue, f.user, ""))
	require.NoError(t, anorak_model.BumpEpicCards(f.ctx, []int64{epic.ID}, false))
	sync()
	assert.False(t, issueByID(t, epic.IssueID).IsClosed)
	setStepStatus(t, f, s3, false, "")
	assert.False(t, sync().StepsClosed)
	assert.False(t, issueByID(t, epic.IssueID).IsClosed, "reopening a step reopens nothing")
	setStepStatus(t, f, s3, true, "")
	sync()
	assert.True(t, issueByID(t, epic.IssueID).IsClosed)
	assert.Equal(t, 2, allDoneComments(t, f, epic.IssueID))

	// a reopen whose notice was lost: the pass mends the card
	_, err = issues_model.ReopenIssue(f.ctx, issueByID(t, s2), f.user)
	require.NoError(t, err)
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, epic.ColTodo, cardColumn(t, f, epic.ProjectID, s2))
	assert.True(t, issueByID(t, epic.IssueID).IsClosed, "reopening a step reopens nothing")
}

// TestAgentEpicCardsMended: the pass mends a missed notice, a deleted column keeps its cards where they are, an
// incomplete epic doesn't close, and deleting the last open step closes the epic.
func TestAgentEpicCardsMended(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps[:2])
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	require.NoError(t, syncEpicCards(f.ctx, epic.ID))

	_, err := issues_model.CloseIssue(f.ctx, issueByID(t, steps[0].IssueID), f.user) // no notice
	require.NoError(t, err)
	require.NoError(t, ReconcileAgents(f.ctx))
	epic = epicByID(t, f, epic.ID)
	assert.Equal(t, epic.ColDone, cardColumn(t, f, epic.ProjectID, steps[0].IssueID))

	require.NoError(t, project_model.DeleteColumnByID(f.ctx, epic.ColDone))
	require.NoError(t, ReconcileAgents(f.ctx))
	epic = epicByID(t, f, epic.ID)
	assert.Zero(t, epic.ColDone)
	_, err = issues_model.CloseIssue(f.ctx, issueByID(t, steps[1].IssueID), f.user)
	require.NoError(t, err)
	epic.State = anorak_model.EpicIncomplete
	require.NoError(t, anorak_model.UpdateAgentEpicCols(f.ctx, epic, "state"))
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, epic.ColTodo, cardColumn(t, f, epic.ProjectID, steps[1].IssueID), "bound for a deleted column, it stays")
	assert.False(t, issueByID(t, epic.IssueID).IsClosed, "an incomplete epic stays open")

	_, err = issues_model.ReopenIssue(f.ctx, issueByID(t, steps[1].IssueID), f.user)
	require.NoError(t, err)
	epic.State = anorak_model.EpicReady
	require.NoError(t, anorak_model.UpdateAgentEpicCols(f.ctx, epic, "state"))
	require.NoError(t, ReconcileAgents(f.ctx))
	// an editor who can no longer edit the epic leaves it and its board open
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	require.NoError(t, closeDoneEpic(f.ctx, epicByID(t, f, epic.ID)))
	assert.False(t, issueByID(t, epic.IssueID).IsClosed)
	p, err := project_model.GetProjectByID(f.ctx, epic.ProjectID)
	require.NoError(t, err)
	assert.False(t, p.IsClosed)
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	require.NoError(t, err)

	last := issueByID(t, steps[1].IssueID)
	require.NoError(t, issue_service.DeleteIssue(f.ctx, f.user, last))
	(&Notifier{}).DeleteIssue(f.ctx, f.user, last)
	assert.False(t, issueByID(t, epic.IssueID).IsClosed, "the notice only hands it to the worker")
	assert.Contains(t, issueByID(t, epic.IssueID).Content, "#"+strconv.FormatInt(last.Index, 10)+"\n", "nor writes the checklist")
	require.NoError(t, syncEpicCards(f.ctx, epic.ID))
	assert.True(t, issueByID(t, epic.IssueID).IsClosed, "the last open step deleted")
	assert.NotContains(t, issueByID(t, epic.IssueID).Content, "#"+strconv.FormatInt(last.Index, 10)+"\n")
}

func issueRef(t *testing.T, id int64) string {
	t.Helper()
	return strconv.FormatInt(issueByID(t, id).Index, 10)
}

func allDoneComments(t *testing.T, f *agentsFixture, issueID int64) int {
	t.Helper()
	n, err := db.GetEngine(f.ctx).Where(builder.Eq{"issue_id": issueID, "type": issues_model.CommentTypeComment, "content": epicAllDone}).Count(new(issues_model.Comment))
	require.NoError(t, err)
	return int(n)
}
