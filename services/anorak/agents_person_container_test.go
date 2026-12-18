// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/anorak/runners"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testImage = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// podmanFake is the account's Podman and user manager, holding what they would
type podmanFake struct {
	mu         sync.Mutex
	calls      []string
	fail       string
	secrets    map[string]string
	volumes    map[string]string // the slot label
	containers map[string]bool
	units      map[string]string // the ActiveState, with "/SubState" when it matters
	entered    map[string]int64  // when the unit last became active, unix
	images     map[string]string // name → ID
}

func exitWith(code string) error { return exec.Command("sh", "-c", "exit "+code).Run() }

func (f *podmanFake) Run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	return f.do(nil, name, args...)
}

func (f *podmanFake) stream() runners.Streamer { return streamFake{f} }

type streamFake struct{ f *podmanFake }

func (s streamFake) Run(_ context.Context, _ []string, stdin io.Reader, _ time.Duration, name string, args ...string) (string, error) {
	return s.f.do(stdin, name, args...)
}

func (f *podmanFake) do(stdin io.Reader, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.Contains(call, f.fail) {
		return "boom", errors.New("exit status 1")
	}
	last := args[len(args)-1]
	unit := strings.TrimSuffix(last, ".service")
	switch {
	case strings.HasPrefix(call, "podman volume exists"):
		if _, ok := f.volumes[last]; !ok {
			return "", exitWith("1")
		}
	case strings.HasPrefix(call, "podman volume inspect"):
		return f.volumes[last], nil
	case strings.HasPrefix(call, "podman volume create"):
		f.volumes[last] = strings.TrimPrefix(args[5], "sh.anorak.slot=")
	case strings.HasPrefix(call, "podman volume rm"):
		delete(f.volumes, last)
	case strings.HasPrefix(call, "podman volume ls") && strings.Contains(call, "Mountpoint"):
		var out []string
		for n := range f.volumes {
			out = append(out, n+" /vol/"+n)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman volume ls"):
		var out []string
		for n, slot := range f.volumes {
			out = append(out, n+" "+slot)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman unshare du"):
		var out []string
		for _, p := range args[slices.Index(args, "--")+1:] {
			out = append(out, "4096\t"+p)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman image ls"):
		var out []string
		for n, id := range f.images {
			out = append(out, id+" "+n)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman image rm"):
		delete(f.images, last)
	case strings.HasPrefix(call, "podman secret exists"):
		if _, ok := f.secrets[last]; !ok {
			return "", exitWith("1")
		}
	case strings.HasPrefix(call, "podman secret create"):
		data, _ := io.ReadAll(stdin)
		f.secrets[args[2]] = string(data)
	case strings.HasPrefix(call, "podman secret rm"):
		delete(f.secrets, last)
	case strings.HasPrefix(call, "podman secret ls"):
		var out []string
		for n := range f.secrets {
			out = append(out, n)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman ps"):
		var out []string
		for n := range f.containers {
			out = append(out, n)
		}
		return strings.Join(out, "\n"), nil
	case strings.HasPrefix(call, "podman container exists"):
		if !f.containers[last] {
			return "", exitWith("1")
		}
	case strings.HasPrefix(call, "podman rm"):
		delete(f.containers, last)
	case strings.HasPrefix(call, "podman image inspect"):
		return "1", nil
	case strings.HasPrefix(call, "podman unshare cat"):
		return "0 1000 1\n1 100000 65536\n65537 300000 32768", nil
	case strings.HasPrefix(call, "systemctl --user start"):
		f.units[unit], f.containers[unit] = "active", true
		if f.entered == nil {
			f.entered = map[string]int64{}
		}
		f.entered[unit] = time.Now().Unix()
	case strings.HasPrefix(call, "systemctl --user stop"):
		if _, ok := f.units[unit]; !ok {
			return "", exitWith("5")
		}
		f.units[unit] = "inactive"
		delete(f.containers, unit) // Quadlet runs it with --rm
	case strings.HasPrefix(call, "systemctl --user show --property=LoadState"):
		if _, ok := f.units[unit]; !ok { // never started: as after a crash before its reload
			return "LoadState=not-found\nNeedDaemonReload=no", nil
		}
		return "LoadState=loaded\nNeedDaemonReload=no", nil
	case strings.HasPrefix(call, "systemctl --user show"):
		state, sub, _ := strings.Cut(f.units[unit], "/")
		return fmt.Sprintf("ActiveState=%s\nSubState=%s\nActiveEnterTimestamp=@%d", state, sub, f.entered[unit]), nil
	}
	return "", nil
}

func (f *podmanFake) secretToken(t *testing.T, userID int64) (uuid, token string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var s struct {
		UUID    string `json:"uuid"`
		Token   string `json:"token"`
		OwnerID int64  `json:"owner_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.secrets[personSecretName(userID)]), &s))
	assert.Equal(t, userID, s.OwnerID)
	return s.UUID, s.Token
}

func personSecretName(userID int64) string { return "anorak-host-" + strconv.FormatInt(userID, 10) }

// setupPeople makes a multi-user server with Podman in a fake, and two people's slots at most
func setupPeople(t *testing.T) (*agentsFixture, *podmanFake) {
	f := newAgentsFixture(t)
	clean := func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentHostUser), new(anorak_model.PersonContainer)))
	}
	clean()
	t.Cleanup(clean)
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	dir := t.TempDir()
	conf := filepath.Join(dir, "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"multi","engine":"podman","agent_host_image":"`+testImage+`","agent_host_image_contract":1,"max_people":2}`), 0o644))
	bin := filepath.Join(dir, "anorak")
	require.NoError(t, os.WriteFile(bin, nil, 0o755))
	fake := &podmanFake{secrets: map[string]string{}, volumes: map[string]string{}, containers: map[string]bool{}, units: map[string]string{}, images: map[string]string{}}
	acc := runners.Account{UID: "1000", Name: "me", Home: filepath.Join(dir, "home")}
	t.Cleanup(test.MockVariableValue(&runners.ConfigPath, conf))
	t.Cleanup(test.MockVariableValue(&runners.SystemdDir, dir))
	t.Cleanup(test.MockVariableValue(&runners.BinaryPath, bin))
	t.Cleanup(test.MockVariableValue[runners.Commands](&runners.Exec, fake))
	t.Cleanup(test.MockVariableValue(&runners.Stream, fake.stream()))
	t.Cleanup(test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) { return acc, nil }))
	t.Cleanup(test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil }))
	t.Cleanup(test.MockVariableValue(&runners.LookupHost, func(string) ([]string, error) { return nil, errors.New("no such host") }))
	t.Cleanup(test.MockVariableValue(&setting.AppURL, "https://anorak.example/"))
	return f, fake
}

