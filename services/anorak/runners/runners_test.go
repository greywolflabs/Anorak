// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	SystemdDir = os.TempDir() // the machine's own init doesn't decide the tests
	unittest.MainTest(m)
}

type fakeExec struct {
	calls   []string
	fail    string
	states  map[string]string // a unit's ActiveState, active when left out
	volumes map[string]string // a volume's cache labels, "<template> <key>", "" for none
}

func (f *fakeExec) Run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	switch {
	case f.fail != "" && strings.Contains(call, f.fail):
		return "boom", errors.New("exit status 1")
	case strings.HasPrefix(call, "podman volume exists"):
		return "", exec.Command("sh", "-c", "exit 1").Run() // Podman's "no such volume"
	case strings.HasPrefix(call, "podman volume create --ignore"):
		if _, ok := f.volumes[args[len(args)-1]]; !ok {
			f.volumes[args[len(args)-1]] = strings.TrimPrefix(args[4], cacheLabel+"=") + " " + strings.TrimPrefix(args[6], cacheKeyLabel+"=")
		}
	case strings.HasPrefix(call, "podman volume inspect"):
		var out []string
		for _, name := range args[3:] {
			out = append(out, name+" "+f.volumes[name])
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman volume ls"):
		var out []string
		for name, labels := range f.volumes {
			if labels != "" {
				out = append(out, name)
			}
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman volume rm"):
		delete(f.volumes, args[2])
	case strings.HasPrefix(call, "systemctl --user show --property=Id,ActiveState"):
		var out []string
		for _, unit := range args[3:] {
			state := f.states[strings.TrimSuffix(unit, ".service")]
			if state == "" {
				state = "active"
			}
			out = append(out, "Id="+unit+"\nActiveState="+state)
		}
		return strings.Join(out, "\n\n"), nil
	}
	return "", nil
}

func TestLabelNamesRefusesAnorak(t *testing.T) {
	names, err := labelNames([]string{"linux", "ubuntu:docker://ubuntu:24.04"})
	require.NoError(t, err)
	assert.Equal(t, []string{"linux", "ubuntu"}, names)
	_, err = labelNames([]string{"linux", "Anorak:docker://alpine"})
	assert.ErrorIs(t, err, actions_model.ErrReservedRunnerLabel)
}

func TestMayWait(t *testing.T) {
	ctx := t.Context()
	assert.Equal(t, 30*time.Second, waitFor(ctx, 30*time.Second))
	assert.Equal(t, PeopleWait, waitFor(MayWait(ctx, PeopleWait), 30*time.Second))
	assert.Equal(t, personStop, waitFor(MayWait(ctx, time.Second), personStop)) // never shorter than the command's own
}

func TestAddAndDelete(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	home := t.TempDir()
	conf := filepath.Join(t.TempDir(), "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	fake := &fakeExec{}
	acc := Account{UID: "1000", Name: "me", Home: home}
	defer test.MockVariableValue(&ConfigPath, conf)()
	defer test.MockVariableValue(&confirmWait, time.Millisecond)()
	defer test.MockVariableValue[Commands](&Exec, fake)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return acc, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return []string{"memory", "pids"}, nil })()
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()
	defer test.MockVariableValue(&setting.Protocol, setting.HTTP)()
	defer test.MockVariableValue(&setting.HTTPAddr, "0.0.0.0")()
	defer test.MockVariableValue(&setting.HTTPPort, "3000")()
	defer test.MockVariableValue(&routeIP, func() (net.IP, error) { return net.IPv4(10, 0, 0, 4), nil })()

	require.NoError(t, db.Insert(ctx, &anorak_model.FleetLabel{Label: "ubuntu-latest", Template: "ubuntu"}))
	_, err := Add(ctx, nil)
	assert.Equal(t, anorak_model.ErrFleetLabel{Label: "ubuntu-latest", Template: "ubuntu"}, err, "the Add runner button's default labels")
	assert.Empty(t, fake.calls, "nothing is made")
	have, err := managed(ctx)
	require.NoError(t, err)
	assert.Empty(t, have, "and no row")
	_, err = db.DeleteByBean(ctx, &anorak_model.FleetLabel{Label: "ubuntu-latest"})
	require.NoError(t, err)

	r, err := Add(ctx, []string{"check:docker://docker.io/library/alpine:3.22"})
	require.NoError(t, err)
	assert.True(t, IsManaged(r))
	assert.Equal(t, []string{"check"}, r.AgentLabels, "the row keeps label names, as a registered runner's does")
	unit, err := os.ReadFile(acc.unitFile(r.Name))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "Image="+Image+"\n")
	assert.Contains(t, string(unit), "PodmanArgs=--privileged --memory 3g --pids-limit 4096\n", "only the limits whose controllers the session has")
	assert.Contains(t, string(unit), "Volume="+acc.stateDir(r.Name)+":/data\n")
	assert.Contains(t, string(unit), "Environment=CONFIG_FILE=/data/config.yaml\n")
	assert.Contains(t, string(unit), "Network=slirp4netns\n", "which takes this machine's address to the host")
	assert.Contains(t, string(unit), "UIDMap=0:0:65537\nGIDMap=0:0:65537\n", "below every person's slot")
	config, err := os.ReadFile(filepath.Join(acc.stateDir(r.Name), "config.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "container:\n    docker_host: \"-\"\n", string(config), "its jobs, from any repository, get no Docker")
	var reg registration
	data, err := os.ReadFile(filepath.Join(acc.stateDir(r.Name), ".runner"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &reg))
	want := registration{ID: r.ID, UUID: r.UUID, Name: r.Name, Token: r.Token, Address: "http://10.0.0.4:3000/"}
	want.Labels = []string{"check:docker://docker.io/library/alpine:3.22"}
	assert.Equal(t, want, reg, "the server on this machine, not ROOT_URL's proxy")
	func() {
		defer test.MockVariableValue(&setting.HTTPAddr, "127.0.0.1")()
		assert.Equal(t, setting.AppURL, address(), "not listening where the container arrives")
		defer test.MockVariableValue(&setting.HTTPAddr, "0.0.0.0")()
		defer test.MockVariableValue(&setting.Protocol, setting.HTTPS)()
		assert.Equal(t, setting.AppURL, address(), "TLS is for ROOT_URL's name")
	}()
	func() {
		defer test.MockVariableValue(&setting.AppSubURL, "/anorak")()
		assert.Equal(t, "http://10.0.0.4:3000/anorak/", address(), "under ROOT_URL's path, which the router serves")
	}()
	row, err := actions_model.GetRunnerByID(ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, r.TokenHash, row.TokenHash, "the token in .runner authenticates as the row")
	assert.Contains(t, fake.calls, "systemctl --user start --no-block "+r.Name+".service")

	fake.fail = "start --no-block"
	_, err = Add(ctx, nil)
	require.Error(t, err)
	fake.fail = ""
	have, err = managed(ctx)
	require.NoError(t, err)
	assert.Len(t, have, 1, "a failed add takes its row away again")
	units, _ := filepath.Glob(filepath.Join(acc.unitDir(), "*.container"))
	assert.Len(t, units, 1, "and its unit file")

	plain := &actions_model.ActionRunner{UUID: "00000000-0000-0000-0000-00000000abcd", Name: "plain"}
	plain.GenerateAndFillToken()
	require.NoError(t, actions_model.CreateRunner(ctx, plain))
	fake.calls = nil
	require.NoError(t, Delete(ctx, plain))
	assert.Empty(t, fake.calls, "another runner only loses its row")

	fake.fail = "podman volume exists"
	require.Error(t, Delete(ctx, r), "Podman failing, not answering no such volume")
	_, err = actions_model.GetRunnerByID(ctx, r.ID)
	require.NoError(t, err, "the row stays, so a retry can finish")
	fake.fail = ""
	require.NoError(t, Delete(ctx, r))
	assert.NoFileExists(t, acc.unitFile(r.Name))
	assert.NoDirExists(t, acc.stateDir(r.Name))
	_, err = actions_model.GetRunnerByID(ctx, r.ID)
	require.ErrorIs(t, err, util.ErrNotExist)
	assert.True(t, slices.Contains(fake.calls, "podman rm --force --ignore "+r.Name))
	require.NoError(t, Delete(ctx, r), "again finds nothing left to do")

	cut, err := Add(ctx, nil)
	require.NoError(t, err)
	fake.fail = "podman rm"
	require.Error(t, Delete(ctx, cut), "a delete cut short")
	fake.fail = ""
	assert.FileExists(t, acc.unitFile(cut.Name))
	Reconcile(ctx)
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: cut.ID})
	assert.NoFileExists(t, acc.unitFile(cut.Name), "the next start finishes it")
	assert.NoFileExists(t, acc.deleting(cut.Name))

	var last *actions_model.ActionRunner
	for range MaxManaged {
		last, err = Add(ctx, nil)
		require.NoError(t, err)
	}
	_, err = Add(ctx, nil)
	require.ErrorIs(t, err, ErrTooMany)

	lastConfig := filepath.Join(acc.stateDir(last.Name), "config.yaml")
	require.NoError(t, os.Remove(lastConfig)) // as an older Anorak made it
	token := func() (*actions_model.ActionRunner, bool) {
		row, err := actions_model.GetRunnerByID(ctx, last.ID)
		require.NoError(t, err)
		data, err := os.ReadFile(filepath.Join(acc.stateDir(last.Name), ".runner"))
		require.NoError(t, err)
		var reg registration
		require.NoError(t, json.Unmarshal(data, &reg))
		assert.Equal(t, DefaultLabels, reg.Labels, "its labels kept")
		return row, row.TokenHash == auth_model.HashToken(reg.Token, row.TokenSalt)
	}
	fake.calls = nil
	require.NoError(t, FenceOldContainers(ctx))
	assert.FileExists(t, lastConfig, "before the server takes runner requests")
	assert.Empty(t, fake.calls, "no systemd call, which can wait for the user manager")
	row, valid := token()
	assert.NotEqual(t, last.TokenHash, row.TokenHash, "the old token is dead: the old process fetches no job, nor does a token read before")
	assert.False(t, valid, "and its .runner has no valid one while the user manager may still run the old unit")

	stop := "systemctl --user stop " + last.Name + ".service"
	fake.calls, fake.fail = nil, stop
	Reconcile(ctx)
	fake.fail = ""
	_, valid = token()
	assert.False(t, valid, "not stopped, so a job it still runs could read a token written now")
	require.NoError(t, os.Remove(lastConfig))
	Reconcile(ctx)
	_, valid = token()
	assert.False(t, valid, "no token without today's config")
	require.NoError(t, os.WriteFile(lastConfig, []byte(containerConfig), 0o600))
	fake.calls = nil
	Reconcile(ctx)
	_, valid = token()
	assert.True(t, valid, "stopped under its new unit, it gets a valid token")
	reload, stopped := slices.Index(fake.calls, "systemctl --user daemon-reload"), slices.Index(fake.calls, stop)
	assert.True(t, reload >= 0 && reload < stopped, "after the user manager has the new unit")
	assert.Greater(t, slices.IndexFunc(fake.calls, func(c string) bool {
		return strings.HasPrefix(c, "systemctl --user start --no-block") && strings.Contains(c, last.Name+".service")
	}), stopped, "then it starts again")
	fake.calls = nil
	Reconcile(ctx)
	assert.NotContains(t, fake.calls, stop, "nothing left to do")

	unitFile := acc.unitFile(last.Name)
	unit, err = os.ReadFile(unitFile)
	require.NoError(t, err)
	older := []byte(strings.ReplaceAll(string(unit), "UIDMap=0:0:65537\nGIDMap=0:0:65537\n", "")) // an older Anorak's
	require.NoError(t, os.WriteFile(unitFile, older, 0o600))
	fake.calls = nil
	Reconcile(ctx)
	assert.NotContains(t, fake.calls, stop, "single-user: no person's container to share IDs with, so its job runs on")
	require.NoError(t, os.WriteFile(unitFile, older, 0o600))
	require.NoError(t, os.WriteFile(ConfigPath, []byte(`{"mode":"multi","engine":"podman"}`), 0o644))
	fake.calls, fake.fail = nil, stop
	Reconcile(ctx)
	fake.fail = ""
	assert.FileExists(t, restartMarker(acc, last.Name), "a failed stop is tried again")
	fake.calls = nil
	Reconcile(ctx)
	assert.Greater(t, slices.Index(fake.calls, stop), slices.Index(fake.calls, "systemctl --user daemon-reload"), "multi-user: restarted under its own IDs")
	assert.NoFileExists(t, restartMarker(acc, last.Name))
	fake.calls = nil
	Reconcile(ctx)
	assert.NotContains(t, fake.calls, stop, "once")
	require.NoError(t, os.WriteFile(restartMarker(acc, last.Name), []byte(markerStarted), 0o600))
	fake.states, fake.calls = map[string]string{last.Name: "failed"}, nil
	assert.Equal(t, []string{last.Name}, confirmPass(ctx, acc, []string{last.Name}), "kept until it runs")
	assert.Contains(t, fake.calls, "systemctl --user start --no-block "+last.Name+".service", "started again")
	require.NoError(t, os.WriteFile(acc.deleting(last.Name), nil, 0o600))
	assert.Empty(t, confirmPass(ctx, acc, []string{last.Name}), "an unfinished delete isn't started again")
	require.NoError(t, os.Remove(acc.deleting(last.Name)))
	fake.states = nil
	assert.Empty(t, confirmPass(ctx, acc, []string{last.Name}))
	assert.NoFileExists(t, restartMarker(acc, last.Name), "running on its new unit")
	require.NoError(t, os.WriteFile(ConfigPath, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	defer test.MockVariableValue(&routeIP, func() (net.IP, error) { return net.IPv4(10, 0, 0, 5), nil })()
	Reconcile(ctx)
	data, err = os.ReadFile(filepath.Join(acc.stateDir(last.Name), ".runner"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &reg))
	assert.Equal(t, "http://10.0.0.5:3000/", reg.Address, "made for another address, it takes today's on its next start")
	assert.NotContains(t, fake.calls, stop, "without a stop that could end a job")
	_, err = Add(ctx, []string{"bad label"})
	require.ErrorIs(t, err, util.ErrInvalidArgument)

	defer test.MockVariableValue(&setting.AppURL, "http://127.0.0.1:3000/")()
	require.NoError(t, os.Remove(conf))
	_, err = Add(ctx, nil)
	require.ErrorIs(t, err, ErrNotEnabled)
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	_, err = Add(ctx, nil)
	require.ErrorIs(t, err, ErrTooMany, "a loopback ROOT_URL passes, as jobs fetch from this machine's address (WSL)")
	jobURL := func(id int64) string {
		u, err := JobURL(ctx, id)
		require.NoError(t, err)
		return u
	}
	assert.Equal(t, "http://10.0.0.5:3000/", jobURL(last.ID))
	assert.Equal(t, setting.AppURL, jobURL(999999), "a runner gone since")
	other := &actions_model.ActionRunner{UUID: "00000000-0000-0000-0000-00000000abce", Name: keyPrefix + "0123456789ab"}
	other.GenerateAndFillToken()
	require.NoError(t, actions_model.CreateRunner(ctx, other))
	assert.Equal(t, setting.AppURL, jobURL(other.ID), "a runner with such a name but no registration of Anorak's")
	func() {
		defer test.MockVariableValue(&routeIP, func() (net.IP, error) { return net.IPv4(127, 0, 1, 1), nil })()
		assert.Equal(t, setting.AppURL, jobURL(last.ID), "no address a container reaches")
		_, err = Add(ctx, nil)
		require.ErrorIs(t, err, ErrLoopback)
		assert.Equal(t, setting.AppURL, address())
	}()
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()
	assert.Equal(t, setting.AppURL, jobURL(last.ID), "a ROOT_URL that works stays, with the links jobs write")
}

// TestUnsupported checks a machine systemd doesn't run: nothing is added or run, and a runner container restored from
// another machine is fenced and goes without systemctl
func TestUnsupported(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	home := t.TempDir()
	conf := filepath.Join(t.TempDir(), "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	fake := &fakeExec{}
	acc := Account{UID: "1000", Name: "me", Home: home}
	defer test.MockVariableValue(&ConfigPath, conf)()
	defer test.MockVariableValue(&SystemdDir, filepath.Join(home, "no-systemd"))()
	defer test.MockVariableValue[Commands](&Exec, fake)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return acc, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) {
		t.Error("the user session is read")
		return nil, nil
	})()
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()

	require.ErrorIs(t, Check(), ErrUnsupported, "whatever the install noted")
	require.NoError(t, os.Remove(conf))
	require.ErrorIs(t, Check(), ErrUnsupported, "or without a note, as on macOS")
	assert.ErrorIs(t, Check(), ErrNotEnabled, "answered as containers being off")
	assert.ErrorIs(t, Check(), util.ErrInvalidArgument)
	assert.False(t, Enabled())
	_, err := Add(ctx, nil)
	require.ErrorIs(t, err, ErrUnsupported)
	require.NoError(t, FleetPass(ctx))

	r := &actions_model.ActionRunner{Name: keyPrefix + "0123456789ab", UUID: "restored", AgentLabels: []string{"ubuntu-latest"}}
	r.GenerateAndFillToken()
	require.NoError(t, actions_model.CreateRunner(ctx, r))
	require.NoError(t, os.MkdirAll(acc.stateDir(r.Name), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(acc.stateDir(r.Name), "config.yaml"), []byte(containerConfig), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(acc.stateDir(r.Name), ".runner"), []byte(`{"token":"restored"}`), 0o600))
	require.NoError(t, os.MkdirAll(acc.unitDir(), 0o700))
	require.NoError(t, os.WriteFile(acc.unitFile(r.Name), []byte("[Container]\n"), 0o600))

	require.NoError(t, FenceOldContainers(ctx))
	fenced := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: r.ID})
	assert.NotEqual(t, r.TokenHash, fenced.TokenHash, "a restored token fetches no job, even with today's config")
	assert.NoFileExists(t, restartMarker(acc, r.Name), "nothing here takes a new one")
	Reconcile(ctx)
	assert.Contains(t, State(ctx, fenced), "systemd")
	require.NoError(t, Delete(ctx, fenced))
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: r.ID})
	assert.NoDirExists(t, acc.stateDir(r.Name), "its token file goes too")
	assert.NoFileExists(t, acc.unitFile(r.Name))
	assert.Empty(t, fake.calls, "no systemctl or podman")
}
