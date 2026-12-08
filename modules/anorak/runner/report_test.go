// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"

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

	first := r.inventoryLocked(all)
	require.Len(t, first, agent.MaxWorkspaces)
	require.NoError(t, agent.ValidateInventory(first))
	assert.Equal(t, []int64{1, 3}, []int64{first[0].Task, first[1].Task}, "the one the server would refuse left out")
	assert.LessOrEqual(t, len(first[1].Blocker.Detail), agent.MaxBlockerDetail)
	assert.True(t, utf8.ValidString(first[1].Blocker.Detail))
	assert.Len(t, all[2].Blocker.Detail, 2*agent.MaxBlockerDetail, "the sandbox's own entry as it was")
	second := r.inventoryLocked(all)
	assert.Equal(t, int64(258), second[0].Task, "the next turn starts where the last ended")
	assert.Nil(t, r.inventoryLocked(nil))
}
