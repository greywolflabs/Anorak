// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/url"
	"testing"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestActionsRunnerFleetLabels refuses a runner that registers or declares a label the instance's fleet owns, without
// naming the fleet's template.
func TestActionsRunnerFleetLabels(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		require.NoError(t, db.Insert(ctx, &anorak_model.FleetLabel{Label: "go", Template: "golang-builder"}))
		t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.FleetLabel))) })
		repoToken, err := actions_model.NewRunnerToken(ctx, 0, 1)
		require.NoError(t, err)
		orgToken, err := actions_model.NewRunnerToken(ctx, 3, 0)
		require.NoError(t, err)
		register := func(token, name string, labels ...string) (*connect.Response[runnerv1.RegisterResponse], error) {
			return newMockRunnerClient("", "").runnerServiceClient.Register(ctx, connect.NewRequest(&runnerv1.RegisterRequest{
				Name: name, Token: token, Version: "mock-runner-version", Labels: labels,
			}))
		}
		refused := func(err error, label string) {
			t.Helper()
			require.Error(t, err)
			assert.Contains(t, err.Error(), `runner label "`+label+`" is reserved for the instance's runner fleet`)
			assert.NotContains(t, err.Error(), "golang-builder")
		}

		_, err = register(repoToken.Token, "fleet-repo", "linux", "go")
		refused(err, "go")
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{Name: "fleet-repo"})
		_, err = register(orgToken.Token, "fleet-org", "go:docker://golang")
		refused(err, "go")
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{Name: "fleet-org"})
		_, err = register("not-a-token", "fleet-none", "go")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "runner registration token not found", "no token, no word on labels")

		resp, err := register(repoToken.Token, "fleet-ok", "linux")
		require.NoError(t, err)
		runner := newMockRunnerClient(resp.Msg.Runner.Uuid, resp.Msg.Runner.Token)
		_, err = runner.runnerServiceClient.Declare(ctx, connect.NewRequest(&runnerv1.DeclareRequest{Version: "mock-runner-version", Labels: []string{"linux", "GO"}}))
		refused(err, "GO")
		row := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{UUID: resp.Msg.Runner.Uuid})
		assert.Equal(t, []string{"linux"}, row.AgentLabels)
	})
}
