// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/glob"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/util"

	"golang.org/x/mod/semver"
)

// ManualRunOptions are what the Run form picks: the code repo's branch or tag, the CI ref, and this run's params.
// CodeCommit and CICommit pin the run to what a driver approved: the refs' commits then, and the trigger as it was read.
type ManualRunOptions struct {
	CodeRef    git.RefName
	CIRef      string
	Params     map[string]any
	CodeCommit string
	CICommit   string
}

// ErrRunMoved refuses a pinned manual run once its code ref or its CI ref no longer points to the pinned commit.
var ErrRunMoved = errors.New("a ref moved since the run was approved")

// IsManualTrigger reports whether t has the Manual Trigger event, which lets anyone with write access run it by hand.
func IsManualTrigger(t *anorak_model.Trigger) bool {
	return slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool { return ev.Type == dispatchEvent })
}

// CanRunTrigger reports whether perm allows running t by hand. Without the Manual Trigger event that is a debug run,
// which only repo admins may start.
func CanRunTrigger(perm access_model.Permission, t *anorak_model.Trigger) bool {
	return perm.CanWrite(unit.TypeCode) && (perm.IsAdmin() || IsManualTrigger(t))
}

// ListCIRefs lists the CI refs a manual run of t can pick, the default first: branches or tags of the CI repo,
// or for Newest tag the release tags matching the pattern, newest first.
func ListCIRefs(ctx context.Context, ciRepo *repo_model.Repository, t *anorak_model.Trigger) ([]string, error) {
	var refs []string
	var err error
	if t.CIRefType == anorak_model.CIRefBranch {
		refs, err = git_model.FindBranchNames(ctx, git_model.FindBranchOptions{RepoID: ciRepo.ID, IsDeletedBranch: optional.Some(false), ListOptions: db.ListOptionsAll})
	} else {
		refs, err = repo_model.GetTagNamesByRepoID(ctx, ciRepo.ID)
	}
	if err != nil {
		return nil, err
	}
	if t.CIRefType == anorak_model.CIRefNewestTag {
		pattern, err := glob.CompileWorkflow(t.CIRef)
		if err != nil {
			return nil, nil //nolint:nilerr // a bad pattern lists nothing, and the trigger form reports it
		}
		refs = slices.DeleteFunc(refs, func(tag string) bool {
			_, ok := pipeline.NewestTag([]string{tag}, pattern.Match)
			return !ok
		})
		slices.SortFunc(refs, func(a, b string) int {
			return semver.Compare("v"+strings.TrimPrefix(b, "v"), "v"+strings.TrimPrefix(a, "v"))
		})
		return refs, nil
	}
	own := t.CIRef
	if t.CIRefType == anorak_model.CIRefBranch && own == "" {
		own = ciRepo.DefaultBranch
	}
	if i := slices.Index(refs, own); i > 0 {
		refs = slices.Insert(slices.Delete(refs, i, i+1), 0, own)
	}
	return refs, nil
}

// withStageLineErr replaces a source's pipelines errors with why a trigger saved with several files doesn't run.
func withStageLineErr(t *anorak_model.Trigger, errs pipeline.FieldErrors) pipeline.FieldErrors {
	if !t.HasStageLine() {
		return errs
	}
	errs = slices.DeleteFunc(errs, func(e pipeline.FieldError) bool { return e.Field == "pipelines" })
	return append(errs, pipeline.FieldError{Field: "pipelines", Message: ErrMultiFileTrigger.Error()})
}

// ManualDefaults are what a manual run of a trigger starts with at one CI ref.
type ManualDefaults struct {
	CIRepo *repo_model.Repository // nil once the repo may no longer use the trigger's CI repo
	CIRefs []string               // as ListCIRefs lists them
	CIRef  string
	Source *TriggerSource
	Errs   pipeline.FieldErrors // why the source doesn't resolve at CIRef
	Params map[string]any       // the trigger's params that CIRef's files declare, nil unless the source resolved
}

// ManualRunDefaults are what a manual run of t starts with at ciRef, or at the first CI ref ListCIRefs lists when
// ciRef is empty.
func ManualRunDefaults(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger, ciRef string) (*ManualDefaults, error) {
	d := &ManualDefaults{CIRef: ciRef}
	visible, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID })
	if i < 0 {
		d.Errs = withStageLineErr(t, pipeline.FieldErrors{{Field: "ci_repo_id", Message: "select a pipeline repo"}})
		return d, nil
	}
	d.CIRepo = visible[i]
	if d.CIRefs, err = ListCIRefs(ctx, d.CIRepo, t); err != nil {
		return nil, err
	}
	if d.CIRef == "" && len(d.CIRefs) > 0 {
		d.CIRef = d.CIRefs[0]
	}
	d.Source, d.Errs, err = ResolveTriggerSource(ctx, repo, TriggerOptions{
		CIRepoID: t.CIRepoID, CIRefType: manualCIRefType(t), CIRef: d.CIRef, Pipelines: pipeline.FormatStages(t.Stages),
	})
	if err != nil {
		return nil, err
	}
	d.Errs = withStageLineErr(t, d.Errs)
	if d.Source.Params != nil {
		d.Params = map[string]any{}
		for _, p := range d.Source.Params {
			if v, ok := t.Params[p.Name]; ok {
				d.Params[p.Name] = v
			}
		}
	}
	return d, nil
}

