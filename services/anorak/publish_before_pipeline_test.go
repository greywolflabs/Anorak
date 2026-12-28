// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const beforePipelineFile = `name: before
on:
  before_publishing:
jobs:
  check:
    runs-on: linux
    steps:
      - run: echo hi
`

// pipelineFixture is the before-push fixture with repo1 linked to the pipeline repository repo2, whose before.yaml
// starts on before_publishing; its runs are recorded for real and begun and approved as the test says.
type pipelineFixture struct {
	*beforeFixture
	rule     *anorak_model.Trigger
	file     string
	begun    []*RunRequest
	approved []int64
}

func newPipelineFixture(t *testing.T) *pipelineFixture {
	f := &pipelineFixture{beforeFixture: newBeforeFixture(t), file: beforePipelineFile}
	ctx := f.ctx
	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 2}))
	_, err := anorak_model.AddCILink(ctx, f.repo.ID, 2, f.admin.ID)
	require.NoError(t, err)
	f.rule = f.addRule("before.yaml", BeforePublishingEvent)
	t.Cleanup(test.MockVariableValue(&readBeforePipelineFile, func(context.Context, *repo_model.Repository, string, string) ([]byte, error) {
		return []byte(f.file), nil
	}))
	t.Cleanup(test.MockVariableValue(&beginBeforePipelineRun, func(_ context.Context, req *RunRequest, _ *anorak_model.Run) {
		f.begun = append(f.begun, req)
	}))
	t.Cleanup(test.MockVariableValue(&approveBeforePipelineRun, func(_ context.Context, _ *repo_model.Repository, run *anorak_model.Run) error {
		f.approved = append(f.approved, run.ID)
		return nil
	}))
	return f
}

func (f *pipelineFixture) addRule(file, event string) *anorak_model.Trigger {
	tr := &anorak_model.Trigger{
		OwnerID: 2, RepoID: f.repo.ID, Name: fileStem(file), CIRepoID: 2, CIRefType: anorak_model.CIRefBranch, File: file, Stages: [][]string{{file}},
		Enabled: true, CreatedBy: 2, Events: []*anorak_model.EventConfig{{Type: event}},
	}
	require.NoError(f.t, anorak_model.InsertTrigger(f.ctx, tr))
	return tr
}

// moveMaster lands to on master, and records the move as the post-receive hook would, by run (0 for a person).
func (f *pipelineFixture) moveMaster(to string, run int64) {
	from := f.git("rev-parse", beforeMaster)
	f.git("update-ref", beforeMaster, to)
	require.NoError(f.t, db.Insert(f.ctx, &anorak_model.PublishMove{
		RepoID: f.repo.ID, RefHash: anorak_model.PublishRefHash(beforeMaster), OldSHA: from, NewSHA: to, PusherID: f.admin.ID, Run: run,
	}))
	queuePublishRef(f.ctx, f.repo, git.RefNameFromBranch("master"), to)
}

func (f *pipelineFixture) finish(run int64, status anorak_model.RunStatus, message string) {
	f.t.Helper()
	require.True(f.t, finishRun(f.ctx, run, status, message))
}

// TestPublishBeforePipeline: a pipeline before each push (rule 18). Picking refuses a missing, switched-off, broken or
// other pipeline; each attempt gets one run, nobody's, held for approval until the attempt names it; only that run
// decides it; failures and cancels hold; a pipeline moving its branch three checks in a row holds; the sweep.
func TestPublishBeforePipeline(t *testing.T) {
	f := newPipelineFixture(t)
	ctx, repo, admin := f.ctx, f.repo, f.admin
	attempt := func(s *api.PublishState) api.PublishAttempt { t.Helper(); return attemptOf(t, s, beforeMaster) }
	choice := func(id int64) *api.PublishBeforePushOption {
		return &api.PublishBeforePushOption{Kind: "pipeline", Trigger: id}
	}
	publish := func(opt *api.PublishBeforePushOption) (*api.PublishState, error) {
		return Publish(ctx, admin, repo, api.PublishOption{Owner: "tj", Name: "app", BeforePush: opt})
	}

	// picking: an unknown, another kind of, switched-off or broken pipeline is refused, and the list says why
	_, err := publish(choice(999))
	assertAgentErr(t, err, "invalid")
	_, err = publish(choice(f.addRule("build.yaml", "push").ID))
	assertAgentErr(t, err, heldPipelineMissing)
	off := f.addRule("off.yaml", BeforePublishingEvent)
	_, err = db.GetEngine(ctx).ID(off.ID).Cols("enabled").Update(&anorak_model.Trigger{Enabled: false})
	require.NoError(t, err)
	_, err = publish(choice(off.ID))
	assertAgentErr(t, err, heldPipelineOff)
	f.file = "on: [\n"
	_, err = publish(choice(f.rule.ID))
	assertAgentErr(t, err, heldPipelineBroken)
	list, err := BeforePushPipelines(ctx, admin, repo)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, []string{"before.yaml", "off.yaml"}, []string{list[0].File, list[1].File})
	assert.Contains(t, list[0].Problem, "can't be read")
	assert.Contains(t, list[1].Problem, "switched off")
	assert.Equal(t, "/user2/repo1/pipelines?ci=user2%2Frepo2&file=before.yaml", list[0].URL)
	// another admin who can't read the pipeline repository is offered none of its pipelines and can't pick one
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: repo.ID, UserID: 4, Mode: perm.AccessModeAdmin}))
	require.NoError(t, access_model.RecalculateUserAccess(ctx, repo, 4))
	blind := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	list, err = BeforePushPipelines(ctx, blind, repo)
	require.NoError(t, err)
	assert.Empty(t, list)
	_, err = checkBeforePipeline(ctx, blind, repo, choice(f.rule.ID))
	assertAgentErr(t, err, "invalid")
	f.file = beforePipelineFile

	// the first push waits for the pipeline's run: nobody's, no commit status, held for approval until it is attached
	// and begun, then let go
	s, err := publish(choice(f.rule.ID))
	require.NoError(t, err)
	require.NotNil(t, s.BeforePush.Pipeline)
	assert.Equal(t, []any{"pipeline", "", "before.yaml", "user2/repo2", ""}, []any{s.BeforePush.Kind, s.BeforePush.RunsAs, s.BeforePush.Pipeline.File, s.BeforePush.Pipeline.CIRepo, s.BeforePush.Pipeline.Problem})
	hidden, err := GetPublishState(ctx, blind, repo) // sees the pipeline's name, not where it lives
	require.NoError(t, err)
	assert.Equal(t, []string{"before.yaml", "", ""}, []string{hidden.BeforePush.Pipeline.File, hidden.BeforePush.Pipeline.CIRepo, hidden.BeforePush.Pipeline.URL})
	master := f.git("rev-parse", beforeMaster)
	a := attempt(f.run())
	require.Len(t, f.begun, 1)
	req := f.begun[0]
	assert.Equal(t, []any{"running", master, beforeMaster, master, true, true}, []any{a.State, a.Commit, req.Ref.String(), req.CommitSHA, req.NoStatus, req.NeedApproval})
	assert.Nil(t, req.Doer, "nobody starts it")
	first := f.runOf(a)
	assert.Equal(t, RunLink(repo, first), a.RunURL)
	assert.Equal(t, []int64{first}, f.approved)
	run, err := anorak_model.GetRun(ctx, first)
	require.NoError(t, err)
	assert.Equal(t, []any{BeforePublishingEvent, int64(0), true}, []any{run.TriggerEvent, run.TriggerUserID, run.NoStatus})
	checkEventFields(t, BeforePublishingEvent, run.EventPayload)
	type tag struct {
		Name   string `json:"name"`
		Object string `json:"object"`
		Commit string `json:"commit"`
	}
	var payload struct {
		Ref     string `json:"ref"`
		Commit  string `json:"commit"`
		Host    string `json:"host"`
		Owner   string `json:"owner"`
		Name    string `json:"name"`
		Attempt string `json:"attempt"`
		Tags    []tag  `json:"tags"`
	}
	require.NoError(t, json.Unmarshal([]byte(run.EventPayload), &payload))
	assert.Equal(t, []string{beforeMaster, master, GitHostGitHub, "tj", "app", a.Attempt}, []string{payload.Ref, payload.Commit, payload.Host, payload.Owner, payload.Name, payload.Attempt})
	assert.Contains(t, payload.Tags, tag{"v1.1", f.git("rev-parse", "refs/tags/v1.1"), master}, "a first push's tags go with it")

	// another run of the pipeline never decides it; the attempt's own success sends that commit
	other := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerID: f.rule.ID, CIRepoID: 2, Status: anorak_model.RunRunning, TriggerEvent: BeforePublishingEvent, Ref: beforeMaster, CommitSHA: master, NoStatus: true}
	require.NoError(t, anorak_model.InsertRun(ctx, other))
	f.finish(other.ID, anorak_model.RunSuccess, "")
	assert.Equal(t, "running", attempt(f.state()).State)
	assert.Empty(t, f.theirs(beforeMaster))
	f.finish(first, anorak_model.RunSuccess, "")
	assert.Equal(t, "passed", attempt(f.run()).State)
	assert.Equal(t, master, f.theirs(beforeMaster))

	// a failure holds with the run's message; a cancel holds too; Check again runs it once more
	f.setMaster()
	a = attempt(f.run())
	f.finish(f.runOf(a), anorak_model.RunFailure, "before.yaml failed")
	a = attempt(f.run())
	assert.Equal(t, []any{"held", heldPipelineFailed, "The pipeline's run failed: before.yaml failed"}, []any{a.State, a.Reason, a.Message})
	hidden, err = GetPublishState(ctx, blind, repo) // nor what its runs said, nor where they are
	require.NoError(t, err)
	held := attempt(hidden)
	assert.Equal(t, []string{"held", "The pipeline's reason is in a pipeline repository you can't read", ""}, []string{held.State, held.Message, held.RunURL})
	_, err = CheckAgain(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	a = attempt(f.run())
	assert.Equal(t, "running", a.State)
	f.finish(f.runOf(a), anorak_model.RunCancelled, "cancelled by user2")
	a = attempt(f.run())
	assert.Equal(t, []any{"held", heldPipelineCancelled}, []any{a.State, a.Reason})
	_, err = TakeOverBeforePush(ctx, admin, repo)
	assertAgentErr(t, err, "not_needed")
	_, err = PushAnyway(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	f.run()

	// a pipeline that moves its branch in three checks in a row holds the next; a person's push starts the count over
	for i := range 3 {
		if i == 0 {
			f.setMaster()
		}
		a = attempt(f.run())
		require.Equal(t, "running", a.State, "check %d", i+1)
		ran := f.runOf(a)
		f.moveMaster(f.commit(beforeMaster), ran)
		f.finish(ran, anorak_model.RunSuccess, "")
	}
	a = attempt(f.run())
	assert.Equal(t, []any{"held", heldPipelineLoop}, []any{a.State, a.Reason})
	_, err = CheckAgain(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	a = attempt(f.run())
	require.Equal(t, "running", a.State)
	ran := f.runOf(a)
	f.moveMaster(f.commit(beforeMaster), ran)
	f.finish(ran, anorak_model.RunSuccess, "")
	a = attempt(f.run())
	ran = f.runOf(a)
	f.moveMaster(f.commit(beforeMaster), 0) // a person pushes while the pipeline runs
	f.finish(ran, anorak_model.RunSuccess, "")
	a = attempt(f.run())
	stored, _, err := anorak_model.GetPublishAttempt(ctx, repo.ID, beforeMaster)
	require.NoError(t, err)
	assert.Equal(t, []any{"running", 0}, []any{a.State, stored.MovedStreak})
	ran = f.runOf(a)
	f.moveMaster(f.commit(beforeMaster), ran)
	f.moveMaster(f.commit(beforeMaster), 0) // a person pushes on top of the pipeline's commit before the next check
	f.finish(ran, anorak_model.RunSuccess, "")
	a = attempt(f.run())
	stored, _, err = anorak_model.GetPublishAttempt(ctx, repo.ID, beforeMaster)
	require.NoError(t, err)
	assert.Equal(t, []any{"running", 0}, []any{a.State, stored.MovedStreak})
	ran, back := f.runOf(a), f.git("rev-parse", beforeMaster)
	f.moveMaster(f.commit(beforeMaster), ran)
	f.moveMaster(back, 0) // a person takes the branch back, and the pipeline pushes again from there
	f.moveMaster(f.commit(beforeMaster), ran)
	f.finish(ran, anorak_model.RunSuccess, "")
	a = attempt(f.run())
	stored, _, err = anorak_model.GetPublishAttempt(ctx, repo.ID, beforeMaster)
	require.NoError(t, err)
	assert.Equal(t, []any{"running", 0}, []any{a.State, stored.MovedStreak})

	// a push tool's finished write counts as its run's move; a reservation alone doesn't
	m := &anorak_model.PublishMove{RepoID: repo.ID, OldSHA: "a1", NewSHA: "b1", PusherID: admin.ID}
	call := &anorak_model.NodeToolCall{ActionsTaskID: 77, CallKey: "k", RepoID: repo.ID, ActorID: admin.ID, Tool: "push", RunID: 4242, Ref: beforeMaster, OldSHA: "a1", SHA: "b1"}
	require.NoError(t, db.Insert(ctx, call))
	by, err := moveRun(ctx, m, beforeMaster)
	require.NoError(t, err)
	assert.Zero(t, by)
	_, err = db.GetEngine(ctx).ID(call.ID).Cols("done").Update(&anorak_model.NodeToolCall{Done: true})
	require.NoError(t, err)
	by, err = moveRun(ctx, m, beforeMaster)
	require.NoError(t, err)
	assert.Equal(t, int64(4242), by)

	// the sweep: a begun run not let go is let go again; one that never began starts over with a new run; one whose end
	// was missed ends; one past 24 hours is held, then cancelled
	stale := timeutil.TimeStampNow() - timeutil.TimeStamp(beforeStartSlack.Seconds()) - 1
	setStored := func(next *anorak_model.PublishAttempt, cols ...string) {
		t.Helper()
		_, err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols(cols...).Update(next)
		require.NoError(t, err)
	}
	ran = f.runOf(a)
	setStored(&anorak_model.PublishAttempt{StartedUnix: stale}, "started_unix")
	approvals := len(f.approved)
	require.NoError(t, sweepAttempts(ctx))
	assert.Equal(t, []any{approvals + 1, ran}, []any{len(f.approved), f.approved[approvals]})
	setStored(&anorak_model.PublishAttempt{Begun: false}, "begun")
	require.NoError(t, sweepAttempts(ctx))
	assert.Equal(t, "retry", attempt(f.state()).State)
	gone, err := anorak_model.GetRun(ctx, ran)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.RunCancelled, gone.Status)
	a = attempt(f.run())
	assert.NotEqual(t, ran, f.runOf(a))
	ran = f.runOf(a)
	_, err = db.GetEngine(ctx).ID(ran).Cols("status").Update(&anorak_model.Run{Status: anorak_model.RunSuccess})
	require.NoError(t, err)
	require.NoError(t, sweepAttempts(ctx))
	assert.Equal(t, "passed", attempt(f.state()).State)
	f.setMaster()
	a = attempt(f.run())
	ran = f.runOf(a)
	setStored(&anorak_model.PublishAttempt{Deadline: timeutil.TimeStampNow() - 1}, "deadline")
	require.NoError(t, sweepAttempts(ctx))
	a = attempt(f.state())
	assert.Equal(t, []any{"held", heldPipelineTimeout}, []any{a.State, a.Reason})
	gone, err = anorak_model.GetRun(ctx, ran)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.RunCancelled, gone.Status)

	// a start rule made again for the same file is found again; a gone one holds; a rename follows the rule
	require.NoError(t, anorak_model.DeleteTrigger(ctx, repo.ID, f.rule.ID))
	again := f.addRule("before.yaml", BeforePublishingEvent)
	_, err = CheckAgain(ctx, admin, repo, api.PublishAttemptOption{Ref: a.Ref, Attempt: a.Attempt})
	require.NoError(t, err)
	assert.Equal(t, "running", attempt(f.run()).State)
	row, _, err := anorak_model.GetPublish(ctx, repo.ID)
	require.NoError(t, err)
	assert.Equal(t, again.ID, row.BeforeTriggerID)
	f.finish(f.runOf(attempt(f.state())), anorak_model.RunSuccess, "")
	_, err = db.GetEngine(ctx).ID(again.ID).Cols("file").Update(&anorak_model.Trigger{File: "checks/before.yaml"})
	require.NoError(t, err)
	s = f.state()
	assert.Equal(t, "checks/before.yaml", s.BeforePush.Pipeline.File)
	require.NoError(t, anorak_model.DeleteTrigger(ctx, repo.ID, again.ID))
	f.setMaster()
	a = attempt(f.run())
	assert.Equal(t, []any{"held", heldPipelineMissing}, []any{a.State, a.Reason})
	assert.NotEmpty(t, f.state().BeforePush.Pipeline.Problem)

	// the post-receive hook records a person's branch moves of a repository with a pipeline before each push, not tags
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.PublishMove)))
	RecordPublishMoves(ctx, repo.ID, admin.ID, "", []git.RefName{"refs/heads/master", "refs/tags/v9", "refs/heads/new"},
		[]string{"a2", "a3", strings.Repeat("0", 40)}, []string{"b2", "b3", "b4"})
	moves := []*anorak_model.PublishMove{}
	require.NoError(t, db.GetEngine(ctx).Find(&moves))
	require.Len(t, moves, 1)
	assert.Equal(t, []any{"a2", "b2", admin.ID, int64(0)}, []any{moves[0].OldSHA, moves[0].NewSHA, moves[0].PusherID, moves[0].Run})
}
