// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type agentsFixture struct {
	t    *testing.T
	ctx  context.Context
	repo *repo_model.Repository
	user *user_model.User
	perm access_model.Permission
	keys int
}

// newAgentsFixture is user2/repo1 with agents on, driven by its owner.
func newAgentsFixture(t *testing.T) *agentsFixture {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))
	ctx := t.Context()
	f := &agentsFixture{t: t, ctx: ctx}
	f.repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	// the agents tables have no fixtures and the repo's git outlives a test, so start each test clean
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, f.repo.ID))
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentConnection), new(anorak_model.AgentRunner), new(anorak_model.AgentHostWorkspace), new(anorak_model.AgentProfile), new(anorak_model.AgentRepoDefault),
		new(anorak_model.ModelServer), new(anorak_model.ModelServerCheck), new(anorak_model.ModelServerOff)))
	_, err := db.GetEngine(ctx).In("setting_key", settingCodingAgents, settingReviewerAgents, settingCodingModels, settingReviewerModels).Delete(new(user_model.Setting))
	require.NoError(t, err)
	// task branches too: a test's cleanup that deletes one may lose a ref lock to a write it left running
	refs, _, refsErr := gitcmd.NewCommand("for-each-ref", "--format=%(refname)", "refs/anorak/", "refs/heads/task/").WithRepo(f.repo).RunStdString(ctx)
	require.NoError(t, refsErr)
	for ref := range strings.SplitSeq(strings.TrimSpace(refs), "\n") {
		if ref != "" {
			require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(ref).WithRepo(f.repo).Run(ctx))
		}
	}
	// and as a repo without an agents store, which its first write makes
	require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(f.repo.AgentsStorageRepo())))
	for _, key := range []string{"anorak.agentsincarnation", "anorak.journalstore"} {
		if err := gitcmd.NewCommand("config", "--local", "--unset-all").AddDynamicArguments(key).WithRepo(f.repo).Run(ctx); !gitcmd.IsErrorExitCode(err, 5) {
			require.NoError(t, err)
		}
	}
	require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents}))
	catchUpSweepAfter.Store(0) // so reconciliation's next pass looks at the repo even before it has tasks
	f.user = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	// tests lease to host 1, the instance's, which the repo uses and which maps user 2; truncating keeps the ID sequence
	runner := &anorak_model.AgentRunner{ID: 1, Level: anorak_model.HostLevelInstance, UUID: newAgentID(), Capabilities: agent.Capabilities{MaxParallel: 2, Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}}}}
	require.NoError(t, db.Insert(ctx, runner))
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentHostUser)))
	require.NoError(t, anorak_model.SetAgentHostUsers(ctx, runner, hostUsers(2), agent.ReportFormat2))
	require.NoError(t, anorak_model.SetAgentRepoHost(ctx, f.repo.ID, runner.ID))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: runner.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	f.perm, err = access_model.GetDoerRepoPermission(ctx, f.repo, f.user)
	require.NoError(t, err)
	return f
}

// journal is the repo's agents store, where its tasks' journals are.
func (f *agentsFixture) journal() git.RepositoryFacade {
	return f.repo.AgentsStorageRepo()
}

func (f *agentsFixture) resolved() *agentJournal {
	j, err := resolveAgentJournal(f.ctx, f.repo)
	require.NoError(f.t, err)
	return j
}

func (f *agentsFixture) run(index int64, cmd AgentCommand) (*AgentCommandResult, error) {
	if cmd.IdempotencyKey == "" {
		f.keys++
		cmd.IdempotencyKey = fmt.Sprintf("key-%d", f.keys)
	}
	return RunAgentCommand(f.ctx, f.user, f.perm, f.repo, index, cmd)
}

func (f *agentsFixture) must(index int64, cmd AgentCommand) *AgentCommandResult {
	r, err := f.run(index, cmd)
	require.NoError(f.t, err)
	return r
}

func (f *agentsFixture) task(index int64) *anorak_model.AgentTask {
	task, has, err := anorak_model.GetAgentTask(f.ctx, f.repo.ID, index)
	require.NoError(f.t, err)
	require.True(f.t, has)
	return task
}

func (f *agentsFixture) create() int64 {
	return f.must(0, AgentCommand{Op: OpCreate, Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "plan it"}).Index
}

func (f *agentsFixture) lease(index int64) (string, int64) {
	attempt, gen, _, err := GrantLease(f.ctx, f.repo, index, 1, 1)
	require.NoError(f.t, err)
	return attempt, gen
}

// hostUsers is a host's report mapping each person to an OS user of their own.
func hostUsers(ids ...int64) []agent.HostUser {
	users := make([]agent.HostUser, 0, len(ids))
	for _, id := range ids {
		users = append(users, agent.HostUser{ID: id, OSUser: fmt.Sprintf("anorak-u%d", id)})
	}
	return users
}

func runnerEvent(kind agent.Kind, turn string, data any) RunnerEvent {
	b, _ := json.Marshal(data)
	return RunnerEvent{ID: newAgentID(), Kind: kind, Turn: turn, Data: b}
}

func assertAgentErr(t *testing.T, err error, code string) {
	t.Helper()
	var ae *AgentError
	if assert.ErrorAs(t, err, &ae) {
		assert.Equal(t, code, ae.Code)
	}
}

func TestAgentTaskFlow(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	task := f.task(index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, agent.PhasePlan, task.Phase)
	assert.EqualValues(t, 2, task.HeadSeq, "task.created and turn.started")
	head, err := journal.Head(f.ctx, f.journal(), index)
	require.NoError(t, err)
	assert.Equal(t, head, task.HeadCommit)

	attempt, gen := f.lease(index)
	assert.EqualValues(t, 1, gen)
	assert.Equal(t, agent.StatusRunning, f.task(index).Status)

	revision := newAgentID()
	batch := []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "1. add a toggle"}),
		runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "here is the plan"}),
		runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{PlanRevision: revision}),
	}
	acks, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, batch)
	require.NoError(t, err)
	require.Len(t, acks, 3)
	assert.Equal(t, agent.StatusPlanReady, f.task(index).Status)

	retried, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, batch)
	require.NoError(t, err, "a retried final batch is acknowledged although its lease ended")
	assert.Equal(t, acks, retried)
	changed := []RunnerEvent{batch[0]}
	changed[0].Data = json.Value(`{"revision_id":"x","number":1,"text":"other"}`)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, changed)
	assertAgentErr(t, err, "conflicting_event")
	_, err = RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
	assertAgentErr(t, err, "fenced")

	_, err = f.run(index, AgentCommand{Op: OpApprovePlan, RevisionID: "stale"})
	assertAgentErr(t, err, "stale")
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	task = f.task(index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, agent.PhaseBuild, task.Phase)
	assert.Equal(t, "task/1-add-dark-mode", task.Branch)
	assert.Equal(t, "65f1bf27bc3bf70f64657658635e66094edbcb4d", task.BranchSHA, "master's head when approved")

	_, err = f.run(index, AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "more", Mode: agent.PhaseBuild})
	assertAgentErr(t, err, "invalid_transition")

	stop := AgentCommand{Op: OpStop, IdempotencyKey: "stop-1"}
	f.must(index, stop)
	assert.Equal(t, agent.StatusStopped, f.task(index).Status)
	again := f.must(index, AgentCommand{Op: OpStop})
	assert.Equal(t, agent.StatusStopped, again.Status, "stopping a stopped task changes nothing")
	kinds := journalKinds(t, f, index)
	assert.Equal(t, agent.KindCommandNoop, kinds[len(kinds)-1], "and is still in the journal")
	replay := f.must(index, stop)
	assert.True(t, replay.Replayed)

	f.must(index, AgentCommand{Op: OpComment, Text: "looks good"})
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	assert.Equal(t, agent.StatusQueued, f.task(index).Status)
}

