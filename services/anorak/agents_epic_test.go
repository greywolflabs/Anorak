// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	project_model "gitea.dev/models/project"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

var epicSteps = []agent.Step{{Title: "Models", Text: "Add the tables."}, {Title: "Page"}, {Title: "Docs", Text: "Write them."}}

func cleanEpics(t *testing.T, f *agentsFixture) {
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentMadeIssue), new(anorak_model.AgentEpic), new(anorak_model.AgentEpicStep)))
}

// plannedTask is a task whose plan with steps waits for approval.
func plannedTask(t *testing.T, f *agentsFixture, steps []agent.Step) (int64, string) {
	t.Helper()
	index := f.create()
	attempt, gen := f.lease(index)
	revision := newAgentID()
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, f.task(index).TurnID, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "the plan", Steps: steps}),
		runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{PlanRevision: revision}),
	})
	require.NoError(t, err)
	return index, revision
}

func taskEpic(t *testing.T, f *agentsFixture, index int64) (*anorak_model.AgentEpic, []*anorak_model.AgentEpicStep) {
	t.Helper()
	epic, has, err := anorak_model.GetTaskEpic(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	require.True(t, has)
	steps, err := anorak_model.EpicSteps(f.ctx, epic.ID)
	require.NoError(t, err)
	return epic, steps
}

func lastCommitKinds(t *testing.T, f *agentsFixture, index int64) []agent.Kind {
	t.Helper()
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	var kinds []agent.Kind
	for _, e := range commits[len(commits)-1].Events {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

func issueByID(t *testing.T, id int64) *issues_model.Issue {
	return unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: id})
}

// TestAgentEpicFromPlan: approving a plan with steps makes the epic issue, a step issue per step, the board and the
// checklist, links the epic with closes off and step 1 with closes on, records it all in one batch after the issue
// events, and a rebuild from refs keeps the later steps unlinked.
func TestAgentEpicFromPlan(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})

	epic, steps := taskEpic(t, f, index)
	assert.Equal(t, anorak_model.EpicReady, epic.State)
	assert.Equal(t, agent.EpicFromPlan, epic.MadeFrom)
	assert.Empty(t, epic.Making)
	epicIssue := issueByID(t, epic.IssueID)
	assert.Equal(t, f.user.ID, epicIssue.PosterID)
	assert.Equal(t, "Add dark mode", epicIssue.Title, "titled as the task's issue would be")
	require.Len(t, steps, 3)
	var stepIssues []*issues_model.Issue
	for i, s := range steps {
		issue := issueByID(t, s.IssueID)
		stepIssues = append(stepIssues, issue)
		assert.Equal(t, epicSteps[i].Title, issue.Title)
		assert.True(t, strings.HasSuffix(issue.Content, fmt.Sprintf("Step %d of #%d", i+1, epicIssue.Index)), issue.Content)
		m, has, err := anorak_model.GetAgentMadeIssue(f.ctx, issue.ID)
		require.NoError(t, err)
		require.True(t, has)
		assert.Equal(t, agent.MadeIssueStep, m.Kind)
		assert.True(t, m.Noted, "epic.created notes every step")
	}
	assert.Equal(t, "Add the tables.\n\nStep 1 of #"+strconv.FormatInt(epicIssue.Index, 10), stepIssues[0].Content)
	assert.Equal(t, map[int64]bool{epicIssue.ID: false, stepIssues[0].ID: true}, linkRows(t, f, index), "later steps wait unlinked")
	assert.Equal(t, []agent.Kind{agent.KindIssueCreated, agent.KindIssueCreated, agent.KindEpicCreated}, lastCommitKinds(t, f, index))

	assert.Contains(t, epicIssue.Content, fmt.Sprintf("<!-- anorak:steps -->\n- [ ] #%d\n- [ ] #%d\n- [ ] #%d\n<!-- /anorak:steps -->",
		stepIssues[0].Index, stepIssues[1].Index, stepIssues[2].Index))
	p, err := project_model.GetProjectByID(f.ctx, epic.ProjectID)
	require.NoError(t, err)
	assert.Equal(t, project_model.TypeIndividual, p.Type, "the owner is the driver")
	assert.Equal(t, f.user.ID, p.OwnerID)
	for issue, col := range map[int64]int64{epicIssue.ID: epic.ColDoing, stepIssues[0].ID: epic.ColDoing, stepIssues[1].ID: epic.ColTodo, stepIssues[2].ID: epic.ColTodo} {
		has, err := db.Exist[project_model.ProjectIssue](f.ctx, builder.Eq{"issue_id": issue, "project_id": p.ID, "project_board_id": col})
		require.NoError(t, err)
		assert.True(t, has, issue)
	}

	view, err := IssueEpic(f.ctx, f.user, epicIssue)
	require.NoError(t, err)
	require.NotNil(t, view)
	assert.Equal(t, f.repo.Link()+"/issues/"+strconv.FormatInt(stepIssues[0].Index, 10), view.Steps[0].Issue.Link(), "linkable")
	assert.Equal(t, []string{StepDoing, StepTodo, StepTodo}, []string{view.Steps[0].State, view.Steps[1].State, view.Steps[2].State})
	assert.Equal(t, p.ID, view.Project.ID)
	number, of, err := IssueEpicStep(f.ctx, stepIssues[1])
	require.NoError(t, err)
	assert.Equal(t, 2, number)
	assert.Equal(t, epicIssue.Link(), of.Link())

	turn, _, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	offered, err := leaseSetSteps(f.ctx, f.repo, f.task(index), turn)
	require.NoError(t, err)
	assert.False(t, offered, "the task has an epic")

	// a rebuild from refs gives the same rows, skipping a step issue that is gone
	require.NoError(t, issue_service.DeleteIssue(f.ctx, f.user, stepIssues[2]))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	rebuilt, rebuiltSteps := taskEpic(t, f, index)
	assert.Equal(t, epicIssue.ID, rebuilt.IssueID)
	assert.Equal(t, p.ID, rebuilt.ProjectID)
	assert.Len(t, rebuiltSteps, 2)
	assert.Equal(t, map[int64]bool{epicIssue.ID: false, stepIssues[0].ID: true}, linkRows(t, f, index))
	m, has, err := anorak_model.GetAgentMadeIssue(f.ctx, stepIssues[1].ID)
	require.NoError(t, err)
	require.True(t, has, "the unlinked step's marker comes back")
	assert.Equal(t, agent.MadeIssueStep, m.Kind)
}

