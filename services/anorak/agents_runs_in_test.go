// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestRunsInRule: dispatch's repo sets select exactly the repos the Go rule places on each host or in each person's own,
// in every mode and default.
func TestRunsInRule(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	clearRows := func(ctx context.Context) {
		_, err := db.GetEngine(ctx).In("repo_id", 2, 3, 4, 5, 6).Delete(new(anorak_model.AgentRepoSetting))
		require.NoError(t, err)
	}
	clearRows(f.ctx)
	t.Cleanup(func() { clearRows(context.Background()) })
	require.NoError(t, anorak_model.SetAgentDefaultHost(f.ctx, 0, 1))
	// repo 1 picked host 1, then personal; 2 never chose; 3 picked host 1; 4 picked none; 5 personal; 6 picked host 7
	require.NoError(t, anorak_model.SetAgentRepoRunsPersonal(f.ctx, 1))
	for repoID, hostID := range map[int64]int64{3: 1, 4: 0, 6: 7} {
		require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, repoID, hostID))
	}
	require.NoError(t, anorak_model.SetAgentRepoRunsPersonal(f.ctx, 5))
	selected := func(cond builder.Cond) map[int64]bool {
		sql, args, err := builder.Select("repo_id").From(builder.Select("id AS repo_id").From("repository").Where(builder.Lte{"id": 6}), "r").Where(cond).ToSQL()
		require.NoError(t, err)
		var ids []int64
		require.NoError(t, db.GetEngine(f.ctx).SQL(sql, args...).Find(&ids))
		out := map[int64]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	for _, mode := range []string{anorak_model.AgentModeSingle, anorak_model.AgentModeMulti} {
		for _, runsIn := range []string{anorak_model.RunsInHost, anorak_model.RunsInPersonal} {
			require.NoError(t, anorak_model.SetAgentMode(f.ctx, mode))
			require.NoError(t, anorak_model.SetAgentRunsIn(f.ctx, runsIn))
			instance, err := anorak_model.GetAgentInstance(f.ctx)
			require.NoError(t, err)
			personal, on1, on7 := selected(anorak_model.PersonalRepos(instance)), selected(anorak_model.HostRepos(instance, 1)), selected(anorak_model.HostRepos(instance, 7))
			for repoID := int64(1); repoID <= 6; repoID++ {
				s, err := anorak_model.GetAgentRepoSetting(f.ctx, repoID)
				require.NoError(t, err)
				p := s.RunsPersonal(instance)
				assert.Equal(t, p, personal[repoID], "%s/%s repo %d personal", mode, runsIn, repoID)
				assert.Equal(t, !p && s.EffectiveHostID(instance) == 1, on1[repoID], "%s/%s repo %d on host 1", mode, runsIn, repoID)
				assert.Equal(t, !p && s.EffectiveHostID(instance) == 7, on7[repoID], "%s/%s repo %d on host 7", mode, runsIn, repoID)
			}
		}
	}
	instance, err := anorak_model.GetAgentInstance(f.ctx)
	require.NoError(t, err)
	assert.True(t, (&anorak_model.AgentRepoSetting{}).RunsPersonal(instance), "multi with personal as the default")
	assert.False(t, (&anorak_model.AgentRepoSetting{HostSet: true}).RunsPersonal(instance), "a repo that picked a host keeps it")
}

