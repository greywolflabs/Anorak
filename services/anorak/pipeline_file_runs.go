// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
)

// maxPipelineCodeRepos bounds the readable code repos a CI repo's pages show, ordered by ID.
var maxPipelineCodeRepos = 500

// PipelineFileTrigger is a trigger, in a code repo the viewer can read, that runs one pipeline file.
type PipelineFileTrigger struct {
	Repo    *repo_model.Repository
	Trigger *anorak_model.Trigger
	Events  []*EventType
	CanRun  bool // the viewer may run it by hand from its Run form
}

// PipelineFileRuns is what a CI repo's Pipelines tab shows of one file's runs: only from code repos the viewer can read.
type PipelineFileRuns struct {
	Triggers      []*PipelineFileTrigger
	OtherTriggers []*PipelineFileTrigger // on a code repo's tab, other repos' triggers: only a rename or delete warns of them
	LastRun       *anorak_model.Run
	LastRunRepo   *repo_model.Repository
	ReadActions   bool   // the viewer can read Actions in LastRunRepo, so the run's job details may show
	Dot           string // the last run as the file list's dot: ok, run, wait (for approval), fail, or empty for none
}

// ListPipelineFileRuns returns, for each of files, its triggers and its last run that the viewer may see.
// A code repo counts when it has a trigger running one of the files or a run that ran one, so history outlives triggers.
// With codeRepo, as its own Pipelines tab shows them, only codeRepo's triggers and runs count.
func ListPipelineFileRuns(ctx context.Context, doer *user_model.User, ciRepo, codeRepo *repo_model.Repository, files []string) (map[string]*PipelineFileRuns, error) {
	out := make(map[string]*PipelineFileRuns, len(files))
	for _, f := range files {
		out[f] = &PipelineFileRuns{}
	}
	triggers, err := anorak_model.TriggersOfCIRepo(ctx, ciRepo.ID)
	if err != nil {
		return nil, err
	}
	triggers = slices.DeleteFunc(triggers, func(t *anorak_model.Trigger) bool { return out[t.PipelineFile()] == nil })
	runRepoIDs, err := anorak_model.RepoIDsWithPipelineRuns(ctx, ciRepo.ID, files)
	if err != nil {
		return nil, err
	}
	candidates := runRepoIDs
	for _, t := range triggers {
		candidates = append(candidates, t.RepoID)
	}
	repos, perms, visible, err := readableCodeRepos(ctx, doer, candidates)
	if err != nil {
		return nil, err
	}

	canRun := doer != nil
	for _, t := range triggers {
		repo, ok := repos[t.RepoID]
		if !ok {
			continue
		}
		ft := &PipelineFileTrigger{Repo: repo, Trigger: t, CanRun: canRun && !repo.IsArchived && CanRunTrigger(perms[t.RepoID], t)}
		for _, ev := range t.Events {
			if et := GetEventType(ev.Type); et != nil && !slices.Contains(ft.Events, et) {
				ft.Events = append(ft.Events, et)
			}
		}
		fr := out[t.PipelineFile()]
		if codeRepo != nil && t.RepoID != codeRepo.ID {
			fr.OtherTriggers = append(fr.OtherTriggers, ft)
		} else {
			fr.Triggers = append(fr.Triggers, ft)
		}
	}

	if codeRepo != nil {
		visible = slices.DeleteFunc(visible, func(id int64) bool { return id != codeRepo.ID })
	}
	last, err := anorak_model.LastPipelineRuns(ctx, ciRepo.ID, files, visible)
	if err != nil {
		return nil, err
	}
	var asked []*anorak_model.Run // only a run that asked for approval can be waiting, so the Actions runs are read for those alone
	for f, r := range last {
		fr := out[f]
		fr.LastRun, fr.LastRunRepo = r, repos[r.RepoID]
		perm := perms[r.RepoID]
		fr.ReadActions = perm.CanRead(unit.TypeActions)
		switch r.Status {
		case anorak_model.RunSuccess:
			fr.Dot = "ok"
		case anorak_model.RunFailure, anorak_model.RunCancelled:
			fr.Dot = "fail"
		default:
			fr.Dot = "run"
			if r.NeedApproval {
				asked = append(asked, r)
			}
		}
	}
	waiting, err := runsAwaitingApproval(ctx, asked)
	if err != nil {
		return nil, err
	}
	for _, r := range asked {
		if waiting[r.ID] {
			out[r.PipelinePath].Dot = "wait"
		}
	}
	return out, nil
}

// readableCodeRepos loads the first maxPipelineCodeRepos of ids, by ID, whose code doer can read, with doer's permission
// there; visible keeps their order. The cap counts readable repos only, so unreadable ones never push a readable one
// out, and nothing says how many were left out: that isn't the viewer's to know.
func readableCodeRepos(ctx context.Context, doer *user_model.User, ids []int64) (repos map[int64]*repo_model.Repository, perms map[int64]access_model.Permission, visible []int64, err error) {
	slices.Sort(ids)
	ids = slices.Compact(ids)
	repos, perms = map[int64]*repo_model.Repository{}, map[int64]access_model.Permission{}
	for _, id := range ids {
		if len(visible) == maxPipelineCodeRepos {
			break
		}
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, nil, nil, err
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil {
			return nil, nil, nil, err
		}
		if !perm.CanRead(unit.TypeCode) {
			continue
		}
		repos[id], perms[id] = repo, perm
		visible = append(visible, id)
	}
	return repos, perms, visible, nil
}

// runsAwaitingApproval reads, in two queries, which of the runs' first Actions runs wait for approval.
func runsAwaitingApproval(ctx context.Context, runs []*anorak_model.Run) (map[int64]bool, error) {
	waiting := map[int64]bool{}
	if len(runs) == 0 {
		return waiting, nil
	}
	ids := make([]int64, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	files, err := anorak_model.ListFirstStageRunFiles(ctx, ids)
	if err != nil {
		return nil, err
	}
	actionRunIDs := make([]int64, 0, len(files))
	runOf := map[int64]int64{}
	for _, f := range files {
		actionRunIDs = append(actionRunIDs, f.ActionRunID)
		runOf[f.ActionRunID] = f.RunID
	}
	actionRuns, err := actions_model.GetRunsByIDs(ctx, actionRunIDs)
	if err != nil {
		return nil, err
	}
	for _, ar := range actionRuns {
		if ar.IsAwaitingApproval() {
			waiting[runOf[ar.ID]] = true
		}
	}
	return waiting, nil
}
