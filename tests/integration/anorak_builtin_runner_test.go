// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/unittest"
	api "gitea.dev/modules/structs"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakBuiltinRunner(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { // the runner API needs a live server
		builtin, err := actions_model.EnsureBuiltinRunner(t.Context())
		require.NoError(t, err)

		t.Run("RunnerAPIRefusesItsUUID", func(t *testing.T) {
			known := &actions_model.ActionRunner{ID: builtin.ID}
			known.GenerateAndFillToken() // as if the token had leaked
			require.NoError(t, actions_model.UpdateRunner(t.Context(), known, "token_hash", "token_salt"))
			client := newMockRunnerClient(actions_model.BuiltinRunnerUUID, known.Token)
			_, err := client.runnerServiceClient.FetchTask(t.Context(), connect.NewRequest(&runnerv1.FetchTaskRequest{}))
			assert.ErrorContains(t, err, "unregistered runner")

			_, err = actions_model.EnsureBuiltinRunner(t.Context())
			require.NoError(t, err)
			assert.NotEqual(t, known.TokenHash, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: builtin.ID}).TokenHash, "a restart drops any known token")
		})

		t.Run("RESTHidesIt", func(t *testing.T) {
			token := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
			list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/actions/runners?limit=50").AddTokenAuth(token), http.StatusOK), &api.ActionRunnersResponse{})
			assert.False(t, slices.ContainsFunc(list.Entries, func(r *api.ActionRunner) bool { return r.ID == builtin.ID }))
			url := fmt.Sprintf("/api/v1/admin/actions/runners/%d", builtin.ID)
			MakeRequest(t, NewRequest(t, "GET", url).AddTokenAuth(token), http.StatusNotFound)
			MakeRequest(t, newRunnerUpdateRequest(t, url, true).AddTokenAuth(token), http.StatusNotFound)
			MakeRequest(t, NewRequest(t, "DELETE", url).AddTokenAuth(token), http.StatusNotFound)
		})

		t.Run("AdminPagesHideIt", func(t *testing.T) {
			session := loginUser(t, "user1")
			url := fmt.Sprintf("/-/admin/actions/runners/%d", builtin.ID)
			session.MakeRequest(t, NewRequest(t, "GET", url), http.StatusNotFound)
			session.MakeRequest(t, NewRequestWithValues(t, "POST", url, map[string]string{"description": "x"}), http.StatusNotFound)
			session.MakeRequest(t, NewRequest(t, "POST", url+"/update-runner?disabled=true"), http.StatusNotFound)
			session.MakeRequest(t, NewRequest(t, "POST", url+"/delete"), http.StatusNotFound)
			stored := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: builtin.ID})
			assert.False(t, stored.IsDisabled)
			assert.Empty(t, stored.Description)
		})
	})
}
