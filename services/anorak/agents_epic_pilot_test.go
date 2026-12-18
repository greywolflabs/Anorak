// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/automergequeue"
	issue_service "gitea.dev/services/issue"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// pilotEpic is a made epic of the fixture's repo with its steps.
func pilotEpic(t *testing.T, f *agentsFixture) (*anorak_model.AgentEpic, []*anorak_model.AgentEpicStep, *issues_model.Issue) {
	t.Helper()
	cleanEpics(t, f)
	index, revision := plannedTask(t, f, epicSteps)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	epic, steps := taskEpic(t, f, index)
	issue := issueByID(t, epic.IssueID)
	issue.Repo = f.repo
	return epic, steps, issue
}

// pilotReady gives the fixture's user, whom its host maps with Claude signed in, what switching auto pilot on needs
// besides merge rights: a Coding agent on that engine.
func pilotReady(t *testing.T, f *agentsFixture, userID int64) *AgentLists {
	t.Helper()
	coder := f.agentProfile(userID, "Coder", "claude", "opus", "", "")
	lists := &AgentLists{Coding: []int64{coder.ID}}
	require.NoError(t, SetAgentLists(f.ctx, userID, lists))
	return lists
}

func epicSaid(t *testing.T, issueID, posterID int64, text string) bool {
	t.Helper()
	said, err := db.Exist[issues_model.Comment](t.Context(), builder.Eq{"issue_id": issueID, "poster_id": posterID, "content": text})
	require.NoError(t, err)
	return said
}

func freshEpic(t *testing.T, id int64) *anorak_model.AgentEpic {
	t.Helper()
	epic, has, err := anorak_model.GetAgentEpic(t.Context(), id)
	require.NoError(t, err)
	require.True(t, has)
	return epic
}

// TestEpicAutopilotSwitch: switching auto pilot on needs Can run agents, a connected engine and the right to merge into
// the default branch with no admin bypass, and is refused on a closed epic; on makes the doer the pilot and says so on the
// epic, again changes nothing; off is for those who can run agents, the pilot or an admin, and says so too.
func TestEpicAutopilotSwitch(t *testing.T) {
	f := newAgentsFixture(t)
	epic, _, issue := pilotEpic(t, f)
	other, otherPerm := collaborator(t, f)
	assertAgentErr(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "kn"), "forbidden") // no Coding agent
	pilotReady(t, f, f.user.ID)

	assertAgentErr(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, ""), "invalid")
	assertAgentErr(t, SetEpicAutopilot(f.ctx, other, otherPerm, f.repo, issue, true, "k0"), "forbidden") // no engine connected

	rule := &git_model.ProtectedBranch{RepoID: f.repo.ID, RuleName: f.repo.DefaultBranch, EnableMergeWhitelist: true}
	require.NoError(t, db.Insert(f.ctx, rule))
	assertAgentErr(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "k1"), "forbidden") // the owner too, no bypass
	v, err := IssueEpic(f.ctx, f.user, issue)
	require.NoError(t, err)
	may, err := MayPilotOn(f.ctx, f.user, f.repo, v)
	require.NoError(t, err)
	assert.False(t, may)
	rule.MergeWhitelistUserIDs = []int64{f.user.ID}
	_, err = db.GetEngine(f.ctx).ID(rule.ID).AllCols().Update(rule)
	require.NoError(t, err)

	require.NoError(t, issue_service.CloseIssue(f.ctx, issue, f.user, ""))
	assertAgentErr(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "k2"), "not_offered")
	require.NoError(t, issue_service.ReopenIssue(f.ctx, issue, f.user, ""))
	upstream := *f.repo
	upstream.OriginalServiceType, upstream.OriginalURL = api.GithubService, "https://github.com/up/stream"
	assertAgentErr(t, SetEpicAutopilot(f.ctx, f.user, f.perm, &upstream, issue, true, "k2u"), "not_offered") // its pull requests open upstream

	require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "k3"))
	on := freshEpic(t, epic.ID)
	assert.Equal(t, f.user.ID, on.PilotID)
	assert.NotZero(t, on.PilotSince)
	onText := "Auto pilot on: each step's pull request merges once its checks are green, as @" + f.user.Name + ", and then the next step starts."
	assert.True(t, epicSaid(t, issue.ID, f.user.ID, onText))
	require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "k4"))
	n, err := db.GetEngine(f.ctx).Where(builder.Eq{"issue_id": issue.ID, "content": onText}).Count(new(issues_model.Comment))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "on again changes nothing")
	v, err = IssueEpic(f.ctx, other, issue)
	require.NoError(t, err)
	assert.Equal(t, f.user.ID, v.Pilot.ID)

	stranger := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	strangerPerm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, stranger)
	require.NoError(t, err)
	assertAgentErr(t, SetEpicAutopilot(f.ctx, stranger, strangerPerm, f.repo, issue, false, "k5"), "forbidden")
	may, err = MayPilotOff(f.ctx, other, otherPerm, f.repo, on)
	require.NoError(t, err)
	assert.True(t, may, "a writer who can run agents")

	require.NoError(t, SetEpicAutopilot(f.ctx, other, otherPerm, f.repo, issue, false, "k6"))
	off := freshEpic(t, epic.ID)
	assert.Zero(t, off.PilotID)
	assert.Equal(t, anorak_model.PilotOff, off.StoppedReason)
	assert.Equal(t, 1, off.StoppedStep)
	assert.NotZero(t, off.StoppedUnix)
	assert.True(t, epicSaid(t, issue.ID, other.ID, "Auto pilot off."))
	require.NoError(t, SetEpicAutopilot(f.ctx, other, otherPerm, f.repo, issue, false, "k7"), "off again changes nothing")

	require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "k8"))
	pilotReady(t, f, other.ID)
	connectUser(t, f, other.ID)
	rule.MergeWhitelistUserIDs = []int64{f.user.ID, other.ID}
	_, err = db.GetEngine(f.ctx).ID(rule.ID).AllCols().Update(rule)
	require.NoError(t, err)
	require.NoError(t, SetEpicAutopilot(f.ctx, other, otherPerm, f.repo, issue, true, "k9"))
	assert.Equal(t, other.ID, freshEpic(t, epic.ID).PilotID, "switching on makes the doer the pilot")
	assert.True(t, epicSaid(t, issue.ID, other.ID, "Auto pilot on: @"+other.Name+" is the pilot now, instead of @"+f.user.Name+"."))
}

