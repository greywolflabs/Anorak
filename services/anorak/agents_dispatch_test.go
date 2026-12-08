// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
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
