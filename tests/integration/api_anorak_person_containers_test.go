// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emptyPodman is an account's Podman holding nothing, which takes every change
type emptyPodman struct{}

func (emptyPodman) Run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	switch {
	case strings.Contains(call, " exists "):
		return "", exec.Command("sh", "-c", "exit 1").Run()
	case strings.HasPrefix(call, "podman image inspect"):
		return "1", nil
	case strings.HasPrefix(call, "podman unshare cat"):
		return "0 1000 1\n1 100000 98304", nil
	}
	return "", nil
}

type emptyStream struct{}

func (emptyStream) Run(ctx context.Context, env []string, _ io.Reader, _ time.Duration, name string, args ...string) (string, error) {
	return emptyPodman{}.Run(ctx, env, name, args...)
}

func TestAPIAnorakPersonContainers(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRunner), new(anorak_model.PersonContainer)))
	})
	dir := t.TempDir()
	conf := filepath.Join(dir, "containers.json")
	bin := filepath.Join(dir, "anorak")
	require.NoError(t, os.WriteFile(bin, nil, 0o755))
	defer test.MockVariableValue(&runners.ConfigPath, conf)()
	defer test.MockVariableValue(&runners.SystemdDir, dir)()
	defer test.MockVariableValue(&runners.BinaryPath, bin)()
	defer test.MockVariableValue[runners.Commands](&runners.Exec, emptyPodman{})()
	defer test.MockVariableValue[runners.Streamer](&runners.Stream, emptyStream{})()
	defer test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
		return runners.Account{UID: "1000", Name: "me", Home: filepath.Join(dir, "home")}, nil
	})()
	defer test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
	admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
	readOnly := getUserToken(t, "user1", auth_model.AccessTokenScopeReadAdmin)
	person := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteAdmin)
	const containers = "/api/v1/admin/agents/containers"
	const ownHost = "/user/settings/agents/host"
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	user1, user2 := loginUser(t, "user1"), loginUser(t, "user2")

	MakeRequest(t, NewRequest(t, "POST", containers+"/2").AddTokenAuth(admin), http.StatusConflict) // not multi-user
	user2.MakeRequest(t, NewRequest(t, "POST", ownHost), http.StatusNotFound)                       // no own hosts on a single-user server
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"multi","engine":"podman","agent_host_image":"sha256:`+strings.Repeat("4", 64)+`","agent_host_image_contract":1}`), 0o644))
	require.NoError(t, anorak_model.SetAgentMode(ctx, anorak_model.AgentModeMulti))

	MakeRequest(t, NewRequest(t, "POST", containers+"/2").AddTokenAuth(person), http.StatusForbidden)
	MakeRequest(t, NewRequest(t, "POST", containers+"/2").AddTokenAuth(readOnly), http.StatusForbidden)
	MakeRequest(t, NewRequest(t, "GET", containers).AddTokenAuth(person), http.StatusForbidden)
	resp := MakeRequest(t, NewRequest(t, "POST", containers+"/2").AddTokenAuth(admin), http.StatusConflict)
	assert.Contains(t, resp.Body.String(), "loopback_root_url")
	// the person reads whom to ask, a site admin why
	var refused struct{ Error, Message string }
	DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "POST", ownHost), http.StatusConflict), &refused)
	assert.Equal(t, "loopback_root_url", refused.Error)
	assert.Equal(t, "Your agent host can't be set up on this server. Tell a site administrator.", refused.Message)
	DecodeJSON(t, user1.MakeRequest(t, NewRequest(t, "POST", ownHost), http.StatusConflict), &refused)
	assert.Contains(t, refused.Message, "ROOT_URL")
	defer test.MockVariableValue(&setting.AppURL, "http://192.0.2.10:3000/")()
	got := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", containers+"/2").AddTokenAuth(admin), http.StatusOK), &api.PersonContainer{})
	assert.Equal(t, "user2", got.Username)
	assert.Equal(t, 0, got.Slot)
	assert.Equal(t, anorak_model.PersonContainerActive, got.State)
	assert.NotZero(t, got.HostID)

	list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", containers).AddTokenAuth(readOnly), http.StatusOK), &[]api.PersonContainer{})
	require.Len(t, *list, 1)
	assert.Equal(t, got.HostID, (*list)[0].HostID)
	assert.True(t, (*list)[0].ImageCurrent)
	assert.Nil(t, (*list)[0].VolumeBytes, "a volume Podman doesn't list isn't measured")

	user1, user2 = loginUser(t, "user1"), loginUser(t, "user2") // the test sessions keep cookies per ROOT_URL
	var own struct {
		OwnHost struct{ State string } `json:"own_host"`
	}
	DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "POST", ownHost), http.StatusOK), &own)
	assert.Equal(t, "stopped", own.OwnHost.State, "an empty Podman runs nothing")
	DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/connections"), http.StatusOK), &own)
	assert.Equal(t, "stopped", own.OwnHost.State)
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, time.Now().Add(time.Hour).Unix()))
	resp = user2.MakeRequest(t, NewRequest(t, "POST", ownHost), http.StatusConflict) // retryable once the upgrade is over
	assert.Contains(t, resp.Body.String(), `"error":"upgrading"`)
	DecodeJSON(t, resp, &own)
	assert.Equal(t, "upgrading", own.OwnHost.State)
	require.NoError(t, anorak_model.SetPeopleDrain(ctx, 0))
	page := user1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/agents"), http.StatusOK).Body.String()
	assert.Contains(t, page, "People's agent hosts")
	assert.Contains(t, page, "1 of 16 places used")
	assert.Contains(t, page, `data-person="2"`)
	user2.MakeRequest(t, NewRequest(t, "POST", "/-/admin/agents/containers/2/delete"), http.StatusForbidden)
	user1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/agents/containers/2/delete"), http.StatusOK) // refused: user2 has a host
	row, err := anorak_model.GetPersonContainer(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.PersonContainerActive, row.State, "nothing deleted")

	MakeRequest(t, NewRequest(t, "DELETE", containers+"/2?volume=yes-please").AddTokenAuth(admin), http.StatusUnprocessableEntity)
	resp = MakeRequest(t, NewRequest(t, "DELETE", containers+"/2?volume=true").AddTokenAuth(admin), http.StatusConflict)
	assert.Contains(t, resp.Body.String(), "host_active", "a host still running in it")
}
