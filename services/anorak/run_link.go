// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/util"
)

// CanControlRun reports whether perm may re-run or cancel run: a code writer, or for a debug run a repo admin, as for
// starting one. A draft run is a code writer's to cancel; it is never re-run (RerunRun).
func CanControlRun(perm access_model.Permission, repo *repo_model.Repository, run *anorak_model.Run) bool {
	return perm.CanWrite(unit.TypeCode) && (!run.Debug || run.Draft || perm.IsAdmin()) && !repo.IsArchived
}

// RunOfActionRun is the trigger run an Actions run belongs to, false for any other Actions run. A re-run shares the
// earlier stages' Actions runs, so it is the newest run that uses it.
func RunOfActionRun(ctx context.Context, actionRun *actions_model.ActionRun) (*anorak_model.Run, bool, error) {
	f, err := anorak_model.GetLatestRunFileByActionRun(ctx, actionRun.ID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	run, err := anorak_model.GetRunByRepo(ctx, actionRun.RepoID, f.RunID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return run, true, nil
}

// RunActionLink is the Actions run page that shows run, false when it has no Actions run left.
func RunActionLink(ctx context.Context, repo *repo_model.Repository, run *anorak_model.Run) (string, bool, error) {
	links, err := RunActionLinks(ctx, repo, []int64{run.ID})
	link, ok := links[run.ID]
	return link, ok, err
}

// RunActionLinks maps each of repo's runs to the Actions run page that shows it, leaving out runs with no Actions run left.
func RunActionLinks(ctx context.Context, repo *repo_model.Repository, runIDs []int64) (map[int64]string, error) {
	deciding, err := DecidingActionRuns(ctx, repo, runIDs)
	if err != nil {
		return nil, err
	}
	links := make(map[int64]string, len(deciding))
	for id, ar := range deciding {
		links[id] = fmt.Sprintf("%s/actions/runs/%d", repo.Link(), ar.ID)
	}
	return links, nil
}

// DecidingActionRuns maps each of repo's runs to the Actions run that decides its result (ID and status only), leaving
// out runs with no Actions run left.
func DecidingActionRuns(ctx context.Context, repo *repo_model.Repository, runIDs []int64) (map[int64]*actions_model.ActionRun, error) {
	files, actionRuns, err := runFileActionRuns(ctx, repo, runIDs)
	if err != nil {
		return nil, err
	}
	byRun := make(map[int64][]*actions_model.ActionRun, len(runIDs))
	for _, f := range files {
		byRun[f.RunID] = append(byRun[f.RunID], actionRuns[f.ActionRunID]) // nil for a deleted Actions run
	}
	deciding := make(map[int64]*actions_model.ActionRun, len(byRun))
	for id, ars := range byRun {
		if ar := decidingActionRun(ars); ar != nil {
			deciding[id] = ar
		}
	}
	return deciding, nil
}

// runFileActionRuns loads the files of runIDs in the order they started, and their Actions runs that still exist in repo.
func runFileActionRuns(ctx context.Context, repo *repo_model.Repository, runIDs []int64) ([]*anorak_model.RunFile, map[int64]*actions_model.ActionRun, error) {
	files := make([]*anorak_model.RunFile, 0, len(runIDs))
	actionRuns := map[int64]*actions_model.ActionRun{}
	if len(runIDs) == 0 {
		return files, actionRuns, nil
	}
	if err := db.GetEngine(ctx).In("run_id", runIDs).Asc("stage", "id").Find(&files); err != nil {
		return nil, nil, err
	}
	actionRunIDs := make([]int64, 0, len(files))
	for _, f := range files {
		actionRunIDs = append(actionRunIDs, f.ActionRunID)
	}
	if len(actionRunIDs) > 0 {
		if err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).In("id", actionRunIDs).Cols("id", "status").Find(&actionRuns); err != nil {
			return nil, nil, err
		}
	}
	return files, actionRuns, nil
}

// decidingActionRun is the Actions run that decides a run's result, from its Actions runs in the order they started:
// the first failed or cancelled one, else the first one still going, else the last one.
func decidingActionRun(actionRuns []*actions_model.ActionRun) *actions_model.ActionRun {
	var going, last *actions_model.ActionRun
	for _, ar := range actionRuns {
		switch {
		case ar == nil:
			continue
		case ar.Status.IsFailure() || ar.Status.IsCancelled():
			return ar
		case going == nil && !ar.Status.IsDone():
			going = ar
		}
		last = ar
	}
	if going != nil {
		return going
	}
	return last
}
