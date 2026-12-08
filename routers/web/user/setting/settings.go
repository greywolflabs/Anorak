// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"strconv"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func SettingsCtxData(ctx *context.Context) {
	ctx.Data["PageIsUserSettings"] = true
	ctx.Data["EnablePackages"] = setting.Packages.Enabled
	ctx.Data["EnableNotifyMail"] = setting.Service.EnableNotifyMail
	ctx.Data["UserDisabledFeatures"] = user_model.DisabledFeaturesWithLoginType(ctx.Doer)
	connectAgents, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		log.Error("CanConnectAgents: %v", err)
	}
	ctx.Data["EnableAgentConnections"] = connectAgents
	memoryOwner, err := anorak_service.MemoryOwner(ctx, ctx.Doer)
	if err != nil {
		log.Error("MemoryOwner: %v", err)
	}
	ctx.Data["ShowMemorySettings"] = memoryOwner
	ctx.Data["ShowPersonalDrive"] = anorak_service.PersonalDriveOn(ctx.Doer)
	ctx.Data["ShowDocSources"] = anorak_service.DocSourcesOn(ctx.Doer)
}

func UpdatePreferences(ctx *context.Context) {
	type preferencesForm struct {
		CodeViewShowFileTree bool `json:"codeViewShowFileTree"`
	}
	form := &preferencesForm{}
	if err := json.NewDecoder(ctx.Req.Body).Decode(&form); err != nil {
		ctx.HTTPError(http.StatusBadRequest, "json decode failed")
		return
	}
	_ = user_model.SetUserSetting(ctx, ctx.Doer.ID, user_model.SettingsKeyCodeViewShowFileTree, strconv.FormatBool(form.CodeViewShowFileTree))
	ctx.JSONOK()
}