// TestAgentBuildWithoutPlan follows a task its driver guides without a plan: an answer leaves it waiting, the first
// build message assigns the branch once, a stopped turn resumes as it was asked for, and a plan proposed later stays
// approvable after more chat, once.
func TestAgentBuildWithoutPlan(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindMessageAgent, f.task(index).TurnID, agent.MessageAgent{Text: "an answer"}),
		runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{}),
	})
	require.NoError(t, err)
	task := f.task(index)
	assert.Equal(t, agent.StatusIdle, task.Status)
	assert.Empty(t, task.Branch)
	_, err = f.run(index, AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "x", Mode: "review"})
	assertAgentErr(t, err, "invalid")

	build := AgentCommand{Op: OpMessage, AfterSeq: task.HeadSeq, Text: "build it", Mode: agent.PhaseBuild, IdempotencyKey: "build-1"}
	first := f.must(index, build)
	task = f.task(index)
	assert.Equal(t, agent.PhaseBuild, task.Phase)
	assert.Equal(t, "task/1-add-dark-mode", task.Branch)
	assert.Equal(t, "65f1bf27bc3bf70f64657658635e66094edbcb4d", task.BranchSHA, "master's head when the build was asked for")
	again := f.must(index, build)
	assert.True(t, again.Replayed)
	assert.Equal(t, first.Seq, again.Seq)
	setBranch(t, f, task.Branch, task.BranchSHA) // the push through the hooks needs a server, see TestAnorakTaskBranch
	attempt, gen = f.lease(index)
	assert.Equal(t, task.BranchSHA, attemptRow(t, f, attempt).BaseSHA, "the build turn starts on the branch the message assigned")
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{})})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "and the tests", Mode: agent.PhaseBuild})
	assert.Equal(t, task.Branch, f.task(index).Branch, "the next build reuses the branch")

	turnMode := func() agent.Phase {
		turn, has, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
		require.NoError(t, err)
		require.True(t, has)
		return turn.Mode
	}
	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	assert.Equal(t, agent.PhaseBuild, turnMode())
	f.must(index, AgentCommand{Op: OpStop})

	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "plan the rest", Mode: agent.PhasePlan})
	attempt, gen = f.lease(index)
	revision := newAgentID()
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, f.task(index).TurnID, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "1. the rest"}),
		runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{PlanRevision: revision}),
	})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "why?", Mode: agent.PhasePlan})
	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
	assert.Equal(t, agent.PhasePlan, turnMode(), "a planning turn resumes as one, in the build phase too")
	f.must(index, AgentCommand{Op: OpStop})

	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	task = f.task(index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, "task/1-add-dark-mode", task.Branch, "the branch the first build assigned")
	f.must(index, AgentCommand{Op: OpStop})
	_, err = f.run(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	assertAgentErr(t, err, "already_approved")

	task = f.task(index)
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	rebuilt, err := catchUpTaskOf(f.ctx, f.repo, index)
	require.NoError(t, err)
	assert.Equal(t, []any{task.Phase, task.Branch, task.BranchSHA, task.Status, task.ApprovedRevision}, []any{rebuilt.Phase, rebuilt.Branch, rebuilt.BranchSHA, rebuilt.Status, rebuilt.ApprovedRevision}, "the journal rebuilds the same task")
	setBranch(t, f, task.Branch, "") // the repo outlives the test
}

func TestAgentCreateBuilding(t *testing.T) {
	f := newAgentsFixture(t)
	create := AgentCommand{Op: OpCreate, Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: agent.PhaseBuild, IdempotencyKey: "build"}
	first := f.must(0, create)
	task := f.task(first.Index)
	assert.Equal(t, agent.PhaseBuild, task.Phase)
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, "task/1-add-dark-mode", task.Branch)
	assert.Equal(t, "65f1bf27bc3bf70f64657658635e66094edbcb4d", task.BranchSHA)
	turn, has, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, agent.PhaseBuild, turn.Mode)
	again := f.must(0, create)
	assert.True(t, again.Replayed)
	assert.Equal(t, []agent.Kind{agent.KindTaskCreated, agent.KindTurnStarted}, journalKinds(t, f, first.Index), "one create")

	title := agenttest.SecretFixtures[0].Secret + " login"
	named := f.task(f.must(0, AgentCommand{Op: OpCreate, Title: title, BaseBranch: "master", Engine: "claude", Text: "fix it", Mode: agent.PhaseBuild}).Index)
	sanitizer, err := NewAgentSanitizer()
	require.NoError(t, err)
	assert.Equal(t, agent.TaskBranch(named.Index, sanitizer.String(title)), named.Branch, "named from the title the journal keeps")
	assert.NotEqual(t, agent.TaskBranch(named.Index, title), named.Branch)

	missing := AgentCommand{Op: OpCreate, Title: "Add dark mode", BaseBranch: "gone", Engine: "claude", Text: "build it", Mode: agent.PhaseBuild, IdempotencyKey: "missing"}
	for range 2 { // a refusal releases its key, so a retry is checked again
		_, err = f.run(0, missing)
		assertAgentErr(t, err, "no_base")
	}
	missing.BaseBranch, missing.IdempotencyKey = "master:README.md", "revision"
	_, err = f.run(0, missing)
	assertAgentErr(t, err, "no_base")
	missing.BaseBranch, missing.Mode, missing.IdempotencyKey = "master", "review", "mode"
	_, err = f.run(0, missing)
	assertAgentErr(t, err, "invalid")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	rebuilt, err := catchUpTaskOf(f.ctx, f.repo, first.Index)
	require.NoError(t, err)
	assert.Equal(t, []any{task.Phase, task.Branch, task.BranchSHA}, []any{rebuilt.Phase, rebuilt.Branch, rebuilt.BranchSHA}, "the journal rebuilds the same task")
}

func journalKinds(t *testing.T, f *agentsFixture, index int64) []agent.Kind {
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	var kinds []agent.Kind
	for _, c := range commits {
		for _, e := range c.Events {
			kinds = append(kinds, e.Kind)
		}
	}
	return kinds
}

