// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"
)

// ownStoreNormalizeKey marks the one-time pick of each repository's own store among the pipeline repos made for it.
const ownStoreNormalizeKey = "anorak_own_store_normalize"

// NormalizeOwnStores leaves every repository at most one own store, once, and links each store kept to its repository.
func NormalizeOwnStores(ctx context.Context) error {
	release, err := globallock.Lock(ctx, ownStoreNormalizeKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, ownStoreNormalizeKey); err != nil || done != "" {
		return err
	}
	kept, err := anorak_model.NormalizeOwnStores(ctx)
	if err != nil {
		return err
	}
	for codeID, storeID := range kept {
		if _, err := anorak_model.AddCILink(ctx, codeID, storeID, 0); err != nil {
			return err
		}
	}
	return system_model.SaveAppStateContent(ctx, ownStoreNormalizeKey, "done")
}

// ErrNoStoreRights is a person who can't change a repository's code setting off its store.
var ErrNoStoreRights = util.NewPermissionDeniedErrorf("only people who can change the repository's code start its pipelines")

// storeReadme is the README a repository's own store starts with.
func storeReadme(store, code string) string {
	return "# " + store + "\n\n" +
		"This is the pipeline store of " + code + ": it keeps that repository's pipelines in git, with their history. Build " +
		"and change them in " + code + "'s Pipelines tab.\n\n" +
		"## Folders\n\n" +
		"- Pipeline files go in any folder, like `team-a/build.yaml` or `go/test.yaml`, or at the top. They are Gitea " +
		"Actions workflows, and they may hold agent nodes.\n" +
		"- `nodes/` is kept for your own nodes.\n" +
		"- `runners/` is kept for runner templates.\n" +
		"- `mcp/` lists the MCP servers tool nodes call.\n"
}

// isFreeRepoName reports whether owner has no repository, nor a directory, by name, and name is usable.
func isFreeRepoName(ctx context.Context, owner *user_model.User, name string) (bool, error) {
	if repo_model.IsUsableRepoName(name) != nil {
		return false, nil
	}
	taken, err := repo_model.IsRepositoryModelExist(ctx, owner, name)
	if err == nil && !taken {
		taken, err = git.IsRepositoryExist(ctx, gitrepo.CodeRepoByName(owner.Name, name))
	}
	return !taken, err
}

// freeStoreNameAt is the first of <name>-ci, <name>-ci-2, … that is free at every owner.
func freeStoreNameAt(ctx context.Context, name string, owners ...*user_model.User) (string, error) {
next:
	for i := 1; i <= 100; i++ {
		candidate := name + "-ci"
		if i > 1 {
			candidate += "-" + strconv.Itoa(i)
		}
		for _, owner := range owners {
			if free, err := isFreeRepoName(ctx, owner, candidate); err != nil {
				return "", err
			} else if !free {
				continue next
			}
		}
		return candidate, nil
	}
	return "", fmt.Errorf("no free name for the pipeline store of %s", name)
}

// EnsureOwnStore is code's own pipeline store, made when it has none: same owner and visibility, named <name>-ci, only
// Code and Pull requests on, linked, and outside every limit. Anyone who can change code's code sets it off; its access
// follows code's (access_model.GetIndividualUserRepoPermission). created says whether this call made it.
func EnsureOwnStore(ctx context.Context, doer *user_model.User, code *repo_model.Repository) (store *repo_model.Repository, created bool, err error) {
	return EnsureOwnStoreNamed(ctx, doer, code, "")
}

// ErrStoreNameTaken is a store name handed out earlier that another repository took before the store was made.
var ErrStoreNameTaken = util.NewAlreadyExistErrorf("the pipeline store's name was taken meanwhile")

