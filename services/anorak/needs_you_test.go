// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNeedsYouCountOf: the top bar's count is the doer's listed tasks that ask them something where they may run
// agents, kept until a task they may list changes.
func TestNeedsYouCountOf(t *testing.T) {
	f := newAgentsFixture(t)
	ForgetNeedsYouCount(f.user.ID)
	waits := func(repoID, index int64, unlisted bool) {
		t.Helper()
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{OwnerID: 2, RepoID: repoID, Index: index, Status: agent.StatusNeedsYou, CreatorID: 2, DriverID: 2, Engine: "claude", Unlisted: unlisted}))
	}
	waits(1, 1, false)
	waits(1, 2, true)  // unlisted
	waits(2, 1, false) // repo2 has no Agents unit
	assert.Equal(t, 1, NeedsYouCountOf(f.ctx, f.user))
	waits(1, 3, false)
	assert.Equal(t, 1, NeedsYouCountOf(f.ctx, f.user), "kept")
	publishAgentTasks(f.user.ID)
	assert.Equal(t, 2, NeedsYouCountOf(f.ctx, f.user), "a change makes what was kept stale")

	keep := NeedsYouRead(f.user.ID) // the sidebar starts its own count
	publishAgentTasks(f.user.ID)    // a task changes meanwhile
	keep(7)
	assert.Equal(t, 2, NeedsYouCountOf(f.ctx, f.user), "the late write is stale")
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, 2)) // the fixture only clears repo1
}
