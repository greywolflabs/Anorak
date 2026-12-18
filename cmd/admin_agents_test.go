// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_runners "gitea.dev/services/anorak/runners"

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

func TestAdminAgentsMode(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRunner)))
	})
	dir := t.TempDir()
	conf := filepath.Join(dir, "containers.json")
	defer test.MockVariableValue(&anorak_runners.ConfigPath, conf)()
	defer test.MockVariableValue(&anorak_runners.SystemdDir, dir)()
	mode := func(m string) error { return newAgentsCommand().Run(t.Context(), []string{"agents", "mode", m}) }
	saved := func() string {
		instance, err := anorak_model.GetAgentInstance(t.Context())
		require.NoError(t, err)
		return instance.Mode
	}
	runsIn := func() string {
		instance, err := anorak_model.GetAgentInstance(t.Context())
		require.NoError(t, err)
		return instance.RunsIn
	}

	assert.ErrorContains(t, mode("multi"), "people's containers", "not without the install's multi-user containers")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"multi","engine":"podman","agent_host_image":"sha256:`+strings.Repeat("3", 64)+`","agent_host_image_contract":1}`), 0o644))
	require.NoError(t, db.Insert(t.Context(), &anorak_model.AgentRunner{UUID: "builtin-uuid", Name: "Built-in", Level: anorak_model.HostLevelInstance, Builtin: true, State: anorak_model.HostActive}))
	assert.ErrorContains(t, mode("multi"), "built-in", "a single-user install isn't half converted")
	assert.Equal(t, anorak_model.AgentModeSingle, saved())
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentRunner)))
	require.NoError(t, mode("multi"))
	assert.Equal(t, anorak_model.AgentModeMulti, saved())
	assert.Equal(t, anorak_model.RunsInPersonal, runsIn(), "no default host on a fresh multi-user install")
	require.NoError(t, anorak_model.SetAgentRunsIn(t.Context(), anorak_model.RunsInHost))
	require.NoError(t, mode("multi"))
	assert.Equal(t, anorak_model.RunsInHost, runsIn(), "a later install run keeps the choice")
	require.NoError(t, mode("single"))
	assert.Error(t, mode("many"))
}

func TestAdminAgentsDrain(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRunner), new(anorak_model.AgentLease)))
	})
	defer test.MockVariableValue(&drainPoll, 10*time.Millisecond)()
	defer test.MockVariableValue(&drainSettle, 0)()
	drain := func(wait string) (string, error) {
		var out strings.Builder
		cmd := newAgentsCommand()
		cmd.Writer = &out
		cmd.Command("drain").Writer = &out
		err := cmd.Run(t.Context(), []string{"agents", "drain", "--wait", wait})
		return out.String(), err
	}
	_, err := drain("0s")
	assert.ErrorContains(t, err, "no agent settings", "nothing to hold on an instance without them")

	require.NoError(t, anorak_model.SetAgentMode(t.Context(), anorak_model.AgentModeMulti))
	host := &anorak_model.AgentRunner{UUID: "person-2-uuid", Name: "user2", OwnerID: 2, Level: anorak_model.HostLevelPerson, State: anorak_model.HostActive}
	require.NoError(t, db.Insert(t.Context(), host))
	lease := &anorak_model.AgentLease{OwnerID: 2, RepoID: 1, TaskID: 1, AttemptID: "attempt", Gen: 1, RunnerID: host.ID, State: anorak_model.LeaseActive}
	require.NoError(t, db.Insert(t.Context(), lease))

	out, err := drain("50ms")
	require.NoError(t, err)
	assert.Contains(t, out, "waiting up to")
	assert.Contains(t, out, "the wait is over: these people's turns stop for the restart and carry on after it: user2 (1)")
	draining, err := anorak_model.PeopleDraining(t.Context())
	require.NoError(t, err)
	assert.True(t, draining, "held past the wait, for the install to stop the server")

	lease.State = anorak_model.LeaseEnded
	_, err = db.GetEngine(t.Context()).ID(lease.ID).Cols("state").Update(lease)
	require.NoError(t, err)
	out, err = drain("1m")
	require.NoError(t, err)
	assert.Equal(t, "people's agents run no turns\n", out, "nothing to wait for")
	_, err = drain("-1s")
	assert.Error(t, err)
}

func TestAdminAgentsSwitchMulti(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRunner),
			new(anorak_model.AgentHostRetirement)))
	})
	dir := t.TempDir()
	conf := filepath.Join(dir, "containers.json")
	defer test.MockVariableValue(&anorak_runners.ConfigPath, conf)()
	defer test.MockVariableValue(&anorak_runners.SystemdDir, dir)()
	run := func(args ...string) (map[string]any, error) {
		var out strings.Builder
		cmd := newAgentsCommand()
		cmd.Writer = &out
		for _, sub := range cmd.Commands {
			sub.Writer = &out
		}
		if err := cmd.Run(t.Context(), append([]string{"agents"}, args...)); err != nil {
			return nil, err
		}
		var printed map[string]any
		require.NoError(t, json.Unmarshal([]byte(out.String()), &printed))
		return printed, nil
	}

	status, err := run("builtin-status")
	require.NoError(t, err)
	assert.Equal(t, "none", status["state"])
	require.NoError(t, newAgentsCommand().Run(t.Context(), []string{"agents", "owner", "--username", "user2"}))
	host := &anorak_model.AgentRunner{UUID: "builtin-uuid", Name: "Built-in", Level: anorak_model.HostLevelInstance, Builtin: true, State: anorak_model.HostActive}
	require.NoError(t, db.Insert(t.Context(), host))
	status, err = run("builtin-status")
	require.NoError(t, err)
	assert.Equal(t, "active", status["state"])

	_, err = run("switch-multi")
	assert.ErrorContains(t, err, "people's containers", "not without the install's multi-user containers")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"multi","engine":"podman","agent_host_image":"sha256:`+strings.Repeat("3", 64)+`","agent_host_image_contract":1}`), 0o644))
	switched, err := run("switch-multi")
	require.NoError(t, err)
	assert.EqualValues(t, host.ID, switched["host_id"])
	status, err = run("builtin-status")
	require.NoError(t, err)
	assert.Equal(t, "retiring", status["state"])
	assert.Equal(t, switched["retirement"], status["retirement"])
	assert.NotEmpty(t, status["waiting_for"])
	require.NoError(t, newAgentsCommand().Run(t.Context(), []string{"agents", "mode", "multi"}), "the end of a switch passes while the built-in host retires")
}