// TestAgentEpicFromBuildTurn: a build turn's steps make the epic as it ends, after the task's issue its first file change
// made in the same batch, which becomes the epic with closes off.
func TestAgentEpicFromBuildTurn(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	r := buildTaskIssueRun(t, f, "add dark mode")
	r.send(t, editCall("c1", "Edit"), editResult("c1", agent.ToolOK), runnerEvent(agent.KindTurnCompleted, "", agent.TurnCompleted{Steps: epicSteps[:2]}))
	taskIssue := r.issue(t)
	require.NotNil(t, taskIssue)
	epic, steps := taskEpic(t, f, r.index)
	assert.Equal(t, taskIssue.ID, epic.IssueID)
	assert.Equal(t, agent.EpicFromTurn, epic.MadeFrom)
	require.Len(t, steps, 2)
	assert.Equal(t, map[int64]bool{taskIssue.ID: false, steps[0].IssueID: true}, linkRows(t, f, r.index))
	assert.Equal(t, []agent.Kind{agent.KindIssueLinked, agent.KindIssueCreated, agent.KindEpicCreated}, lastCommitKinds(t, f, r.index))

	// a second build turn's steps make no second epic
	require.NoError(t, reserveEpic(f.ctx, f.repo, f.task(r.index), agent.EpicFromTurn, "", epicSteps))
	again, _ := taskEpic(t, f, r.index)
	assert.Equal(t, epic.ID, again.ID)
}