// pilotTaskOn points a task at the fixture's open pull request #3 (branch2 into master) in status, as a finished build turn
// with a checkpoint leaves it.
func pilotTaskOn(t *testing.T, f *agentsFixture, task *anorak_model.AgentTask, status agent.Status) {
	t.Helper()
	task.Status, task.Phase, task.Branch, task.PRIndex, task.LastCheckpoint = status, agent.PhaseBuild, "branch2", 3, "c0ffee"
	_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("status", "phase", "branch", "pr_index", "last_checkpoint").Update(task)
	require.NoError(t, err)
}

func scheduledBy(t *testing.T, pullID int64) int64 {
	t.Helper()
	has, sched, err := pull_model.GetScheduledMergeByPullID(t.Context(), pullID)
	require.NoError(t, err)
	if !has {
		return 0
	}
	return sched.DoerID
}

func stepTasks(t *testing.T, issueID int64) []*anorak_model.AgentTask {
	t.Helper()
	var tasks []*anorak_model.AgentTask
	require.NoError(t, db.GetEngine(t.Context()).Where(builder.In("id", builder.Select("task_id").From("anorak_agent_issue_link").
		Where(builder.Eq{"issue_id": issueID, "closes": true}))).OrderBy("id").Find(&tasks))
	return tasks
}