// EnsureOwnStoreNamed is EnsureOwnStore making the store under name when it has none, as an agent's turn was told it,
// so its git token reaches it; a name taken meanwhile is ErrStoreNameTaken. "" picks the first free one.
func EnsureOwnStoreNamed(ctx context.Context, doer *user_model.User, code *repo_model.Repository, name string) (store *repo_model.Repository, created bool, err error) {
	if code.IsArchived {
		return nil, false, util.NewPermissionDeniedErrorf("%s is archived", code.FullName())
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, code.ID); err != nil || isCI {
		return nil, false, errors.Join(err, util.NewInvalidArgumentErrorf("%s is a pipeline repository", code.FullName()))
	}
	codePerm, err := access_model.GetDoerRepoPermission(ctx, code, doer)
	if err != nil {
		return nil, false, err
	}
	if !codePerm.CanWrite(unit_model.TypeCode) {
		return nil, false, ErrNoStoreRights
	}
	err = globallock.LockAndDo(ctx, fmt.Sprintf("anorak_own_store_%d", code.ID), func(ctx context.Context) error {
		if store, err = anorak_model.OwnStoreOf(ctx, code.ID); err != nil || store != nil {
			return err
		}
		store, err = createOwnStore(ctx, doer, codePerm, code, name)
		created = err == nil
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if err := addCILink(ctx, doer, code, store); err != nil { // the own store always counts as linked
		return nil, false, err
	}
	return store, created, nil
}

// createOwnStore makes the store, and removes it again when a step after the repository fails, so a retry starts over
// rather than leaving a second repository behind.
func createOwnStore(ctx context.Context, doer *user_model.User, codePerm access_model.Permission, code *repo_model.Repository, name string) (*repo_model.Repository, error) {
	if err := code.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if name == "" {
		var err error
		if name, err = freeStoreNameAt(ctx, code.Name, code.Owner); err != nil {
			return nil, err
		}
	} else if free, err := isFreeRepoName(ctx, code.Owner, name); err != nil {
		return nil, err
	} else if !free {
		return nil, ErrStoreNameTaken
	}
	store, err := repo_service.CreateRepository(ctx, doer, code.Owner, repo_service.CreateRepoOptions{
		Name:          name,
		Description:   "Pipeline store of " + code.FullName(),
		Readme:        "Default",
		AutoInit:      true,
		IsPrivate:     code.IsPrivate,
		DefaultBranch: code.DefaultBranch,
		TrustModel:    repo_model.DefaultTrustModel,
		AnorakStore:   true,
	})
	if err != nil {
		return nil, err
	}
	added, err := giveStoreAccess(ctx, doer, codePerm, store) // first, as the README's push checks it
	if err == nil {
		err = setUpOwnStore(ctx, doer, code, store)
	}
	if err == nil && added { // marked a store, its access follows the code repo now
		err = repo_service.DeleteCollaboration(ctx, store, doer)
	}
	if err != nil {
		if errDel := repo_service.DeleteRepositoryDirectly(ctx, store.ID); errDel != nil {
			log.Error("remove the half-made pipeline store %s: %v", store.FullName(), errDel)
		}
		return nil, fmt.Errorf("set up the pipeline store %s: %w", store.FullName(), err)
	}
	return store, nil
}

func setUpOwnStore(ctx context.Context, doer *user_model.User, code, store *repo_model.Repository) error {
	if _, err := files_service.ChangeRepoFiles(ctx, store, doer, &files_service.ChangeRepoFilesOptions{
		OldBranch: store.DefaultBranch,
		Message:   "Explain the pipeline store",
		Files:     []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", ContentReader: strings.NewReader(storeReadme(store.Name, code.FullName()))}},
	}); err != nil {
		return err
	}
	if err := store.LoadUnits(ctx); err != nil {
		return err
	}
	var off []unit_model.Type
	for _, u := range store.Units {
		if u.Type != unit_model.TypeCode && u.Type != unit_model.TypePullRequests {
			off = append(off, u.Type)
		}
	}
	if err := repo_service.UpdateRepositoryUnits(ctx, store, nil, off); err != nil {
		return err
	}
	return setPipelineRepo(ctx, store, true, code.ID)
}

// giveStoreAccess makes doer a collaborator on the new repo with the access they have on code, write or admin, when it
// gives them less, until it is marked a store; added says whether it did.
func giveStoreAccess(ctx context.Context, doer *user_model.User, codePerm access_model.Permission, store *repo_model.Repository) (bool, error) {
	want := perm.AccessModeWrite
	if codePerm.IsAdmin() {
		want = perm.AccessModeAdmin
	}
	storePerm, err := access_model.GetDoerRepoPermission(ctx, store, doer)
	if err != nil || storePerm.AccessMode >= want {
		return false, err
	}
	return true, repo_service.AddOrUpdateCollaborator(ctx, store, doer, want)
}

// storeFollowsRename gives code's store the new name <name>-ci when it still has the one it was given and that is free.
func storeFollowsRename(ctx context.Context, doer *user_model.User, code *repo_model.Repository, oldName string) error {
	store, err := anorak_model.OwnStoreOf(ctx, code.ID)
	if err != nil || store == nil || !strings.EqualFold(store.Name, oldName+"-ci") {
		return err
	}
	name := code.Name + "-ci"
	if strings.EqualFold(store.Name, name) {
		return nil
	}
	if err := code.LoadOwner(ctx); err != nil {
		return err
	}
	if free, err := isFreeRepoName(ctx, code.Owner, name); err != nil || !free {
		return err
	}
	return repo_service.ChangeRepositoryName(ctx, doer, store, name)
}

// storeFollowsTransfer moves a transferred repo's store to its new owner, under a free name there, and keeps it linked.
// A store transferred on its own stops being one.
func storeFollowsTransfer(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	codeID, err := anorak_model.CreatedFor(ctx, repo.ID)
	if err != nil {
		return err
	}
	if codeID != 0 {
		code, err := repo_model.GetRepositoryByID(ctx, codeID)
		if err != nil && !repo_model.IsErrRepoNotExist(err) {
			return err
		}
		if code == nil || code.OwnerID != repo.OwnerID {
			return anorak_model.ClearStore(ctx, repo.ID)
		}
		return nil
	}
	store, err := anorak_model.StoreLeftBehind(ctx, repo.ID)
	if err != nil || store == nil {
		return err
	}
	if store.OwnerID != repo.OwnerID {
		if err := repo.LoadOwner(ctx); err != nil {
			return err
		}
		if err := store.LoadOwner(ctx); err != nil {
			return err
		}
		if free, err := isFreeRepoName(ctx, repo.Owner, store.Name); err != nil {
			return err
		} else if !free {
			name, err := freeStoreNameAt(ctx, repo.Name, repo.Owner, store.Owner)
			if err != nil {
				return err
			}
			if err := repo_service.ChangeRepositoryName(ctx, doer, store, name); err != nil {
				return err
			}
		}
		if err := repo_service.TransferOwnershipDirectly(ctx, doer, repo.Owner, store); err != nil {
			return err
		}
	}
	_, err = anorak_model.AddCILink(ctx, repo.ID, store.ID, doer.ID) // a transfer drops every link
	return err
}

// OwnStoreName is the full name of code's own store, or the one it gets when it is made now.
func OwnStoreName(ctx context.Context, code *repo_model.Repository) (string, error) {
	store, err := anorak_model.OwnStoreOf(ctx, code.ID)
	if err != nil {
		return "", err
	} else if store != nil {
		return store.FullName(), nil
	}
	if err := code.LoadOwner(ctx); err != nil {
		return "", err
	}
	name, err := freeStoreNameAt(ctx, code.Name, code.Owner)
	return code.OwnerName + "/" + name, err
}
