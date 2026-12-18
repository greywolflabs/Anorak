// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/require"
)

// linkedPipelineRepo makes <code>-ci beside code, a pipeline repository as private as code where only admins put
// changes live, as a converted store starts, and links it to code as doer, an admin of both.
func linkedPipelineRepo(t *testing.T, doer *user_model.User, code *repo_model.Repository) *repo_model.Repository {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, code.LoadOwner(ctx))
	ci, err := repo_service.CreateRepository(ctx, doer, code.Owner, repo_service.CreateRepoOptions{
		Name: code.Name + "-ci", Readme: "Default", AutoInit: true, IsPrivate: code.IsPrivate, DefaultBranch: code.DefaultBranch,
		TrustModel: repo_model.DefaultTrustModel,
	})
	require.NoError(t, err)
	require.NoError(t, anorak_service.SetPipelineRepo(ctx, ci, true))
	adminsPutLive(t, ci, true)
	require.NoError(t, anorak_service.LinkCIRepo(ctx, doer, code, ci))
	return ci
}

// legacyPipelineStore makes <code>-ci as an older version made code's hidden pipeline store: only Code and Pull
// requests, no rows of its own, created for code and linked to it by nobody, for the upgrade to convert.
func legacyPipelineStore(t *testing.T, doer *user_model.User, code *repo_model.Repository) *repo_model.Repository {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, code.LoadOwner(ctx))
	store, err := repo_service.CreateRepository(ctx, doer, code.Owner, repo_service.CreateRepoOptions{
		Name: code.Name + "-ci", Readme: "Default", AutoInit: true, IsPrivate: code.IsPrivate, DefaultBranch: code.DefaultBranch,
		TrustModel: repo_model.DefaultTrustModel, AnorakStore: true,
	})
	require.NoError(t, err)
	require.NoError(t, store.LoadUnits(ctx))
	var off []unit_model.Type
	for _, u := range store.Units {
		if u.Type != unit_model.TypeCode && u.Type != unit_model.TypePullRequests {
			off = append(off, u.Type)
		}
	}
	require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, store, nil, off))
	require.NoError(t, anorak_model.MarkPipelineRepoFor(ctx, store, code.ID))
	_, err = anorak_model.AddCILink(ctx, code.ID, store.ID, 0)
	require.NoError(t, err)
	store, err = repo_model.GetRepositoryByID(ctx, store.ID)
	require.NoError(t, err)
	require.NoError(t, store.LoadOwner(ctx))
	return store
}

// adminsPutLive sets ci's "Who can put changes live" to admins only, or to everyone who writes there.
func adminsPutLive(t *testing.T, ci *repo_model.Repository, on bool) {
	t.Helper()
	_, err := anorak_model.SetAdminsPutLive(t.Context(), ci.ID, on)
	require.NoError(t, err)
}