// TestPersonalPlacement: a repo whose agents run in each person's own host leases its tasks to their driver's host
// only, every lease check follows it, and switching back fences the lease and saves the work.
func TestPersonalPlacement(t *testing.T) {
	defer test.MockVariableValue(&completedWorkspaceGrace, 0)()
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	repoHost := fixtureRunner(t, f)

	assertAgentErr(t, SetRepoRunsPersonal(f.ctx, f.repo), "not_multi")
	assertAgentErr(t, SetAgentRunsIn(f.ctx, anorak_model.RunsInPersonal), "not_multi")
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	hosts := map[int64]*anorak_model.AgentRunner{}
	for _, owner := range []int64{2, 4} {
		host, _, err := EnsurePersonHost(f.ctx, owner)
		require.NoError(t, err)
		host.Capabilities = runnerCapabilities("claude")
		host.Capabilities.Extensions = []string{agent.ExtensionMCPPrograms}
		host.Protocol = agent.ReportFormat3
		_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities", "protocol").Update(host)
		require.NoError(t, err)
		require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, host, []agent.HostUser{{ID: owner, OSUser: "anorak", UID: 1000}}, agent.ReportFormat3))
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: owner, RunnerID: host.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		hosts[owner] = host
	}
	mine := hosts[2]
	open, done := f.create(), f.create()
	f.must(done, AgentCommand{Op: OpClose})
	_, err := DispatchAgentTurn(f.ctx, mine)
	require.ErrorIs(t, err, ErrNoAgentWork, "the repo still runs its agents on its host")

	require.NoError(t, SetRepoRunsPersonal(f.ctx, f.repo))
	for _, other := range []*anorak_model.AgentRunner{repoHost, hosts[4]} {
		_, err = DispatchAgentTurn(f.ctx, other)
		require.ErrorIs(t, err, ErrNoAgentWork, "host %d", other.ID)
	}
	// an upgrade's drain holds new turns off people's own hosts, also a grant that read the host before it; one past its
	// time holds nothing
	require.NoError(t, anorak_model.SetPeopleDrain(f.ctx, time.Now().Add(time.Minute).Unix()))
	_, err = DispatchAgentTurn(f.ctx, mine)
	require.ErrorIs(t, err, ErrNoAgentWork, "drained")
	conn, has, err := db.Get[anorak_model.AgentConnection](f.ctx, builder.Eq{"runner_id": mine.ID})
	require.NoError(t, err)
	require.True(t, has)
	_, _, _, err = grantLease(f.ctx, f.repo, open, mine.ID, conn.ID, nil)
	require.ErrorIs(t, err, errFenced)
	require.NoError(t, anorak_model.SetPeopleDrain(f.ctx, time.Now().Add(-time.Second).Unix()))
	turns, err := PersonTurnsRunning(f.ctx)
	require.NoError(t, err)
	assert.Empty(t, turns)
	lease, err := DispatchAgentTurn(f.ctx, mine)
	require.NoError(t, err, "the driver's own host")
	assert.True(t, lease.KeepSessions, "its page's switch, on as nobody set it")
	turns, err = PersonTurnsRunning(f.ctx)
	require.NoError(t, err)
	assert.Equal(t, map[int64]int{2: 1}, turns, "what a drain waits for")
	_, err = RenewLease(f.ctx, f.repo, open, mine.ID, lease.Attempt, lease.Gen)
	require.NoError(t, err)
	say := func() error {
		_, err := IngestRunnerBatch(f.ctx, f.repo, open, mine.ID, lease.Attempt, lease.Gen, []RunnerEvent{runnerEvent(agent.KindMessageAgent, f.task(open).TurnID, agent.MessageAgent{Text: "hi"})})
		return err
	}
	require.NoError(t, say())
	for credentialOwner, want := range map[int64]bool{2: true, 4: false} {
		serves, err := hostServes(f.ctx, mine, f.repo, 2, credentialOwner)
		require.NoError(t, err)
		assert.Equal(t, want, serves, "credential owner %d", credentialOwner)
	}
	serves, err := hostServes(f.ctx, hosts[4], f.repo, 4, 4)
	require.NoError(t, err)
	assert.True(t, serves, "person 4's tasks run on their own host")

	// its heartbeat keeps the open task's folder, removes the done one's, and its terminal stays open
	ws := func(task, gen int64) agent.InventoryEntry {
		return agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak", OSUID: 1000, Repo: f.repo.ID, Kind: agent.WorkspaceBuild, Task: task, Gen: gen}, State: "ready"}
	}
	beat := func(entries ...agent.InventoryEntry) ([]agent.WorkspaceRemoval, []agent.SaveOrder) {
		t.Helper()
		remove, save, err := heartbeatAnswer(f.ctx, mine, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: []agent.HostUser{{ID: 2, OSUser: "anorak", UID: 1000}}, Inventory: entries}, agent.ReportFormat3, answerRules{savedWork: true, inventory: true})
		require.NoError(t, err)
		return remove, save
	}
	remove, save := beat(ws(open, 1), ws(done, 1))
	assert.Equal(t, []agent.WorkspaceRemoval{{WorkspaceReport: ws(done, 1).WorkspaceReport, Reason: agent.RemovalTaskDone}}, remove)
	assert.Empty(t, save)
	someoneElse := ws(done, 1)
	someoneElse.Person = 4
	remove, save = beat(someoneElse)
	assert.Empty(t, remove, "nothing for a folder of someone it was never given work for")
	assert.Empty(t, save)
	require.ErrorIs(t, CheckTerminalGitAccess(f.ctx, f.repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), anorak_model.AgentTerminalGrant{Host: mine.ID, Person: 4, Repo: f.repo.ID}), errTerminalTokenRefused)
	window := []agent.TerminalWindowReport{{Person: 2, Repo: f.repo.ID, Kind: agent.WorkspaceProjectFolder}}
	closures, err := terminalClosures(f.ctx, mine, window)
	require.NoError(t, err)
	assert.Empty(t, closures)
	closures, err = terminalClosures(f.ctx, repoHost, window)
	require.NoError(t, err)
	assert.Equal(t, window, closures, "the repo's host no longer runs person 2's agents there")

	// MCP programs start on the actor's own host, and someone without one is told why
	got, failure, err := mcpProgramHost(f.ctx, f.repo, f.user, "notes.yaml", false)
	require.NoError(t, err)
	assert.Empty(t, failure)
	assert.Equal(t, mine.ID, got.ID)
	_, failure, err = mcpProgramHost(f.ctx, f.repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}), "notes.yaml", false)
	require.NoError(t, err)
	assert.Contains(t, failure, "each person's own")

	// back on its host: the lease is fenced and the work in the person's host saved
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, repoHost.ID))
	_, err = RenewLease(f.ctx, f.repo, open, mine.ID, lease.Attempt, lease.Gen)
	require.ErrorIs(t, err, errFenced)
	require.ErrorIs(t, say(), errFenced)
	_, save = beat(ws(open, 2))
	require.Len(t, save, 1)
	assert.Equal(t, agent.SaveMoved, save[0].Reason)
	closures, err = terminalClosures(f.ctx, mine, window)
	require.NoError(t, err)
	assert.Equal(t, window, closures)

	// the instance's default places the repos that never chose, and a pick outranks it
	_, err = db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Delete(new(anorak_model.AgentRepoSetting))
	require.NoError(t, err)
	require.NoError(t, SetAgentRunsIn(f.ctx, anorak_model.RunsInPersonal))
	for driver, want := range map[int64]int64{2: mine.ID, 4: hosts[4].ID} {
		host, err := hostFor(f.ctx, f.repo, driver)
		require.NoError(t, err)
		require.NotNil(t, host)
		assert.Equal(t, want, host.ID)
	}
	repo, err := RepoAgentHost(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Nil(t, repo, "no repo-wide host")
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, repoHost.ID))
	host, err := hostFor(f.ctx, f.repo, 2)
	require.NoError(t, err)
	assert.Equal(t, repoHost.ID, host.ID)
}