func TestAgentCommandIdempotency(t *testing.T) {
	f := newAgentsFixture(t)
	create := AgentCommand{Op: OpCreate, IdempotencyKey: "create-1", Title: "T", BaseBranch: "master", Engine: "claude"}
	first := f.must(0, create)
	assert.EqualValues(t, 2, first.Seq)
	second := f.must(0, create)
	assert.Equal(t, AgentCommandResult{Index: second.Index, Seq: second.Seq, Status: second.Status}, *first, "a replay answers what the first run did")
	assert.True(t, second.Replayed)
	other := create
	other.Title = "Other"
	_, err := f.run(0, other)
	assertAgentErr(t, err, "idempotency_key_reused")

	// a command written before its receipt was finished, by a claimant that then stalled
	index := first.Index
	comment := AgentCommand{Op: OpComment, IdempotencyKey: "comment-1", Text: "hi"}
	canonical, _ := json.MarshalDeterministic(comment)
	key := serverDigest("2", "1", strconv.FormatInt(index, 10), OpComment, "comment-1")
	request := serverDigest(string(canonical))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentReceipt{RepoID: 1, ClientKey: key, Request: request, State: anorak_model.ReceiptRunning, ClaimToken: "stalled", ClaimedAt: time.Now().UnixMilli(), TaskIndex: index}))
	_, err = f.run(index, comment)
	assertAgentErr(t, err, "in_progress")
	_, err = appendAgentTask(f.ctx, f.repo, index, func(*anorak_model.AgentTask) (*writePlan, error) {
		data, _ := json.Marshal(agent.Comment{Text: "hi"})
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindComment, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}, Client: &agent.ClientRef{Key: key, Request: request}, Data: data}}}, nil
	})
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentReceipt)).Where("client_key = ?", key).Update(map[string]any{"claimed_at": time.Now().Add(-2 * receiptClaim).UnixMilli()})
	require.NoError(t, err)
	seq := f.task(index).HeadSeq
	replay := f.must(index, comment)
	assert.True(t, replay.Replayed, "the takeover finds the command in the journal")
	assert.Equal(t, seq, f.task(index).HeadSeq, "and writes nothing")
	stale := &anorak_model.AgentReceipt{ID: unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentReceipt{ClientKey: key}).ID, ClaimToken: "stalled"}
	finishReceipt(f.ctx, stale, &AgentCommandResult{Seq: 999})
	assert.NotContains(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentReceipt{ClientKey: key}).Response, "999", "a lost claim does not overwrite")

	// a create retried after its receipt expired still finds its task
	_, err = db.GetEngine(f.ctx).Where("1 = 1").Delete(new(anorak_model.AgentReceipt))
	require.NoError(t, err)
	again := f.must(0, create)
	assert.Equal(t, first.Index, again.Index)
	assert.Equal(t, first.Seq, again.Seq, "rebuilt from the commit that holds the command")
	assert.True(t, again.Replayed)

	// a refused takeover of a create keeps the receipt and its index, so a stalled claimant that resumes and writes
	// that index is found by the retry, and the key never creates a second task
	refused := AgentCommand{Op: OpCreate, IdempotencyKey: "refused", Title: "T", BaseBranch: "master", Engine: "codex"}
	canonical, _ = json.MarshalDeterministic(refused)
	key, request = serverDigest("2", "1", "create", OpCreate, "refused"), serverDigest(string(canonical))
	reservedIndex, err := anorak_model.NextAgentTaskIndex(f.ctx, f.repo.ID)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentReceipt{RepoID: 1, ClientKey: key, Request: request, State: anorak_model.ReceiptRunning, ClaimToken: "stalled", ClaimedAt: time.Now().Add(-2 * receiptClaim).UnixMilli(), TaskIndex: reservedIndex}))
	_, err = f.run(0, refused)
	assertAgentErr(t, err, "not_connected")
	reserved := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentReceipt{ClientKey: key})
	assert.Equal(t, reservedIndex, reserved.TaskIndex)
	assert.Zero(t, reserved.ClaimedAt, "the refusal gives up its claim")
	runner := fixtureRunner(t, f)
	runner.Capabilities.Engines = append(runner.Capabilities.Engines, agent.EngineInfo{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}})
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: runner.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	tasks, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Count(new(anorak_model.AgentTask))
	require.NoError(t, err)
	retry := f.must(0, refused)
	assert.Equal(t, reservedIndex, retry.Index, "the retry writes the index the stalled claimant holds")
	_, err = appendAgentTask(f.ctx, f.repo, reservedIndex, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task != nil { // the stalled claimant resumes as RunAgentCommand does
			if replay, err := commandInJournal(f.ctx, f.repo, f.resolved(), task, key, request); err != nil || replay != nil {
				return &writePlan{done: true}, err
			}
		}
		events, err := planCommand(f.ctx, f.user, f.perm, f.repo, task, reservedIndex, refused)
		if err != nil {
			return nil, err
		}
		events[0].Client = &agent.ClientRef{Key: key, Request: request}
		return &writePlan{events: events}, nil
	})
	require.NoError(t, err)
	after, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Count(new(anorak_model.AgentTask))
	require.NoError(t, err)
	assert.Equal(t, tasks+1, after, "so the key creates one task")
	// other refusals delete their receipt, since every claimant of the key writes the same task
	_, err = f.run(index, AgentCommand{Op: OpMessage, IdempotencyKey: "stale", Text: "go", Mode: agent.PhasePlan, AfterSeq: 999})
	assertAgentErr(t, err, "stale")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentReceipt{ClientKey: serverDigest("2", "1", strconv.FormatInt(index, 10), OpMessage, "stale")})

	reader, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, nil)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, f.user, reader, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}), index, comment)
	assertAgentErr(t, err, "not_found")
}

func TestAgentConcurrentWrites(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = RunAgentCommand(f.ctx, f.user, f.perm, f.repo, index, AgentCommand{Op: OpComment, IdempotencyKey: fmt.Sprintf("c-%d", i), Text: "x"})
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			assert.ErrorIs(t, err, errAgentsBusy, "only a journal that keeps moving refuses")
		}
	}
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	assert.Equal(t, commits[len(commits)-1].Meta.HeadSeq, f.task(index).HeadSeq, "every write was projected, in order")
}

type recordingPublisher struct {
	fail bool
	seqs []int64
}

func (p *recordingPublisher) PublishAgentEvents(_ context.Context, _, _ int64, events []agent.Envelope) error {
	if p.fail {
		return errors.New("broker down")
	}
	for _, e := range events {
		p.seqs = append(p.seqs, e.Seq)
	}
	return nil
}

func TestAgentCrashRecovery(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	pub := &recordingPublisher{fail: true}
	defer test.MockVariableValue[AgentPublisher](&agentPublisher, pub)()

	published := f.task(index).PublishedSeq
	f.must(index, AgentCommand{Op: OpComment, Text: "one"})
	assert.Equal(t, published, f.task(index).PublishedSeq, "a failed publish leaves published_seq pending")

	// a durable append whose projection never happened
	task := f.task(index)
	data, _ := json.Marshal(agent.Comment{Text: "two"})
	e := agent.Envelope{V: 1, ID: newAgentID(), Task: index, Seq: task.HeadSeq + 1, Time: agentNow(), Kind: agent.KindComment, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}, Data: data}
	next := *task
	require.NoError(t, applyEventState(&next, &e))
	_, err := journal.Append(f.ctx, f.journal(), git.Sha1ObjectFormat, task.HeadCommit, []agent.Envelope{e}, metaOf(&next), agentSig())
	require.NoError(t, err)
	assert.Equal(t, task.HeadSeq, f.task(index).HeadSeq, "the projection is behind")

	pub.fail = false
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, task.HeadSeq+1, f.task(index).HeadSeq, "reconciliation projects it")
	assert.Equal(t, f.task(index).HeadSeq, f.task(index).PublishedSeq)
	require.Len(t, pub.seqs, 2)
	for i, seq := range pub.seqs {
		assert.Equal(t, published+int64(i)+1, seq, "published once each, in order, from where it stopped")
	}
}

func TestAgentLeaseExpiryAndPendingStop(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", f.task(index).ID).Update(map[string]any{"expires_at": time.Now().Add(-time.Second).UnixMilli()})
	require.NoError(t, err)
	_, err = RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
	assertAgentErr(t, err, "fenced")
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, agent.StatusQueued, f.task(index).Status, "a lost lease queues the turn again")
	turn, has, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	require.True(t, has)
	assert.Positive(t, turn.StartedUnix)
	assert.Zero(t, turn.EndedUnix, "the turn queued again still runs, the gap counted")

	stale := &anorak_model.AgentLease{TaskID: f.task(index).ID, AttemptID: attempt, Gen: gen, State: anorak_model.LeaseExpiring}
	attempt2, gen2 := f.lease(index)
	assert.EqualValues(t, 2, gen2)
	seq := f.task(index).HeadSeq
	require.NoError(t, ExpireLease(f.ctx, f.repo, stale))
	assert.Equal(t, seq, f.task(index).HeadSeq, "a stale expiry does nothing to the new attempt")

	task := f.task(index)
	task.PendingStop = "archived"
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, task, "pending_stop"))
	_, err = RenewLease(f.ctx, f.repo, index, 1, attempt2, gen2)
	assertAgentErr(t, err, "fenced")
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt2, gen2, []RunnerEvent{runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "hi"})})
	assertAgentErr(t, err, "fenced")
	require.NoError(t, ReconcileAgents(f.ctx))
	task = f.task(index)
	assert.Equal(t, agent.StatusStopped, task.Status)
	assert.Empty(t, task.PendingStop)
	turn, _, err = anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, turn.EndedUnix, turn.StartedUnix, "the stop ends it")
	assert.Positive(t, turn.EndedUnix)
	_, _, _, err = GrantLease(f.ctx, f.repo, index, 1, 1)
	assertAgentErr(t, err, "not_queued")
}