func manualCIRefType(t *anorak_model.Trigger) anorak_model.CIRefType {
	if t.CIRefType == anorak_model.CIRefNewestTag {
		return anorak_model.CIRefTag // the form lists the matching tags, and the one picked runs
	}
	return t.CIRefType
}

// StartManualRun runs t now for the code commit and CI ref in opts, whether t is enabled or not. It is a debug run unless t
// has the Manual Trigger event and the CI ref is at the commit t's own ref points to. Files that declare
// workflow_dispatch run as one, so they get their inputs, and the others as a push of the chosen ref. It returns pipeline.FieldErrors on code_ref, ci_ref or params when opts
// cannot run, and starts nothing then, nor when a pinned run finds a ref moved (ErrRunMoved) or t edited (ErrTriggerChanged).
func StartManualRun(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, t *anorak_model.Trigger, opts ManualRunOptions) (*anorak_model.Run, error) {
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil {
		return nil, err
	} else if !runnableIn(t, repo, isCI) {
		return nil, util.ErrNotExist
	}
	var errs pipeline.FieldErrors
	var commit *git.Commit
	if opts.CodeRef.IsBranch() || opts.CodeRef.IsTag() {
		var err error
		if commit, err = codeCommit(ctx, repo, opts.CodeRef); err != nil && !errors.Is(err, util.ErrNotExist) {
			return nil, err
		}
	}
	if commit == nil {
		errs = append(errs, pipeline.FieldError{Field: "code_ref", Message: "select a branch or tag of this repo"})
	}

	source, sourceErrs, err := ResolveTriggerSource(ctx, repo, TriggerOptions{
		CIRepoID: t.CIRepoID, CIRefType: manualCIRefType(t), CIRef: opts.CIRef, Pipelines: pipeline.FormatStages(t.Stages), Params: opts.Params,
	})
	if err != nil {
		return nil, err
	}
	sourceErrs = withStageLineErr(t, sourceErrs)
	errs = append(errs, sourceErrs...)
	if source.Params != nil {
		if paramErrs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(source.Params, opts.Params)); ok {
			errs = append(errs, paramErrs...)
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	if opts.CodeCommit != "" && (commit.ID.String() != opts.CodeCommit || source.CommitSHA != opts.CICommit) {
		return nil, ErrRunMoved
	}

	debug := !IsManualTrigger(t)
	if !debug { // other CI files must not satisfy the trigger's required status
		own, err := ResolveCIRef(ctx, source.CIRepo, t.CIRefType, t.CIRef)
		debug = err != nil || own != source.CommitSHA
	}

	// files that do not declare workflow_dispatch run as a push of the chosen ref, the event they are written for
	commits := repository.NewPushCommits()
	commits.HeadCommit = repository.CommitToPushCommit(commit)
	commits.Commits, commits.Len = []*repository.PushCommit{commits.HeadCommit}, 1
	pushOpts := &repository.PushUpdateOptions{RefFullName: opts.CodeRef, NewCommitID: commit.ID.String()}
	req := &RunRequest{
		TriggerID: t.ID, TriggerName: t.Name, Repo: repo, Doer: by.Doer, Event: "manual", Ref: opts.CodeRef, CommitSHA: commit.ID.String(),
		CIRepo: source.CIRepo, CICommitSHA: source.CommitSHA, Stages: source.Stages, Params: paramsOrEmpty(opts.Params),
		Payload: pushPayloadFunc(ctx, by.Doer, repo, pushOpts, commits), Manual: true, Debug: debug,
		History: by.history(t, anorak_model.TriggerHistoryRun, []anorak_model.TriggerFieldChange{
			{Field: "ref", After: opts.CodeRef.String()}, {Field: "commit", After: commit.ID.String()},
		}),
	}
	if opts.CodeCommit != "" {
		req.TriggerVersion = &t.Version
	}
	run, err := insertRun(ctx, req)
	if errors.Is(err, ErrTriggerChanged) {
		return nil, err
	} else if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRunNotRecorded, err)
	}
	beginRun(ctx, req, run)
	return run, nil
}

// ErrRunNotRecorded is a manual run that could not be saved, so nothing started.
var ErrRunNotRecorded = errors.New("the run could not be recorded")

// codeCommit returns util.ErrNotExist when ref does not exist in repo.
func codeCommit(ctx context.Context, repo *repo_model.Repository, ref git.RefName) (*git.Commit, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	var sha string
	if ref.IsBranch() {
		sha, err = gitRepo.GetBranchCommitID(ctx, ref.BranchName())
	} else {
		sha, err = gitRepo.GetTagCommitID(ctx, ref.TagName())
	}
	if git.IsErrNotExist(err) {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	return gitRepo.GetCommit(ctx, sha)
}
