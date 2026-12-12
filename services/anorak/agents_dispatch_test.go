// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func fixtureRunner(t *testing.T, f *agentsFixture) *anorak_model.AgentRunner {
	return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: 1})
}

// connectUser gives a user an agent on the repo's host: the host maps them, and they have Claude connected on it.
func connectUser(t *testing.T, f *agentsFixture, userID int64) *anorak_model.AgentRunner {
	runner := fixtureRunner(t, f)
	var ids []int64
	require.NoError(t, db.GetEngine(f.ctx).Table(new(anorak_model.AgentHostUser)).Where("host_id = ?", runner.ID).Cols("user_id").Find(&ids))
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, runner, hostUsers(append(ids, userID)...), agent.ReportFormat2))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: userID, RunnerID: runner.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	return runner
}

// TestGitAuthor: a driver's commits name them by their git name, else their username, else their ID, and always by their
// no-reply address, never the real one they may not keep private.
func TestGitAuthor(t *testing.T) {
	u := &user_model.User{ID: 7, Name: "ann", LowerName: "ann", FullName: "Ann <Lee>\r", Email: "ann@real.test"}
	assert.Equal(t, &agent.LeaseAuthor{Name: "Ann Lee", Email: u.GetPlaceholderEmail()}, gitAuthor(u))
	u.FullName = " "
	assert.Equal(t, "ann", gitAuthor(u).Name)
	u.FullName = `,:;"'\`
	assert.Equal(t, "ann", gitAuthor(u).Name, "a name of only what git strips, which it refuses")
	u.Name = "<>"
	assert.Equal(t, "user-7", gitAuthor(u).Name)
	u.FullName = strings.Repeat("é", 200)
	assert.Equal(t, strings.Repeat("é", 128), gitAuthor(u).Name)
	defer test.MockVariableValue(&setting.Service.NoReplyAddress, strings.Repeat("a", 300)+".test")()
	assert.True(t, gitAuthor(u).Usable(), "a long no-reply domain, never cut")
	assert.True(t, strings.HasSuffix(gitAuthor(u).Email, ".test"))
	setting.Service.NoReplyAddress = "<noreply>"
	assert.Nil(t, gitAuthor(u), "an address git can't take names nobody")
}

func TestDispatchAgentTurn(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	first, second := f.create(), f.create()

	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NotNil(t, lease)
	task := f.task(first)
	assert.Equal(t, first, lease.Task, "the oldest queued turn first")
	assert.Equal(t, task.TurnID, lease.Turn)
	assert.Equal(t, agent.PhasePlan, lease.Mode)
	assert.True(t, lease.ContextReports)
	assert.Empty(t, lease.Effort, "the engine's own")
	assert.Equal(t, agent.LoginSubscription, lease.Login)
	assert.Equal(t, anorak_model.AgentPushToken(lease.Attempt), lease.GitToken)
	assert.Equal(t, &agent.LeaseAuthor{Name: "User Two", Email: f.user.GetPlaceholderEmail()}, lease.Author, "the driver, by their no-reply address")
	master, _, err := gitcmd.NewCommand("rev-parse", "refs/heads/master").WithRepo(f.repo).RunStdString(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, master[:40], lease.BaseSHA, "a planning attempt starts from the base branch's head")
	attempt, _, err := anorak_model.GetAgentAttempt(f.ctx, lease.Attempt)
	require.NoError(t, err)
	assert.Equal(t, attempt.Seq, lease.Head)
	assert.Equal(t, "user2", lease.Repo.Owner)
	assert.Contains(t, lease.Repo.CloneURL, "user2/repo1.git")

	// with a slot free, a host the repo doesn't use runs none of these, and the repo's host runs none for a driver it
	// doesn't map, or with a stale report
	runner.Capabilities.MaxParallel = 2
	other := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Capabilities: runner.Capabilities}
	require.NoError(t, db.Insert(f.ctx, other))
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, other, hostUsers(2), agent.ReportFormat2))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: other.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	_, err = DispatchAgentTurn(f.ctx, other)
	require.ErrorIs(t, err, ErrNoAgentWork, "the repo doesn't use it")
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, runner, hostUsers(4), agent.ReportFormat2))
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "it doesn't map the driver")
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, runner, hostUsers(2), agent.ReportFormat2))
	restore := test.MockVariableValue(&hostUsersFresh, 0)
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "a stale report maps nobody")
	restore()

	// a second Claude turn of the account runs beside the first while the runner has a slot; a full runner takes
	// nothing more
	lease2, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err, "Claude's turns share a login")
	assert.Equal(t, second, lease2.Task)
	codex := runner.Capabilities
	codex.Engines = append(codex.Engines, agent.EngineInfo{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}})
	runner.Capabilities = codex
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: runner.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	f.must(0, AgentCommand{Op: OpCreate, Title: "With codex", BaseBranch: "master", Engine: "codex", Text: "plan it"})
	f.must(0, AgentCommand{Op: OpCreate, Title: "With codex too", BaseBranch: "master", Engine: "codex", Text: "plan it"})
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "the runner runs at most max_parallel turns")
	runner.Capabilities.MaxParallel = 4
	l, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err, "another engine's turn takes a free slot")
	assert.Equal(t, "codex", l.Engine)
	l, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err, "Codex's turns share a login too")
	assert.Equal(t, "codex", l.Engine)
}

// TestHostFencing fences a running attempt once its host stops serving it: the host no longer maps the credential
// owner, its report goes stale, or the repo moves to another host. Renewals, event ingest and git access all stop.
func TestHostFencing(t *testing.T) {
	for name, change := range map[string]func(f *agentsFixture) func(){
		"unmapped": func(f *agentsFixture) func() {
			require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, fixtureRunner(t, f), hostUsers(4), agent.ReportFormat2))
			return func() {}
		},
		"stale": func(f *agentsFixture) func() {
			return test.MockVariableValue(&hostUsersFresh, 0)
		},
		"reassigned": func(f *agentsFixture) func() {
			other := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID()}
			require.NoError(t, db.Insert(f.ctx, other))
			require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, other.ID))
			return func() {}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentsFixture(t)
			index := f.create()
			attempt, gen := f.lease(index)
			_, err := RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
			require.NoError(t, err)
			defer change(f)()
			_, err = RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
			assertAgentErr(t, err, "fenced")
			_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindMessageAgent, f.task(index).TurnID, agent.MessageAgent{Text: "hi"})})
			assertAgentErr(t, err, "fenced")
			_, err = CheckAgentGitAccess(f.ctx, f.repo, f.user, attempt, false)
			assertAgentErr(t, err, "fenced")
		})
	}
}

// TestDisabledWriter disables one of two writers sharing the repo's host: their attempt is fenced and their turns don't
// go out, while the other writer's attempt goes on.
func TestDisabledWriter(t *testing.T) {
	f := newAgentsFixture(t)
	runner := connectUser(t, f, 4)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	theirs, err := RunAgentCommand(f.ctx, user4, perm4, f.repo, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "x", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	require.NoError(t, err)
	mine := f.create()
	theirLease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.Equal(t, theirs.Index, theirLease.Task)
	attempt, gen := f.lease(mine)

	_, err = db.GetEngine(f.ctx).ID(4).Cols("prohibit_login").Update(&user_model.User{ProhibitLogin: true})
	require.NoError(t, err)
	_, err = RenewLease(f.ctx, f.repo, theirs.Index, runner.ID, theirLease.Attempt, theirLease.Gen)
	assertAgentErr(t, err, "fenced")
	_, err = RenewLease(f.ctx, f.repo, mine, runner.ID, attempt, gen)
	require.NoError(t, err, "the other writer's attempt goes on")
}

func TestDispatchAPIKeyLogin(t *testing.T) {
	f := newAgentsFixture(t)
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentConnection)).Where("owner_id = 2").Update(map[string]any{"login": agent.LoginAPIKey})
	require.NoError(t, err)
	runner := fixtureRunner(t, f)
	runner.Capabilities.Engines[0].Logins = []agent.Login{agent.LoginAPIKey}
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)

	index := f.create()
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, f.task(index).TurnID)
	require.NoError(t, err)
	assert.Equal(t, agent.LoginAPIKey, turn.Identity.Login, "the turn records the login the driver has")
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, agent.LoginAPIKey, lease.Login)
}

func TestAgentLeaseCalls(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	f.must(index, AgentCommand{Op: OpComment, Text: "for the people reading"})
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NotNil(t, lease)

	// the conversation runs through the attempt's start, without comments, page by page
	page, err := AgentLeaseConversation(f.ctx, runner, lease.Attempt, lease.Gen, 0, 1, false)
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
	assert.Equal(t, int64(1), page.Next)
	var kinds []agent.Kind
	for after := int64(0); ; {
		page, err := AgentLeaseConversation(f.ctx, runner, lease.Attempt, lease.Gen, after, 0, false)
		require.NoError(t, err)
		for _, e := range page.Events {
			kinds = append(kinds, e.Kind)
			assert.LessOrEqual(t, e.Seq, lease.Head)
		}
		if after = page.Next; after == 0 {
			break
		}
	}
	assert.NotContains(t, kinds, agent.KindComment)
	assert.Equal(t, agent.KindAttemptStarted, kinds[len(kinds)-1])

	// an approval the driver answers comes back as a command until the runner acknowledges it
	requestID := newAgentID()
	acks, err := IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: "bash", Summary: "run it", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}}),
	}})
	require.NoError(t, err)
	require.Len(t, acks, 1)
	page, err = AgentLeaseConversation(f.ctx, runner, lease.Attempt, lease.Gen, lease.Head-1, 0, false)
	require.NoError(t, err)
	assert.Equal(t, []int64{lease.Head}, []int64{page.Events[len(page.Events)-1].Seq}, "what the attempt wrote itself is not in it")
	renewed, err := RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen})
	require.NoError(t, err)
	assert.Empty(t, renewed.Commands)
	for _, d := range []agent.ApprovalDecision{agent.AllowTask, agent.AllowAll} { // as a runner tool's that asks every call
		_, err = f.run(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: d})
		assertAgentErr(t, err, "invalid") // the request doesn't offer it
	}
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	if assert.Len(t, turn.Waits, 1, "the wait for the answer is left out of the turn's time") {
		assert.GreaterOrEqual(t, turn.Waits[0].From, turn.StartedUnix)
		assert.GreaterOrEqual(t, turn.Waits[0].To, turn.Waits[0].From)
		assert.Positive(t, turn.Waits[0].To)
	}
	renewed, err = RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen, Ack: renewed.Cursor})
	require.NoError(t, err)
	require.Len(t, renewed.Commands, 1)
	assert.Equal(t, agent.Command{ID: renewed.Commands[0].ID, Seq: renewed.Commands[0].Seq, Op: agent.CommandAnswer, RequestID: requestID, Decision: agent.AllowOnce}, renewed.Commands[0])
	again, err := RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen})
	require.NoError(t, err)
	assert.Equal(t, renewed.Commands, again.Commands, "unacknowledged, it comes again")
	again, err = RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen, Ack: renewed.Cursor})
	require.NoError(t, err)
	assert.Empty(t, again.Commands)

	// deltas go through; another runner's calls with the attempt are fenced
	require.NoError(t, PublishAgentLeaseDeltas(f.ctx, runner, lease.Attempt, &agent.DeltaBatch{Gen: lease.Gen, Deltas: []agent.RunnerDelta{messageDelta(lease.Turn, 0, true, "hi")}}))
	require.NoError(t, PublishAgentLeaseDeltas(f.ctx, runner, lease.Attempt, &agent.DeltaBatch{Gen: lease.Gen, Context: &agent.ContextWindow{UsedTokens: 12_000, WindowTokens: 200_000}}), "a context window alone")
	assertAgentErr(t, PublishAgentLeaseDeltas(f.ctx, runner, lease.Attempt, &agent.DeltaBatch{Gen: lease.Gen, Context: &agent.ContextWindow{UsedTokens: -1}}), "invalid")
	other := &anorak_model.AgentRunner{OwnerID: 2, UUID: newAgentID(), TokenHash: newAgentID()}
	require.NoError(t, db.Insert(f.ctx, other))
	_, err = RenewAgentLease(f.ctx, other, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen})
	assertAgentErr(t, err, "fenced")
	_, err = AgentLeaseConversation(f.ctx, other, lease.Attempt, lease.Gen, 0, 0, false)
	assertAgentErr(t, err, "fenced")

	// a lease nobody renews ends within the expiry worker's next pass, and the turn is queued again
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where(builder.Eq{"attempt_id": lease.Attempt}).Update(map[string]any{"expires_at": time.Now().Add(-time.Second).UnixMilli()})
	require.NoError(t, err)
	require.NoError(t, expireAgentLeases(f.ctx))
	assert.Equal(t, agent.StatusQueued, f.task(index).Status)
	_, err = RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen})
	assertAgentErr(t, err, "fenced")
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "nothing is dispatched while agents are off")
}

// TestRunnerWithdrawsApproval: a runner withdraws a card whose call the engine gave up, only its attempt's pending one or
// one the driver's answer beat it to, and the task runs on.
func TestRunnerWithdrawsApproval(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.True(t, lease.WithdrawApprovals)
	ingest := func(events ...agent.RunnerEvent) error {
		_, err := IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: events})
		return err
	}
	ask := func(id string) agent.RunnerEvent {
		return runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: id, CallID: "c1", Tool: "bash", Summary: "run it", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}})
	}
	withdraw := func(id, reason string) agent.RunnerEvent {
		return runnerEvent(agent.KindApprovalVoided, lease.Turn, agent.ApprovalVoided{RequestID: id, Reason: reason})
	}

	first := newAgentID()
	require.NoError(t, ingest(ask(first)))
	assertAgentErr(t, ingest(withdraw(first, "stopped")), "invalid")
	assertAgentErr(t, ingest(withdraw(newAgentID(), agent.VoidGivenUp)), "invalid")
	require.NoError(t, ingest(withdraw(first, agent.VoidGivenUp)))
	task := f.task(index)
	assert.Equal(t, agent.StatusRunning, task.Status)
	assert.Empty(t, task.PendingApproval)
	_, err = f.run(index, AgentCommand{Op: OpAnswer, RequestID: first, Decision: agent.AllowOnce})
	assertAgentErr(t, err, "stale")

	second := newAgentID()
	require.NoError(t, ingest(ask(second)))
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: second, Decision: agent.Deny})
	require.NoError(t, ingest(withdraw(second, agent.VoidGivenUp)), "the answer came first")
	assert.Equal(t, agent.StatusRunning, f.task(index).Status)
	assertAgentErr(t, ingest(withdraw(newAgentID(), agent.VoidGivenUp)), "invalid")

	third := newAgentID()
	require.NoError(t, ingest(ask(third), withdraw(third, agent.VoidGivenUp), runnerEvent(agent.KindTurnCompleted, lease.Turn, agent.TurnCompleted{})))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status)
}

// TestDispatchRaces covers what can change between dispatch choosing a turn and granting it, and leases that expired
// without anyone ending them yet.
func TestDispatchRaces(t *testing.T) {
	t.Run("TakenOver", func(t *testing.T) {
		// the host chooses user 2's turn; before the grant, user 2 stops it and user 4 takes over and resumes
		f := newAgentsFixture(t)
		runner := fixtureRunner(t, f)
		index := f.create()
		connectUser(t, f, 4)
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
		require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
		perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
		require.NoError(t, err)
		defer test.MockVariableValue(&beforeDispatchGrant, func() {
			f.must(index, AgentCommand{Op: OpStop})
			for _, cmd := range []AgentCommand{{Op: OpTakeover, DriverID: 2}, {Op: OpResume, AfterSeq: f.task(index).HeadSeq + 2}} { // after the takeover and its settings
				cmd.IdempotencyKey = newAgentID()
				_, err := RunAgentCommand(f.ctx, user4, perm4, f.repo, index, cmd)
				require.NoError(t, err)
			}
		})()
		_, err = DispatchAgentTurn(f.ctx, runner)
		require.ErrorIs(t, err, ErrNoAgentWork)
		task := f.task(index)
		assert.Equal(t, int64(4), task.DriverID)
		assert.Equal(t, agent.StatusQueued, task.Status, "user 4's turn waits for the next poll")
	})

	t.Run("Unmapped", func(t *testing.T) {
		// the host chooses user 2's turn; before the grant, its report stops mapping user 2
		f := newAgentsFixture(t)
		runner := fixtureRunner(t, f)
		index := f.create()
		defer test.MockVariableValue(&beforeDispatchGrant, func() {
			require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, fixtureRunner(t, f), nil, agent.ReportFormat2))
		})()
		_, err := DispatchAgentTurn(f.ctx, runner)
		require.ErrorIs(t, err, ErrNoAgentWork)
		assert.Equal(t, agent.StatusQueued, f.task(index).Status)
	})

	t.Run("ExpiredLease", func(t *testing.T) {
		// a lease past its expiry that nobody ended yet stops counting only once it can't be renewed any more
		f := newAgentsFixture(t)
		runner := fixtureRunner(t, f)
		runner.Capabilities.MaxParallel = 1
		first := f.create()
		lease, err := DispatchAgentTurn(f.ctx, runner)
		require.NoError(t, err)
		second := f.create()
		_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where(builder.Eq{"attempt_id": lease.Attempt}).Update(map[string]any{"expires_at": time.Now().Add(-time.Second).UnixMilli()})
		require.NoError(t, err)
		next, err := DispatchAgentTurn(f.ctx, runner)
		require.NoError(t, err)
		assert.Equal(t, second, next.Task)
		old, _, err := anorak_model.GetAgentLease(f.ctx, f.task(first).ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.LeaseExpiring, old.State, "no renewal can bring the old lease back")
		active, err := db.GetEngine(f.ctx).Where("runner_id = ? AND state = ?", runner.ID, anorak_model.LeaseActive).Count(new(anorak_model.AgentLease))
		require.NoError(t, err)
		assert.Equal(t, int64(1), active)
	})

	t.Run("PastTheFirstPage", func(t *testing.T) {
		// the oldest queued turns need an engine the runner lost; a later one still runs
		f := newAgentsFixture(t)
		runner := fixtureRunner(t, f)
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: runner.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		runner.Capabilities.Engines = append(runner.Capabilities.Engines, agent.EngineInfo{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}})
		_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
		require.NoError(t, err)
		for range 2 {
			f.must(0, AgentCommand{Op: OpCreate, Title: "With codex", BaseBranch: "master", Engine: "codex", Text: "plan it"})
		}
		index := f.create()
		_, err = db.GetEngine(f.ctx).Where("engine = ?", "codex").Delete(new(anorak_model.AgentConnection))
		require.NoError(t, err)
		defer test.MockVariableValue(&dispatchScan, 1)()
		lease, err := DispatchAgentTurn(f.ctx, runner)
		require.NoError(t, err)
		assert.Equal(t, index, lease.Task)
	})
}

// TestLeaseAccessRevoked takes the driver's write access away while their turn runs: every lease call is fenced, and
// a retry of what the server already stored is still acknowledged.
func TestLeaseAccessRevoked(t *testing.T) {
	f := newAgentsFixture(t)
	runner := connectUser(t, f, 4)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, user4, perm4, f.repo, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "x", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	require.NoError(t, err)
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	stored := &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{runnerEvent(agent.KindMessageAgent, lease.Turn, agent.MessageAgent{Text: "before"})}}
	acks, err := IngestAgentLease(f.ctx, runner, lease.Attempt, stored)
	require.NoError(t, err)

	_, err = db.GetEngine(f.ctx).Where("repo_id = 1 AND user_id = 4").Cols("mode").Update(&repo_model.Collaboration{Mode: 1})
	require.NoError(t, err)
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	_, err = RenewAgentLease(f.ctx, runner, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen})
	assertAgentErr(t, err, "fenced")
	_, err = AgentLeaseConversation(f.ctx, runner, lease.Attempt, lease.Gen, 0, 0, false)
	assertAgentErr(t, err, "fenced")
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{runnerEvent(agent.KindMessageAgent, lease.Turn, agent.MessageAgent{Text: "after"})}})
	assertAgentErr(t, err, "fenced")
	assertAgentErr(t, PublishAgentLeaseDeltas(f.ctx, runner, lease.Attempt, &agent.DeltaBatch{Gen: lease.Gen, Deltas: []agent.RunnerDelta{messageDelta(lease.Turn, 0, true, "hi")}}), "fenced")
	again, err := IngestAgentLease(f.ctx, runner, lease.Attempt, stored)
	require.NoError(t, err)
	assert.Equal(t, acks, again, "a retry of what is stored is acknowledged")
}

// TestDispatchInheritedHost runs a repo's turns on the instance's default host when the repo never picked one, and on
// the built-in host only for its owner.
func TestDispatchInheritedHost(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	index := f.create()
	_, err := db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Delete(new(anorak_model.AgentRepoSetting))
	require.NoError(t, err)
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "no default host yet")

	require.NoError(t, anorak_model.SetAgentDefaultHost(f.ctx, 0, runner.ID))
	runner.Builtin = true
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("builtin").Update(runner)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters))
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "the built-in host runs its owner's turns only")
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 4, 2, anorak_model.AgentPolicyWriters))
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, index, lease.Task)

	// and the host's heartbeat keeps the repo's folder there, which hasn't moved
	runner.Protocol = agent.ReportFormat3
	ws := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: index, Gen: 1}
	beat := &agent.HeartbeatRequest{
		ReportFormat: agent.ReportFormat3, Users: []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}},
		Inventory: []agent.InventoryEntry{{WorkspaceReport: ws, State: "ready"}},
	}
	remove, save, err := heartbeatAnswer(f.ctx, runner, beat, agent.ReportFormat3, answerRules{savedWork: true, inventory: true})
	require.NoError(t, err)
	assert.Empty(t, remove)
	assert.Empty(t, save, "not saved as moved")
}

// TestDispatchPromptNodeTurn: a prompt node's turn goes only to a host that runs turns with no workspace, since an
// older one would clone for it, and its lease carries nothing to clone or call with.
func TestDispatchPromptNodeTurn(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	master, _, gitErr := gitcmd.NewCommand("rev-parse", "refs/heads/master").WithRepo(f.repo).RunStdString(f.ctx)
	require.NoError(t, gitErr)
	node := &NodeStart{Turn: agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "body", Type: agent.OutputText}}, MaxTurns: 1, Commit: master[:40], NoWorkspace: true}, Origin: agent.NodeOrigin{RunID: 7, JobID: 8}}
	f.must(0, AgentCommand{Op: OpCreate, Title: "summarize", BaseBranch: "master", Engine: "claude", Text: "Summarize", Node: node})
	extensions := func(ext ...string) {
		runner.Capabilities.Extensions = ext
		_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
		require.NoError(t, err)
	}
	extensions(agent.ExtensionNodeTurns)
	_, err := DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "a host from before prompt nodes")
	extensions(agent.ExtensionNodeTurns, agent.ExtensionPromptNodes)
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, agent.PhaseNode, lease.Mode)
	assert.True(t, lease.Node.NoWorkspace)
	assert.Empty(t, lease.GitToken)
	assert.Empty(t, lease.ReadToken)
	assert.False(t, lease.PipelineTools)
	assert.Empty(t, lease.NodeTools)
}

// TestUnlistedNodeTask: a node task its origin marks unlisted stays out of task lists, but not out of a pin's lookup,
// and a rebuild from the journal keeps it so; an origin without the mark, as before it, stays listed.
func TestUnlistedNodeTask(t *testing.T) {
	f := newAgentsFixture(t)
	start := func(unlisted bool) int64 {
		node := &NodeStart{Turn: agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "body", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40), NoWorkspace: true}, Origin: agent.NodeOrigin{RunID: 7, JobID: 8, Unlisted: unlisted}}
		return f.must(0, AgentCommand{Op: OpCreate, Title: "summarize", BaseBranch: "master", Engine: "claude", Text: "Summarize", Node: node}).Index
	}
	hidden, listed := start(true), start(false)
	indexes := func(withUnlisted bool) []int64 {
		tasks, err := ListAgentTasks(f.ctx, f.repo, AgentTaskFilter{WithUnlisted: withUnlisted})
		require.NoError(t, err)
		var out []int64
		for _, task := range tasks {
			out = append(out, task.Index)
		}
		return out
	}
	check := func() {
		assert.True(t, f.task(hidden).Unlisted)
		assert.False(t, f.task(listed).Unlisted)
		assert.Equal(t, []int64{listed}, indexes(false))
		assert.ElementsMatch(t, []int64{hidden, listed}, indexes(true))
	}
	check()
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	check()
}

// TestModelServerTurns: agents on a person's two model servers beside their sign-ins on one host. Each turn runs on its
// own server's connection with its key; server turns take no account's turn, whatever the engine's SharedLogin, while
// a sign-in turn of an engine without it still waits for its account; and a turn queued for a server that doesn't
// answer, or isn't there, moves to the person's next agent that can run.
// modelServerHost makes the fixture's host run Claude and OpenCode on model servers too, with user 2's API key for
// OpenCode, and gives it with a maker of user 2's servers on it that answer.
func modelServerHost(t *testing.T, f *agentsFixture) (*anorak_model.AgentRunner, func(name, key string) *anorak_model.ModelServer) {
	host := fixtureRunner(t, f)
	host.Capabilities.MaxParallel = 8
	host.Capabilities.Engines = []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}, {Name: "opencode", Logins: []agent.Login{agent.LoginAPIKey}}}
	host.Capabilities.Extensions = []string{agent.ExtensionModelServers, agent.ExtensionHistorySummary}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: host.ID, Engine: "opencode", Login: agent.LoginAPIKey, Status: anorak_model.ConnectionConnected}))
	return host, func(name, key string) *anorak_model.ModelServer {
		enc, err := encryptKey(key)
		require.NoError(t, err)
		s := &anorak_model.ModelServer{
			RunnerID: host.ID, OwnerID: 2, Name: name, LowerName: strings.ToLower(name), URL: "http://" + strings.ToLower(name) + ":11434", KeyEnc: enc,
			Engines: []string{"claude", "opencode"}, Kinds: []agent.ModelServerKind{agent.KindAnthropic, agent.KindChat}, Models: []agent.ModelInfo{{ID: "qwen3-coder:30b"}},
			Status: anorak_model.ModelServerAnswers,
		}
		require.NoError(t, db.Insert(f.ctx, s))
		_, err = anorak_model.SyncModelServerConnections(f.ctx, s, host, nil)
		require.NoError(t, err)
		return s
	}
}

// onServer is user 2's agent on engine with the server's model.
func (f *agentsFixture) onServer(name, engine string, s *anorak_model.ModelServer) *anorak_model.AgentProfile {
	p := f.agentProfile(2, name, engine, "qwen3-coder:30b", "", "")
	p.ModelServer, p.ModelServerSource = s.Name, agent.ServerOwn
	require.NoError(f.t, anorak_model.UpdateAgentProfile(f.ctx, p))
	return p
}

func TestModelServerTurns(t *testing.T) {
	f := newAgentsFixture(t)
	host, server := modelServerHost(t, f)
	ollama, gpu := server("home-ollama", "sk-1"), server("GPU", "")
	local, big, sonnet := f.onServer("Local", "claude", ollama), f.onServer("Big", "opencode", gpu), f.agentProfile(2, "Sonnet", "claude", "sonnet", "", "")
	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{local.ID, big.ID, sonnet.ID}}))
	start := func(cmd AgentCommand) (*anorak_model.AgentTask, *anorak_model.AgentTurn) {
		cmd.Op, cmd.Title, cmd.BaseBranch, cmd.Text = OpCreate, "Add a health check", "master", "plan it"
		task := f.task(f.must(0, cmd).Index)
		turn, _, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
		require.NoError(t, err)
		return task, turn
	}

	_, turn := start(AgentCommand{Agent: local.ID})
	assert.Equal(t, agent.LoginModelServer, turn.Identity.Login)
	assert.Equal(t, "home-ollama", turn.Identity.ModelServer)
	assert.Nil(t, turn.Identity.Fallback)
	start(AgentCommand{Agent: big.ID})
	start(AgentCommand{Agent: big.ID})
	start(AgentCommand{Agent: sonnet.ID})
	start(AgentCommand{Engine: "opencode"})
	start(AgentCommand{Engine: "opencode"})
	grant := func() (*agent.Lease, *anorak_model.AgentConnection) {
		lease, err := DispatchAgentTurn(f.ctx, host)
		require.NoError(t, err)
		attempt, _, err := anorak_model.GetAgentAttempt(f.ctx, lease.Attempt)
		require.NoError(t, err)
		return lease, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentConnection{ID: attempt.ConnectionID})
	}
	lease, conn := grant()
	assert.Equal(t, ollama.ID, conn.ModelServerID)
	assert.Equal(t, &agent.LeaseModelServer{Name: "home-ollama", Source: agent.ServerOwn, URL: "http://home-ollama:11434", Key: "sk-1", Kind: agent.KindAnthropic}, lease.ModelServer)
	assert.Empty(t, lease.HistorySummary, "the summary model isn't on the server")
	for range 2 {
		lease, conn = grant()
		assert.Equal(t, gpu.ID, conn.ModelServerID, "OpenCode shares no sign-in, but a server's turns run side by side")
		assert.Equal(t, agent.KindChat, lease.ModelServer.Kind)
		assert.Empty(t, lease.ModelServer.Key)
	}
	lease, conn = grant()
	assert.Zero(t, conn.ModelServerID, "a sign-in turn beside the server turns")
	assert.Nil(t, lease.ModelServer)
	assert.NotEmpty(t, lease.HistorySummary)
	lease, _ = grant()
	assert.Equal(t, agent.LoginAPIKey, lease.Login)
	_, err := DispatchAgentTurn(f.ctx, host)
	require.ErrorIs(t, err, ErrNoAgentWork, "OpenCode's account runs one sign-in turn at a time, with slots to spare")

	// queued for a server that doesn't answer, the turn runs on the next Coding agent; for one that isn't there, past it
	_, err = db.GetEngine(f.ctx).ID(ollama.ID).Cols("status").Update(&anorak_model.ModelServer{Status: anorak_model.ModelServerNoAnswer})
	require.NoError(t, err)
	task, turn := start(AgentCommand{Agent: local.ID})
	assert.Equal(t, big.ID, task.Agent.ID)
	assert.Equal(t, &agent.TurnFallback{From: copyOf(local), Server: "home-ollama", ServerSource: agent.ServerOwn, Reason: agent.FallbackServerUnreachable, Tried: []int64{local.ID}}, turn.Identity.Fallback)
	assert.Equal(t, "GPU", turn.Identity.ModelServer)
	events, _, err := ListAgentEvents(f.ctx, f.repo, task.Index, 0, 0)
	require.NoError(t, err)
	kinds := make([]agent.Kind, 0, len(events))
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	assert.Equal(t, []agent.Kind{agent.KindTaskCreated, agent.KindTaskSettings, agent.KindTurnStarted}, kinds)
	assert.Equal(t, agent.ActorSystem, events[1].Actor.Type)
	require.NoError(t, anorak_model.DeleteModelServer(f.ctx, gpu.ID))
	task, turn = start(AgentCommand{Agent: big.ID})
	assert.Equal(t, sonnet.ID, task.Agent.ID)
	assert.Equal(t, agent.FallbackServerMissing, turn.Identity.Fallback.Reason)
	assert.Equal(t, agent.LoginSubscription, turn.Identity.Login)
	next, ok, err := nextAgent(f.ctx, f.repo, 2, agent.Copy{AIModel: agent.AIModel{Engine: "claude", Model: "x", Server: "HOME-OLLAMA", ServerSource: agent.ServerOwn}}, nil)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, sonnet.ID, next.ID, "a one-off pick starts from the top, past its own server and agents that can't run")
	_, ok, err = nextAgent(f.ctx, f.repo, 2, copyOf(local), []int64{sonnet.ID})
	require.NoError(t, err)
	assert.False(t, ok, "never one the chain tried")

	// with no other agent that can run, the turn stays on its agent, and a missing server refuses a new task
	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{local.ID, big.ID}}))
	task, turn = start(AgentCommand{Agent: local.ID})
	assert.Equal(t, local.ID, task.Agent.ID)
	assert.Nil(t, turn.Identity.Fallback)
	_, err = f.run(0, AgentCommand{Op: OpCreate, Title: "Gone", BaseBranch: "master", Text: "plan it", Agent: big.ID})
	assertAgentErr(t, err, "no_server")
	_, reason, err := placement(f.ctx, host, f.repo, task, turn)
	require.NoError(t, err)
	assert.Empty(t, reason, "a server that didn't answer its last check still gets its turn, which fails fast if it's gone")
}

// TestModelServerFallback: a plan or build turn whose model server stopped answering moves to the driver's next agent
// in the same write, its open card voided, each agent once; another failure, or no agent left, leaves it failed.
func TestModelServerFallback(t *testing.T) {
	f := newAgentsFixture(t)
	host, server := modelServerHost(t, f)
	ollama, gpu := server("home-ollama", ""), server("GPU", "")
	local, big, sonnet := f.onServer("Local", "claude", ollama), f.onServer("Big", "opencode", gpu), f.agentProfile(2, "Sonnet", "claude", "sonnet", "", "")
	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{local.ID, big.ID, sonnet.ID}}))
	fail := func(reason string, before ...agent.RunnerEvent) (*anorak_model.AgentTask, *agent.Lease, []agent.Envelope) {
		lease, err := DispatchAgentTurn(f.ctx, host)
		require.NoError(t, err)
		for i := range before {
			before[i].Turn = lease.Turn
		}
		events := append(slices.Clone(before), runnerEvent(agent.KindTurnFailed, lease.Turn, agent.TurnFailed{Reason: reason, Retryable: true}))
		_, err = IngestAgentLease(f.ctx, host, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: events})
		require.NoError(t, err)
		task := f.task(lease.Task)
		journal, _, err := ListAgentEvents(f.ctx, f.repo, task.Index, 0, 0)
		require.NoError(t, err)
		return task, lease, journal
	}
	kinds := func(events []agent.Envelope) (out []agent.Kind) {
		for _, e := range events {
			out = append(out, e.Kind)
		}
		return out
	}
	index := f.must(0, AgentCommand{Op: OpCreate, Title: "Add a health check", BaseBranch: "master", Text: "plan it", Agent: local.ID}).Index

	// from a running turn with an open card: failed, then queued on the next agent, in one write
	card := runnerEvent(agent.KindApprovalRequested, "", agent.ApprovalRequested{RequestID: newAgentID(), CallID: "c1", Tool: "bash", Summary: "run it", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}})
	task, lease, journal := fail(agent.FailModelServerUnreachable, card)
	moved := journal[len(journal)-4:]
	assert.Equal(t, []agent.Kind{agent.KindApprovalRequested, agent.KindTurnFailed, agent.KindApprovalVoided, agent.KindTaskResumed, agent.KindTaskSettings, agent.KindTurnStarted}, kinds(journal[len(journal)-6:]))
	assert.Equal(t, agent.StatusQueued, task.Status)
	assert.Equal(t, big.ID, task.Agent.ID)
	assert.NotEqual(t, lease.Turn, task.TurnID)
	assert.Equal(t, task.TurnID, moved[1].Turn, "the resume is the new turn's")
	assert.Empty(t, task.PendingApproval)
	assert.Empty(t, task.FailReason)
	assert.Equal(t, InboxRunning, inboxGroup(task, 2, false, time.Now()), "not a failure that waits on the driver")
	_, pushed := taskPush(journal[len(journal)-5:], task.Status, 2)
	assert.False(t, pushed)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	assert.Equal(t, &agent.TurnFallback{FromTurn: lease.Turn, From: copyOf(local), Server: "home-ollama", ServerSource: agent.ServerOwn, Reason: agent.FallbackServerUnreachable, Tried: []int64{local.ID}}, turn.Identity.Fallback)
	assert.Equal(t, "GPU", turn.Identity.ModelServer)
	checked, err := db.Exist[anorak_model.ModelServerCheck](f.ctx, builder.Eq{"server_id": ollama.ID})
	require.NoError(t, err)
	assert.True(t, checked, "the server is checked again")
	old, _, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	assert.Positive(t, old.EndedUnix)
	assert.Equal(t, anorak_model.LeaseEnded, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentLease{TaskID: task.ID}).State)

	// the added events alone take a failed task to the same place
	scratch := &anorak_model.AgentTask{Status: agent.StatusFailed, TurnID: lease.Turn, DriverID: 2}
	for i := range moved {
		require.NoError(t, applyEventState(scratch, &moved[i]))
	}
	assert.Equal(t, agent.StatusQueued, scratch.Status)
	assert.Equal(t, task.TurnID, scratch.TurnID)
	assert.Equal(t, big.ID, scratch.Agent.ID)
	assert.Empty(t, scratch.PendingApproval)

	// the chain goes on past every agent it tried, then another failure stays failed
	from := task.TurnID
	task, _, _ = fail(agent.FailModelServerUnreachable)
	assert.Equal(t, sonnet.ID, task.Agent.ID)
	turn, _, err = anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	assert.Equal(t, from, turn.Identity.Fallback.FromTurn)
	assert.Equal(t, []int64{local.ID, big.ID}, turn.Identity.Fallback.Tried)
	task, _, journal = fail("engine_error")
	assert.Equal(t, agent.StatusFailed, task.Status)
	assert.Equal(t, agent.KindTurnFailed, journal[len(journal)-1].Kind)

	// with no agent left, the turn stays failed; a review turn never moves
	require.NoError(t, SetAgentLists(f.ctx, 2, &AgentLists{Coding: []int64{local.ID, big.ID}}))
	f.must(0, AgentCommand{Op: OpCreate, Title: "Add a readme", BaseBranch: "master", Text: "plan it", Agent: big.ID})
	task, _, journal = fail(agent.FailModelServerUnreachable)
	assert.Equal(t, agent.StatusFailed, task.Status)
	assert.Equal(t, big.ID, task.Agent.ID)
	assert.Equal(t, agent.KindTurnFailed, journal[len(journal)-1].Kind)
	assert.NotEqual(t, index, task.Index)
	c := copyOf(local)
	after, err := eventsAfterFailure(f.ctx, f.repo, task, &anorak_model.AgentTurn{Mode: agent.PhaseReview, Identity: agent.TurnIdentity{Login: agent.LoginModelServer, Agent: &c}}, "")
	require.NoError(t, err)
	assert.Empty(t, after)
}