// TestAgentEpicRecovery: a crash after some pieces carries on from them in one batch, never linking later steps; a
// driver who lost access since ends it as incomplete, naming the missing steps.
func TestAgentEpicRecovery(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	editor := f.user
	reserved := func(index int64) (*anorak_model.AgentTask, *anorak_model.AgentEpic, []*anorak_model.AgentEpicStep) {
		task := f.task(index)
		require.NoError(t, reserveEpic(f.ctx, f.repo, task, agent.EpicFromTurn, "", epicSteps))
		epic, steps := taskEpic(t, f, index)
		require.NoError(t, chooseEpicIssue(f.ctx, f.repo, task, epic, editor))
		epicIssue := issueByID(t, epic.IssueID)
		require.NoError(t, makeStepIssue(f.ctx, f.repo, task, epic, epicIssue, editor, steps[0]))
		require.NoError(t, makeStepIssue(f.ctx, f.repo, task, epic, epicIssue, editor, steps[1]))
		return task, epic, steps
	}

	index := f.create()
	_, epic, _ := reserved(index)
	noteMadeIssues(f.ctx)
	assert.Empty(t, madeIssueEvents(t, f, index), "the issue.created of an epic's pieces is the epic's batch's")
	require.NoError(t, ReconcileAgents(f.ctx))
	done, steps := taskEpic(t, f, index)
	assert.Equal(t, anorak_model.EpicReady, done.State)
	require.Len(t, steps, 3)
	n, err := db.GetEngine(f.ctx).Where("task_id = ? AND kind = ?", f.task(index).ID, agent.MadeIssueStep).Count(new(anorak_model.AgentMadeIssue))
	require.NoError(t, err)
	assert.EqualValues(t, 3, n, "nothing made twice")
	assert.Equal(t, map[int64]bool{epic.IssueID: false, steps[0].IssueID: true}, linkRows(t, f, index))
	assert.Len(t, madeIssueEvents(t, f, index), 2, "the epic issue and step 1")

	index = f.create()
	reserved(index)
	_, err = db.GetEngine(f.ctx).ID(editor.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.GetEngine(f.ctx).ID(editor.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	})
	require.NoError(t, ReconcileAgents(f.ctx))
	incomplete, steps := taskEpic(t, f, index)
	assert.Equal(t, anorak_model.EpicIncomplete, incomplete.State)
	assert.Len(t, steps, 2)
	view, err := IssueEpic(f.ctx, f.user, issueByID(t, incomplete.IssueID))
	require.NoError(t, err)
	assert.Equal(t, []int{3}, view.Missing)
	assert.Nil(t, view.Project, "no board was made before access was lost")

	// a reservation whose driver can't post before anything is made is dropped
	index = f.create()
	require.NoError(t, reserveEpic(f.ctx, f.repo, f.task(index), agent.EpicFromTurn, "", epicSteps))
	require.NoError(t, syncEpic(f.ctx, f.repo, index))
	_, has, err := anorak_model.GetTaskEpic(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	assert.False(t, has)
}

// TestAgentEpicBoard: a collaborator who can't make projects for the owner gets the board in the repo, and a repo with
// Projects off gets none; the Epic section says which.
func TestAgentEpicBoard(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	collaborator := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: collaborator.ID, Mode: perm.AccessModeWrite}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, collaborator.ID))
	epicIssue := issueByID(t, 1)
	board := func() *anorak_model.AgentEpic {
		epic := &anorak_model.AgentEpic{RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, MakerKey: newAgentID(), EditorID: collaborator.ID, State: anorak_model.EpicReady, MadeFrom: agent.EpicFromTurn, IssueID: epicIssue.ID}
		require.NoError(t, db.Insert(f.ctx, epic))
		require.NoError(t, makeEpicBoard(f.ctx, f.repo, epic, epicIssue, collaborator, nil))
		return epic
	}
	epic := board()
	assert.Equal(t, anorak_model.EpicBoardRepo, epic.ProjectNote)
	p, err := project_model.GetProjectByID(f.ctx, epic.ProjectID)
	require.NoError(t, err)
	assert.Equal(t, f.repo.ID, p.RepoID)
	view, err := IssueEpic(f.ctx, f.user, epicIssue)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.EpicBoardRepo, view.ProjectNote)
	require.NoError(t, anorak_model.DeleteAgentEpic(f.ctx, epic.ID))

	_, err = db.GetEngine(f.ctx).Where(builder.Eq{"repo_id": f.repo.ID, "type": unit_model.TypeProjects}).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	f.repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID})
	epic = board()
	assert.Equal(t, anorak_model.EpicBoardNone, epic.ProjectNote)
	assert.Zero(t, epic.ProjectID)
	assert.True(t, epic.ProjectDecided)
}

