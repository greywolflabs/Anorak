// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_runners "gitea.dev/services/anorak/runners"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRunnerExec struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeRunnerExec) Run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if strings.HasPrefix(call, "podman volume exists") {
		return "", exec.Command("sh", "-c", "exit 1").Run() // Podman's "no such volume"
	}
	return "", nil
}

func (f *fakeRunnerExec) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, call)
}

// TestAnorakRunnerContainers checks the runners pages' Add runners: the form on the admin page, a link to it for site admins
// elsewhere, none for others or without the install's containers, and no one-click Add any more; the API still adds a
// runner container. A bulk or API delete takes them apart. Where systemd doesn't run the machine, Add runners says why
// it's off and a restored runner container goes without systemctl.
func TestAnorakRunnerContainers(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	require.NoError(t, db.DeleteAllRecords("action_runner"))
	home := t.TempDir()
	conf := filepath.Join(t.TempDir(), "containers.json")
	fake := &fakeRunnerExec{}
	defer test.MockVariableValue(&anorak_runners.ConfigPath, conf)()
	defer test.MockVariableValue[anorak_runners.Commands](&anorak_runners.Exec, fake)()
	defer test.MockVariableValue(&anorak_runners.CurrentAccount, func() (anorak_runners.Account, error) {
		return anorak_runners.Account{UID: "1000", Name: "me", Home: home}, nil
	})()
	defer test.MockVariableValue(&anorak_runners.Controllers, func(string) ([]string, error) { return nil, nil })()
	defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3003/")()
	unitFile := func(name string) string { return filepath.Join(home, ".config/containers/systemd", name+".container") }
	adminURL := "/-/admin/actions/runners"
	repoURL := "/user2/repo1/settings/actions/runners"
	admin := loginUser(t, "user1")
	owner := loginUser(t, "user2")

	resp := admin.MakeRequest(t, NewRequest(t, "GET", adminURL), http.StatusOK)
	assert.NotContains(t, resp.Body.String(), "data-add-runners", "no Add runners without the install's containers")

	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	resp = admin.MakeRequest(t, NewRequest(t, "GET", adminURL), http.StatusOK)
	assert.Contains(t, resp.Body.String(), `data-global-init="initAddRunners"`)
	assert.Contains(t, resp.Body.String(), "data-add-runners")
	resp = admin.MakeRequest(t, NewRequest(t, "GET", repoURL), http.StatusOK)
	assert.Contains(t, resp.Body.String(), adminURL+"?add=1", "the form lives on the admin page")
	assert.NotContains(t, resp.Body.String(), "initAddRunners")
	resp = owner.MakeRequest(t, NewRequest(t, "GET", repoURL), http.StatusOK)
	assert.NotContains(t, resp.Body.String(), adminURL+"?add=1", "a repo owner who isn't a site admin")
	for _, page := range []string{adminURL, repoURL, "/user/settings/actions/runners"} {
		admin.MakeRequest(t, NewRequest(t, "POST", page+"/add"), http.StatusNotFound)
	}
	token := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin) // the API still adds one, for scripts like tools/check-containers.sh
	req := NewRequestWithJSON(t, "POST", "/api/v1/admin/actions/runners/containers", &api.AddRunnerContainerOption{Labels: []string{"check"}}).AddTokenAuth(token)
	apiRunner := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.ActionRunner{})
	assert.FileExists(t, unitFile(apiRunner.Name))
	webRunner := &actions_model.ActionRunner{Name: anorak_model.RunnerContainerPrefix + "0123456789ab", UUID: "older", AgentLabels: []string{"ubuntu-latest"}}
	require.NoError(t, actions_model.CreateRunner(ctx, webRunner)) // one an older Add runner made
	require.NoError(t, os.WriteFile(unitFile(webRunner.Name), []byte("[Container]\n"), 0o600))
	plain := &actions_model.ActionRunner{Name: "plain", TokenHash: "p", UUID: "p"}
	require.NoError(t, actions_model.CreateRunner(ctx, plain))
	admin.MakeRequest(t, NewRequestWithValues(t, "POST", adminURL+"/bulk", map[string]string{
		"action": "delete",
		"ids":    fmt.Sprintf("%d,%d", webRunner.ID, plain.ID),
	}), http.StatusOK)
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: webRunner.ID})
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: plain.ID})
	assert.NoFileExists(t, unitFile(webRunner.Name), "a bulk delete takes a runner container apart too")
	assert.True(t, fake.called("systemctl --user stop "+webRunner.Name+".service"))

	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/admin/actions/runners/%d", apiRunner.ID)).AddTokenAuth(token), http.StatusNoContent)
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: apiRunner.ID})
	assert.NoFileExists(t, unitFile(apiRunner.Name))

	require.NoError(t, os.Remove(conf)) // as on macOS, whose install writes none
	defer test.MockVariableValue(&anorak_runners.SystemdDir, filepath.Join(home, "no-systemd"))()
	read := 0
	defer test.MockVariableValue(&anorak_runners.Machine, func(string) (float64, int64, error) { read++; return 4, 8 * 1024 * 1024 * 1024, nil })()
	off := "Runner containers need systemd running this machine"
	resp = admin.MakeRequest(t, NewRequest(t, "GET", adminURL), http.StatusOK)
	assert.Contains(t, resp.Body.String(), off)
	assert.NotContains(t, resp.Body.String(), "data-add-runners", "nothing opens the form")
	resp = admin.MakeRequest(t, NewRequest(t, "GET", repoURL), http.StatusOK)
	assert.Contains(t, resp.Body.String(), off)
	assert.NotContains(t, resp.Body.String(), adminURL+"?add=1")
	resp = admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK)
	assert.Contains(t, resp.Body.String(), off, "the Fleet page's Add runners too")
	assert.Zero(t, read, "which reads no capacity")
	req = NewRequestWithJSON(t, "POST", "/api/v1/admin/actions/runners/containers", &api.AddRunnerContainerOption{}).AddTokenAuth(token)
	assert.Contains(t, MakeRequest(t, req, http.StatusNotFound).Body.String(), "runner containers need systemd")
	restored := &actions_model.ActionRunner{Name: anorak_model.RunnerContainerPrefix + "ba9876543210", TokenHash: "r", UUID: "r"}
	require.NoError(t, actions_model.CreateRunner(ctx, restored))
	resp = admin.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", adminURL, restored.ID)), http.StatusOK)
	assert.Contains(t, resp.Body.String(), off)
	assert.NotContains(t, resp.Body.String(), "journalctl")
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/admin/actions/runners/%d", restored.ID)).AddTokenAuth(token), http.StatusNoContent)
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: restored.ID})
	assert.False(t, fake.called("systemctl --user stop "+restored.Name+".service"))
}
