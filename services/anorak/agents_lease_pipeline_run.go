// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
)

var (
	errRunMoved           = agentErr(http.StatusConflict, "conflict", "the branch moved since you approved: ask again")
	errRunPipelineChanged = agentErr(http.StatusConflict, "conflict", "the pipeline changed since you approved: ask again")
	errAPIRunMoved        = agentErr(http.StatusConflict, "conflict", "a ref is no longer at the expected commit: preview the run again")
	errAPIRunChanged      = agentErr(http.StatusConflict, "conflict", "the pipeline is no longer at that version: read it again")
)

// leaseRunnablePipeline is pipeline id with the attempt's driver, who may run it by hand in this turn: a build turn,
// a pipeline with the Manual trigger, which no driver runs without, and code write access.
func leaseRunnablePipeline(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64) (*pipelineDriver, *anorak_model.Trigger, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, err
	}
	if d.mode.ReadOnly() {
		return nil, nil, agentErr(http.StatusForbidden, "refused", "this turn runs nothing: pipelines run only in build turns")
	}
	t, err := d.runnable(ctx, id)
	return d, t, err
}

// runnable is pipeline id, which the driver may run by hand with code write access: for an agent one with the Manual
// trigger, as no agent starts debug runs, admins' neither; over REST also a debug run of one without, for an admin, as
// on its page.
func (d *pipelineDriver) runnable(ctx context.Context, id int64) (*anorak_model.Trigger, error) {
	t, err := d.trigger(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case !IsManualTrigger(t) && d.task != 0:
		return nil, agentErr(http.StatusForbidden, "refused", "%s has no Manual trigger (workflow_dispatch): try your draft of it with run_pipeline's draft, or add workflow_dispatch to its on: in a pipeline change", t.Name)
	case !IsManualTrigger(t) && d.perm.CanWrite(unit_model.TypeCode) && !d.perm.IsAdmin():
		return nil, agentErr(http.StatusForbidden, "refused", "%s has no Manual trigger (workflow_dispatch): a debug run of it needs a repository admin", t.Name)
	case d.repo.IsArchived || !CanRunTrigger(d.perm, t):
		return nil, agentErr(http.StatusForbidden, "refused", "%s can't run this repository's pipelines: that needs write access to its code", d.driver.Name)
	}
	return t, nil
}

// runRef is the code ref a run starts on, with its commit: ref, a branch or tag of the repo by its full or short name,
// or when it is empty the task's branch, once something was pushed to it, or for a REST caller the default branch.
func (d *pipelineDriver) runRef(ctx context.Context, ref string) (git.RefName, string, error) {
	invalid := func(format string, args ...any) (git.RefName, string, error) {
		return "", "", agentErr(http.StatusUnprocessableEntity, "invalid", format, args...)
	}
	if ref = strings.TrimSpace(ref); ref == "" && d.task == 0 {
		ref = d.repo.DefaultBranch // as the Run form starts
	}
	if ref == "" {
		if d.branch == "" {
			return invalid("this task has no branch: pass ref")
		}
		head, err := taskBranchHead(ctx, d.repo, d.branch)
		switch {
		case err != nil:
			return "", "", err
		case head == "":
			return invalid("the task's branch %s is missing", d.branch)
		case head == d.base:
			return invalid("nothing has been pushed to %s yet: push first, or pass ref", d.branch)
		}
		return git.RefNameFromBranch(d.branch), head, nil
	}
	refs := []git.RefName{git.RefName(ref)}
	if !refs[0].IsBranch() && !refs[0].IsTag() {
		refs = []git.RefName{git.RefNameFromBranch(ref), git.RefNameFromTag(ref)} // a branch first, as the Run form lists them
	}
	for _, r := range refs {
		commit, err := codeCommit(ctx, d.repo, r)
		if err == nil {
			return r, commit.ID.String(), nil
		} else if !errors.Is(err, util.ErrNotExist) {
			return "", "", err
		}
	}
	return invalid("ref: %s is not a branch or tag of this repository", ref)
}

// runStart is what a manual run of t would run now: the code ref and its commit, and the CI ref with the params.
func (d *pipelineDriver) runStart(ctx context.Context, t *anorak_model.Trigger, ref, ciRef string) (git.RefName, string, *ManualDefaults, error) {
	codeRef, sha, err := d.runRef(ctx, ref)
	if err != nil {
		return "", "", nil, err
	}
	defaults, err := ManualRunDefaults(ctx, d.repo, t, strings.TrimSpace(ciRef))
	if err != nil {
		return "", "", nil, err
	}
	if len(defaults.Errs) > 0 {
		return "", "", nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", defaults.Errs.Error())
	}
	return codeRef, sha, defaults, nil
}

