// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminAgentsOwner(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	run := func(args ...string) error {
		return newAgentsCommand().Run(t.Context(), append([]string{"agents", "owner"}, args...))
	}
	saved := func() *anorak_model.AgentInstance {
		instance, err := anorak_model.GetAgentInstance(t.Context())
		require.NoError(t, err)
		return instance
	}
	assert.Equal(t, anorak_model.AgentPolicyWriters, saved().Policy, "an instance without one lets writers in, as before")

	require.NoError(t, run("--username", "user2"))
	assert.EqualValues(t, 2, saved().OwnerUserID)
	assert.Equal(t, anorak_model.AgentPolicyOwner, saved().Policy, "only the owner, by default")
	require.NoError(t, run("--username", "user2"), "again changes nothing")
	assert.ErrorContains(t, run("--username", "user4"), "--replace", "another owner only on purpose")
	require.NoError(t, run("--username", "user4", "--replace", "--policy", "writers"))
	assert.EqualValues(t, 4, saved().OwnerUserID)
	assert.Equal(t, anorak_model.AgentPolicyWriters, saved().Policy)
	assert.Error(t, run("--username", "org3"), "an organization owns nothing here")
	assert.Error(t, run("--username", "user2", "--replace", "--policy", "everyone"))
}

func TestAdminAgentsSwitch(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	enabled := func(command string) bool {
		require.NoError(t, newAgentsCommand().Run(t.Context(), []string{"agents", command}))
		instance, err := anorak_model.GetAgentInstance(t.Context())
		require.NoError(t, err)
		return instance.Enabled
	}
	assert.True(t, enabled("enable"))
	assert.True(t, enabled("enable"), "again changes nothing")
	assert.False(t, enabled("disable"))

	cfg, err := setting.NewConfigProviderFromData("[anorak.agents]\nENABLED = false")
	require.NoError(t, err)
	defer test.MockVariableValue(&setting.CfgProvider, cfg)()
	assert.ErrorContains(t, newAgentsCommand().Run(t.Context(), []string{"agents", "enable"}), "remove it there", "app.ini decides")
	assert.False(t, enabled("disable"), "the same way as app.ini is fine")
}

func TestAdminAgentsBuiltinHost(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRunner)))
	})
	const id, token = "0196f6a0-0000-7000-8000-000000000003", "0123456789abcdef0123456789abcdef01234567"
	run := func() (string, error) {
		var out strings.Builder
		cmd := newAgentsCommand()
		cmd.Reader, cmd.Writer = strings.NewReader(token+"\n"), &out
		sub := cmd.Command("builtin-host")
		sub.Reader, sub.Writer = cmd.Reader, cmd.Writer
		err := cmd.Run(t.Context(), []string{"agents", "builtin-host", "--uuid", id})
		return out.String(), err
	}
	_, err := run()
	assert.ErrorContains(t, err, "owner", "it serves the owner, so it needs one")

	require.NoError(t, newAgentsCommand().Run(t.Context(), []string{"agents", "owner", "--username", "user2"}))
	out, err := run()
	require.NoError(t, err)
	var printed struct {
		HostID  int64 `json:"host_id"`
		OwnerID int64 `json:"owner_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &printed))
	assert.EqualValues(t, 2, printed.OwnerID)
	instance, err := anorak_model.GetAgentInstance(t.Context())
	require.NoError(t, err)
	assert.Equal(t, printed.HostID, instance.DefaultHostID, "the default host of repos that never chose one")
	again, err := run()
	require.NoError(t, err)
	assert.Equal(t, out, again, "again finds the same host")
}
