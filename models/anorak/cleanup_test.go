// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDropPublishedPipelines(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	e := db.GetEngine(t.Context())
	for _, q := range []string{
		"CREATE TABLE branci_pipeline (id INTEGER PRIMARY KEY)",
		"CREATE TABLE branci_pipeline_version (id INTEGER PRIMARY KEY)",
		"ALTER TABLE `branci_trigger` ADD COLUMN `pipeline_id` INTEGER NOT NULL DEFAULT 0",
	} {
		_, err := e.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, InsertTrigger(t.Context(), &Trigger{OwnerID: 2, RepoID: 1, Name: "old", CreatedBy: 2}))

	for range 2 {
		require.NoError(t, DropPublishedPipelines(t.Context()))
	}
	unittest.AssertCount(t, &Trigger{}, 0)
	for _, table := range []string{"branci_pipeline", "branci_pipeline_version"} {
		exists, err := e.IsTableExist(table)
		require.NoError(t, err)
		assert.False(t, exists, table)
	}
	sess, ok := e.(db.Session)
	require.True(t, ok)
	tables, err := sess.Engine().DBMetas()
	require.NoError(t, err)
	for _, table := range tables {
		if table.Name == "branci_trigger" {
			assert.Nil(t, table.GetColumn("pipeline_id"))
			assert.NotNil(t, table.GetColumn("ci_repo_id"))
			assert.NotEmpty(t, table.Indexes, "indexes are restored")
		}
	}
}

func TestDropOldConnectionIndex(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	e := db.GetEngine(t.Context())
	_, err := e.Exec("CREATE UNIQUE INDEX `UQE_anorak_agent_connection_owner_runner_engine` ON `anorak_agent_connection` (`owner_id`, `runner_id`, `engine`)")
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, DropOldConnectionIndex(t.Context()))
	}
	require.NoError(t, db.Insert(t.Context(), &AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "claude", Login: agent.LoginSubscription, Status: ConnectionConnected}))
	require.NoError(t, db.Insert(t.Context(), &AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "claude", ModelServerID: 1, Login: agent.LoginModelServer, Status: ConnectionConnected}))
	assert.Error(t, db.Insert(t.Context(), &AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "claude", ModelServerID: 1, Login: agent.LoginModelServer}), "one row per server")
}

func TestDropPreviewPorts(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	e := db.GetEngine(t.Context())
	for _, q := range []string{
		"ALTER TABLE `anorak_agent_preview_address` ADD COLUMN `port` INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE `anorak_agent_preview_pass` ADD COLUMN `browser_hash` VARCHAR(64) NOT NULL DEFAULT ''",
		"INSERT INTO `anorak_agent_preview_address` (`addr_key`, `port`, `label`) VALUES ('port:47100', 47100, '')",
	} {
		_, err := e.Exec(q)
		require.NoError(t, err, q)
	}
	_, err := InsertLabelAddress(t.Context(), "abc", "run", 3000, 2, "p", 1)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, DropPreviewPorts(t.Context()))
	}
	unittest.AssertCount(t, &AgentPreviewAddress{}, 1) // the label's
	sess, ok := e.(db.Session)
	require.True(t, ok)
	tables, err := sess.Engine().DBMetas()
	require.NoError(t, err)
	for _, table := range tables {
		switch table.Name {
		case "anorak_agent_preview_address":
			assert.Nil(t, table.GetColumn("port"))
			assert.NotEmpty(t, table.Indexes, "indexes are restored")
		case "anorak_agent_preview_pass":
			assert.Nil(t, table.GetColumn("browser_hash"))
		}
	}
}
