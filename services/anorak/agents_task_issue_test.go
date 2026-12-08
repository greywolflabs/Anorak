// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

type taskIssueRun struct {
	f             *agentsFixture
	index, gen    int64
	attempt, turn string
}

// buildTaskIssueRun is a task whose first turn builds, leased to the fixture's host.
func buildTaskIssueRun(t *testing.T, f *agentsFixture, text string, issues ...agent.IssueLink) *taskIssueRun {
	t.Helper()
	index := f.must(0, AgentCommand{Op: OpCreate, Title: "can you add dark mode", AutoTitle: true, BaseBranch: "master", Engine: "claude", Text: text, Mode: agent.PhaseBuild, Issues: issues}).Index
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA)
	attempt, gen := f.lease(index)
	return &taskIssueRun{f: f, index: index, gen: gen, attempt: attempt, turn: f.task(index).TurnID}
}

func (r *taskIssueRun) send(t *testing.T, events ...RunnerEvent) {
	t.Helper()
	for i := range events {
		events[i].Turn = r.turn
	}
	_, err := IngestRunnerBatch(r.f.ctx, r.f.repo, r.index, 1, r.attempt, r.gen, events)
	require.NoError(t, err)
}

func editCall(id, tool string) RunnerEvent {
	return runnerEvent(agent.KindToolCall, "", agent.ToolCall{CallID: id, Tool: tool, Title: "README.md"})
}

func editResult(id string, status agent.ToolStatus) RunnerEvent {
	return runnerEvent(agent.KindToolResult, "", agent.ToolResult{CallID: id, Status: status})
}

// taskIssue is the issue the task made for itself, nil without one.
func (r *taskIssueRun) issue(t *testing.T) *issues_model.Issue {
	t.Helper()
	task := r.f.task(r.index)
	var made []*anorak_model.AgentMadeIssue
	require.NoError(t, db.GetEngine(r.f.ctx).Where(builder.Eq{"task_id": task.ID, "kind": agent.MadeIssueTask}).Find(&made))
	if len(made) == 0 {
		return nil
	}
	require.Len(t, made, 1)
	return unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: made[0].IssueID})
}