func TestAgentRebuildFromRefs(t *testing.T) {
	f := newAgentsFixture(t)
	first := f.create()
	f.lease(first)
	second := f.create()
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))

	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	task := f.task(first)
	assert.Equal(t, agent.StatusStopped, task.Status, "an active task is stopped as recovered")
	assert.EqualValues(t, 1, task.Generation)
	lease, has, err := anorak_model.GetAgentLease(f.ctx, task.ID)
	require.NoError(t, err)
	assert.True(t, has)
	assert.Equal(t, anorak_model.LeaseEnded, lease.State, "leases never come back")
	assert.Equal(t, "Add dark mode", f.task(second).Title)
	next, err := anorak_model.NextAgentTaskIndex(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.Greater(t, next, second, "the index allocator restarts above the refs")

	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 1)) // the rows went with the repo's host
	third := f.create()
	require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(agent.TaskRef(first)).WithRepo(f.journal()).Run(f.ctx))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.True(t, f.task(first).Damaged, "a projected task whose ref is gone")
	assert.Equal(t, agent.StatusStopped, f.task(third).Status, "and the rebuild goes on past it")
}

func TestAgentContentIsRedacted(t *testing.T) {
	f := newAgentsFixture(t)
	defer test.MockVariableValue(&agentTaskSecrets, func(context.Context, *anorak_model.AgentTask) ([]string, error) {
		return []string{agenttest.RegisteredSecret}, nil
	})()
	var all strings.Builder
	for _, fx := range agenttest.SecretFixtures {
		all.WriteString(fx.Text + "\n")
	}
	index := f.create()
	f.must(index, AgentCommand{Op: OpComment, Text: all.String()})
	attempt, gen := f.lease(index)
	task := f.task(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, Output: all.String()}),
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: newAgentID(), Number: 1, Text: all.String()}),
	})
	require.NoError(t, err)

	head, err := journal.Head(f.ctx, f.journal(), index)
	require.NoError(t, err)
	files, _, err := gitcmd.NewCommand("ls-tree", "-r", "--name-only").AddDynamicArguments(head).WithRepo(f.journal()).RunStdString(f.ctx)
	require.NoError(t, err)
	for path := range strings.SplitSeq(strings.TrimSpace(files), "\n") {
		blob, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(head + ":" + path).WithRepo(f.journal()).RunStdString(f.ctx)
		require.NoError(t, err)
		agenttest.AssertNoSecrets(t, blob)
	}
	revision := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentPlanRevision{TaskID: task.ID, Number: 1})
	agenttest.AssertNoSecrets(t, revision.Text)
	assert.Contains(t, revision.Text, "[REDACTED:")
}

func TestAgentTurnBudget(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where("turn_id = ?", task.TurnID).Update(map[string]any{"content_bytes": agent.MaxTurnBytes - 5})
	require.NoError(t, err)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "this is past the budget"})})
	require.NoError(t, err)
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	last := commits[len(commits)-1].Events[0]
	assert.Contains(t, string(last.Data), "[anorak: omitted 23 bytes]", "the turn's budget survives a restart through the projection")
}

func TestAgentRunnerBatchChecks(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	msg := runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "hi"})

	acks, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{msg, msg})
	require.NoError(t, err)
	assert.Len(t, acks, 1, "an identical repeat is merged")
	assert.Equal(t, task.HeadSeq+1, f.task(index).HeadSeq)

	reordered := msg
	reordered.Data = json.Value(`{ "text" : "hi" }`)
	again, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{reordered})
	require.NoError(t, err, "whitespace does not make a retry conflict")
	assert.Equal(t, acks[0].Seq, again[0].Seq)

	fresh := runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "new"})
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{fresh, msg})
	assertAgentErr(t, err, "invalid") // stored events must come first

	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 99, attempt, gen, []RunnerEvent{fresh})
	assertAgentErr(t, err, "fenced") // another runner cannot use the attempt
	_, err = RenewLease(f.ctx, f.repo, index, 99, attempt, gen)
	assertAgentErr(t, err, "fenced")

	refs := runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{
		{Kind: "instructions", Path: "AGENTS.md", Confirmed: true},
		{Kind: agent.ContextTasksSnapshot},
		{Kind: agent.ContextTasksList, Confirmed: true},
		{Kind: agent.ContextTaskConversation, Task: 2, FromSeq: 1, ToSeq: 4, Confirmed: true},
		{Kind: "instructions", Path: "web/AGENTS.md", Scope: agent.ContextScopeRepo, Reason: "nested", Order: 2, SHA: "65f1bf27bc3bf70f64657658635e66094edbcb4d", Confirmed: true},
		{Kind: "skill", Name: "release-notes", Scope: agent.ContextScopeRepo},
		{Kind: "mcp", Name: "github", Scope: agent.ContextScopeRepo, Status: "connected", Transport: "stdio"},
		{Kind: "skill", Count: 12, Scope: agent.ContextScopeSystem},
		{Kind: "mcp", Name: "claude.ai Slack", Scope: agent.ContextScopeUser, Status: "needs-auth", Transport: "http"},
		{Kind: "plugin", Name: "review@marketplace", Scope: agent.ContextScopePlugin},
		{Kind: "instructions", Path: "~/.claude/CLAUDE.md", Scope: agent.ContextScopeUser},
		{Kind: agent.ContextTasksSnapshot, Count: 30, LeftOut: 4},
		{Kind: agent.ContextHistoryLeftOut, FromSeq: 1, ToSeq: 3, FromTurn: 1, ToTurn: 2},
	}})
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{refs})
	require.NoError(t, err, "files, skills and MCP servers, counts, and the repo's other tasks the turn read")
	sessions := runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{
		{Kind: agent.ContextSession, Reason: agent.SessionNew, Why: []string{"pause", "later_code", "state", "pause"}},
		{Kind: agent.ContextSession, Reason: agent.SessionContinued},
		{Kind: agent.ContextCompaction, Trigger: "auto", BeforeTokens: 967_000, AfterTokens: 31_000},
		{Kind: agent.ContextCompaction},
		{Kind: agent.ContextTasksSnapshot, Count: 3, Reason: agent.ContextKept},
	}})
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{sessions})
	require.NoError(t, err, "how the session started, a later host's code dropped, its compactions, and a block it kept")
	stored, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	var loaded agent.ContextLoaded
	require.NoError(t, json.Unmarshal(stored[len(stored)-1].Events[0].Data, &loaded))
	assert.Equal(t, []string{"pause", "state"}, loaded.Items[0].Why)
	tooMany := make([]agent.ContextItem, agent.MaxContextItems+1)
	for i := range tooMany {
		tooMany[i] = agent.ContextItem{Kind: agent.ContextTasksList}
	}
	for name, e := range map[string]RunnerEvent{
		"too many context items":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: tooMany}),
		"a task item with a path":          runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextTasksList, Path: "x"}}}),
		"a conversation without a range":   runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextTaskConversation, Task: 2, FromSeq: 5, ToSeq: 4}}}),
		"a file naming a task":             runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Path: "s.md", Task: 2}}}),
		"a skill with a path and a name":   runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Path: "s.md", Name: "s"}}}),
		"a skill named with a path":        runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "../s"}}}),
		"a count without a scope":          runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Count: 3}}}),
		"a commit ID of a name":            runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "s", SHA: "65f1bf27bc3bf70f64657658635e66094edbcb4d"}}}),
		"an unknown scope":                 runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "s", Scope: "team"}}}),
		"an unknown reason":                runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "AGENTS.md", Reason: "because"}}}),
		"a transport on a skill":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "s", Transport: "stdio"}}}),
		"a task item with a scope":         runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextTasksList, Scope: agent.ContextScopeRepo}}}),
		"a name without a scope":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "s"}}}),
		"a home path in the repo":          runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "~/.claude/CLAUDE.md", Scope: agent.ContextScopeRepo}}}),
		"an absolute path without a scope": runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "/home/tj/CLAUDE.md"}}}),
		"a path out of the repo":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "web/../../x.md", Scope: agent.ContextScopeRepo}}}),
		"a count past the bound":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Count: 10_001, Scope: agent.ContextScopeUser}}}),
		"left out turns without a range":   runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextHistoryLeftOut, FromTurn: 1, ToTurn: 2}}}),
		"left out tasks of a file":         runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "AGENTS.md", LeftOut: 2}}}),
		"a continued session with reasons": runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextSession, Reason: agent.SessionContinued, Why: []string{"pause"}}}}),
		"a session of no reason":           runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextSession}}}),
		"a kept file":                      runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "AGENTS.md", Reason: agent.ContextKept}}}),
		"a kept page of tasks":             runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextTasksList, Reason: agent.ContextKept}}}),
		"a compaction's figure on a file":  runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "instructions", Path: "AGENTS.md", BeforeTokens: 3}}}),
		"a compaction trigger in words":    runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: agent.ContextCompaction, Trigger: "Near the window"}}}),

		"a revision out of order": runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: newAgentID(), Number: 5, Text: "x"}),
		"a bad call_id":           runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "has spaces", Status: agent.ToolOK}),
		"a checkpoint off-branch": runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{SHA: "65f1bf27bc3bf70f64657658635e66094edbcb4d", Branch: "master"}),
		"a server kind":           runnerEvent(agent.KindTaskStopped, task.TurnID, agent.TaskStopped{Reason: "driver"}),
	} {
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{e})
		assertAgentErr(t, err, "invalid")
		_ = name
	}

	token := agenttest.SecretFixtures[2].Secret
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: token, Status: agent.ToolOK})})
	require.NoError(t, err)
	commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
	require.NoError(t, err)
	b, _ := json.Marshal(commits[len(commits)-1].Events)
	agenttest.AssertNoSecrets(t, string(b)) // a call_id is a free-form name, so it is redacted
	assert.Equal(t, agent.StatusRunning, f.task(index).Status, "nothing invalid moved the task")
}

