// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
)

// UsedByTrigger is a trigger in another repo that runs files of a pipeline repo.
type UsedByTrigger struct {
	Repo    *repo_model.Repository
	Trigger *anorak_model.Trigger
	CanEdit bool // doer may edit it, so Open trigger goes to its form
}

// Files are the pipeline files it runs: one, or an older stage line's.
func (u *UsedByTrigger) Files() []string {
	return slices.Concat(u.Trigger.Stages...)
}

// TriggersUsingCIRepo lists the triggers that run ciRepo's files, from code repos doer can read, by repo name then trigger.
func TriggersUsingCIRepo(ctx context.Context, doer *user_model.User, ciRepo *repo_model.Repository) ([]*UsedByTrigger, error) {
	triggers, err := anorak_model.TriggersOfCIRepo(ctx, ciRepo.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(triggers))
	for _, t := range triggers {
		ids = append(ids, t.RepoID)
	}
	repos, perms, visible, err := readableCodeRepos(ctx, doer, ids)
	if err != nil {
		return nil, err
	}
	used := make([]*UsedByTrigger, 0, len(triggers))
	for _, id := range visible {
		for _, t := range triggers {
			if t.RepoID == id {
				used = append(used, &UsedByTrigger{Repo: repos[id], Trigger: t, CanEdit: doer != nil && CanEditTriggers(perms[id], repos[id])})
			}
		}
	}
	slices.SortStableFunc(used, func(a, b *UsedByTrigger) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Repo.FullName()), strings.ToLower(b.Repo.FullName())), strings.Compare(a.Trigger.Name, b.Trigger.Name))
	})
	return used, nil
}