// TestTaskIssue: the agent's first file change in a build turn, an ok result of a file-editing call or a checkpoint off
// the branch's start, makes the task's issue as the driver, linked with closes on; the issue follows the automatic
// title once, unless someone renamed it; nothing else makes one, nor a second.
func TestTaskIssue(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentMadeIssue)))

	text := "can you add dark mode " + strings.Repeat("é", 5000)
	r := buildTaskIssueRun(t, f, text)
	r.send(t, editCall("c0", "Read"), editCall("c1", "Edit"), editCall("c2", "Write"), editResult("c2", agent.ToolError), editResult("c0", agent.ToolOK))
	assert.Nil(t, r.issue(t), "no file changed yet")
	assert.Equal(t, []string{"c1"}, f.task(r.index).TurnEdits, "a result ends its call, out of order too")
	r.send(t, editResult("c1", agent.ToolOK))
	issue := r.issue(t)
	require.NotNil(t, issue)
	task := f.task(r.index)
	assert.Equal(t, f.user.ID, issue.PosterID)
	assert.Equal(t, "can you add dark mode", issue.Title)
	body, line, ok := strings.Cut(issue.Content, "\n\nMade by Anorak task ")
	require.True(t, ok)
	assert.LessOrEqual(t, len(body), maxTaskIssueText)
	assert.True(t, strings.HasPrefix(text, strings.TrimSuffix(body, taskIssueCut)) && strings.HasSuffix(body, taskIssueCut))
	assert.Equal(t, f.repo.HTMLURL()+"/agents/"+strconv.FormatInt(r.index, 10), line)
	assert.True(t, task.FileChanged)
	assert.False(t, task.IssueDue)
	assert.Empty(t, task.TurnEdits)
	assert.Equal(t, map[int64]bool{issue.ID: true}, linkRows(t, f, r.index), "closes on")
	assert.Equal(t, []agent.IssueCreated{{IssueID: issue.ID, Kind: agent.MadeIssueTask, Closes: true}}, madeIssueEvents(t, f, r.index))

	r.send(t, runnerEvent(agent.KindTurnCompleted, "", agent.TurnCompleted{Title: "Dark mode"}))
	assert.Equal(t, "Dark mode", unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID}).Title, "set_title renames it once")

	f.must(r.index, AgentCommand{Op: OpUnlinkIssue, IssueID: issue.ID})
	_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("issue_due").Update(&anorak_model.AgentTask{IssueDue: true})
	require.NoError(t, err)
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, issue.ID, r.issue(t).ID, "never a second, also once unlinked")
	assert.False(t, f.task(r.index).IssueDue)

	// a person's rename of the issue is theirs
	r = buildTaskIssueRun(t, f, "tidy the docs")
	r.send(t, runnerEvent(agent.KindCheckpoint, "", agent.Checkpoint{SHA: f.task(r.index).BranchSHA, Branch: f.task(r.index).Branch}),
		runnerEvent(agent.KindCheckpoint, "", agent.Checkpoint{SHA: strings.Repeat("1", 40), Branch: f.task(r.index).Branch, Adopted: true}))
	assert.Nil(t, r.issue(t), "a checkpoint at the start or adopting the branch changes nothing")
	r.send(t, runnerEvent(agent.KindCheckpoint, "", agent.Checkpoint{SHA: strings.Repeat("2", 40), Branch: f.task(r.index).Branch}))
	issue = r.issue(t)
	require.NotNil(t, issue)
	assert.Equal(t, "tidy the docs\n\nMade by Anorak task "+f.repo.HTMLURL()+"/agents/"+strconv.FormatInt(r.index, 10), issue.Content)
	require.NoError(t, issue_service.ChangeTitle(f.ctx, issue, f.user, "Docs tidy"))
	r.send(t, runnerEvent(agent.KindTurnCompleted, "", agent.TurnCompleted{Title: "Tidy docs"}))
	assert.Equal(t, "Docs tidy", unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID}).Title)
	assert.False(t, f.task(r.index).IssueRetitle)

	// planning never makes one
	index := f.create()
	attempt, gen := f.lease(index)
	plan := &taskIssueRun{f: f, index: index, attempt: attempt, gen: gen, turn: f.task(index).TurnID}
	plan.send(t, editCall("p1", "Edit"), editResult("p1", agent.ToolOK))
	assert.Nil(t, plan.issue(t))
	assert.False(t, f.task(index).FileChanged)

	// a task with a linked issue makes none, one waiting to be unlinked counts as none
	linked := buildTaskIssueRun(t, f, "fix the login", agent.IssueLink{IssueID: 1, Closes: true})
	linked.send(t, editCall("l1", "MultiEdit"), editResult("l1", agent.ToolOK))
	assert.Nil(t, linked.issue(t))
	assert.True(t, f.task(linked.index).FileChanged)
	unlinking := buildTaskIssueRun(t, f, "fix the logout", agent.IssueLink{IssueID: 1, Closes: true})
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentIssueLink)).Where(builder.Eq{"task_id": f.task(unlinking.index).ID}).Update(map[string]any{"pending_unlink": true})
	require.NoError(t, err)
	unlinking.send(t, editCall("u1", "NotebookEdit"), editResult("u1", agent.ToolOK))
	assert.NotNil(t, unlinking.issue(t))

	// the repo setting off makes none
	require.NoError(t, anorak_model.SetAgentRepoAutoIssues(f.ctx, f.repo.ID, false))
	off := buildTaskIssueRun(t, f, "rename a field")
	off.send(t, editCall("o1", "Edit"), editResult("o1", agent.ToolOK))
	assert.Nil(t, off.issue(t))
	assert.Empty(t, f.task(off.index).NoIssue)
	require.NoError(t, anorak_model.SetAgentRepoAutoIssues(f.ctx, f.repo.ID, true))

	// a driver who couldn't post it gets none, and the task says why
	due := buildTaskIssueRun(t, f, "bump a version")
	dueTask := f.task(due.index)
	whyNot := func(repo *repo_model.Repository, driverID int64, prohibit bool) string {
		t.Helper()
		_, err := db.GetEngine(f.ctx).ID(dueTask.ID).Cols("issue_due", "driver_id", "no_issue").Update(&anorak_model.AgentTask{IssueDue: true, DriverID: driverID})
		require.NoError(t, err)
		_, err = db.GetEngine(f.ctx).ID(driverID).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: prohibit})
		require.NoError(t, err)
		require.NoError(t, syncTaskIssue(f.ctx, repo, due.index))
		task := f.task(due.index)
		assert.False(t, task.IssueDue)
		assert.Nil(t, due.issue(t))
		return task.NoIssue
	}
	private, noIssues := *f.repo, *f.repo
	private.IsPrivate = true
	noIssues.Units = []*repo_model.RepoUnit{{RepoID: f.repo.ID, Type: unit_model.TypeCode}}
	assert.Equal(t, NoIssueCantRead, whyNot(&private, 4, false))
	assert.Empty(t, whyNot(&noIssues, 2, false), "issues off make none, which isn't the driver's doing")
	assert.Equal(t, NoIssueBlocked, whyNot(f.repo, 29, false))
	assert.Equal(t, NoIssueCantSignIn, whyNot(f.repo, 2, true))
	_, err = db.GetEngine(f.ctx).ID(2).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: false})
	require.NoError(t, err)

	// a crash after the first change leaves it due, and reconciliation makes it once
	_, err = db.GetEngine(f.ctx).ID(dueTask.ID).Cols("issue_due", "driver_id", "no_issue").Update(&anorak_model.AgentTask{IssueDue: true, DriverID: 2})
	require.NoError(t, err)
	require.NoError(t, ReconcileAgents(f.ctx))
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.NotNil(t, due.issue(t))
	assert.Empty(t, f.task(due.index).NoIssue)

	// a rebuild from refs follows the journal and makes nothing due
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	rebuilt := f.task(off.index)
	assert.True(t, rebuilt.FileChanged)
	assert.False(t, rebuilt.IssueDue)
	var stillDue []string
	require.NoError(t, db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": f.repo.ID, "issue_due": true}).Cols("title").Find(&stillDue))
	assert.Empty(t, stillDue)
}
