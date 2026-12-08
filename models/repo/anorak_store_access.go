// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/anorak/ownstore"
	"gitea.dev/modules/util"
)

// StoreCodeRepoOr is the code repo whose own pipeline store repo is, whose people and teams count for it, else repo.
func StoreCodeRepoOr(ctx context.Context, repo *Repository) (*Repository, error) {
	codeID, err := ownstore.CodeRepoID(ctx, repo.ID)
	if err != nil || codeID == 0 {
		return repo, err
	}
	return GetRepositoryByID(ctx, codeID)
}

// ErrAccessFollowsCode refuses giving people or teams access to a code repo's own pipeline store, whose access follows
// the code repo.
type ErrAccessFollowsCode struct {
	Store, Code string // full names
}

func (e ErrAccessFollowsCode) Error() string {
	return "access to " + e.Store + " follows " + e.Code + ": give access there"
}

func (e ErrAccessFollowsCode) Unwrap() error {
	return util.ErrInvalidArgument
}

// CheckAccessNotFollowed refuses repo when it is a store, whose own collaborators and teams count for nothing.
func CheckAccessNotFollowed(ctx context.Context, repo *Repository) error {
	code, err := StoreCodeRepoOr(ctx, repo)
	if err != nil || code == repo {
		return err
	}
	return ErrAccessFollowsCode{Store: repo.FullName(), Code: code.FullName()}
}
