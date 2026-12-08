// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// prepareCreateRepoType keeps the repo type picked on the create page when the form is shown again with an error.
func prepareCreateRepoType(ctx *context.Context) {
	ctx.Data["repo_type"] = ctx.FormString("repo_type")
}

// finishCreateRepoType makes a just created repo a CI repo when that type was picked. The repo exists either way,
// so a failure only warns, and the setting can still be turned on in Settings > Pipelines.
func finishCreateRepoType(ctx *context.Context, repo *repo_model.Repository) {
	if ctx.FormString("repo_type") != "pipeline" {
		return
	}
	if err := anorak_service.SetPipelineRepo(ctx, repo, true); err != nil {
		log.Error("SetPipelineRepo(%s): %v", repo.FullName(), err)
		ctx.Flash.Warning(ctx.Tr("repo.pipelines_repo_type_failed"))
	}
}
