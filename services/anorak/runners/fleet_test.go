// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

const gib = 1024 * 1024 * 1024

func applySpec(t *testing.T, templates ...anorak_model.FleetSpecTemplate) {
	t.Helper()
	spec := &anorak_model.FleetSpec{Templates: templates}
	for i := range spec.Templates {
		st := &spec.Templates[i]
		st.PolicyHash = st.Name + "|" + st.From + st.Image + "|" + strings.Join(st.Labels, ",")
	}
	data, err := json.Marshal(spec)
	require.NoError(t, err)
	ctx := t.Context()
	require.NoError(t, db.Insert(ctx, &anorak_model.FleetApply{CommitSHA: "c", How: "apply", State: anorak_model.FleetApplyApplied, Spec: string(data)}))
	require.NoError(t, anorak_model.RetireFleetSlots(ctx, spec))
}

func TestFleetPass(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	home := t.TempDir()
	conf := filepath.Join(home, "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	defer test.MockVariableValue(&ConfigPath, conf)()
	fake := &fakeExec{states: map[string]string{}, volumes: map[string]string{}}
	acc := Account{UID: "1000", Name: "me", Home: home}
	defer test.MockVariableValue[Commands](&Exec, fake)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return acc, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
	defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")()

	slotsOf := func() (current, all []*anorak_model.FleetSlot) {
		all, err := anorak_model.ListFleetSlots(ctx, 0)
		require.NoError(t, err)
		for _, s := range all {
			if s.Current() {
				current = append(current, s)
			}
		}
		return current, all
	}
	slot := func(template string, idx int) *anorak_model.FleetSlot {
		current, _ := slotsOf()
		for _, s := range current {
			if s.Template == template && s.Idx == idx {
				return s
			}
		}
		t.Fatalf("no current slot %s/%d", template, idx)
		return nil
	}
	settle := func() { // past the grace a just-started unit gets
		_, err := db.GetEngine(ctx).Table(new(anorak_model.FleetSlot)).Where("1=1").Update(map[string]any{"created_unix": timeutil.TimeStampNow() - 120})
		require.NoError(t, err)
	}
	pass := func() {
		t.Helper()
		fake.calls = nil
		require.NoError(t, FleetPass(ctx))
	}

	goT := anorak_model.FleetSpecTemplate{Name: "go", Labels: []string{"go"}, From: "golang:1.27", CPU: 2, Memory: 3 * gib, PerJob: true, Count: 2}
	deploy := anorak_model.FleetSpecTemplate{Name: "deploy", Labels: []string{"deploy"}, From: "alpine:3.22", CPU: 0.5, Memory: gib / 2, Count: 1}
	applySpec(t, goT, deploy)

	t.Run("comes up", func(t *testing.T) {
		pass()
		current, all := slotsOf()
		require.Len(t, current, 3)
		assert.Len(t, all, 3)
		for _, s := range current {
			assert.Equal(t, anorak_model.FleetSlotReady, s.Phase)
		}
		g := slot("go", 0)
		r, err := actions_model.GetRunnerByID(ctx, g.RunnerID)
		require.NoError(t, err)
		assert.True(t, r.Ephemeral, "a per-job runner takes one job")
		assert.Equal(t, []string{"go"}, r.AgentLabels)
		assert.Equal(t, g.Key, r.Name)
		var reg registration
		data, err := os.ReadFile(filepath.Join(acc.stateDir(g.Key), ".runner"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &reg))
		assert.True(t, reg.Ephemeral)
		assert.Equal(t, []string{"go:docker://golang:1.27"}, reg.Labels)
		unit, err := os.ReadFile(acc.unitFile(g.Key))
		require.NoError(t, err)
		assert.Contains(t, string(unit), "PodmanArgs=--privileged --memory 3072m --cpus 2 --pids-limit 4096\n")
		assert.Contains(t, string(unit), "Network=slirp4netns\nUIDMap=0:0:65537\nGIDMap=0:0:65537\n")
		assert.Contains(t, string(unit), "Restart=no\n", "the fleet owns restarts")
		config, err := os.ReadFile(filepath.Join(acc.stateDir(g.Key), "config.yaml"))
		require.NoError(t, err)
		assert.Equal(t, "container:\n    force_pull: false\n", string(config), "a per-job runner's jobs get its Docker")
		d := slot("deploy", 0)
		unit, err = os.ReadFile(acc.unitFile(d.Key))
		require.NoError(t, err)
		assert.Contains(t, string(unit), "--memory 512m --cpus 0.5 ")
		config, err = os.ReadFile(filepath.Join(acc.stateDir(d.Key), "config.yaml"))
		require.NoError(t, err)
		assert.Equal(t, "container:\n    force_pull: false\n    docker_host: '-'\n", string(config), "a long-lived runner's don't")
		dr, err := actions_model.GetRunnerByID(ctx, d.RunnerID)
		require.NoError(t, err)
		assert.False(t, dr.Ephemeral)
		assert.Equal(t, 1, countCalls(fake.calls, "systemctl --user daemon-reload"), "one reload for the pass")
		assert.Equal(t, 1, countCalls(fake.calls, "systemctl --user start --no-block "), "one start for all")

		pass()
		again, _ := slotsOf()
		assert.Len(t, again, 3, "a second pass makes nothing twice")
		assert.Zero(t, countCalls(fake.calls, "start --no-block"))
	})

	t.Run("takes a new address", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Protocol, setting.HTTP)()
		defer test.MockVariableValue(&setting.HTTPAddr, "0.0.0.0")()
		defer test.MockVariableValue(&setting.HTTPPort, "3000")()
		defer test.MockVariableValue(&routeIP, func() (net.IP, error) { return net.IPv4(172, 22, 0, 9), nil })()
		pass()
		d := slot("deploy", 0)
		var reg registration
		data, err := os.ReadFile(filepath.Join(acc.stateDir(d.Key), ".runner"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &reg))
		assert.Equal(t, "http://172.22.0.9:3000/", reg.Address, "for its next start, as WSL's can change with a boot")
		assert.Zero(t, countCalls(fake.calls, "systemctl --user stop"), "without a stop that could end a job")
		defer test.MockVariableValue(&setting.AppURL, "http://localhost:3000/")()
		u, err := JobURL(ctx, d.RunnerID)
		require.NoError(t, err)
		assert.Equal(t, "http://172.22.0.9:3000/", u, "its jobs fetch there on a loopback ROOT_URL")
	})

	t.Run("Reconcile leaves fleet runners alone", func(t *testing.T) {
		Reconcile(ctx)
		g := slot("go", 0)
		assert.FileExists(t, acc.unitFile(g.Key))
		_, err := actions_model.GetRunnerByID(ctx, g.RunnerID)
		require.NoError(t, err)
	})

	t.Run("replaces a per-job runner", func(t *testing.T) {
		old := slot("go", 0)
		require.NoError(t, actions_model.DeleteRunner(ctx, old.RunnerID)) // as its finished job does
		pass()
		assert.NoFileExists(t, acc.unitFile(old.Key))
		assert.NoDirExists(t, acc.stateDir(old.Key))
		assert.Contains(t, fake.calls, "podman rm --force --ignore "+old.Key)
		g := slot("go", 0)
		assert.NotEqual(t, old.Key, g.Key)
		assert.Equal(t, anorak_model.FleetSlotReady, g.Phase)
		assert.FileExists(t, acc.unitFile(g.Key))

		fake.states[g.Key] = "failed"
		pass()
		assert.Equal(t, g.Key, slot("go", 0).Key, "not while it may still be starting")
		settle()
		pass()
		assert.NotEqual(t, g.Key, slot("go", 0).Key)
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: g.RunnerID})

		d := slot("deploy", 0)
		fake.states[d.Key] = "failed" // a long-lived one is started again
		settle()
		pass()
		assert.Equal(t, d.Key, slot("deploy", 0).Key)
		assert.Contains(t, fake.calls, "systemctl --user start --no-block "+d.Key+".service")
		delete(fake.states, d.Key)

		g = slot("go", 0)
		_, err := db.GetEngine(ctx).ID(d.ID).Cols("config").Update(&anorak_model.FleetSlot{Config: 0}) // as an older Anorak made it
		require.NoError(t, err)
		pass()
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{ID: d.ID})
		assert.NotEqual(t, d.Key, slot("deploy", 0).Key, "a runner with an older config is replaced, at once when idle")
		assert.Equal(t, g.Key, slot("go", 0).Key, "one with today's stays")
	})

	t.Run("scales down and replaces a changed long-lived runner after its job", func(t *testing.T) {
		g1, d := slot("go", 1), slot("deploy", 0)
		task := &actions_model.ActionTask{JobID: 1, RunnerID: d.RunnerID, Status: actions_model.StatusRunning, RepoID: 1, OwnerID: 2}
		require.NoError(t, db.Insert(ctx, task))
		goT.Count = 1
		deploy.From = "alpine:3.23"
		applySpec(t, goT, deploy)
		dr, err := actions_model.GetRunnerByID(ctx, d.RunnerID)
		require.NoError(t, err)
		assert.True(t, dr.IsDisabled, "the apply disables it, so it takes no new job")

		pass()
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{ID: g1.ID})
		assert.NoFileExists(t, acc.unitFile(g1.Key), "an idle runner goes at once")
		kept, err := anorak_model.GetFleetSlot(ctx, d.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.FleetSlotRetiring, kept.Phase, "a busy one stays until its job ends")
		nd := slot("deploy", 0)
		assert.NotEqual(t, d.Key, nd.Key, "its replacement comes up beside it")
		data, err := os.ReadFile(filepath.Join(acc.stateDir(nd.Key), ".runner"))
		require.NoError(t, err)
		assert.Contains(t, string(data), "deploy:docker://alpine:3.23")

		task.Status = actions_model.StatusSuccess
		_, err = db.GetEngine(ctx).ID(task.ID).Cols("status").Update(task)
		require.NoError(t, err)
		pass()
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{ID: d.ID})
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: d.RunnerID})
		current, all := slotsOf()
		assert.Len(t, current, 2)
		assert.Len(t, all, 2)
	})

	t.Run("survives a restart mid-phase", func(t *testing.T) {
		// an add cut short before its runner row, one cut short after it, and a delete cut short
		before := &anorak_model.FleetSlot{Template: "go", Idx: 5, PolicyHash: "x", Labels: []string{"go"}, From: "golang:1.27", CPU: 1, Memory: gib, Key: "anorak-fleet-go-5-0000aaaa", Phase: anorak_model.FleetSlotCreating}
		require.NoError(t, db.Insert(ctx, before))
		half := &actions_model.ActionRunner{UUID: "00000000-0000-0000-0000-0000000fleet", Name: "anorak-fleet-go-6-0000bbbb", AgentLabels: []string{"go"}}
		half.GenerateAndFillToken()
		require.NoError(t, actions_model.CreateRunner(ctx, half))
		after := &anorak_model.FleetSlot{Template: "go", Idx: 6, PolicyHash: "x", Labels: []string{"go"}, From: "golang:1.27", CPU: 1, Memory: gib, Key: half.Name, Phase: anorak_model.FleetSlotCreating, RunnerID: half.ID}
		require.NoError(t, db.Insert(ctx, after))
		cut := slot("go", 0)
		_, err := anorak_model.SetFleetSlotPhase(ctx, cut, anorak_model.FleetSlotDeleting)
		require.NoError(t, err)
		orphan := filepath.Join(acc.unitDir(), "anorak-fleet-go-9-deadbeef.container")
		require.NoError(t, os.WriteFile(orphan, []byte("x"), 0o600))

		fake.fail = "podman rm --force --ignore " + cut.Key
		require.Error(t, FleetPass(ctx))
		fake.fail = ""
		kept, err := anorak_model.GetFleetSlot(ctx, cut.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.FleetSlotDeleting, kept.Phase, "a failed removal is tried again")
		assert.NoFileExists(t, orphan, "a unit no slot names goes")

		b, err := anorak_model.GetFleetSlot(ctx, before.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.FleetSlotReady, b.Phase)
		assert.NotZero(t, b.RunnerID)
		a, err := anorak_model.GetFleetSlot(ctx, after.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.FleetSlotReady, a.Phase)
		row, err := actions_model.GetRunnerByID(ctx, half.ID)
		require.NoError(t, err)
		assert.NotEqual(t, half.TokenHash, row.TokenHash, "the lost token is replaced")
		assert.FileExists(t, filepath.Join(acc.stateDir(half.Name), ".runner"))

		pass()
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{ID: cut.ID})
		assert.Equal(t, anorak_model.FleetSlotReady, slot("go", 0).Phase)
	})

	t.Run("an apply between row and start", func(t *testing.T) {
		goT.Count = 2
		applySpec(t, goT, deploy)
		require.NoError(t, (&fleetPass{ctx: ctx, acc: acc}).addSlots())
		g1 := slot("go", 1)
		goT.Count = 1
		applySpec(t, goT, deploy) // retires it while it's still creating
		pass()
		unittest.AssertNotExistsBean(t, &anorak_model.FleetSlot{ID: g1.ID})
		assert.NoFileExists(t, acc.unitFile(g1.Key))
		assert.NotContains(t, strings.Join(fake.calls, "\n"), "start --no-block "+g1.Key)
	})

	t.Run("caches outlive their runners and go with their template", func(t *testing.T) {
		key := strings.Repeat("ab", 32)
		vol := anorak_model.FleetCacheVolume("ci", key)
		ci := anorak_model.FleetSpecTemplate{
			Name: "ci", Labels: []string{"ci"}, From: "golang:1.27", CPU: 1, Memory: gib, PerJob: true, Count: 1, Policy: anorak_model.FleetPolicy{Repos: []int64{1}},
			Caches: []anorak_model.FleetCache{{Path: "/root/.cache/go-build", Volume: vol, Key: key}},
		}
		orphan := anorak_model.FleetCacheVolume("old", strings.Repeat("ef", 32))
		fake.volumes[orphan] = "old " + strings.Repeat("ef", 32)
		notOurs := "anorak-cache-ci-" + strings.Repeat("0", 32)
		fake.volumes[notOurs] = "ci " + strings.Repeat("cd", 32) // its name isn't its key's
		applySpec(t, goT, deploy, ci)
		pass()
		c := slot("ci", 0)
		assert.Equal(t, ci.Caches, c.Caches)
		assert.Equal(t, "ci "+key, fake.volumes[vol])
		assert.NotContains(t, fake.volumes, orphan, "a cache nothing uses goes")
		assert.Contains(t, fake.volumes, notOurs, "a volume that isn't the fleet's is left alone")
		config, err := os.ReadFile(filepath.Join(acc.stateDir(c.Key), "config.yaml"))
		require.NoError(t, err)
		assert.Contains(t, string(config), "force_pull: false\n")
		assert.Contains(t, string(config), "options: -v /anorak-cache/"+vol+":/root/.cache/go-build\n")
		assert.Contains(t, string(config), "- /anorak-cache/"+vol+"\n")
		unit, err := os.ReadFile(acc.unitFile(c.Key))
		require.NoError(t, err)
		assert.Contains(t, string(unit), "Volume="+vol+":/anorak-cache/"+vol+"\n")

		require.NoError(t, actions_model.DeleteRunner(ctx, c.RunnerID)) // its job ended
		pass()
		pass()
		assert.NotEqual(t, c.Key, slot("ci", 0).Key, "replaced")
		assert.Contains(t, fake.volumes, vol, "the cache stays for the next runner")

		ci.Count = 0
		applySpec(t, goT, deploy, ci)
		for range 3 {
			pass()
		}
		assert.Contains(t, fake.volumes, vol, "a count of 0 keeps the template's cache")

		applySpec(t, goT, deploy)
		fake.fail = "podman volume rm " + vol // a container still uses it
		for range 3 {
			pass()
		}
		assert.Contains(t, fake.volumes, vol)
		fake.fail = ""
		pass()
		assert.NotContains(t, fake.volumes, vol, "the next pass removes it")
		ci.Count = 1

		fake.volumes[vol] = "" // a volume of that name the fleet didn't make
		applySpec(t, goT, deploy, ci)
		assert.ErrorContains(t, FleetPass(ctx), "a volume named "+vol+" exists that the fleet didn't make")
		_, all := slotsOf()
		for _, s := range all {
			if s.Template == "ci" {
				assert.Equal(t, anorak_model.FleetSlotCreating, s.Phase, "no runner on someone else's volume")
			}
		}
	})
}

