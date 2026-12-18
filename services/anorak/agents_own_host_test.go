// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOwnHostStatus walks a person's own host through each state, in the order the first match wins.
func TestOwnHostStatus(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx
	doer := &user_model.User{ID: 2, Name: "user2", IsActive: true}
	state := func() string {
		t.Helper()
		own, err := OwnHostStatus(ctx, doer)
		require.NoError(t, err)
		require.NotNil(t, own)
		return own.State
	}
	assert.Equal(t, OwnHostNone, state())
	require.NoError(t, anorak_model.SetAgentMode(ctx, anorak_model.AgentModeSingle))
	own, err := OwnHostStatus(ctx, doer)
	require.NoError(t, err)
	assert.Nil(t, own, "a single-user server has no own hosts")
	require.NoError(t, anorak_model.SetAgentMode(ctx, anorak_model.AgentModeMulti))

	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	host, err := personHostLocked(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, OwnHostInstalling, state(), "running, its host never reported")
	report := func(at time.Time) {
		host.UsersUnix, host.LastOnlineUnix = timeutil.TimeStamp(at.Unix()), timeutil.TimeStamp(at.Unix())
		_, err := db.GetEngine(ctx).ID(host.ID).Cols("users_unix", "last_online_unix").Update(host)
		require.NoError(t, err)
	}
	report(time.Now().Add(time.Second))
	assert.Equal(t, OwnHostReady, state())
	fake.entered["anorak-person-2"] = time.Now().Add(time.Minute).Unix() // started again after that report
	assert.Equal(t, OwnHostConnecting, state(), "a report from before the restart doesn't count")
	fake.entered["anorak-person-2"] = time.Now().Add(-time.Minute).Unix()

	for unit, want := range map[string]string{"activating": OwnHostMaking, "activating/auto-restart": OwnHostFailed, "failed": OwnHostFailed, "inactive": OwnHostStopped} {
		fake.units["anorak-person-2"] = unit
		assert.Equal(t, want, state(), unit)
	}
	fake.fail = "systemctl --user show --timestamp"
	assert.Equal(t, OwnHostUnknown, state())
	fake.fail = ""
	fake.units["anorak-person-2"] = "active"

	// an upgrade's drain holds it, and an ensure meanwhile starts nothing
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, time.Now().Add(10*time.Minute).Unix()))
	assert.Equal(t, OwnHostUpgrading, state())
	fake.calls = nil
	_, err = EnsurePersonContainer(ctx, nil, 2)
	assertAgentErr(t, err, "upgrading")
	assert.False(t, slices.ContainsFunc(fake.calls, func(c string) bool { return strings.Contains(c, "start") }))
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, 0))
	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)

	host.State = anorak_model.HostRetiring
	_, err = db.GetEngine(ctx).ID(host.ID).Cols("state").Update(host)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, time.Now().Add(10*time.Minute).Unix()))
	assert.Equal(t, OwnHostRemoving, state(), "a removal wins over the drain")
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, 0))

	// its retirement over, the container goes and the volume stays: signing in again brings it back
	_, err = db.DeleteByID[anorak_model.AgentRunner](ctx, host.ID)
	require.NoError(t, err)
	ReconcilePeople(ctx)
	row, err := anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.PersonContainerKept, row.State)
	assert.Equal(t, OwnHostNone, state())

	// the table counts the kept volume's place and offers its files, a host without a container its removal
	people, err := ListPeopleHosts(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, people.Used)
	assert.Equal(t, 2, people.Max)
	require.Len(t, people.Rows, 1)
	assert.True(t, people.Rows[0].CanDeleteFiles)
	assert.False(t, people.Rows[0].CanRemove)
	other, _, err := EnsurePersonHost(ctx, 4)
	require.NoError(t, err)
	people, err = ListPeopleHosts(ctx)
	require.NoError(t, err)
	require.Len(t, people.Rows, 2)
	assert.Equal(t, other.ID, people.Rows[1].HostID)
	assert.True(t, people.Rows[1].CanRemove)
	assert.False(t, people.Rows[1].CanDeleteFiles)
}
