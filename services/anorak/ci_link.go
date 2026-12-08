// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
)

// ReadableCIReposOf is the CI repos of ownerID whose code doer can read: those a new repo of that owner may link.
func ReadableCIReposOf(ctx context.Context, doer *user_model.User, ownerID int64) ([]*repo_model.Repository, error) {
	repos, err := anorak_model.ListPipelineReposByOwner(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	readable := repos[:0]
	for _, ci := range repos {
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil {
			return nil, err
		}
		if perm.CanRead(unit_model.TypeCode) {
			readable = append(readable, ci)
		}
	}
	return readable, nil
}

// LinkableCIRepos is the CI repos doer may link repo to: those repo may use whose code doer can read.
func LinkableCIRepos(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]*repo_model.Repository, error) {
	readable, err := ReadableCIReposOf(ctx, doer, repo.OwnerID)
	return slices.DeleteFunc(readable, func(r *repo_model.Repository) bool { return r.ID == repo.ID }), err
}

// LinkCIRepo links repo to the CI repo ci, one doer may link. Linking what is linked already changes nothing.
func LinkCIRepo(ctx context.Context, doer *user_model.User, repo, ci *repo_model.Repository) error {
	linkable, err := LinkableCIRepos(ctx, doer, repo)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(linkable, func(r *repo_model.Repository) bool { return r.ID == ci.ID }) {
		return util.NewInvalidArgumentErrorf("%s is not a pipeline repository this repository can use", ci.FullName())
	}
	return addCILink(ctx, doer, repo, ci)
}

func addCILink(ctx context.Context, doer *user_model.User, repo, ci *repo_model.Repository) error {
	added, err := anorak_model.AddCILink(ctx, repo.ID, ci.ID, doer.ID)
	if err != nil || !added {
		return err
	}
	audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkAdd, repo, "ci_repo", ci.FullName(), "ci_repo_id", ci.ID)
	return nil
}

// UnlinkCIRepo leaves the triggers that use the CI repo running. The repo's own store can't be unlinked.
func UnlinkCIRepo(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ciRepoID int64) error {
	if store, err := anorak_model.OwnStoreOf(ctx, repo.ID); err != nil {
		return err
	} else if store != nil && store.ID == ciRepoID {
		return util.NewInvalidArgumentErrorf("%s is this repository's own pipeline store, which stays linked", store.FullName())
	}
	removed, err := anorak_model.RemoveCILink(ctx, repo.ID, ciRepoID)
	if err != nil || !removed {
		return err
	}
	name := strconv.FormatInt(ciRepoID, 10)
	if ci, err := repo_model.GetRepositoryByID(ctx, ciRepoID); err == nil {
		name = ci.FullName()
	}
	audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkRemove, repo, "ci_repo", name, "ci_repo_id", ciRepoID)
	return nil
}

// leaseCILinks names a lease's linked CI repos, those the turn's account can read, which the Pipelines list already shows
// the code repo's readers by name. For a CI repo it names the code repos that link to it only where anyone who can read
// the task can see them, public repos of a public owner, since whatever the agent repeats lands in the task, and
// stops at agent.MaxCIUsedBy.
func leaseCILinks(ctx context.Context, repo *agent.LeaseRepo, accountID int64) error {
	if repo.CIRepo {
		names, err := anorak_model.ListPublicCILinkUsers(ctx, repo.ID, agent.MaxCIUsedBy)
		repo.CIUsedBy = names
		return err
	}
	_, account, err := user_model.GetPossibleUserByID(ctx, accountID)
	if err != nil {
		return err
	}
	links, err := anorak_model.ListCILinks(ctx, repo.ID)
	if err != nil {
		return err
	}
	for _, r := range links {
		perm, err := access_model.GetDoerRepoPermission(ctx, r, account)
		if err != nil {
			return err
		}
		if perm.CanRead(unit_model.TypeCode) {
			repo.CILinks = append(repo.CILinks, r.FullName())
		}
	}
	return nil
}
