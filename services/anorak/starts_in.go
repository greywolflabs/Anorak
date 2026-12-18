// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
)

// StartsInRepo is a code repository a pipeline file of a linked pipeline repository starts in, as its Starts in card
// shows it.
type StartsInRepo struct {
	Repo    *repo_model.Repository
	Row     *anorak_model.Trigger // nil until the file has a row there
	CanEdit bool                  // the viewer may switch the row and resolve what keeps it from being made
	Blocked *anorak_model.Trigger // a single-pipeline use of the same file there, which keeps the row from being made
	Taken   string                // the trigger that posts the file's status name there, which keeps the row from being made
	Error   string                // why the last sync there failed
}

// StartsIn lists the code repositories linking store that doer can read, each with the row of the store's file there
// and, without one, why: a use of the file, or its status name taken. name is the file's status name.
func StartsIn(ctx context.Context, doer *user_model.User, store *repo_model.Repository, file, name string) ([]*StartsInRepo, error) {
	links, err := anorak_model.ListCILinkRepos(ctx, store.ID)
	if err != nil {
		return nil, err
	}
	var out []*StartsInRepo
	for _, code := range links {
		perm, err := access_model.GetDoerRepoPermission(ctx, code, doer)
		if err != nil {
			return nil, err
		}
		if !perm.CanRead(unit_model.TypeCode) {
			continue
		}
		in := &StartsInRepo{Repo: code, CanEdit: CanEditTriggers(perm, code)}
		triggers, err := anorak_model.ListTriggers(ctx, code.ID)
		if err != nil {
			return nil, err
		}
		for _, t := range triggers {
			switch {
			case t.IsFileOwned() && t.CIRepoID == store.ID && t.File == file:
				in.Row = t
			case blocksFile(t, store) == file:
				in.Blocked = t
			}
		}
		if in.Row == nil && in.Blocked == nil {
			if i := slices.IndexFunc(triggers, func(t *anorak_model.Trigger) bool { return t.Name == name }); i >= 0 {
				in.Taken = triggers[i].Name
				if triggers[i].IsFileOwned() {
					in.Taken = fileStem(triggers[i].File)
				}
			}
		}
		if in.Blocked != nil && in.Row != nil {
			in.Blocked = nil
		}
		state, err := anorak_model.GetLinkSync(ctx, store.ID, code.ID)
		if err != nil {
			return nil, err
		}
		if state.Error != errWaitsForPerson {
			in.Error = state.Error
		}
		out = append(out, in)
	}
	return out, nil
}

// SwitchUseToLinked stops code's single-pipeline use id, which kept its linked pipeline repository's file from getting
// its own row there, and makes that row: the file then starts here as its Starts on says. Its runs stay.
func SwitchUseToLinked(ctx context.Context, doer *user_model.User, perm access_model.Permission, code *repo_model.Repository, id int64) error {
	if !CanEditTriggers(perm, code) {
		return util.ErrPermissionDenied
	}
	t, err := anorak_model.GetTrigger(ctx, code.ID, id)
	if err != nil {
		return err
	}
	ci, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if err != nil {
		return err
	}
	if blocksFile(t, ci) == "" {
		return util.NewInvalidArgumentErrorf("%s doesn't run one pipeline of %s as it is in production", t.Name, ci.FullName())
	}
	if err := withLinkLocks(ctx, code.ID, ci.ID, func() error { // an unlink can't land between the check and the delete
		if linked, err := anorak_model.IsCILinked(ctx, code.ID, ci.ID); err != nil {
			return err
		} else if !linked {
			return util.NewInvalidArgumentErrorf("%s isn't linked to %s", ci.FullName(), code.FullName())
		}
		return deleteTrigger(ctx, code, TriggerChangeBy{Doer: doer}, t.ID, optional.Some(t.Version))
	}); err != nil {
		return err
	}
	if err := SyncStartRules(ctx, ci, TriggerChangeBy{Doer: doer}, false); err != nil && !errors.Is(err, util.ErrNotExist) {
		return err
	}
	return nil
}