// TestEpicPilotRun: auto pilot follows the step's task (a person's included), starts one when none works on the current
// step (one only, in Work, linked with closes on, as the pilot), schedules the merge of an idle task's open pull request
// as the pilot and takes it off for a new turn, and stops, saying why on the epic and in the task's journal, when checks
// go red, the merge is blocked, its task waits on a person or ends with nothing to merge, the pilot loses access, or every
// step is done.
func TestEpicPilotRun(t *testing.T) {
	f := newAgentsFixture(t)
	defer test.MockVariableValue(&automergequeue.AddToQueue, func(automergequeue.AutoMergeItem) {})()
	epic, steps, issue := pilotEpic(t, f)
	lists := pilotReady(t, f, f.user.ID)
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	switchOn := func(key string) {
		t.Helper()
		require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, key))
	}
	pass := func() *anorak_model.AgentEpic {
		t.Helper()
		require.NoError(t, syncEpicPilot(f.ctx, epic.ID))
		return freshEpic(t, epic.ID)
	}

	switchOn("on1")
	maker := stepTasks(t, steps[0].IssueID)[0]
	assert.Equal(t, maker.ID, pass().PilotTask, "a person's step task is followed")
	pilotTaskOn(t, f, maker, agent.StatusIdle)
	pass()
	assert.Equal(t, f.user.ID, scheduledBy(t, pr.ID), "its open pull request merges once green, as the pilot")
	pilotTaskOn(t, f, maker, agent.StatusNeedsYou)
	on := pass()
	assert.Equal(t, f.user.ID, on.PilotID, "a person's task needing them is theirs")
	assert.Zero(t, scheduledBy(t, pr.ID), "a new turn takes the schedule off")

	require.NoError(t, issue_service.CloseIssue(f.ctx, issueByID(t, steps[0].IssueID), f.user, "")) // closed by hand
	on = pass()
	started := stepTasks(t, steps[1].IssueID)
	require.Len(t, started, 1)
	task := started[0]
	assert.True(t, task.Autopilot)
	assert.Equal(t, f.user.ID, task.DriverID)
	assert.Equal(t, agent.PhaseBuild, task.Phase, "in Work")
	assert.Equal(t, task.ID, on.PilotTask)
	on.PilotTask = 0
	require.NoError(t, anorak_model.UpdateAgentEpicCols(f.ctx, on, "pilot_task"))
	assert.Equal(t, task.ID, pass().PilotTask, "found again, not started twice")
	assert.Len(t, stepTasks(t, steps[1].IssueID), 1)

	pilotTaskOn(t, f, task, agent.StatusIdle)
	on = pass()
	assert.Equal(t, f.user.ID, scheduledBy(t, pr.ID))
	assert.Equal(t, pr.ID, on.PilotPull)

	rule := &git_model.ProtectedBranch{RepoID: f.repo.ID, RuleName: "master", EnableStatusCheck: true, StatusCheckContexts: []string{"ci"}}
	require.NoError(t, db.Insert(f.ctx, rule))
	gitRepo, err := git.OpenRepository(f.ctx, f.repo)
	require.NoError(t, err)
	head, err := gitRepo.GetBranchCommitID(f.ctx, "branch2")
	gitRepo.Close()
	require.NoError(t, err)
	status := func(state commitstatus.CommitStatusState) {
		t.Helper()
		require.NoError(t, commitstatus_service.CreateCommitStatus(f.ctx, f.repo, f.user, head, &git_model.CommitStatus{State: state, Context: "ci", TargetURL: "https://ci.example/1"}))
	}
	status(commitstatus.CommitStatusFailure)
	off := pass()
	assert.Zero(t, off.PilotID)
	assert.Equal(t, anorak_model.PilotChecksFailed, off.StoppedReason)
	assert.Equal(t, 2, off.StoppedStep)
	assert.Zero(t, scheduledBy(t, pr.ID), "a stop takes its schedule off")
	assert.True(t, epicSaid(t, issue.ID, f.user.ID, fmt.Sprintf("Auto pilot stopped at step 2 (#%d): its checks failed.", issueByID(t, steps[1].IssueID).Index)))
	assert.Contains(t, lastCommitKinds(t, f, task.Index), agent.KindAutopilotStopped)
	require.NoError(t, syncEpicPilot(f.ctx, epic.ID), "off: a pass does nothing")
	assert.Zero(t, scheduledBy(t, pr.ID))

	status(commitstatus.CommitStatusSuccess)
	rule.RequiredApprovals = 1
	_, err = db.GetEngine(f.ctx).ID(rule.ID).Cols("required_approvals").Update(rule)
	require.NoError(t, err)
	switchOn("on2")
	off = pass()
	assert.Equal(t, anorak_model.PilotMergeBlocked, off.StoppedReason, "green, but the merge check refuses the pilot")
	assert.Zero(t, scheduledBy(t, pr.ID))
	_, err = db.GetEngine(f.ctx).ID(rule.ID).Delete(rule)
	require.NoError(t, err)

	pilotTaskOn(t, f, task, agent.StatusNeedsYou)
	switchOn("on3")
	assert.Equal(t, anorak_model.PilotNeedsYou, pass().StoppedReason)

	pilotTaskOn(t, f, task, agent.StatusIdle)
	task.Branch, task.PRIndex, task.LastCheckpoint = "task/none", 0, ""
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("branch", "pr_index", "last_checkpoint").Update(task)
	require.NoError(t, err)
	switchOn("on4")
	assert.Equal(t, anorak_model.PilotQuestion, pass().StoppedReason, "nothing to merge")

	setStatus := func(status agent.Status, stalled string) {
		t.Helper()
		task.Status, task.ReviewStalled = status, stalled
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("status", "review_stalled").Update(task)
		require.NoError(t, err)
	}
	pilotTaskOn(t, f, task, agent.StatusIdle)
	switchOn("on4f")
	pass()
	require.Equal(t, f.user.ID, scheduledBy(t, pr.ID))
	setStatus(agent.StatusFailed, "")
	off = pass()
	assert.Equal(t, anorak_model.PilotStepFailed, off.StoppedReason)
	assert.Zero(t, scheduledBy(t, pr.ID), "a failed step takes the schedule off")
	assert.True(t, epicSaid(t, issue.ID, f.user.ID, fmt.Sprintf("Auto pilot stopped at step 2 (#%d): its task failed.", issueByID(t, steps[1].IssueID).Index)))
	for _, c := range []struct {
		name            string
		status          agent.Status
		stalled, reason string
	}{
		{"reviews stalled", agent.StatusIdle, "rounds", anorak_model.PilotStepFailed},
		{"stopped by a person", agent.StatusStopped, "", anorak_model.PilotStepFailed},
		{"closed with its step open", agent.StatusDone, "", anorak_model.PilotStepFailed},
	} {
		setStatus(agent.StatusIdle, "")
		switchOn("on-" + c.name)
		pass()
		setStatus(c.status, c.stalled)
		assert.Equal(t, c.reason, pass().StoppedReason, c.name)
	}
	setStatus(agent.StatusIdle, "")
	prIssue := issueByID(t, pr.IssueID)
	require.NoError(t, issue_service.CloseIssue(f.ctx, prIssue, f.user, ""))
	switchOn("on-closed-pr")
	assert.Equal(t, anorak_model.PilotMergeBlocked, pass().StoppedReason, "a pull request a person closed isn't opened again")
	require.NoError(t, issue_service.ReopenIssue(f.ctx, prIssue, f.user, ""))

	switchOn("on5")
	require.NoError(t, SetAgentLists(f.ctx, f.user.ID, &AgentLists{}))
	assert.Equal(t, anorak_model.PilotAccessLost, pass().StoppedReason)
	require.NoError(t, SetAgentLists(f.ctx, f.user.ID, lists))

	switchOn("on6")
	for _, s := range steps[1:] {
		require.NoError(t, issue_service.CloseIssue(f.ctx, issueByID(t, s.IssueID), f.user, ""))
	}
	done := pass()
	assert.Equal(t, anorak_model.PilotDone, done.StoppedReason)
	assert.Zero(t, done.StoppedStep)
}