func TestPersonContainerEnsure(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx

	row, err := EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	assert.Equal(t, 0, row.Slot)
	assert.Equal(t, anorak_model.PersonContainerActive, row.State)
	assert.Equal(t, testImage, row.Image)
	host, err := personHostLocked(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, host.ID, row.HostID)
	uuid, token := fake.secretToken(t, 2)
	_, err = AuthenticateRunner(ctx, uuid, token)
	require.NoError(t, err, "the container's secret holds the host's token")
	assert.Equal(t, "active", fake.units["anorak-person-2"])
	assert.Equal(t, "0", fake.volumes["anorak-home-2"])
	unit, err := os.ReadFile(filepath.Join(acc(t).Home, ".config/containers/systemd/anorak-person-2.container"))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "--uidmap 0:65537:2048 --gidmap 0:65537:2048")
	assert.Contains(t, string(unit), "--memory 4g --memory-swap 4g --cpus 2 --pids-limit 4096")
	assert.Contains(t, string(unit), "Image=1111")
	assert.NotContains(t, string(unit), token, "the token stays out of the unit")
	for _, c := range fake.calls {
		assert.NotContains(t, c, token, "and out of every command line")
	}

	fake.calls = nil
	again, err := EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	assert.Equal(t, row.ID, again.ID)
	_, err = AuthenticateRunner(ctx, uuid, token)
	require.NoError(t, err, "asking again never rotates")
	assert.False(t, slices.ContainsFunc(fake.calls, func(c string) bool {
		return strings.Contains(c, "secret create") || strings.Contains(c, "stop") || strings.Contains(c, "daemon-reload")
	}))
	delete(fake.units, "anorak-person-2") // its file written, the reload lost to a crash
	fake.calls = nil
	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	assert.Contains(t, fake.calls, "systemctl --user daemon-reload")

	// two people at once get two slots; a third finds none
	_, err = EnsurePersonContainer(ctx, nil, 4)
	require.NoError(t, err)
	r4, err := anorak_model.GetPersonContainer(ctx, 4)
	require.NoError(t, err)
	assert.Equal(t, 1, r4.Slot)
	_, err = EnsurePersonContainer(ctx, nil, 5)
	assertAgentErr(t, err, "no_slot")
	assert.False(t, unittestExists(t, 5), "no row for one who got no slot")

	// a lost secret: a new token, the old one dead
	delete(fake.secrets, "anorak-host-2")
	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	_, err = AuthenticateRunner(ctx, uuid, token)
	assertAgentErr(t, err, "unauthorized")
	uuid2, token2 := fake.secretToken(t, 2)
	assert.Equal(t, uuid, uuid2, "the same host")
	_, err = AuthenticateRunner(ctx, uuid2, token2)
	require.NoError(t, err)
}

