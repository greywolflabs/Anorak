// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStream is each runner's own Docker: it answers, and holds what was loaded into it
type fakeStream struct {
	mu     sync.Mutex
	loaded map[string]string // runner key → the archive loaded
	loads  int
	down   bool // the runners' Docker doesn't answer
}

func (f *fakeStream) Run(_ context.Context, _ []string, stdin io.Reader, _ time.Duration, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	switch {
	case strings.Contains(call, " docker info ") && f.down:
		return "Cannot connect to the Docker daemon", errors.New("exit status 1")
	case strings.Contains(call, " docker image inspect "):
		if _, ok := f.loaded[args[1]]; !ok {
			return "Error: No such image", errors.New("exit status 1")
		}
	case strings.HasSuffix(call, " docker load"):
		data, err := io.ReadAll(stdin)
		if err != nil {
			return "", err
		}
		f.loaded[args[2]] = string(data)
		f.loads++
		return "Loaded image", nil
	}
	return "", nil
}

func TestFleetLoadsBuiltImage(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	home := t.TempDir()
	conf := filepath.Join(home, "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	defer test.MockVariableValue(&ConfigPath, conf)()
	fake := &fakeExec{states: map[string]string{}}
	stream := &fakeStream{loaded: map[string]string{}}
	acc := Account{UID: "1000", Name: "me", Home: home}
	defer test.MockVariableValue[Commands](&Exec, fake)()
	defer test.MockVariableValue[Streamer](&Stream, stream)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return acc, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
	defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")()
	defer test.MockVariableValue(&ExportImage, func(_ context.Context, ref string, w io.Writer) error {
		_, err := io.WriteString(w, "archive of "+ref)
		return err
	})()

	const image = "fleet.anorak.invalid/go@sha256:2b582bf529ef3d12ae46c35978ccad7eff4ba4946646026ce6eaa18951b3f2b0"
	applySpec(t, anorak_model.FleetSpecTemplate{Name: "go", Labels: []string{"go"}, Image: image, CPU: 2, Memory: 3 * gib, Count: 1})
	current := func() *anorak_model.FleetSlot {
		slots, err := anorak_model.ListFleetSlots(ctx, 0)
		require.NoError(t, err)
		for _, s := range slots {
			if s.Current() {
				return s
			}
		}
		t.Fatal("no current slot")
		return nil
	}
	runner := func(s *anorak_model.FleetSlot) *actions_model.ActionRunner {
		r, err := actions_model.GetRunnerByID(ctx, s.RunnerID)
		require.NoError(t, err)
		return r
	}
	settle := func() { // past the grace a just-started unit gets
		_, err := db.GetEngine(ctx).Table(new(anorak_model.FleetSlot)).Where("1=1").
			Update(map[string]any{"created_unix": timeutil.TimeStampNow() - 120, "phase_unix": timeutil.TimeStampNow() - 120})
		require.NoError(t, err)
	}

	// it starts with its runner disabled, Docker's containerd store and pulls off, and loads before taking a job
	require.NoError(t, FleetPass(ctx))
	s := current()
	assert.Equal(t, anorak_model.FleetSlotLoading, s.Phase)
	assert.True(t, runner(s).IsDisabled, "no job before its image is in")
	var reg registration
	data, err := os.ReadFile(filepath.Join(acc.stateDir(s.Key), ".runner"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &reg))
	assert.Equal(t, []string{"go:docker://" + image}, reg.Labels)
	unit, err := os.ReadFile(acc.unitFile(s.Key))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "Volume="+acc.stateDir(s.Key)+"/daemon.json:/etc/docker/daemon.json:ro\n")
	assert.Contains(t, string(unit), "Environment=CONFIG_FILE=/data/config.yaml\n")
	daemon, err := os.ReadFile(filepath.Join(acc.stateDir(s.Key), "daemon.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"features":{"containerd-snapshotter":true}}`, string(daemon))
	config, err := os.ReadFile(filepath.Join(acc.stateDir(s.Key), "config.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "container:\n    force_pull: false\n    docker_host: '-'\n", string(config))

	require.NoError(t, FleetPass(ctx))
	s = current()
	assert.Equal(t, anorak_model.FleetSlotReady, s.Phase)
	assert.False(t, runner(s).IsDisabled)
	assert.Equal(t, "archive of "+image, stream.loaded[s.Key])
	assert.Equal(t, 1, stream.loads)

	// a stopped long-lived runner is disabled and checked again: the image is still in its Docker, so no load
	settle()
	fake.states[s.Key] = "failed"
	require.NoError(t, FleetPass(ctx))
	s = current()
	assert.Equal(t, anorak_model.FleetSlotLoading, s.Phase)
	assert.True(t, runner(s).IsDisabled)
	assert.Contains(t, strings.Join(fake.calls, "\n"), "systemctl --user start --no-block "+s.Key+".service")
	delete(fake.states, s.Key)
	require.NoError(t, FleetPass(ctx))
	s = current()
	assert.Equal(t, anorak_model.FleetSlotReady, s.Phase)
	assert.False(t, runner(s).IsDisabled)
	assert.Equal(t, 1, stream.loads)

	// a Docker that doesn't answer within LoadTimeout is restarted, and the new start gets a whole LoadTimeout again
	require.NoError(t, anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		_, err := anorak_model.SetFleetSlotLoading(ctx, s)
		return err
	}))
	_, err = db.GetEngine(ctx).Table(new(anorak_model.FleetSlot)).ID(s.ID).Update(map[string]any{"phase_unix": timeutil.TimeStampNow() - 3600})
	require.NoError(t, err)
	stream.down = true
	fake.calls = nil
	require.NoError(t, FleetPass(ctx))
	assert.Contains(t, strings.Join(fake.calls, "\n"), "systemctl --user stop "+s.Key+".service")
	fake.calls = nil
	require.NoError(t, FleetPass(ctx))
	assert.NotContains(t, strings.Join(fake.calls, "\n"), "systemctl --user stop "+s.Key+".service")
	stream.down = false
	require.NoError(t, FleetPass(ctx))
	s = current()
	assert.Equal(t, anorak_model.FleetSlotReady, s.Phase)

	// an apply that retires a loading slot keeps its runner disabled
	require.NoError(t, anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		_, err := anorak_model.SetFleetSlotLoading(ctx, s)
		return err
	}))
	applySpec(t, anorak_model.FleetSpecTemplate{Name: "go", Labels: []string{"go"}, Image: image + "x", CPU: 2, Memory: 3 * gib, Count: 1})
	old, err := anorak_model.GetFleetSlot(ctx, s.ID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.FleetSlotRetiring, old.Phase)
	ok, err := anorak_model.SetFleetSlotLoaded(ctx, s)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.True(t, runner(old).IsDisabled)
}
