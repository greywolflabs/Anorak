// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInventoryReport reports the inventory in turns of at most MaxWorkspaces entries, the next starting where the last
// ended, leaves out an entry the server would refuse, and cuts a long blocker detail on a character boundary without
// changing the sandbox's entry.
func TestInventoryReport(t *testing.T) {
	r := &Runner{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var all []InventoryEntry
	for i := range 300 {
		all = append(all, InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceBuild, Task: int64(i + 1), Gen: 1}, State: "ready"})
	}
	all[1].State = "lost"
	all[2].Blocker = &agent.Blocker{Code: agent.BlockerSpoolFull, Detail: strings.Repeat("é", agent.MaxBlockerDetail)}

	first := r.inventoryLocked(all, agent.MaxInventoryBytes)
	require.Len(t, first, agent.MaxWorkspaces)
	require.NoError(t, agent.ValidateInventory(first))
	assert.Equal(t, []int64{1, 3}, []int64{first[0].Task, first[1].Task}, "the one the server would refuse left out")
	assert.LessOrEqual(t, len(first[1].Blocker.Detail), agent.MaxBlockerDetail)
	assert.True(t, utf8.ValidString(first[1].Blocker.Detail))
	assert.Len(t, all[2].Blocker.Detail, 2*agent.MaxBlockerDetail, "the sandbox's own entry as it was")
	second := r.inventoryLocked(all, agent.MaxInventoryBytes)
	assert.Equal(t, int64(258), second[0].Task, "the next turn starts where the last ended")
	assert.Nil(t, r.inventoryLocked(nil, agent.MaxInventoryBytes))
}

// TestBlockerReport reports the first entries needing the admin within the bounds, with how many there are, and an
// empty report when there are none; the inventory and then the blockers get only the room the whole heartbeat has left.
func TestBlockerReport(t *testing.T) {
	r := &Runner{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var needs []InventoryEntry
	for i := range 80 {
		needs = append(needs, InventoryEntry{
			WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceBuild, Task: int64(i + 1), Gen: 1, Blocked: true},
			State:           "recovery_required", Blocker: &agent.Blocker{Code: agent.BlockerRecoveryRequired, Detail: strings.Repeat("é", agent.MaxBlockerDetail)},
		})
	}
	report := r.blockerReport(needs, agent.MaxBlockerReportBytes)
	assert.Equal(t, 80, report.Total)
	assert.NotEmpty(t, report.Entries)
	assert.LessOrEqual(t, len(report.Entries), agent.MaxBlockerEntries)
	require.NoError(t, report.Validate())
	b, err := json.Marshal(r.blockerReport(nil, agent.MaxBlockerReportBytes))
	require.NoError(t, err)
	assert.JSONEq(t, `{"entries":[],"total":0}`, string(b), "present and empty says there are none")

	req := &agent.HeartbeatRequest{Version: strings.Repeat("v", 1000*1024)}
	room := heartbeatRoom(req, agent.MaxInventoryBytes)
	assert.Less(t, room, agent.MaxInventoryBytes, "the rest of the heartbeat leaves less room")
	var all []InventoryEntry
	for i := range agent.MaxWorkspaces {
		all = append(all, InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceBuild, Task: int64(i + 1), Gen: 1}, State: "ready", Operation: fmt.Sprint(strings.Repeat("o", 60), i)})
	}
	req.Inventory = r.inventoryLocked(all, room)
	assert.NotEmpty(t, req.Inventory, "the inventory goes on, however many blockers there are")
	assert.Less(t, len(req.Inventory), len(all), "taking its turns in what is left")
	req.Blockers = r.blockerReport(needs, heartbeatRoom(req, agent.MaxBlockerReportBytes))
	assert.Less(t, len(req.Blockers.Entries), len(report.Entries), "the blockers get what the inventory leaves")
	assert.Equal(t, 80, req.Blockers.Total, "still counting them all")
	b, err = json.Marshal(req)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(b), agent.MaxHeartbeatBytes, "the whole heartbeat stays within what any server takes")
	assert.Equal(t, 0, heartbeatRoom(&agent.HeartbeatRequest{Version: strings.Repeat("v", agent.MaxHeartbeatBytes)}, agent.MaxInventoryBytes))
}
