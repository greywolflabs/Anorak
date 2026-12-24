// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package shared

import (
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// ToRepo is convert.ToRepo with what depends on who asks: who can see a project's chats.
func ToRepo(ctx *context.APIContext, repo *repo_model.Repository, permission access_model.Permission) *api.Repository {
	out := convert.ToRepo(ctx, repo, permission)
	if out == nil || out.ProjectName == "" {
		return out
	}
	seen, err := anorak_model.ReposSeenBy(ctx, ctx.Doer, repo)
	if err != nil {
		log.Error("ReposSeenBy(%s): %v", repo.FullName(), err)
		return out
	}
	out.SeenBy = seen[repo.ID]
	return out
}