// TestAgentEpicChecklist: a failed edit leaves the checklist due and the Epic section says it is out of date; the next
// pass writes it, keeping a person's text outside the markers, and a block that wouldn't change isn't written again.
func TestAgentEpicChecklist(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps[:2])
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	epicIssue := issueByID(t, epic.IssueID)
	require.NoError(t, issues_model.UpdateIssueCols(f.ctx, &issues_model.Issue{ID: epicIssue.ID, Content: "Notes of mine\n"}, "content"))
	_, err := issues_model.CloseIssue(f.ctx, issueByID(t, steps[0].IssueID), f.user)
	require.NoError(t, err)
	_, err = db.Exec(f.ctx, "UPDATE anorak_agent_epic SET steps_seq = steps_seq + 1 WHERE id = ?", epic.ID)
	require.NoError(t, err)

	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	assert.Error(t, syncEpicChecklist(f.ctx, epic.ID))
	view, err := IssueEpic(f.ctx, f.user, epicIssue)
	require.NoError(t, err)
	assert.True(t, view.ChecklistStale)
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	require.NoError(t, err)

	require.NoError(t, ReconcileAgents(f.ctx))
	written := issueByID(t, epicIssue.ID)
	assert.Equal(t, fmt.Sprintf("Notes of mine\n\n<!-- anorak:steps -->\n- [x] #%d\n- [ ] #%d\n<!-- /anorak:steps -->",
		issueByID(t, steps[0].IssueID).Index, issueByID(t, steps[1].IssueID).Index), written.Content)
	fresh, _ := taskEpic(t, f, index)
	assert.False(t, fresh.StepsFailed)
	assert.Equal(t, fresh.StepsSeq, fresh.StepsDone)

	_, err = db.Exec(f.ctx, "UPDATE anorak_agent_epic SET steps_seq = steps_seq + 1 WHERE id = ?", epic.ID)
	require.NoError(t, err)
	require.NoError(t, syncEpicChecklist(f.ctx, epic.ID))
	assert.Equal(t, written.ContentVersion, issueByID(t, epicIssue.ID).ContentVersion, "nothing to change, no edit")
}

// TestAgentEpicStepsGates: set_steps isn't offered where the repo's issues are off or the driver can't sign in.
func TestAgentEpicStepsGates(t *testing.T) {
	f := newAgentsFixture(t)
	cleanEpics(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.NoError(t, err)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	offered := func() bool {
		ok, err := leaseSetSteps(f.ctx, f.repo, f.task(index), turn)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, offered())
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	assert.False(t, offered(), "the driver can't sign in")
	_, err = db.GetEngine(f.ctx).ID(f.user.ID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Where(builder.Eq{"repo_id": f.repo.ID, "type": unit_model.TypeIssues}).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	f.repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: f.repo.ID})
	assert.False(t, offered(), "issues off")
}
