// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineRun templates.TplName = "repo/pipelines/run"

// PipelineRun shows the form that runs a trigger now.
func PipelineRun(ctx *context.Context) {
	t := getRunnablePipelineTrigger(ctx)
	if t == nil {
		return
	}
	renderPipelineRunForm(ctx, t, anorak_service.ManualRunOptions{CodeRef: git.RefNameFromBranch(ctx.Repo.Repository.DefaultBranch), Params: t.Params}, nil)
}

func PipelineRunPost(ctx *context.Context) {
	t := getRunnablePipelineTrigger(ctx)
	if t == nil {
		return
	}
	if err := ctx.Req.ParseForm(); err != nil {
		ctx.HTTPError(http.StatusBadRequest, err.Error())
		return
	}
	opts := anorak_service.ManualRunOptions{CodeRef: git.RefName(ctx.Req.PostForm.Get("code_ref")), CIRef: strings.TrimSpace(ctx.Req.PostForm.Get("ci_ref"))}
	for key, vs := range ctx.Req.PostForm {
		// the last value wins, so a checked boolean overrides its hidden "false", and an empty field is left out
		if name, ok := strings.CutPrefix(key, "params."); ok && name != "" && len(vs) > 0 && vs[len(vs)-1] != "" {
			if opts.Params == nil {
				opts.Params = map[string]any{}
			}
			opts.Params[name] = vs[len(vs)-1]
		}
	}
	run, err := anorak_service.StartManualRun(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t, opts)
	if errs := asFieldErrors(err); errs != nil {
		renderPipelineRunForm(ctx, t, opts, errs)
		return
	} else if errors.Is(err, anorak_service.ErrRunNotRecorded) {
		log.Error("StartManualRun: %v", err)
		ctx.Flash.Error(ctx.Tr("repo.pipelines_run_failed"))
	} else if err != nil {
		ctx.ServerError("StartManualRun", err)
		return
	} else if run.Status == anorak_model.RunRunning {
		ctx.Flash.Success(ctx.Tr("repo.pipelines_run_started", t.Name))
	} else {
		ctx.Flash.Error(ctx.Tr("repo.pipelines_run_did_not_start", t.Name, run.Message))
	}
	ctx.Redirect(usePageLink(ctx, t))
}

// getRunnablePipelineTrigger hides a trigger the doer may not run by hand, as Gitea hides what a user cannot reach.
func getRunnablePipelineTrigger(ctx *context.Context) *anorak_model.Trigger {
	t := getPipelineTrigger(ctx)
	if t != nil && !anorak_service.CanRunTrigger(ctx.Repo.Permission, t) {
		ctx.NotFound(nil)
		return nil
	}
	return t
}

func renderPipelineRunForm(ctx *context.Context, t *anorak_model.Trigger, opts anorak_service.ManualRunOptions, errs pipeline.FieldErrors) {
	ctx.Data["Title"] = ctx.Tr("repo.pipelines_run_title", t.Name)
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	ctx.Data["Trigger"], ctx.Data["UsePageLink"] = t, usePageLink(ctx, t)
	ctx.Data["IsDebugRun"] = !anorak_service.IsManualTrigger(t)
	ctx.Data["Pipelines"] = pipeline.FormatStages(t.Stages)

	branches, err := branchNames(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("FindBranchNames", err)
		return
	}
	tags, err := repo_model.GetTagNamesByRepoID(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("GetTagNamesByRepoID", err)
		return
	}
	codeRefs := make([]git.RefName, 0, len(branches)+len(tags))
	for _, b := range branches {
		codeRefs = append(codeRefs, git.RefNameFromBranch(b))
	}
	for _, tag := range tags {
		codeRefs = append(codeRefs, git.RefNameFromTag(tag))
	}
	ctx.Data["CodeRefs"] = codeRefs

	var params []pipeline.Param
	defaults, err := anorak_service.ManualRunDefaults(ctx, ctx.Repo.Repository, t, opts.CIRef)
	if err != nil {
		ctx.ServerError("ManualRunDefaults", err)
		return
	}
	if defaults.CIRepo != nil {
		opts.CIRef = defaults.CIRef
		ctx.Data["CIRepo"] = defaults.CIRepo
		ctx.Data["CIRefs"] = useVersionChoices(ctx, defaults.CIRefs)
		ctx.Data["CIRefOwn"] = defaults.Own
		params = defaults.Source.Params
	}
	if errs == nil && t.HasStageLine() {
		errs = defaults.Errs
	}

	ctx.Data["Opts"] = opts
	ctx.Data["SourceResolved"] = params != nil
	ctx.Data["ParamFields"] = pipelineParamFields(params, opts.Params)
	ctx.Data["FormErrors"] = pipelineTriggerFormErrors(errs, params, nil)
	ctx.Data["RunLink"] = fmt.Sprintf("%s/triggers/%d/run", ctx.Repo.RepoLink, t.ID)
	ctx.HTML(http.StatusOK, tplPipelineRun)
}

type useVersionChoice struct {
	Value, Label string
}

// useVersionChoices label what a run by hand may run: production, a version, or a tag, and which the pipeline runs.
func useVersionChoices(ctx *context.Context, versions []anorak_service.UseVersion) []useVersionChoice {
	out := make([]useVersionChoice, 0, len(versions))
	for _, v := range versions {
		label := v.Ref
		switch {
		case v.Type == anorak_model.CIRefVersion && v.Head:
			label = ctx.Locale.TrString("repo.pipelines_run_version_production", v.Number)
		case v.Type == anorak_model.CIRefVersion && v.Number > 0:
			label = ctx.Locale.TrString("repo.pipelines_run_version", v.Number, v.Note)
		case v.Type == anorak_model.CIRefVersion:
			label = v.Ref[:min(len(v.Ref), 10)]
		}
		if v.Own {
			label = ctx.Locale.TrString("repo.pipelines_run_version_own", label)
		}
		out = append(out, useVersionChoice{Value: v.Ref, Label: label})
	}
	return out
}
