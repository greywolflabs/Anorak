// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestKeepSessionsSwitch: a turn's lease carries the host page's switch as the host's row says when the turn is
// leased; nobody setting it keeps sessions and off doesn't, a
// person's own host has the switch too, and a retiring host's can't change.
func TestKeepSessionsSwitch(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	require.Empty(t, host.KeepSessions)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	assert.True(t, lease.KeepSessions, "nobody set it")

	require.NoError(t, SetAgentHostKeepSessions(f.ctx, host, false))
	off := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID})
	assert.Equal(t, anorak_model.KeepSessionsOff, off.KeepSessions)
	assert.False(t, off.KeepsSessions(), "an admin turned it off")
	require.NoError(t, SetAgentHostKeepSessions(f.ctx, host, true))
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID}).KeepsSessions())
	require.NoError(t, SetAgentHostKeepSessions(f.ctx, host, false))
	host.State = anorak_model.HostRetiring
	assertAgentErr(t, SetAgentHostKeepSessions(f.ctx, host, true), "not_found")
	assert.Equal(t, anorak_model.KeepSessionsOff, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID}).KeepSessions, "a retiring host takes no new turns")
	assert.True(t, (&anorak_model.AgentRunner{Level: anorak_model.HostLevelPerson}).KeepsSessions(), "issue 1526")
}
