// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/storage"
)

// AgentSaveFetchDeadline bounds how long one fetch of saved work may take to send.
var AgentSaveFetchDeadline = time.Hour

// leaseSaveViewer is whose saved work an attempt reads: its turn's credential owner, with their permission now, while
// the attempt holds its lease as every lease call checks. The viewer is never the host's, nor one the host names.
func leaseSaveViewer(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*repo_model.Repository, *user_model.User, access_model.Permission, error) {
	var none access_model.Permission
	repo, _, turn, err := leaseCurrentTurn(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, none, err
	}
	owner, err := user_model.GetUserByID(ctx, turn.Identity.CredentialOwnerID)
	if user_model.IsErrUserNotExist(err) {
		return nil, nil, none, errFenced
	}
	if err != nil {
		return nil, nil, none, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, owner)
	if err != nil {
		return nil, nil, none, err
	}
	return repo, owner, perm, nil
}

// leaseCurrentTurn is the repo, task and turn of one of the runner's attempts that holds its lease at gen and runs its
// task's current turn.
func leaseCurrentTurn(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*repo_model.Repository, *anorak_model.AgentTask, *anorak_model.AgentTurn, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, nil, nil, err
	}
	task, err := catchUpTaskOf(ctx, repo, index)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := checkLease(ctx, task, runner.ID, attemptID, gen); err != nil {
		return nil, nil, nil, err
	}
	if attempt.TurnID != task.TurnID {
		return nil, nil, nil, errFenced
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil || !has {
		return nil, nil, nil, cmp.Or[error](err, errFenced)
	}
	return repo, task, turn, nil
}

func toSavedWork(s *anorak_model.AgentSave) agent.SavedWork {
	w := agent.SavedWork{
		ID: s.ID, Person: s.UserID, Kind: s.Kind, Reason: s.Reason, Tasks: s.Tasks, Size: s.Size, Checksum: s.Checksum, Saved: int64(s.CompletedUnix),
	}
	if w.Tasks == nil {
		w.Tasks = []int64{}
	}
	if s.Manifest != nil {
		w.Branch, w.Head = s.Manifest.Branch, s.Manifest.Head
	}
	return w
}

// AgentLeaseSavedWork lists a page of the repo's saved work of an attempt's credential owner, their own only, also for
// an admin: what an agent's tools answer goes into the task's conversation, which every reader of the code reads.
func AgentLeaseSavedWork(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, before int64, limit int) (*agent.SavedWorkPage, error) {
	repo, owner, perm, err := leaseSaveViewer(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	saves, next, err := listAgentSaves(ctx, repo.ID, owner.ID, false, perm.CanRead(unit_model.TypeCode), before, limit)
	if err != nil {
		return nil, err
	}
	page := &agent.SavedWorkPage{Saves: make([]agent.SavedWork, 0, len(saves)), Next: next}
	for _, s := range saves {
		page.Saves = append(page.Saves, toSavedWork(s))
	}
	return page, nil
}

// OpenAgentLeaseSavedWork opens one of an attempt's credential owner's own saved work, as AgentLeaseSavedWork lists them,
// with its bundle to stream and a check, made again before the stream ends, that the attempt still may.
func OpenAgentLeaseSavedWork(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64) (*agent.SavedWorkMetadata, storage.Object, func(context.Context) error, error) {
	visible := func(ctx context.Context) (*anorak_model.AgentSave, error) {
		repo, owner, perm, err := leaseSaveViewer(ctx, runner, attemptID, gen)
		if err != nil {
			return nil, err
		}
		save, err := GetVisibleAgentSave(ctx, owner, perm, repo, id)
		if err == nil && save.UserID != owner.ID {
			return nil, errSaveNotFound
		}
		return save, err
	}
	save, err := visible(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	bundle, err := OpenAgentSaveBundle(save)
	if err != nil {
		return nil, nil, nil, err
	}
	still := func(ctx context.Context) error {
		_, err := visible(ctx)
		return err
	}
	return &agent.SavedWorkMetadata{SavedWork: toSavedWork(save), Manifest: save.Manifest}, bundle, still, nil
}
