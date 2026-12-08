// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/test"
	"gitea.dev/modules/updatechecker"
	"gitea.dev/services/contexttest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelfCheckPost(t *testing.T) {
	defer test.MockVariableValue(&setting.PublicURLDetection)()
	defer test.MockVariableValue(&setting.AppURL, "http://config/sub/")()
	defer test.MockVariableValue(&setting.AppSubURL, "/sub")()

	data := struct {
		Problems []string `json:"problems"`
	}{}

	setting.PublicURLDetection = setting.PublicURLLegacy
	ctx, resp := contexttest.MockContext(t, "GET http://host/sub/admin/self_check?location_origin=http://frontend")
	SelfCheckPost(ctx)
	assert.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &data))
	assert.Equal(t, []string{
		ctx.Locale.TrString("admin.self_check.location_origin_mismatch", "http://frontend/sub/", "http://config/sub/"),
	}, data.Problems)

	setting.PublicURLDetection = setting.PublicURLAuto
	ctx, resp = contexttest.MockContext(t, "GET http://host/sub/admin/self_check?location_origin=http://frontend")
	SelfCheckPost(ctx)
	assert.Equal(t, http.StatusOK, resp.Code)
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &data))
	assert.Equal(t, []string{
		ctx.Locale.TrString("admin.self_check.location_origin_mismatch", "http://frontend/sub/", "http://host/sub/"),
	}, data.Problems)
}

func TestDashboardShowsNoSavedVersionWhileTheCheckerIsOff(t *testing.T) {
	unittest.PrepareTestEnv(t)
	defer test.MockVariableValue(&system.AppState, system.StateStore(&system.DBStore{}))()
	defer test.MockVariableValue(&setting.AppVer, "0.1.0")()
	require.NoError(t, updatechecker.UpdateRemoteVersion(t.Context(), "1.99.0")) // what a check saved before
	require.True(t, updatechecker.GetNeedUpdate(t.Context()))
	ctx, _ := contexttest.MockContext(t, "-/admin")
	Dashboard(ctx)
	assert.Nil(t, ctx.Data["NeedUpdate"])
	assert.Nil(t, ctx.Data["RemoteVersion"])
}
