// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package v1

import (
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/repo"
)

// repoSettingsRoutes are the repository settings pages Gitea has no API for
//, for repository admins as the pages are.
func repoSettingsRoutes(m *web.Router) {
	m.Group("", func() {
		m.Combo("/public_access").Get(repo.GetRepoPublicAccess).Put(repo.SetRepoPublicAccess)
		m.Combo("/actions/permissions").Get(repo.GetRepoActionsPermissions).Patch(repo.EditRepoActionsPermissions)
		m.Get("/actions/collaborative_owners", repo.ListRepoCollaborativeOwners)
		m.Combo("/actions/collaborative_owners/{collaborator}").Put(repo.AddRepoCollaborativeOwner).Delete(repo.RemoveRepoCollaborativeOwner)
		m.Get("/lfs/objects", repo.ListRepoLFSObjects)
		m.Delete("/lfs/objects/{oid}", repo.DeleteRepoLFSObject)
	}, reqToken(), reqAdmin())
}
