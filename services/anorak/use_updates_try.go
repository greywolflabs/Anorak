// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
)

// UpdateTryOptions are Try it first's: the code ref (refs/heads/x, refs/tags/x or refs/pull/N/head), settings over the
// use's, and the offered commit the dialog showed, which must still be production's newest.
type UpdateTryOptions struct {
	Ref    git.RefName
	Params map[string]any
	To     string
}

// StartUpdateTry runs a pinned use's offered version once on a ref of its code repo, as doer: a run of the use that
// posts no status, isn't its last run, starts no chained runs, never cancels or is cancelled by real runs, and leaves
// the use's version as it is. It replaces doer's running try of the use. Who: someone who may change the use (a repo
// admin) and may run its Actions, reading the pipeline repo. Errors are util.ErrNotExist, a TryError, or
// pipeline.FieldErrors on ref and params.*.
func StartUpdateTry(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, t *anorak_model.Trigger, opts UpdateTryOptions) (*anorak_model.Run, error) {
	if !CanEditTriggers(perm, repo) || t.IsFileOwned() {
		return nil, util.ErrNotExist
	}
	if err := tryAccess(ctx, doer, repo); err != nil {
		return nil, err
	}
	ciRepo, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	if ok, err := canReadCode(ctx, ciRepo, doer); err != nil {
		return nil, err
	} else if !ok {
		return nil, util.ErrNotExist
	}
	if ok, reason, err := CanUsePipelineRepo(ctx, repo, ciRepo); err != nil {
		return nil, err
	} else if !ok {
		return nil, &TryError{Message: (&UseOffError{Reason: reason}).Error(), Forbidden: true}
	}
	u, err := PendingUseUpdate(ctx, ciRepo, t)
	if err != nil {
		return nil, err
	}
	if !u.Pending() {
		return nil, &TryError{Message: "there's no newer version to try"}
	}
	if opts.To != "" && opts.To != u.To.Commit {
		return nil, &TryError{Message: fmt.Sprintf("version %d came out since: open the update again", u.To.Number), Moved: true}
	}

	params := maps.Clone(t.Params)
	if params == nil {
		params = map[string]any{}
	}
	maps.Copy(params, opts.Params)
	topts := TriggerOptionsOf(t)
	topts.CIRefType, topts.CIRef, topts.Params = anorak_model.CIRefVersion, u.To.Commit, params
	source, errs, err := ResolveTriggerSource(ctx, repo, topts)
	if err != nil {
		return nil, err
	} else if len(errs) > 0 {
		return nil, errs
	}
	if paramErrs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(source.Params, params)); ok {
		for i := range paramErrs {
			paramErrs[i].Field = "params." + paramErrs[i].Field
		}
		return nil, paramErrs
	}

	req := &RunRequest{
		TriggerID: t.ID, TriggerName: t.Name, Repo: repo, Doer: doer, CIRepo: ciRepo, CICommitSHA: u.To.Commit,
		Stages: source.Stages, Params: params, Debug: true, NoStatus: true, UpdateTry: true,
	}
	if err := setTryRef(ctx, doer, repo, opts.Ref, req); err != nil {
		return nil, err
	}
	req.History = TriggerChangeBy{Doer: doer}.history(t, anorak_model.TriggerHistoryRun, []anorak_model.TriggerFieldChange{
		{Field: "ref", After: req.Ref.String()}, {Field: "commit", After: req.CommitSHA}, {Field: "version", After: fmt.Sprintf("%d (try)", u.To.Number)},
	})
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_update_try:%d:%d", t.ID, doer.ID))
	if err != nil {
		return nil, err
	}
	run, err := insertRun(ctx, req)
	if err != nil {
		release()
		return nil, fmt.Errorf("%w: %w", ErrRunNotRecorded, err)
	}
	older, err := anorak_model.OlderUpdateTriesOf(ctx, run)
	if err != nil {
		log.Error("%s older update tries of run %d: %v", logPrefix, run.ID, err)
	}
	for _, o := range older {
		if err := cancelRun(ctx, o.ID, fmt.Sprintf("replaced by update try #%d", run.ID), false, false); err != nil {
			log.Error("%s cancel update try %d for run %d: %v", logPrefix, o.ID, run.ID, err)
		}
	}
	release()
	beginRun(ctx, req, run)
	return run, nil
}

// UpdateTryRefs are what Try it first can run on in a code repo: its branches (default first), tags and open pull
// requests between its own branches.
func UpdateTryRefs(ctx context.Context, repo *repo_model.Repository) (branches, tags []string, pulls []TryPull, _ error) {
	return tryRefs(ctx, repo)
}

// TryAccessOf is nil when doer may try in codeRepo (code and Actions write, Actions on), else why not as a TryError.
func TryAccessOf(ctx context.Context, doer *user_model.User, codeRepo *repo_model.Repository) error {
	return tryAccess(ctx, doer, codeRepo)
}
