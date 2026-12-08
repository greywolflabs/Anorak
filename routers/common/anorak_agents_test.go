// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFromAPIReviewerIDs: a settings body without reviewers keeps the task's, and an empty list clears them.
func TestFromAPIReviewerIDs(t *testing.T) {
	decode := func(body string) *[]int64 {
		var o api.AgentSettingsOption
		require.NoError(t, json.Unmarshal([]byte(body), &o))
		return FromAPIReviewerIDs(o.Reviewers)
	}
	assert.Nil(t, decode(`{"agent":3}`))
	assert.Equal(t, &[]int64{}, decode(`{"reviewers":[]}`))
	assert.Equal(t, &[]int64{4, 5}, decode(`{"reviewers":[4,5]}`))
}

// TestToAPIAgentTaskPendingSaves: everyone sees that a task's saves are on their way, only its driver and admins which.
func TestToAPIAgentTaskPendingSaves(t *testing.T) {
	task := &anorak_model.AgentTask{Index: 3, DriverID: 2}
	pending := map[int64][]*anorak_model.AgentSave{3: {{Operation: "op-1", Reason: agent.SaveRetired}}}
	reader := access_model.Permission{AccessMode: perm.AccessModeRead}
	saved := &api.AgentPendingSave{Operation: "op-1", Reason: string(agent.SaveRetired)}
	assert.Equal(t, []*api.AgentPendingSave{saved}, ToAPIAgentTask(task, pending, &user_model.User{ID: 2}, reader, nil).PendingSaves)
	assert.Equal(t, []*api.AgentPendingSave{saved}, ToAPIAgentTask(task, pending, &user_model.User{ID: 5}, access_model.Permission{AccessMode: perm.AccessModeAdmin}, nil).PendingSaves)
	assert.Equal(t, []*api.AgentPendingSave{{}}, ToAPIAgentTask(task, pending, &user_model.User{ID: 5}, reader, nil).PendingSaves)
	assert.Equal(t, []*api.AgentPendingSave{{}}, ToAPIAgentTask(task, pending, nil, reader, nil).PendingSaves)
}

// TestToAPIAgentTaskAgents: a task shows its agents' copies without their instructions, a deleted agent's as deleted.
func TestToAPIAgentTaskAgents(t *testing.T) {
	task := &anorak_model.AgentTask{
		Agent:     agent.Copy{ID: 4, Name: "Coder", AIModel: agent.AIModel{Engine: "claude"}, Instructions: "be brief"},
		Reviewers: []agent.Copy{{ID: 5, Name: "Gone", AIModel: agent.AIModel{Engine: "codex", Effort: "high"}, Instructions: "look for leaks"}},
	}
	got := ToAPIAgentTask(task, nil, nil, access_model.Permission{}, container.SetOf[int64](4))
	assert.Equal(t, &api.AgentTaskAgent{ID: 4, Name: "Coder", Engine: "claude"}, got.Agent)
	assert.Equal(t, []*api.AgentTaskAgent{{ID: 5, Name: "Gone", Engine: "codex", Effort: "high", Deleted: true}}, got.Reviewers)
	b, err := json.Marshal(got)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "be brief")
	assert.NotContains(t, string(b), "look for leaks")
}
