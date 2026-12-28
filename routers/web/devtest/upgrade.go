// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package devtest

import (
	"net/http"
	"os"
	"path/filepath"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/updatechecker"
	"gitea.dev/services/context"
	"gitea.dev/services/upgrade"
)

var upgradeDefaults = struct {
	base, source string
	owner        int
	appVer       string
}{upgrade.Base, upgrade.SourceFile, upgrade.BaseOwner, setting.AppVer}

// UpgradeButton sets this e2e server up as a release install with the upgrade helper's folders in its work path, an
// offer of version over running, and the test as the helper (tests/e2e/admin-upgrade.test.ts); action=reset undoes it.
func UpgradeButton(ctx *context.Context) {
	dir := filepath.Join(setting.AppWorkPath, "upgrade-e2e")
	if err := os.RemoveAll(dir); err != nil {
		ctx.ServerError("RemoveAll", err)
		return
	}
	if err := upgrade.Forget(ctx); err != nil {
		ctx.ServerError("Forget", err)
		return
	}
	if err := user_model.DeleteUserSetting(ctx, ctx.Doer.ID, user_model.SettingsKeyUpgradeSeen); err != nil {
		ctx.ServerError("DeleteUserSetting", err)
		return
	}
	if ctx.FormString("action") == "reset" {
		upgrade.Base, upgrade.SourceFile, upgrade.BaseOwner = upgradeDefaults.base, upgradeDefaults.source, upgradeDefaults.owner
		setting.AppVer = upgradeDefaults.appVer
		if err := system.AppState.Set(ctx, &updatechecker.CheckerState{}); err != nil {
			ctx.ServerError("AppState", err)
			return
		}
		ctx.JSONOK()
		return
	}
	base := filepath.Join(dir, "helper")
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{base, 0o755}, {filepath.Join(base, "requests"), 0o700}, {filepath.Join(base, "status"), 0o750}} {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			ctx.ServerError("MkdirAll", err)
			return
		}
		if err := os.Chmod(d.path, d.mode); err != nil { // past the umask
			ctx.ServerError("Chmod", err)
			return
		}
	}
	source := filepath.Join(dir, "install-source")
	if err := os.WriteFile(source, []byte(upgrade.SourceRelease+"\n"), 0o600); err != nil {
		ctx.ServerError("WriteFile", err)
		return
	}
	upgrade.Base, upgrade.SourceFile, upgrade.BaseOwner = base, source, os.Getuid()
	setting.AppVer = ctx.FormString("running")
	rel := &updatechecker.Release{Version: ctx.FormString("version"), Date: "2026-12-30", Notes: "https://docs.anorak.sh/changelog/", Highlights: []string{"Token usage: see what each agent used this week"}}
	if err := system.AppState.Set(ctx, &updatechecker.CheckerState{Release: rel}); err != nil {
		ctx.ServerError("AppState", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]string{"base": base})
}