// TestEpicPilotCleanup: a repo transfer and the deletion of the task auto pilot follows on an open step stop it, decided
// in their own transactions and carried out by the next pass; a rebuild from refs brings it back off.
func TestEpicPilotCleanup(t *testing.T) {
	f := newAgentsFixture(t)
	epic, steps, issue := pilotEpic(t, f)
	pilotReady(t, f, f.user.ID)
	switchOn := func(key string) {
		t.Helper()
		require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, key))
		require.NoError(t, syncEpicPilot(f.ctx, epic.ID))
	}

	switchOn("on1")
	maker := stepTasks(t, steps[0].IssueID)[0]
	require.NoError(t, anorak_model.MoveAgentRowsToOwner(f.ctx, f.repo.ID, f.repo.OwnerID))
	assert.Equal(t, anorak_model.PilotTransferred, freshEpic(t, epic.ID).PilotStop)
	require.NoError(t, syncEpicPilot(f.ctx, epic.ID))
	off := freshEpic(t, epic.ID)
	assert.Zero(t, off.PilotID)
	assert.Equal(t, anorak_model.PilotTransferred, off.StoppedReason)
	assert.Empty(t, off.PilotStop)
	assert.Contains(t, lastCommitKinds(t, f, maker.Index), agent.KindAutopilotStopped)

	switchOn("on2")
	started := freshEpic(t, epic.ID).PilotTask
	require.NotEqual(t, maker.ID, started, "the transfer unlinked the maker's step")
	task, has, err := anorak_model.GetAgentTaskByID(f.ctx, started)
	require.NoError(t, err)
	require.True(t, has)
	idle := func(task *anorak_model.AgentTask) {
		t.Helper()
		task.Status = agent.StatusIdle
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("status").Update(task)
		require.NoError(t, err)
	}
	other := f.task(f.create())
	idle(other)
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, other.Index, false))
	assert.Empty(t, freshEpic(t, epic.ID).PilotStop, "a task auto pilot doesn't follow")
	idle(task)
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, task.Index, false))
	assert.Equal(t, anorak_model.PilotTaskDeleted, freshEpic(t, epic.ID).PilotStop)
	require.NoError(t, syncEpicPilot(f.ctx, epic.ID))
	off = freshEpic(t, epic.ID)
	assert.Equal(t, anorak_model.PilotTaskDeleted, off.StoppedReason)
	assert.Equal(t, 1, off.StoppedStep)
	assert.True(t, epicSaid(t, issue.ID, f.user.ID, fmt.Sprintf("Auto pilot stopped at step 1 (#%d): its task was deleted.", issueByID(t, steps[0].IssueID).Index)))

	switchOn("on3")
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	rebuilt, _ := taskEpic(t, f, maker.Index)
	assert.Zero(t, rebuilt.PilotID, "no journal holds the switch")
}