// TestAgentSettings: the driver sets what the next turns run as, an agent whose engine, model and effort the repo's host
// must run for them and take, or a one-off model at its engine's effort; the same pick changes nothing, and the next
// turn asks for it.
func TestAgentSettings(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create() // claude, opus
	n := 0
	as := func(engine, model, effort string) error {
		n++
		p := &anorak_model.AgentProfile{Name: fmt.Sprintf("Agent %d", n), Engine: engine, Model: model, Effort: effort}
		require.NoError(t, CreateAgentProfile(f.ctx, f.user.ID, p))
		_, err := f.run(index, AgentCommand{Op: OpSettings, Agent: p.ID})
		return err
	}
	oneOff := func(engine, model string) error {
		_, err := f.run(index, AgentCommand{Op: OpSettings, Engine: engine, Model: model})
		return err
	}
	assertAgentErr(t, as("claude", "opus", "high"), "effort_unsupported") // the host lists no efforts yet
	assertAgentErr(t, oneOff("claude", "-rf"), "invalid")
	assertAgentErr(t, oneOff("codex", ""), "not_connected")
	_, err := f.run(index, AgentCommand{Op: OpSettings, Agent: 999})
	assertAgentErr(t, err, "invalid") // not one of theirs
	_, err = f.run(index, AgentCommand{Op: OpSettings, Agent: 1, Engine: "claude"})
	assertAgentErr(t, err, "invalid") // both
	host := f.host()
	host.Capabilities.Engines = []agent.EngineInfo{
		{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}, Efforts: []string{"low", "high"}},
		{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}, Efforts: []string{"low", "ultra"}, Models: []agent.ModelInfo{
			{ID: "gpt-6-luna", Name: "Luna", Efforts: []string{"low"}, Default: true},
			{ID: "gpt-6.2-sol", Efforts: []string{"low", "ultra"}},
			{ID: "codex-no-effort"},
		}},
	}
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: host.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))

	for _, model := range []string{"gpt-6-luna", "", "codex-no-effort"} {
		assertAgentErr(t, as("codex", model, "ultra"), "effort_unsupported")
	}
	luna := &anorak_model.AgentProfile{Name: "Luna ultra", Engine: "codex", Model: "gpt-6-luna", Effort: "ultra"}
	require.NoError(t, CreateAgentProfile(f.ctx, f.user.ID, luna))
	_, err = f.run(0, AgentCommand{Op: OpCreate, Title: "A task", BaseBranch: "master", Agent: luna.ID, Text: "plan it"})
	assertAgentErr(t, err, "effort_unsupported")
	require.NoError(t, as("codex", "", "low"))
	require.NoError(t, as("codex", "saved-unlisted-model", "ultra"))
	require.NoError(t, as("codex", "gpt-6.2-sol", "ultra"))
	assert.Equal(t, "codex", f.task(index).Engine)
	require.NoError(t, oneOff("codex", "gpt-6-luna"))
	task := f.task(index)
	assert.Equal(t, agent.AIModel{Engine: "codex", Model: "gpt-6-luna"}, task.Agent.AIModel, "a one-off pick runs at the engine's effort")
	assert.Equal(t, []any{int64(0), ""}, []any{task.Agent.ID, task.Agent.Instructions}, "with no instructions")
	assert.Contains(t, []string{"Luna", "gpt-6-luna"}, task.Agent.Name, "named after its model")
	require.NoError(t, as("claude", "opus", "high"))
	task = f.task(index)
	assert.Equal(t, []string{"claude", "opus", "high"}, []string{task.Engine, task.Model, task.Effort})
	f.must(index, AgentCommand{Op: OpSettings, Agent: task.Agent.ID})
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, agent.KindCommandNoop, events[len(events)-1].Kind, "the same agent changes nothing")

	runner := fixtureRunner(t, f)
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, []string{"claude", "opus", ""}, []string{lease.Engine, lease.Model, lease.Effort}, "the queued turn keeps what it was queued with")

	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "go on", Mode: agent.PhasePlan})
	events, _, err = ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	var started agent.TurnStarted
	require.NoError(t, json.Unmarshal(events[len(events)-1].Data, &started))
	assert.Equal(t, "high", started.Identity.EffortRequested, "the next turn asks for the effort")
	assert.Equal(t, "claude", started.Identity.Engine)
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, "high", lease.Effort)

	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpClose})
	assertAgentErr(t, oneOff("claude", "sonnet"), "invalid_transition")
}