func acc(t *testing.T) runners.Account {
	a, err := runners.CurrentAccount()
	require.NoError(t, err)
	return a
}

func unittestExists(t *testing.T, userID int64) bool {
	row, err := anorak_model.GetPersonContainer(context.Background(), userID)
	require.NoError(t, err)
	return row != nil
}

// TestPersonContainerCrash cuts an ensure short after each step, and the next one finishes it with a working token.
func TestPersonContainerCrash(t *testing.T) {
	for _, step := range []string{"volume create", "secret create", "daemon-reload", "start --no-block"} {
		t.Run(step, func(t *testing.T) {
			f, fake := setupPeople(t)
			fake.fail = step
			_, err := EnsurePersonContainer(f.ctx, nil, 2)
			require.Error(t, err)
			fake.fail = ""
			ReconcilePeople(f.ctx)
			uuid, token := fake.secretToken(t, 2)
			_, err = AuthenticateRunner(f.ctx, uuid, token)
			require.NoError(t, err)
			assert.Equal(t, "active", fake.units["anorak-person-2"])
		})
	}
}

func TestPersonContainerRemove(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx
	_, err := EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	assertAgentErr(t, RemovePersonContainer(ctx, nil, 2, true), "host_active")

	// an admin removes the host: it runs on until its retirement is over, then its container goes and the volume stays
	host, err := personHostLocked(ctx, 2)
	require.NoError(t, err)
	retirement, err := RetireAgentHost(ctx, host)
	require.NoError(t, err)
	ReconcilePeople(ctx)
	assert.Equal(t, "active", fake.units["anorak-person-2"], "a retiring host finishes inside its container")
	delete(fake.secrets, "anorak-host-2")
	fake.units["anorak-person-2"] = "failed"
	ReconcilePeople(ctx)
	assert.Equal(t, "active", fake.units["anorak-person-2"], "a broken retiring container is repaired")
	uuid, token := fake.secretToken(t, 2)
	retiring, err := AuthenticateRunner(ctx, uuid, token)
	require.NoError(t, err)
	assert.Equal(t, host.ID, retiring.ID, "with the same host")
	require.NoError(t, ForgetAgentHost(ctx, host, retirement))
	ReconcilePeople(ctx)
	row, err := anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.PersonContainerKept, row.State)
	assert.NotContains(t, fake.containers, "anorak-person-2")
	assert.NotContains(t, fake.secrets, "anorak-host-2")
	assert.Contains(t, fake.volumes, "anorak-home-2", "a living person's volume stays")

	// back with the same slot and volume
	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	row, err = anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, 0, row.Slot)
	assert.Equal(t, anorak_model.PersonContainerActive, row.State)

	// a removal cut short at the volume is finished as asked
	host, err = personHostLocked(ctx, 2)
	require.NoError(t, err)
	retirement, err = RetireAgentHost(ctx, host)
	require.NoError(t, err)
	require.NoError(t, ForgetAgentHost(ctx, host, retirement))
	fake.fail = "volume rm"
	require.Error(t, RemovePersonContainer(ctx, nil, 2, true))
	fake.fail = ""
	ReconcilePeople(ctx)
	assert.False(t, unittestExists(t, 2), "the slot goes with the volume")
	assert.NotContains(t, fake.volumes, "anorak-home-2")
}