func TestFleetIdleSeesCaches(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	fake := &fakeExec{volumes: map[string]string{"anorak-cache-old-" + strings.Repeat("0", 32): "old " + strings.Repeat("0", 64)}}
	defer test.MockVariableValue[Commands](&Exec, fake)()
	acc := Account{UID: "1000", Name: "me", Home: t.TempDir()}
	idle, err := fleetIdle(t.Context(), acc)
	require.NoError(t, err)
	assert.False(t, idle, "a cache left after a restore is removed by a pass")
	clear(fake.volumes)
	idle, err = fleetIdle(t.Context(), acc)
	require.NoError(t, err)
	assert.True(t, idle)
}

func countCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestFleetCapacity(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	have := []string{"cpu", "memory"}
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return Account{UID: "1000", Home: t.TempDir()}, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return have, nil })()
	defer test.MockVariableValue(&Machine, func(string) (float64, int64, error) { return 4, 8 * gib, nil })()

	spec := &anorak_model.FleetSpec{Templates: []anorak_model.FleetSpecTemplate{{Name: "go", CPU: 2, Memory: 3 * gib, Count: 2}}}
	c, err := FleetCapacity(ctx, spec, nil)
	require.NoError(t, err)
	assert.Zero(t, c.Needs())
	assert.InDelta(t, 4.0, c.PeakCPUs, 0.001)

	require.NoError(t, db.Insert(ctx, &anorak_model.FleetSlot{Template: "go", Key: "anorak-fleet-go-0-00000001", Phase: anorak_model.FleetSlotRetiring, CPU: 2, Memory: 3 * gib}))
	c, err = FleetCapacity(ctx, spec, nil)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.FleetNeedsCapacity, c.Needs(), "a runner on its way out counts, busy or not")

	require.NoError(t, db.Insert(ctx, &anorak_model.FleetSlot{Template: "go", Key: "anorak-fleet-go-0-00000002", Phase: anorak_model.FleetSlotReady, CPU: 2, Memory: 3 * gib, PolicyHash: "old"}))
	spec.Templates[0].Count, spec.Templates[0].PolicyHash = 1, "new"
	c, err = FleetCapacity(ctx, spec, nil)
	require.NoError(t, err)
	assert.InDelta(t, 6.0, c.PeakCPUs, 0.001, "a runner this apply replaces counts beside its replacement")

	oneOff := &actions_model.ActionRunner{UUID: "capacity-one-off", Name: keyPrefix + "0123456789ab"}
	require.NoError(t, actions_model.CreateRunner(ctx, oneOff))
	withOneOff, err := FleetCapacity(ctx, spec, nil)
	require.NoError(t, err)
	without, err := FleetCapacity(ctx, spec, map[int64]bool{oneOff.ID: true})
	require.NoError(t, err)
	assert.InDelta(t, oneOffCPU, withOneOff.PeakCPUs-without.PeakCPUs, 0.001, "a runner container the apply removes isn't counted")

	have = []string{"memory", "pids"}
	c, err = FleetCapacity(ctx, spec, nil)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.FleetNeedsCapacity|anorak_model.FleetNeedsLimits, c.Needs())

	assert.Equal(t, "PodmanArgs=--privileged\n", podmanArgs(fleetQuadlet(runnerSpec{Key: "k", Memory: gib, CPU: 1}, "/s", nil)), "no controllers, no limits")
}

func podmanArgs(unit string) string {
	i := slices.IndexFunc(strings.Split(unit, "\n"), func(l string) bool { return strings.HasPrefix(l, "PodmanArgs=") })
	return strings.Split(unit, "\n")[i] + "\n"
}