// TestAgentRepoMCPAllowed: the driver allows the repo's MCP servers as they stand where the next turn starts, the lease
// carries the allowance, taking it back or a takeover clears it, and a changed .mcp.json refuses an old allowance.
func TestAgentRepoMCPAllowed(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	current := "d1"
	defer test.MockVariableValue(&taskRepoMCP, func(context.Context, *repo_model.Repository, *anorak_model.AgentTask) (*agent.RepoMCP, error) {
		return &agent.RepoMCP{Servers: []string{"github"}, Digest: current}, nil
	})()
	allow := func(digest string) error {
		_, err := f.run(index, AgentCommand{Op: OpSettings, MCPAllowed: &digest})
		return err
	}
	assertAgentErr(t, allow("d0"), "stale")
	require.NoError(t, allow("d1"))
	task := f.task(index)
	assert.Equal(t, "d1", task.MCPAllowed)
	assert.Equal(t, []string{"claude", "opus"}, []string{task.Engine, task.Model}, "the engine and model stay")
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"engine":"claude","model":"opus","agent":{"name":"opus","engine":"claude","model":"opus"},"mcp_allowed":"d1"}`, string(events[len(events)-1].Data))
	lease, err := DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, "d1", lease.MCPAllowed)

	require.NoError(t, allow(""))
	assert.Empty(t, f.task(index).MCPAllowed)
	current = "d2"
	require.NoError(t, allow("d2"))

	f.must(index, AgentCommand{Op: OpStop})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	connectUser(t, f, 4)
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: 2})
	require.NoError(t, err)
	assert.Empty(t, f.task(index).MCPAllowed, "the servers would run as the new driver, who hasn't allowed them")
}

func TestAgentTakeover(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	connectUser(t, f, 4)
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	takeover := func() error {
		_, err := RunAgentCommand(f.ctx, user4, perm4, f.repo, index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: 2})
		return err
	}
	assertAgentErr(t, takeover(), "takeover_running") // queued counts as running
	f.must(index, AgentCommand{Op: OpStop})
	host := f.host()
	host.Capabilities.Engines = append(host.Capabilities.Engines, agent.EngineInfo{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}})
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: host.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	f.must(index, AgentCommand{Op: OpSettings, Engine: "codex", Model: "gpt-6.2-sol"}) // user 4 has only Claude
	setAllowAll(f.ctx, t, 4, true)
	require.NoError(t, takeover())
	task := f.task(index)
	assert.EqualValues(t, 4, task.DriverID)
	assert.Equal(t, agent.StatusStopped, task.Status)
	assert.Equal(t, []string{"claude", ""}, []string{task.Engine, task.Model}, "an engine the new driver can run, with its defaults")
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	var created agent.TaskCreated
	var took agent.TaskTakeover
	require.NoError(t, json.Unmarshal(events[0].Data, &created))
	require.Equal(t, agent.KindTaskSettings, events[len(events)-1].Kind)
	require.NoError(t, json.Unmarshal(events[len(events)-2].Data, &took))
	assert.False(t, created.AllowAll, "the creator's setting is off")
	assert.True(t, took.AllowAll, "the new driver's setting, recorded with the takeover")
	assert.Equal(t, agent.PermissionAsk, created.Permissions[agent.GroupCommands])
	assert.Equal(t, agent.PermissionDo, took.Permissions[agent.GroupCommands], "allow-all reads as the commands group")
	assert.Len(t, took.Permissions, len(agent.PermissionGroups), "every group, starting settings filled in")
	assert.Equal(t, took.Permissions, task.Permissions, "the task row holds the takeover's")
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, index, AgentCommand{Op: OpResume, IdempotencyKey: newAgentID(), AfterSeq: f.task(index).HeadSeq})
	require.NoError(t, err)
	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, &agent.LeaseAuthor{Name: "user4", Email: user4.GetPlaceholderEmail()}, lease.Author, "the new driver's turns commit as them, a blank full name as their username")

	setAllowAll(f.ctx, t, f.user.ID, true)
	events, _, err = ListAgentEvents(f.ctx, f.repo, f.create(), 0, 1)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(events[0].Data, &created))
	assert.True(t, created.AllowAll, "and the creator's, with the task")
}

type countingPublisher struct {
	mu    sync.Mutex
	calls int
}

func (p *countingPublisher) PublishAgentEvents(context.Context, int64, int64, []agent.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return nil
}

func TestAgentPublishCompareAndSwap(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	pub := &countingPublisher{}
	defer test.MockVariableValue[AgentPublisher](&agentPublisher, pub)()
	task := f.task(index)
	_, err := db.GetEngine(f.ctx).Table(task).ID(task.ID).Update(map[string]any{"published_seq": 0})
	require.NoError(t, err)
	task.PublishedSeq = 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { assert.NoError(t, publishAgentTask(f.ctx, f.repo, f.resolved(), task)) })
	}
	wg.Wait()
	assert.Equal(t, task.HeadSeq, f.task(index).PublishedSeq, "one swap wins, the rest change nothing")
}

func TestAgentReconcileFindsQuietWrites(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	f.must(index, AgentCommand{Op: OpStop})
	task := f.task(index)

	// a durable write on a stopped, fully published task that crashed before its projection
	data, _ := json.Marshal(agent.Comment{Text: "late"})
	e := agent.Envelope{V: 1, ID: newAgentID(), Task: index, Seq: task.HeadSeq + 1, Time: agentNow(), Kind: agent.KindComment, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}, Data: data}
	next := *task
	require.NoError(t, applyEventState(&next, &e))
	_, err := journal.Append(f.ctx, f.journal(), git.Sha1ObjectFormat, task.HeadCommit, []agent.Envelope{e}, metaOf(&next), agentSig())
	require.NoError(t, err)

	// and a task whose ref was written but never projected at all
	created := agent.Envelope{V: 1, ID: newAgentID(), Task: 7, Seq: 1, Time: agentNow(), Kind: agent.KindTaskCreated, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}}
	created.Data, _ = json.Marshal(agent.TaskCreated{Title: "orphan", BaseBranch: "master", Engine: "claude", DriverID: 2})
	orphan := &anorak_model.AgentTask{Index: 7}
	require.NoError(t, applyEventState(orphan, &created))
	_, err = journal.Append(f.ctx, f.journal(), git.Sha1ObjectFormat, "", []agent.Envelope{created}, metaOf(orphan), agentSig())
	require.NoError(t, err)

	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, task.HeadSeq+1, f.task(index).HeadSeq)
	assert.Equal(t, "orphan", f.task(7).Title)
}

func TestAgentBudgetIgnoresBatchBoundaries(t *testing.T) {
	f := newAgentsFixture(t)
	stored := func(split bool) []string {
		index := f.create()
		attempt, gen := f.lease(index)
		task := f.task(index)
		_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where("turn_id = ?", task.TurnID).Update(map[string]any{"content_bytes": agent.MaxTurnBytes - 100})
		require.NoError(t, err)
		events := []RunnerEvent{
			runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: strings.Repeat("a", 101)}),
			runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: strings.Repeat("b", 20)}),
		}
		if split {
			for _, e := range events {
				_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{e})
				require.NoError(t, err)
			}
		} else {
			_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
			require.NoError(t, err)
		}
		commits, err := journal.Read(f.ctx, f.journal(), index, "", 0)
		require.NoError(t, err)
		var texts []string
		for _, c := range commits {
			for _, e := range c.Events {
				if e.Kind == agent.KindMessageAgent {
					var d agent.MessageAgent
					require.NoError(t, json.Unmarshal(e.Data, &d))
					texts = append(texts, d.Text)
				}
			}
		}
		return texts
	}
	combined := stored(false)
	assert.Equal(t, []string{"[anorak: omitted 101 bytes]", strings.Repeat("b", 20)}, combined)
	assert.Equal(t, combined, stored(true), "one batch or two store the same")
}

func TestAgentCommandAnswersItsOwnCommit(t *testing.T) {
	f := newAgentsFixture(t)
	granted := false
	defer test.MockVariableValue(&afterAgentProjection, func(ctx context.Context, repo *repo_model.Repository, index int64) {
		if granted {
			return
		}
		granted = true
		// another process's write, just before the create's final catch-up (a memory lock is per process)
		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		require.NoError(t, err)
		e := agent.Envelope{V: 1, ID: newAgentID(), Task: index, Seq: task.HeadSeq + 1, Time: agentNow(), Kind: agent.KindAttemptStarted, Turn: task.TurnID, Attempt: newAgentID(), Gen: 1, Actor: agent.Actor{Type: agent.ActorSystem}}
		e.Data, _ = json.Marshal(agent.AttemptStarted{RunnerID: 1, Gen: 1, ExpiresAt: agentNow().Add(agent.LeaseTTL)})
		next := *task
		require.NoError(t, applyEventState(&next, &e))
		_, err = journal.Append(ctx, repo.AgentsStorageRepo(), git.Sha1ObjectFormat, task.HeadCommit, []agent.Envelope{e}, metaOf(&next), agentSig())
		require.NoError(t, err)
	})()
	create := AgentCommand{Op: OpCreate, IdempotencyKey: "own-commit", Title: "T", BaseBranch: "master", Engine: "claude"}
	first := f.must(0, create)
	assert.EqualValues(t, 2, first.Seq)
	assert.Equal(t, agent.StatusQueued, first.Status)
	assert.Equal(t, agent.StatusRunning, f.task(first.Index).Status, "the lease grant landed")
	_, err := db.GetEngine(f.ctx).Where("1 = 1").Delete(new(anorak_model.AgentReceipt))
	require.NoError(t, err)
	replay := f.must(0, create)
	assert.Equal(t, first.Seq, replay.Seq)
	assert.Equal(t, first.Status, replay.Status)
}

func TestAgentPlanRevisionChain(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	r1, r2, r3 := newAgentID(), newAgentID(), newAgentID()
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: r1, Number: 1, Text: "a"}),
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: r2, Number: 2, Text: "b", BasedOn: r1}),
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: r3, Number: 3, Text: "c", BasedOn: r1}),
	})
	assertAgentErr(t, err, "invalid") // r3 must build on r2, the latest when it arrives
}

func TestAgentDeleteTask(t *testing.T) {
	f := newAgentsFixture(t)
	create := AgentCommand{Op: OpCreate, IdempotencyKey: "made", Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}
	index := f.must(0, create).Index
	f.lease(index)
	assertAgentErr(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false), "active")
	f.must(index, AgentCommand{Op: OpStop})
	deletable := func(index int64) bool {
		t.Helper()
		d, err := AgentTasksDeletable(f.ctx, f.user, f.perm, f.repo, []*anorak_model.AgentTask{f.task(index)})
		require.NoError(t, err)
		return d[index]
	}
	assert.True(t, deletable(index), "as soon as the stop is written")

	stalled := &anorak_model.AgentReceipt{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, ClientKey: "stalled", Request: "r", State: anorak_model.ReceiptRunning, ClaimToken: "c", TaskIndex: index}
	require.NoError(t, db.Insert(f.ctx, stalled))
	assertAgentErr(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false), "busy")
	assert.False(t, deletable(index), "nor offered while a command runs")
	_, err := db.DeleteByID[anorak_model.AgentReceipt](f.ctx, stalled.ID)
	require.NoError(t, err)

	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	readerPerm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, reader)
	require.NoError(t, err)
	assertAgentErr(t, DeleteAgentTask(f.ctx, reader, readerPerm, f.repo, index, false), "forbidden")

	task := f.task(index)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocSearch)))
	defer func() {
		require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocSearch)))
	}()
	_, artifact, err := PutArtifact(f.ctx, f.repo, DocWriter{Doer: f.user, Task: task}, PutDocOptions{Path: "report.md", Content: strings.NewReader("by the task"), Size: 11})
	require.NoError(t, err)
	_, _, err = PutDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: f.user}, PutDocOptions{Path: "report.md", Content: strings.NewReader("a doc"), Size: 5})
	require.NoError(t, err)
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false))
	head, err := journal.Head(f.ctx, f.journal(), index)
	require.NoError(t, err)
	assert.Empty(t, head, "its journal goes")
	_, err = GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindArtifact, task.ID, "report.md")
	assert.ErrorIs(t, err, ErrDocNotExist, "its artifacts go")
	_, err = storage.AnorakDocs.Stat(artifact.StoragePath)
	assert.Error(t, err, "with their blobs")
	_, err = GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "report.md")
	assert.NoError(t, err, "a doc of the same name stays")
	for _, table := range []any{new(anorak_model.AgentTurn), new(anorak_model.AgentAttempt), new(anorak_model.AgentLease), new(anorak_model.AgentEvent)} {
		n, err := db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Count(table)
		require.NoError(t, err)
		assert.Zero(t, n, "%T", table)
	}
	require.NoError(t, ReconcileAgents(f.ctx))
	_, has, err := anorak_model.GetAgentTask(f.ctx, f.repo.ID, index)
	require.NoError(t, err)
	assert.False(t, has, "reconciliation finds nothing to bring back")
	assertAgentErr(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false), "not_found")
	_, err = f.run(0, create)
	assertAgentErr(t, err, "not_found") // the create's receipt stays and never makes the task again
	n, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Count(new(anorak_model.AgentTask))
	require.NoError(t, err)
	assert.Zero(t, n)

	damaged := f.create()
	assert.Greater(t, damaged, index, "its index is never used again")
	attempt, gen := f.lease(damaged)
	task = f.task(damaged)
	task.Damaged = true
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, task, "damaged"))
	assertAgentErr(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, damaged, false), "held")
	soon, err := AgentTaskDeleteSoon(f.ctx, f.user, f.perm, f.repo, task)
	require.NoError(t, err)
	assert.True(t, soon, "its page reads the state again once the host let go")
	_, err = RenewLease(f.ctx, f.repo, damaged, 1, attempt, gen)
	assertAgentErr(t, err, "fenced") // nothing can stop it, so its host lets go
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", task.ID).Update(map[string]any{"expires_at": 0})
	require.NoError(t, err)
	lease, _, err := anorak_model.GetAgentLease(f.ctx, task.ID)
	require.NoError(t, err)
	require.NoError(t, ExpireLease(f.ctx, f.repo, lease))
	lease, _, err = anorak_model.GetAgentLease(f.ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.LeaseEnded, lease.State, "its journal takes no lease.lost, so the lease just ends")
	assert.True(t, deletable(damaged), "a damaged task can't be stopped, so it goes once its lease expired")
	soon, err = AgentTaskDeleteSoon(f.ctx, f.user, f.perm, f.repo, task)
	require.NoError(t, err)
	assert.False(t, soon)
	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, damaged, false))
}

// TestAgentReviewerSettings: a task starts with the driver's first Reviewers as agents, two on one model included,
// reviewing when there are any, and the driver changes them with Settings by agent ID.
func TestAgentReviewerSettings(t *testing.T) {
	f := newAgentsFixture(t)
	opus := f.agentProfile(f.user.ID, "Opus", "claude", "opus", "", "")
	security, perf := f.agentProfile(f.user.ID, "Security", "claude", "sonnet", "medium", "Security."), f.agentProfile(f.user.ID, "Perf", "codex", "gpt-6-luna", "", "")
	docs := f.agentProfile(f.user.ID, "Docs", "claude", "sonnet", "medium", "Docs.")
	require.NoError(t, SetAgentLists(f.ctx, f.user.ID, &AgentLists{Coding: []int64{opus.ID}, Reviewers: []int64{security.ID, perf.ID, docs.ID}}))

	index := f.create()
	task := f.task(index)
	assert.Equal(t, []agent.Copy{copyOf(security), copyOf(perf), copyOf(docs)}, task.Reviewers, "two agents may share a model")
	assert.True(t, task.Reviews)

	off := false
	f.must(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{perf.ID}, Reviews: &off})
	task = f.task(index)
	assert.Equal(t, []agent.Copy{copyOf(perf)}, task.Reviewers)
	assert.False(t, task.Reviews)
	assert.Equal(t, int64(0), task.Agent.ID, "reviewers alone leave the coding pick")
	f.must(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{perf.ID}}) // the same reviewers
	assert.Equal(t, []agent.Copy{copyOf(perf)}, f.task(index).Reviewers)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, agent.KindCommandNoop, events[len(events)-1].Kind, "the same values change nothing")
	many := make([]int64, 0, agent.MaxReviewers+1)
	for i := range agent.MaxReviewers + 1 {
		many = append(many, f.agentProfile(f.user.ID, fmt.Sprintf("R%d", i), "claude", "", "", "").ID)
	}
	for _, ids := range [][]int64{many, {perf.ID, perf.ID}, {0}} {
		_, err = f.run(index, AgentCommand{Op: OpSettings, Reviewers: &ids})
		assertAgentErr(t, err, "invalid")
	}
	other := f.agentProfile(4, "Theirs", "claude", "", "", "")
	_, err = f.run(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{other.ID}})
	assertAgentErr(t, err, "invalid") // another person's agent

	_, err = DeleteAgentProfile(f.ctx, f.user.ID, perf.ID)
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{perf.ID, security.ID}}) // a deleted reviewer the task has stays
	assert.Equal(t, []agent.Copy{copyOf(perf), copyOf(security)}, f.task(index).Reviewers)
}

// TestAgentReviewerEdges: reviews turn on only with reviewers, a task created without a list doesn't review, a
// takeover moves the task to the taker's own agents, and a stored list that no longer passes reads as empty.
func TestAgentReviewerEdges(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	task := f.task(index)
	assert.Empty(t, task.Reviewers)
	assert.False(t, task.Reviews, "no list, no reviews")
	on, off := true, false
	_, err := f.run(index, AgentCommand{Op: OpSettings, Reviews: &on})
	assertAgentErr(t, err, "invalid") // no reviewers to ask
	sonnet := f.agentProfile(f.user.ID, "Sonnet", "claude", "sonnet", "", "Mine.")
	f.must(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{sonnet.ID}, Reviews: &on})
	f.must(index, AgentCommand{Op: OpSettings, Reviews: &off})
	assert.False(t, f.task(index).Reviews, "the switch alone")
	f.must(index, AgentCommand{Op: OpSettings, Reviews: &on})
	f.must(index, AgentCommand{Op: OpSettings, Reviewers: &[]int64{}})
	task = f.task(index)
	assert.Empty(t, task.Reviewers)
	assert.False(t, task.Reviews, "removing the last reviewer turns reviews off")

	f.must(index, AgentCommand{Op: OpSettings, Agent: f.agentProfile(f.user.ID, "Coder", "claude", "opus", "", "Mine too.").ID, Reviewers: &[]int64{sonnet.ID}, Reviews: &on})
	connectUser(t, f, 4)
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	perm, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	theirs := f.agentProfile(4, "Their reviewer", "codex", "", "", "")
	require.NoError(t, SetAgentLists(f.ctx, 4, &AgentLists{Reviewers: []int64{theirs.ID}}))
	f.must(index, AgentCommand{Op: OpStop})
	_, err = RunAgentCommand(f.ctx, user4, perm, f.repo, index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: 2})
	require.NoError(t, err)
	task = f.task(index)
	assert.Equal(t, int64(4), task.DriverID)
	assert.Equal(t, agent.AIModel{Engine: "claude", Model: "opus"}, task.Agent.AIModel, "the taker runs the model as a one-off pick")
	assert.Equal(t, []any{int64(0), ""}, []any{task.Agent.ID, task.Agent.Instructions}, "not the old driver's agent")
	assert.Equal(t, []agent.Copy{copyOf(theirs)}, task.Reviewers, "the taker's own reviewers")
	assert.True(t, task.Reviews)

	require.NoError(t, user_model.SetUserSetting(f.ctx, f.user.ID, settingReviewerAgents, `{"not":"a list"}`))
	reviewers, err := firstReviewerCopies(f.ctx, f.user.ID)
	require.NoError(t, err)
	assert.Empty(t, reviewers, "a stored list that doesn't parse reads as empty")
}

// TestAgentReopen: a completed task comes back with Reopen or its driver's message, as idle with its conversation, and
// a message to it starts the turn too.
func TestAgentReopen(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	kinds := func() (out []agent.Kind) {
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		for _, e := range events[len(events)-3:] {
			out = append(out, e.Kind)
		}
		return out
	}
	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpReopen})
	assert.Equal(t, agent.StatusStopped, f.task(index).Status, "a task that isn't completed takes no reopen")
	assert.Equal(t, agent.KindCommandNoop, kinds()[2])

	f.must(index, AgentCommand{Op: OpClose})
	require.Equal(t, agent.StatusDone, f.task(index).Status)
	f.must(index, AgentCommand{Op: OpReopen})
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "idle, whatever it was before")
	f.must(index, AgentCommand{Op: OpReopen})
	assert.Equal(t, agent.KindCommandNoop, kinds()[2], "twice is once")

	f.must(index, AgentCommand{Op: OpClose})
	_, err := f.run(index, AgentCommand{Op: OpMessage, AfterSeq: 1, Text: "more", Mode: agent.PhasePlan})
	assertAgentErr(t, err, "stale")
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "more", Mode: agent.PhasePlan})
	assert.Equal(t, agent.StatusQueued, f.task(index).Status)
	assert.Equal(t, []agent.Kind{agent.KindTaskReopened, agent.KindMessageUser, agent.KindTurnStarted}, kinds())

	listed := func(archived bool) bool {
		tasks, err := ListAgentTasks(f.ctx, f.repo, AgentTaskFilter{Done: optional.Some(true), Archived: optional.Some(archived)})
		require.NoError(t, err)
		return slices.ContainsFunc(tasks, func(task *anorak_model.AgentTask) bool { return task.Index == index })
	}
	f.must(index, AgentCommand{Op: OpArchive})
	require.Equal(t, agent.StatusDone, f.task(index).Status, "archiving a queued task closes it")
	assert.True(t, f.task(index).Archived)
	assert.True(t, listed(true))
	f.must(index, AgentCommand{Op: OpArchive})
	assert.Equal(t, agent.KindCommandNoop, kinds()[2], "archiving an archived task changes nothing")
	f.must(index, AgentCommand{Op: OpReopen})
	assert.False(t, f.task(index).Archived, "reopening clears it")
	f.must(index, AgentCommand{Op: OpClose})
	assert.True(t, listed(false))
	f.must(index, AgentCommand{Op: OpArchive})
	assert.True(t, f.task(index).Archived, "a completed task moves to Archived")
	assert.True(t, listed(true))
	assert.False(t, listed(false))
	f.must(index, AgentCommand{Op: OpMessage, AfterSeq: f.task(index).HeadSeq, Text: "more", Mode: agent.PhasePlan})
	assert.False(t, f.task(index).Archived, "a message reopens an archived task too")

	f.must(index, AgentCommand{Op: OpStop})
	f.must(index, AgentCommand{Op: OpClose})
	archive := func(archived bool) {
		f.repo.IsArchived = archived
		_, err := db.GetEngine(f.ctx).ID(f.repo.ID).Cols("is_archived").Update(f.repo)
		require.NoError(t, err)
	}
	archive(true)
	defer archive(false)
	_, err = f.run(index, AgentCommand{Op: OpReopen})
	assertAgentErr(t, err, "not_eligible")
}

// TestArchiveReplay: a journal replays an archive, also of a completed task, and refuses a second plain close.
func TestArchiveReplay(t *testing.T) {
	task := &anorak_model.AgentTask{}
	apply := func(kind agent.Kind, data string) error {
		return applyEventState(task, &agent.Envelope{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: json.Value(data)})
	}
	require.NoError(t, apply(agent.KindTaskCreated, `{"title":"t","base_branch":"main","engine":"claude","model":"opus","driver_id":2,"text":"x"}`))
	require.NoError(t, apply(agent.KindTaskClosed, `{"reason":"closed"}`))
	assert.False(t, task.Archived)
	require.NoError(t, apply(agent.KindTaskClosed, `{"reason":"archived"}`))
	assert.True(t, task.Archived)
	assert.Equal(t, agent.StatusDone, task.Status)
	require.NoError(t, apply(agent.KindTaskReopened, `{}`))
	assert.False(t, task.Archived)
	assert.Equal(t, agent.StatusIdle, task.Status)
	require.NoError(t, apply(agent.KindTaskClosed, `{"reason":"archived"}`))
	assert.ErrorIs(t, apply(agent.KindTaskClosed, `{"reason":"closed"}`), agent.ErrDamaged, "a done task takes no plain close")
	assert.ErrorIs(t, apply(agent.KindTaskClosed, `{"reason":"archived"}`), agent.ErrDamaged, "nor a second archive")
}