func TestPersonContainerDeletedPerson(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx
	_, err := EnsurePersonContainer(ctx, nil, 4)
	require.NoError(t, err)
	host, err := personHostLocked(ctx, 4)
	require.NoError(t, err)
	retirement, err := RetireAgentHost(ctx, host)
	require.NoError(t, err)
	require.NoError(t, ForgetAgentHost(ctx, host, retirement))
	_, err = db.DeleteByID[user_model.User](ctx, 4) // as though deleted: the reconcile reads only whether they exist
	require.NoError(t, err)
	ReconcilePeople(ctx)
	assert.False(t, unittestExists(t, 4))
	assert.NotContains(t, fake.volumes, "anorak-home-4", "a deleted person's volume goes, freeing the slot")

	// one whose host went while they were alive keeps the volume until they are deleted
	_, err = EnsurePersonContainer(ctx, nil, 5)
	require.NoError(t, err)
	host, err = personHostLocked(ctx, 5)
	require.NoError(t, err)
	retirement, err = RetireAgentHost(ctx, host)
	require.NoError(t, err)
	require.NoError(t, ForgetAgentHost(ctx, host, retirement))
	ReconcilePeople(ctx)
	assert.Contains(t, fake.volumes, "anorak-home-5")
	_, err = db.DeleteByID[user_model.User](ctx, 5)
	require.NoError(t, err)
	ReconcilePeople(ctx)
	assert.False(t, unittestExists(t, 5))
	assert.NotContains(t, fake.volumes, "anorak-home-5", "a kept volume goes with its deleted person")

	fake.volumes["anorak-home-999999"] = "1"
	ReconcilePeople(ctx)
	assert.False(t, unittestExists(t, 999999), "an unknown volume of no living person is never adopted")
	assert.Contains(t, fake.volumes, "anorak-home-999999")
	fake.volumes["anorak-home-6"] = "1"
	_, err = EnsurePersonContainer(ctx, nil, 6)
	assertAgentErr(t, err, "volume_conflict") // two volumes labelled with one slot: nobody gets it
	fake.volumes["anorak-home-7"] = "01"
	ReconcilePeople(ctx)
	assert.False(t, unittestExists(t, 6))
	assert.False(t, unittestExists(t, 7), "nor is either adopted, 01 being slot 1 too")
}

func TestPersonContainerOrphans(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx
	fake.containers["anorak-person-9"], fake.secrets["anorak-host-9"] = true, "{}"
	fake.volumes["anorak-home-9"] = "01"
	fake.volumes["anorak-home-8"] = ""
	ReconcilePeople(ctx)
	assert.NotContains(t, fake.containers, "anorak-person-9", "a container without a record or host goes")
	assert.NotContains(t, fake.secrets, "anorak-host-9")
	row, err := anorak_model.GetPersonContainer(ctx, 9)
	require.NoError(t, err)
	require.NotNil(t, row, "its labelled volume comes back as a kept row")
	assert.Equal(t, 1, row.Slot)
	assert.Equal(t, anorak_model.PersonContainerKept, row.State)
	assert.Contains(t, fake.volumes, "anorak-home-8", "a volume without a label stays")
	require.NoError(t, runners.EnsurePersonVolume(ctx, 9, 1), "its container takes it, 01 being slot 1")

	_, err = EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	r2, err := anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, 0, r2.Slot, "the kept row's slot is held")

	// a volume whose slot another holds blocks only its own person
	fake.volumes["anorak-home-4"] = "0"
	_, err = EnsurePersonContainer(ctx, nil, 4)
	assertAgentErr(t, err, "volume_conflict")
	list, err := ListPersonContainers(ctx)
	require.NoError(t, err)
	i := slices.IndexFunc(list, func(p *PersonContainerInfo) bool { return p.UserID == 4 })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, list[i].Conflict)
	require.NoError(t, RemovePersonContainer(ctx, nil, 4, true))
	assert.NotContains(t, fake.volumes, "anorak-home-4")
}

