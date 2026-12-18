// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestBuiltinHost sets up the built-in host as the install does, again and again, makes it the host of every repo
// that never chose one, and lets it map the instance's owner only.
func TestBuiltinHost(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	clean := func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentRunner), new(anorak_model.AgentInstance),
			new(anorak_model.AgentRepoSetting), new(anorak_model.AgentHostUser)))
	}
	clean()
	t.Cleanup(clean)
	const id, token = "0196f6a0-0000-7000-8000-000000000001", "0123456789abcdef0123456789abcdef01234567"

	host, err := ProvisionBuiltinHost(ctx, id, token, "Built-in")
	require.NoError(t, err)
	assert.True(t, host.Builtin)
	again, err := ProvisionBuiltinHost(ctx, id, token, "Built-in")
	require.NoError(t, err)
	assert.Equal(t, host.ID, again.ID, "the same credentials find the same host")
	_, err = ProvisionBuiltinHost(ctx, id, strings.Repeat("f", 40), "Built-in")
	require.ErrorIs(t, err, ErrBuiltinHostTaken)
	_, err = ProvisionBuiltinHost(ctx, "0196f6a0-0000-7000-8000-000000000002", token, "Built-in")
	require.ErrorIs(t, err, ErrBuiltinHostTaken, "one built-in host")
	_, err = ProvisionBuiltinHost(ctx, "not-a-uuid", token, "Built-in")
	require.Error(t, err)
	_, err = ProvisionBuiltinHost(ctx, id, "short", "Built-in")
	require.Error(t, err)
	authed, err := AuthenticateRunner(ctx, id, token)
	require.NoError(t, err, "the host signs in with what its config holds")
	assert.Equal(t, host.ID, authed.ID)

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	assigned, err := RepoAgentHost(ctx, repo)
	require.NoError(t, err)
	require.NotNil(t, assigned, "a repo that never chose a host uses the built-in one")
	assert.Equal(t, host.ID, assigned.ID)
	require.NoError(t, anorak_model.SetAgentRepoWorkspaceMode(ctx, repo.ID, "project"))
	assigned, err = RepoAgentHost(ctx, repo)
	require.NoError(t, err)
	assert.NotNil(t, assigned, "choosing the workspace mode isn't choosing a host")
	require.NoError(t, SetRepoAgentHost(ctx, repo, 0))
	assigned, err = RepoAgentHost(ctx, repo)
	require.NoError(t, err)
	assert.Nil(t, assigned, "a repo whose admin chose none has none")

	// whatever the host reports, it maps the owner only
	require.NoError(t, db.Insert(ctx, []*anorak_model.AgentHostUser{{HostID: host.ID, UserID: 2, OSUser: "tj"}, {HostID: host.ID, UserID: 4, OSUser: "other"}}))
	host.UsersUnix = timeutil.TimeStampNow() // as a fresh report of the people it maps has it
	for _, c := range []struct {
		user int64
		maps bool
	}{{2, false}, {4, false}} {
		maps, err := hostMaps(ctx, host, c.user)
		require.NoError(t, err)
		assert.Equal(t, c.maps, maps, "no owner yet: user %d", c.user)
	}
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	maps, err := hostMaps(ctx, host, 2)
	require.NoError(t, err)
	assert.True(t, maps, "the owner")
	maps, err = hostMaps(ctx, host, 4)
	require.NoError(t, err)
	assert.False(t, maps, "a writer the host listed, who isn't the owner")
	people, err := AgentHostPeople(ctx, []*anorak_model.AgentRunner{host})
	require.NoError(t, err)
	assert.Equal(t, 1, people[host.ID], "it counts the owner only")

	// a host deleted leaves the repos that picked it with none, as their admins' pick, and the default goes with it
	picked := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID()}
	require.NoError(t, db.Insert(ctx, picked))
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentRepoSetting{RepoID: repo2.ID, HostID: picked.ID})) // picked before host_set existed
	require.NoError(t, anorak_model.DeleteAgentHosts(ctx, builder.Eq{"id": picked.ID}))
	assigned, err = RepoAgentHost(ctx, repo2)
	require.NoError(t, err)
	assert.Nil(t, assigned, "not the default host instead")
	require.NoError(t, anorak_model.DeleteAgentHosts(ctx, builder.Eq{"id": host.ID}))
	instance, err := anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.Zero(t, instance.DefaultHostID)

	// the default only changes from the one a save read, so two provisionings at once never both win
	require.NoError(t, anorak_model.SetAgentDefaultHost(ctx, 0, 7))
	require.ErrorIs(t, anorak_model.SetAgentDefaultHost(ctx, 0, 8), anorak_model.ErrAgentInstanceChanged)
	require.NoError(t, anorak_model.SetAgentDefaultHost(ctx, 7, 7))
}

