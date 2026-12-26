// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const peopleImage = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

func TestPeopleConfig(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "containers.json")
	defer test.MockVariableValue(&ConfigPath, conf)()
	write := func(s string) { require.NoError(t, os.WriteFile(conf, []byte(s), 0o644)) }
	base := `"mode":"multi","engine":"podman","agent_host_image":"` + peopleImage + `","agent_host_image_contract":1`

	write(`{"mode":"single","engine":"podman"}`)
	_, err := People()
	assert.ErrorIs(t, err, ErrPeopleOff)
	write(`{` + base + `}`)
	c, err := People()
	require.NoError(t, err)
	assert.Equal(t, 16, c.MaxPeople)
	assert.Equal(t, PersonLimits{Memory: "4g", CPUs: 2, Pids: 4096}, c.Limits)
	write(`{` + base + `,"max_people":3,"person_limits":{"memory":"1536m"}}`)
	c, err = People()
	require.NoError(t, err)
	assert.Equal(t, 3, c.MaxPeople)
	assert.Equal(t, PersonLimits{Memory: "1536m", CPUs: 2, Pids: 4096}, c.Limits, "an admin's change, the rest default")

	for _, bad := range []string{
		`"mode":"multi","engine":"podman","agent_host_image":"latest","agent_host_image_contract":1`,
		`"mode":"multi","engine":"podman","agent_host_image":"` + peopleImage + `","agent_host_image_contract":2`,
		base + `,"max_people":0`,
		base + `,"person_limits":{"memory":"100m"}`,
		base + `,"person_limits":{"memory":"4 GB"}`,
		base + `,"person_limits":{"cpus":0.1}`,
		base + `,"person_limits":{"pids":10}`,
	} {
		write(`{` + bad + `}`)
		_, err := People()
		assert.Error(t, err, bad)
		assert.NotErrorIs(t, err, ErrPeopleOff, bad)
	}
}

func TestPersonUnit(t *testing.T) {
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example/")()
	defer test.MockVariableValue(&setting.EnableAcme, false)()
	resolves := []string{"192.0.2.10"}
	defer test.MockVariableValue(&LookupHost, func(string) ([]string, error) { return resolves, nil })()
	defer test.MockVariableValue(&LocalAddrs, func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.1")}, &net.IPNet{IP: net.ParseIP("192.0.2.10")}}, nil
	})()
	s := PersonSpec{UserID: 7, Slot: 2, Image: peopleImage, Limits: PersonLimits{Memory: "2g", CPUs: 1.5, Pids: 2048}}

	unit := personUnit(s)
	assert.Contains(t, unit, "Image=2222")
	assert.Contains(t, unit, "ContainerName=anorak-person-7\n")
	assert.Contains(t, unit, "Volume=anorak-home-7:/home/agent\n")
	assert.Contains(t, unit, "Volume=/usr/local/bin/anorak:/usr/local/bin/anorak:ro\n")
	assert.Contains(t, unit, "--secret anorak-host-7,target=anorak-host,mode=0400 --uidmap 0:69633:2048 --gidmap 0:69633:2048 "+
		"--memory 2g --memory-swap 2g --cpus 1.5 --pids-limit 2048 --stop-timeout 60 --security-opt no-new-privileges --security-opt unmask=/proc/* --add-host anorak.example:host-gateway\n")
	assert.Contains(t, unit, "TimeoutStartSec=1800\nTimeoutStopSec=90\n") // an image copy fits in a start
	assert.Contains(t, unit, "Network=slirp4netns\n")

	resolves = []string{"198.51.100.1"} // a proxy elsewhere is reached as people reach it
	assert.NotContains(t, personUnit(s), "--add-host")
	defer test.MockVariableValue(&setting.EnableAcme, true)() // its own --domain, whatever the name resolves to here
	assert.Contains(t, personUnit(s), "--add-host anorak.example:host-gateway")
	defer test.MockVariableValue(&setting.AppURL, "http://192.0.2.10:3000/")()
	assert.NotContains(t, personUnit(s), "--add-host", "an address needs no name")

	defer test.MockVariableValue(&setting.AppURL, "http://localhost:3000/")()
	loopback, err := LoopbackRoot()
	assert.NoError(t, err)
	assert.True(t, loopback)
}

func TestCovers(t *testing.T) {
	need := [2]int{personBase, SlotBase(16)}
	assert.True(t, covers("0 1000 1\n1 100000 65536\n65537 300000 32768", need))
	assert.True(t, covers("0 1000 1\n1 100000 98304", need), "one range")
	assert.False(t, covers("0 1000 1\n1 100000 65536", need), "no room for slots")
	assert.False(t, covers("0 1000 1\n1 100000 65536\n65540 300000 40000", need), "a gap")
	assert.False(t, covers("bad", need))
}

func TestCheckPeople(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "anorak")
	require.NoError(t, os.WriteFile(bin, nil, 0o755))
	defer test.MockVariableValue(&BinaryPath, bin)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return Account{UID: "1000", Name: "me", Home: t.TempDir()}, nil })()
	defer test.MockVariableValue[Commands](&Exec, &fakeExec{})()
	c := &PeopleConfig{Image: peopleImage, Contract: 1, MaxPeople: 2}
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return []string{"memory", "pids"}, nil })()
	assert.ErrorContains(t, CheckPeople(t.Context(), c, peopleImage), "cpu")
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return nil, errors.New("no session") })()
	assert.Error(t, CheckPeople(t.Context(), c, peopleImage))
}