func TestPersonContainerNotMulti(t *testing.T) {
	f, _ := setupPeople(t)
	require.NoError(t, os.WriteFile(runners.ConfigPath, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	_, err := EnsurePersonContainer(f.ctx, nil, 2)
	assertAgentErr(t, err, "not_multi")
	assertAgentErr(t, RemovePersonContainer(f.ctx, nil, 2, false), "not_multi")
	_, err = ListPersonContainers(f.ctx)
	assertAgentErr(t, err, "not_multi")
}

// setPeopleImage records another image in containers.json, as an upgrade's install does, keeping the ones given
func setPeopleImage(t *testing.T, image string, keep ...string) {
	data, err := json.Marshal(map[string]any{"mode": "multi", "engine": "podman", "agent_host_image": image, "agent_host_image_contract": 1, "max_people": 2, "keep_agent_host_images": keep})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(runners.ConfigPath, data, 0o644))
}

const (
	newImage   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	olderImage = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
)

// TestPersonContainerUpgrade: after an upgrade records a new image, each container is made again on it with a new
// token, once; nothing moves while a drain holds people's hosts; old images go once nothing starts from them, keeping
// the ones the install keeps for a restore.
func TestPersonContainerUpgrade(t *testing.T) {
	f, fake := setupPeople(t)
	ctx := f.ctx
	_, err := EnsurePersonContainer(ctx, nil, 2)
	require.NoError(t, err)
	uuid, token := fake.secretToken(t, 2)
	fake.images = map[string]string{"localhost/anorak-agent-host:v0": olderImage, "localhost/anorak-agent-host:v1": testImage, "localhost/anorak-agent-host:v2": newImage}
	setPeopleImage(t, newImage, olderImage)

	require.NoError(t, anorak_model.SetPeopleDrain(ctx, time.Now().Add(time.Minute).Unix()))
	fake.calls = nil
	ReconcilePeople(ctx)
	assert.Empty(t, fake.calls, "a drain moves nothing")
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, 0))

	list, err := ListPersonContainers(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.False(t, list[0].ImageCurrent)
	require.NotNil(t, list[0].VolumeBytes)
	assert.EqualValues(t, 4096, *list[0].VolumeBytes)

	fake.fail = "start --no-block" // cut short: the row keeps the old image, and nothing is pruned
	ReconcilePeople(ctx)
	fake.fail = ""
	row, err := anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, testImage, row.Image)
	assert.Contains(t, fake.images, "localhost/anorak-agent-host:v1")

	ReconcilePeople(ctx)
	row, err = anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, newImage, row.Image)
	unit, err := os.ReadFile(filepath.Join(acc(t).Home, ".config/containers/systemd/anorak-person-2.container"))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "Image=2222")
	assert.Equal(t, "active", fake.units["anorak-person-2"])
	_, err = AuthenticateRunner(ctx, uuid, token)
	assertAgentErr(t, err, "unauthorized")
	uuid2, token2 := fake.secretToken(t, 2)
	assert.Equal(t, uuid, uuid2, "the same host")
	_, err = AuthenticateRunner(ctx, uuid2, token2)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"localhost/anorak-agent-host:v0": olderImage, "localhost/anorak-agent-host:v2": newImage}, fake.images,
		"the old image goes, the one kept for a restore stays")

	fake.calls = nil
	ReconcilePeople(ctx)
	assert.False(t, slices.ContainsFunc(fake.calls, func(c string) bool { return strings.Contains(c, "secret create") }), "made again once")

	// a restore takes every secret away: each host gets a new token from the next pass
	delete(fake.secrets, "anorak-host-2")
	ReconcilePeople(ctx)
	_, err = AuthenticateRunner(ctx, uuid2, token2)
	assertAgentErr(t, err, "unauthorized")
	uuid3, token3 := fake.secretToken(t, 2)
	_, err = AuthenticateRunner(ctx, uuid3, token3)
	require.NoError(t, err)
}
