// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPillState: green while an online host has an engine connected, red offline when no host with one is online, red
// not signed in when hosts are online with nothing connected, nothing without hosts.
func TestPillState(t *testing.T) {
	host := func(online bool, connected ...string) *HostConnections {
		h := &HostConnections{Name: "box", Online: online, Engines: []EngineConnection{{Name: "claude"}, {Name: "codex"}}}
		for i := range h.Engines {
			for _, c := range connected {
				if h.Engines[i].Name == c {
					h.Engines[i].Connection = &ConnectionState{Connected: true}
				}
			}
		}
		return h
	}
	state := func(hosts ...*HostConnections) string {
		if pill := pillState(hosts); pill != nil {
			return pill.State
		}
		return ""
	}
	assert.Empty(t, state())
	assert.Equal(t, PillOK, state(host(true, "claude")))
	assert.Equal(t, PillOK, state(host(false, "codex"), host(true, "claude")), "one usable host is enough")
	assert.Equal(t, PillOffline, state(host(false, "claude"), host(true)), "the host signed in on is down")
	assert.Equal(t, PillOffline, state(host(false)))
	assert.Equal(t, PillNotSigned, state(host(true), host(false)))
	pill := pillState([]*HostConnections{host(true, "claude", "codex")})
	assert.Equal(t, []PillHost{{Name: "box", Online: true, Engines: []string{"claude", "codex"}}}, pill.Hosts)
}

// TestAgentsPillOf: the pill is kept until one of the person's sign-ins changes.
func TestAgentsPillOf(t *testing.T) {
	f := newAgentsFixture(t)
	ForgetAgentsPill(f.user.ID)
	pill := AgentsPillOf(f.ctx, f.user)
	require.NotNil(t, pill)
	assert.Equal(t, PillOK, pill.State)
	_, err := db.GetEngine(f.ctx).Where("owner_id = ?", f.user.ID).Cols("status").Update(&anorak_model.AgentConnection{Status: anorak_model.ConnectionDisconnected})
	require.NoError(t, err)
	assert.Equal(t, PillOK, AgentsPillOf(f.ctx, f.user).State, "kept")
	ForgetAgentsPill(f.user.ID)
	assert.Equal(t, PillNotSigned, AgentsPillOf(f.ctx, f.user).State)
}

// TestAgentsPillRace: a pill read before a sign-in changed is never kept as current, even when it's written after.
func TestAgentsPillRace(t *testing.T) {
	f := newAgentsFixture(t)
	c := diffCache()
	gen := keptPills.gen(c, f.user.ID) // a read starts
	ForgetAgentsPill(f.user.ID)        // a sign-in changes meanwhile
	keptPills.keep(c, f.user.ID, gen, &AgentsPill{State: PillOffline})
	assert.Equal(t, PillOK, AgentsPillOf(f.ctx, f.user).State, "the late write is stale")

	gen = keptPills.gen(c, f.user.ID)
	ForgetAgentsPill(f.user.ID)
	require.NoError(t, c.Delete(keptPills.genKey(f.user.ID))) // the change's marker evicted before the late write
	keptPills.keep(c, f.user.ID, gen, &AgentsPill{State: PillOffline})
	assert.Equal(t, PillOK, AgentsPillOf(f.ctx, f.user).State, "a generation made anew never matches an old read")
}