// AgentLeasePipelineRunPreview answers what a manual run of pipeline id by the attempt's driver would run now, on ref
// (the task's branch when empty) with the CI ref ciRef (the pipeline's first when empty), for its approval card.
func AgentLeasePipelineRunPreview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, ref, ciRef string) (*agent.PipelineRunPreview, error) {
	d, t, err := leaseRunnablePipeline(ctx, runner, attemptID, gen, id)
	if err != nil {
		return nil, err
	}
	return d.runPreview(ctx, t, ref, ciRef)
}

func (d *pipelineDriver) runPreview(ctx context.Context, t *anorak_model.Trigger, ref, ciRef string) (*agent.PipelineRunPreview, error) {
	codeRef, sha, defaults, err := d.runStart(ctx, t, ref, ciRef)
	if err != nil {
		return nil, err
	}
	return &agent.PipelineRunPreview{
		PipelineName: agent.PipelineName{ID: t.ID, Name: t.Name}, Ref: codeRef.String(), SHA: sha,
		CIRepo: defaults.CIRepo.FullName(), CIRef: defaults.CIRef, CISHA: defaults.Source.CommitSHA,
		Pipelines: pipeline.FormatStages(t.Stages), Params: defaults.Params, Version: t.Version,
	}, nil
}

// AgentLeaseRunPipeline starts the manual run of pipeline id its driver approved, with the call's params over the
// preview's, refused unless both refs are at the commits and the pipeline at the version its card read.
func AgentLeaseRunPipeline(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, req agent.PipelineRunRequest) (*agent.PipelineRunStarted, error) {
	if req.ExpectedSHA == "" || req.ExpectedCISHA == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the commits and the version the approval card read")
	}
	d, t, err := leaseRunnablePipeline(ctx, runner, attemptID, gen, id)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "run_pipeline")
	}
	if err != nil {
		return nil, err
	}
	return d.startRun(ctx, t, req.Ref, req.CIRef, req.Params, req.ExpectedSHA, req.ExpectedCISHA, optional.Some(req.ExpectedVersion))
}

// startRun starts a manual run of t with params over its CI files' own, pinned to the commits and the version expected
// when one is given, the ones a run_pipeline card read, and otherwise on what the refs point to now.
func (d *pipelineDriver) startRun(ctx context.Context, t *anorak_model.Trigger, ref, ciRef string, params map[string]any, expectSHA, expectCISHA string, expectVersion optional.Option[int64]) (*agent.PipelineRunStarted, error) {
	moved, changed := errRunMoved, errRunPipelineChanged
	if d.task == 0 { // a REST run, which no card read
		moved, changed = errAPIRunMoved, errAPIRunChanged
	}
	if expectVersion.Has() && t.Version != expectVersion.Value() {
		return nil, changed
	}
	codeRef, sha, defaults, err := d.runStart(ctx, t, ref, ciRef)
	if err != nil {
		return nil, err
	}
	if expectSHA != "" && sha != expectSHA || expectCISHA != "" && defaults.Source.CommitSHA != expectCISHA {
		return nil, moved
	}
	opts := ManualRunOptions{CodeRef: codeRef, CIRef: defaults.CIRef, Params: make(map[string]any, len(defaults.Params)+len(params))}
	maps.Copy(opts.Params, defaults.Params) // nil when the CI files declare none
	maps.Copy(opts.Params, params)
	if expectSHA != "" || expectCISHA != "" || expectVersion.Has() {
		opts.CodeCommit, opts.CICommit = sha, defaults.Source.CommitSHA // also holds the version as the run is saved
	}
	run, err := StartManualRun(ctx, d.repo, TriggerChangeBy{Doer: d.driver, AgentTask: d.task}, t, opts)
	switch errs, invalid := errors.AsType[pipeline.FieldErrors](err); {
	case errors.Is(err, ErrRunMoved):
		return nil, moved
	case errors.Is(err, ErrTriggerChanged):
		return nil, changed
	case invalid:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", errs.Error())
	case errors.Is(err, ErrRunNotRecorded):
		log.Error("%s run of trigger %d in %s by %s (agent task %d): %v", logPrefix, t.ID, d.repo.FullName(), d.driver.Name, d.task, err)
		if d.task == 0 {
			return nil, agentErr(http.StatusInternalServerError, "not_recorded", "the run could not be recorded, so nothing started")
		}
		return nil, agentErr(http.StatusInternalServerError, "not_recorded", "the run could not be recorded, so nothing started: tell the driver instead of retrying")
	case err != nil:
		return nil, err
	}
	return pipelineRunStarted(ctx, d.repo, run), nil
}