// TestPersonalUserSide: in a repo whose agents run in each person's own host, starting, taking over, the engines, the
// effort check, attachments and node checks all read the doer's own host, someone without one is told so, and a repo
// host it left no longer vouches for signing in.
func TestPersonalUserSide(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	repoHost := fixtureRunner(t, f)
	repoHost.Capabilities.Extensions = []string{agent.ExtensionFirstTurnAttachments, agent.ExtensionNodeTurns}
	_, err := db.GetEngine(f.ctx).ID(repoHost.ID).Cols("capabilities").Update(repoHost)
	require.NoError(t, err)
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
	require.NoError(t, err)
	index := f.create()
	f.must(index, AgentCommand{Op: OpStop})

	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	ownHost := func(owner int64) *anorak_model.AgentRunner {
		host, _, err := EnsurePersonHost(f.ctx, owner)
		require.NoError(t, err)
		host.Capabilities = agent.Capabilities{MaxParallel: 1, Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}, Efforts: []string{"high"}}}}
		_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
		require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, host, []agent.HostUser{{ID: owner, OSUser: "anorak", UID: 1000}}, agent.ReportFormat3))
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: owner, RunnerID: host.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		return host
	}
	ownHost(2)
	assertAgentErr(t, checkSettings(f.ctx, f.repo, 2, agent.AIModel{Engine: "claude", Effort: "high"}, false), "effort_unsupported") // the repo's host has no efforts
	require.NoError(t, SetRepoRunsPersonal(f.ctx, f.repo))

	start, err := RepoStartState(f.ctx, f.repo, f.user)
	require.NoError(t, err)
	assert.Empty(t, start.Code, "the doer's own host runs claude for them")
	require.Len(t, start.Engines, 1)
	require.NoError(t, checkSettings(f.ctx, f.repo, 2, agent.AIModel{Engine: "claude", Effort: "high"}, false), "the effort their own host offers")
	_, err = createAttachments(f.ctx, f.repo, f.user, []string{"x"})
	assertAgentErr(t, err, "host_too_old") // their own host takes no files, though the repo's host did
	require.ErrorContains(t, checkNodeHost(f.ctx, f.repo, 2, &agent.NodeTurn{}), "can't run agent nodes")

	start, err = RepoStartState(f.ctx, f.repo, user4)
	require.NoError(t, err)
	assert.Equal(t, StartNoOwnHost, start.Code)
	assertAgentErr(t, checkRepoAgent(f.ctx, f.repo, 4, agent.AIModel{Engine: "claude"}), StartNoOwnHost)
	takeover := func() error {
		_, err := RunAgentCommand(f.ctx, user4, perm4, f.repo, index, AgentCommand{Op: OpTakeover, IdempotencyKey: newAgentID(), DriverID: 2})
		return err
	}
	assertAgentErr(t, takeover(), StartNoOwnHost)
	ownHost(4)
	require.NoError(t, takeover(), "the new driver works from the branch in their own host")
	assert.Equal(t, int64(4), f.task(index).DriverID)

	// a repo host vouches for signing in only while a repo runs its agents there
	mine := &anorak_model.AgentRunner{Level: anorak_model.HostLevelRepo, RepoID: f.repo.ID, UUID: newAgentID(), TokenHash: "repo-host", Capabilities: runnerCapabilities("claude")}
	require.NoError(t, db.Insert(f.ctx, mine))
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, mine, hostUsers(2), agent.ReportFormat2))
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, mine.ID))
	may, err := MaySignInOnHost(f.ctx, mine, f.user)
	require.NoError(t, err)
	assert.True(t, may)
	require.NoError(t, SetRepoRunsPersonal(f.ctx, f.repo))
	may, err = MaySignInOnHost(f.ctx, mine, f.user)
	require.NoError(t, err)
	assert.False(t, may, "its host_id stays, but the repo runs in each person's own")
}