// TestEpicPilotAcross: auto pilot waits while the step task's Merge all run runs, and stops when only home's pull
// request merged, since that alone closes the step while another repo's change is still out.
func TestEpicPilotAcross(t *testing.T) {
	f := newAgentsFixture(t)
	defer test.MockVariableValue(&automergequeue.AddToQueue, func(automergequeue.AutoMergeItem) {})()
	epic, steps, issue := pilotEpic(t, f)
	pilotReady(t, f, f.user.ID)
	require.NoError(t, SetEpicAutopilot(f.ctx, f.user, f.perm, f.repo, issue, true, "on"))
	pass := func() *anorak_model.AgentEpic {
		t.Helper()
		require.NoError(t, syncEpicPilot(f.ctx, epic.ID))
		return freshEpic(t, epic.ID)
	}
	task := stepTasks(t, steps[0].IssueID)[0]
	require.Equal(t, task.ID, pass().PilotTask)
	pilotTaskOn(t, f, task, agent.StatusIdle)
	added := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // user3/repo3
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTaskRepo{
		OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, TaskID: task.ID, AddedRepoID: added.ID, FullNameAtAdd: added.FullName(),
		Folder: "repo3", Position: 1, BaseBranch: "master", Branch: "repo1/task/1-x", State: anorak_model.TaskRepoReady, PRIndex: 1,
	}))
	merge := func(state, reason string) {
		t.Helper()
		task.MergeState, task.MergeReason, task.MergeBy = state, reason, f.user.ID
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("merge_state", "merge_reason", "merge_by").Update(task)
		require.NoError(t, err)
	}
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})

	merge(agent.MergeRunning, "")
	on := pass()
	assert.Equal(t, []any{f.user.ID, task.ID}, []any{on.PilotID, on.PilotTask}, "a run under way is waited for")
	assert.Zero(t, scheduledBy(t, pr.ID), "home's pull request doesn't merge by itself")

	pr.HasMerged = true
	_, err := db.GetEngine(f.ctx).ID(pr.ID).Cols("has_merged").Update(pr)
	require.NoError(t, err)
	merge(agent.MergeStopped, agent.MergeStopChecks)
	off := pass()
	assert.Equal(t, anorak_model.PilotMergeBlocked, off.StoppedReason, "home merged, repo3 not: the step isn't done")
	assert.Zero(t, off.PilotID)
}