// pipelineRunStarted answers a run just started as run_pipeline does.
func pipelineRunStarted(ctx context.Context, repo *repo_model.Repository, run *anorak_model.Run) *agent.PipelineRunStarted {
	if now, err := anorak_model.GetRun(ctx, run.ID); err == nil {
		run = now // its first stage may have ended it at once
	}
	return &agent.PipelineRunStarted{
		RunID: run.ID, URL: repo.HTMLURL() + "/triggers/runs/" + strconv.FormatInt(run.ID, 10), Status: string(run.Status), Message: run.Message,
		Debug: run.Debug, Ref: run.Ref, SHA: run.CommitSHA, CISHA: run.CICommitSHA,
	}
}

// leaseDraftRun is the task's draft of a pipeline file a run_pipeline draft call tries, in the pipeline repository it
// names (its only draft's when empty), and this repository's ref (the task's branch when empty) with its commit.
func leaseDraftRun(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repoName, file, ref string) (*pipelineDriver, *repo_model.Repository, *agent.DraftRunPreview, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, nil, nil, err
	}
	b, ci, err := leaseCIBranch(ctx, d, repoName)
	if err != nil {
		return nil, nil, nil, err
	}
	draft, err := tryDraft(ctx, d.driver, ci, b.Branch, "")
	if err != nil {
		return nil, nil, nil, tryAgentErr(err)
	}
	if _, _, err := readTryFile(ctx, ci, draft.Head, file); err != nil {
		return nil, nil, nil, tryAgentErr(err)
	}
	codeRef, sha, err := d.runRef(ctx, ref)
	if err != nil {
		return nil, nil, nil, err
	}
	return d, ci, &agent.DraftRunPreview{Repo: ci.FullName(), Branch: b.Branch, Head: draft.Head, File: file, Ref: codeRef.String(), SHA: sha}, nil
}

// tryAgentErr is what an agent tool says when a try of its draft can't run.
func tryAgentErr(err error) error {
	var refused *TryError
	switch {
	case errors.Is(err, util.ErrNotExist):
		return agentErr(http.StatusConflict, "no_draft", "the task has no draft there: call start_pipeline_change and push first")
	case errors.As(err, &refused) && refused.Moved:
		return agentErr(http.StatusConflict, "moved", "%s", refused.Message)
	case errors.As(err, &refused) && refused.Forbidden:
		return agentErr(http.StatusForbidden, "refused", "%s", refused.Message)
	case errors.As(err, &refused):
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", refused.Message)
	}
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", errs.Error())
	}
	return err
}

// AgentLeaseDraftRunPreview answers what trying a pipeline file of the task's draft would run, for run_pipeline's card.
func AgentLeaseDraftRunPreview(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, repoName, file, ref string) (*agent.DraftRunPreview, error) {
	_, _, p, err := leaseDraftRun(ctx, runner, attemptID, gen, repoName, file, ref)
	return p, err
}

// AgentLeaseRunDraft tries a pipeline of the task's draft once, as the driver, as Try draft does on the Pipelines tab: no
// status, no chained runs, never production. It runs only while the draft and the ref are at the commits its card read.
func AgentLeaseRunDraft(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, req agent.DraftRunRequest) (*agent.PipelineRunStarted, error) {
	if req.ExpectedHead == "" || req.ExpectedSHA == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give the commits the approval card read")
	}
	d, ci, p, err := leaseDraftRun(ctx, runner, attemptID, gen, req.Repo, req.File, req.Ref)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "run_pipeline")
	}
	if err != nil {
		return nil, err
	}
	if p.Head != req.ExpectedHead || p.SHA != req.ExpectedSHA {
		return nil, errRunMoved
	}
	run, err := StartDraftRun(ctx, d.driver, ci, TryOptions{File: p.File, RepoID: d.repo.ID, Ref: git.RefName(p.Ref), Params: req.Params, Head: p.Head, Branch: p.Branch})
	if errors.Is(err, ErrRunNotRecorded) {
		log.Error("%s draft run of %s in %s by %s (agent task %d): %v", logPrefix, p.File, p.Repo, d.driver.Name, d.task, err)
		return nil, agentErr(http.StatusInternalServerError, "not_recorded", "the run could not be recorded, so nothing started: tell the driver instead of retrying")
	} else if err != nil {
		return nil, tryAgentErr(err)
	}
	return pipelineRunStarted(ctx, d.repo, run), nil
}