// TestSwitchToMultiUser switches a single-user instance as the install does: repos on the built-in host and those that
// never chose move to people's own hosts, the rest keep theirs, the built-in host retires, and the built-in host can't
// come back.
func TestSwitchToMultiUser(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	clean := func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentRunner), new(anorak_model.AgentInstance),
			new(anorak_model.AgentRepoSetting), new(anorak_model.AgentHostRetirement)))
	}
	clean()
	t.Cleanup(clean)
	const id, token = "0196f6a0-0000-7000-8000-000000000011", "0123456789abcdef0123456789abcdef01234567"
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyOwner))
	older := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Builtin: true, State: anorak_model.HostActive}
	require.NoError(t, db.Insert(ctx, older))
	_, err := RetireAgentHost(ctx, older)
	require.NoError(t, err)
	builtin, err := ProvisionBuiltinHost(ctx, id, token, "Built-in")
	require.NoError(t, err, "a new built-in host while an older one retires")
	other := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), State: anorak_model.HostActive}
	require.NoError(t, db.Insert(ctx, other))
	require.NoError(t, anorak_model.SetAgentRepoHost(ctx, 2, builtin.ID))
	require.NoError(t, anorak_model.SetAgentRepoHost(ctx, 3, other.ID))
	require.NoError(t, anorak_model.SetAgentRepoHost(ctx, 4, 0))

	hostID, retirement, err := SwitchToMultiUser(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, builtin.ID, hostID, "the active built-in host retires, not the older one")
	assert.NotEmpty(t, retirement)
	instance, err := anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.True(t, instance.Multi())
	assert.Equal(t, anorak_model.RunsInPersonal, instance.RunsIn)
	assert.Zero(t, instance.DefaultHostID)
	assert.Equal(t, anorak_model.AgentPolicyOwner, instance.Policy, "keep leaves who uses agents as saved")
	for repoID, personal := range map[int64]bool{1: true, 2: true, 3: false, 4: false} {
		s, err := anorak_model.GetAgentRepoSetting(ctx, repoID)
		require.NoError(t, err)
		assert.Equal(t, personal, s.RunsPersonal(instance), "repo %d", repoID)
	}
	host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: builtin.ID})
	assert.Equal(t, anorak_model.HostRetiring, host.State)
	assert.Equal(t, retirement, host.RetirementID)

	again, retirementAgain, err := SwitchToMultiUser(ctx, true)
	require.NoError(t, err)
	assert.Equal(t, hostID, again)
	assert.Equal(t, retirement, retirementAgain, "a run cut short and run again finds the same retirement")
	instance, err = anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.AgentPolicyOwner, instance.Policy, "an instance multi already keeps what it has")

	_, err = ProvisionBuiltinHost(ctx, "0196f6a0-0000-7000-8000-000000000012", token, "Built-in")
	require.ErrorIs(t, err, ErrBuiltinHostMulti)

	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance), new(anorak_model.AgentRunner)))
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyOwner))
	hostID, retirement, err = SwitchToMultiUser(ctx, true)
	require.NoError(t, err)
	assert.Zero(t, hostID)
	assert.Empty(t, retirement)
	instance, err = anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.AgentPolicyWriters, instance.Policy, "writers lets whoever can write to a repo use agents")
}
