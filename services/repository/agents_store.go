// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"errors"
	"io/fs"
	"os"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
)

// The hidden agents store follows its code repo: a rename or
// transfer moves it and deletion removes it, and only a store the repo owns is ever moved or removed.

// renameAgentsStore moves a store and lockAgentRepo takes a repo's agent lock; tests replace them.
var (
	renameAgentsStore = git.RenameRepository
	lockAgentRepo     = func(ctx context.Context, repoID int64) (globallock.ReleaseFunc, error) {
		return globallock.Lock(ctx, anorak_model.AgentRepoLockKey(repoID))
	}
)

// lockAgentMigration waits for a migration of the repo's journals into its store, which a rename, transfer or deletion
// takes before the agent lock so it never moves or removes the store while the migration fills it; tests replace it.
var lockAgentMigration = func(ctx context.Context, repoID int64) (globallock.ReleaseFunc, error) {
	return globallock.Lock(ctx, anorak_model.AgentJournalMigrationLockKey(repoID))
}

// ownsAgentsStore reports whether the repo, whose code repo is at code, has its own store at store. Something there
// that isn't its store is never its to move or remove; a store it is bound to that is gone is logged.
func ownsAgentsStore(ctx context.Context, repoID int64, code, store gitrepo.RepositoryFacade) (bool, error) {
	has, err := journal.CheckStore(ctx, code, store, repoID)
	switch {
	case errors.Is(err, journal.ErrStoreCollision):
		return false, nil
	case errors.Is(err, journal.ErrStoreMissing):
		log.Error("The agents store of repo %d is missing", repoID)
		return false, nil
	}
	return has, err
}

// HasAgentsStore reports whether the repo has its own agents store.
func HasAgentsStore(ctx context.Context, repo *repo_model.Repository) (bool, error) {
	return ownsAgentsStore(ctx, repo.ID, repo, repo.AgentsStorageRepo())
}

// StartInAgentsStore calls start, which starts git in the store it is given, once the repo is still where repo says
// and has its own store there. It holds the owner's and the repo's agent locks until start returns, so no rename of
// either, transfer or deletion puts another store at the path before git holds it. It answers false, without calling
// start, otherwise.
func StartInAgentsStore(ctx context.Context, repo *repo_model.Repository, start func(store git.RepositoryFacade) error) (bool, error) {
	releaseOwner, err := globallock.Lock(ctx, anorak_model.AgentOwnerLockKey(repo.OwnerID))
	if err != nil {
		return false, err
	}
	defer releaseOwner()
	release, err := lockAgentRepo(ctx, repo.ID)
	if err != nil {
		return false, err
	}
	defer release()
	saved, err := repo_model.GetRepositoryByID(ctx, repo.ID)
	if repo_model.IsErrRepoNotExist(err) || err == nil && (saved.OwnerName != repo.OwnerName || saved.Name != repo.Name) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if has, err := HasAgentsStore(ctx, saved); err != nil || !has {
		return false, err
	}
	return true, start(saved.AgentsStorageRepo())
}

// agentsStoreToMove reports whether the repo has its own store at from, for a rename or transfer to move to to, which
// it refuses when a repo of the store's name or anything on disk holds the destination.
func agentsStoreToMove(ctx context.Context, repoID int64, code, from, to gitrepo.RepositoryFacade, newOwner *user_model.User, newName string) (bool, error) {
	if has, err := ownsAgentsStore(ctx, repoID, code, from); err != nil || !has {
		return false, err
	}
	taken, err := repo_model.IsRepositoryModelExist(ctx, newOwner, newName+".agents")
	if err != nil {
		return false, err
	}
	if _, statErr := os.Lstat(gitrepo.RepoLocalPath(to)); taken || !errors.Is(statErr, fs.ErrNotExist) {
		return false, repo_model.ErrRepoAlreadyExist{Uname: newOwner.Name, Name: newName}
	}
	return true, nil
}
