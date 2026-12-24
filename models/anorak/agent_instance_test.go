// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentInstanceBefore is the settings row as installs before Preview was on by default saved it.
type agentInstanceBefore struct {
	ID       int64  `xorm:"pk"`
	Enabled  bool   `xorm:"NOT NULL DEFAULT false"`
	Policy   string `xorm:"VARCHAR(16) NOT NULL DEFAULT 'writers'"`
	Previews bool   `xorm:"NOT NULL DEFAULT false"`
}

func (*agentInstanceBefore) TableName() string { return "anorak_agent_instance" }

func TestAgentInstancePreviewsUpgrade(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	x := unittest.GetXORMEngine()
	t.Cleanup(func() {
		require.NoError(t, x.DropTables(new(AgentInstance)))
		require.NoError(t, x.Sync(new(AgentInstance)))
	})
	for _, saved := range []bool{false, true} {
		require.NoError(t, x.DropTables(new(AgentInstance)))
		require.NoError(t, x.Sync(new(agentInstanceBefore)))
		_, err := x.Insert(&agentInstanceBefore{ID: agentInstanceID, Enabled: true, Policy: AgentPolicyWriters, Previews: saved})
		require.NoError(t, err)
		require.NoError(t, x.Sync(new(AgentInstance))) // as startup does
		i, err := GetAgentInstance(t.Context())
		require.NoError(t, err)
		assert.True(t, i.Enabled)
		assert.True(t, i.PreviewsOn(), "on, whatever the old column held (%v)", saved)
		func() {
			defer test.MockVariableValue(&PreviewsINI, optional.Some(false))()
			assert.False(t, i.PreviewsOn(), "app.ini decides")
		}()
		require.NoError(t, SetAgentPreviews(t.Context(), false))
		i, err = GetAgentInstance(t.Context())
		require.NoError(t, err)
		assert.False(t, i.PreviewsOn(), "the switch saves into the new column")
	}
}
