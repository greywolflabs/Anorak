// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
)

// The pipelines REST API, in docs/anorak/agents.md: the pipeline tools' answers and changes, as the token's user with
// their permission, and no agent task's. The route has checked that they can read the code.

func apiPipelineDriver(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission) (*pipelineDriver, error) {
	ci, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	return &pipelineDriver{repo: repo, driver: doer, perm: perm, ciRepo: ci}, nil
}

// APIPipelines lists the repo's pipelines as list_pipelines does.
func APIPipelines(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission) (*agent.PipelineList, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	return d.list(ctx)
}

// APIPipeline reads one of the repo's pipelines as read_pipeline does.
func APIPipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64) (*agent.Pipeline, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	return d.read(ctx, id)
}

// APIPipelineRuns lists a pipeline's latest runs as list_pipeline_runs does.
func APIPipelineRuns(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, limit int) (*agent.PipelineRunList, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	return d.runs(ctx, id, limit)
}

// APIPipelineRun reads one of the repo's runs as read_pipeline_run does.
func APIPipelineRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, runID int64) (*agent.PipelineRunDetail, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	return d.run(ctx, runID)
}

// apiChangeDriver is as whom a REST change acts, with the version it is made at: the one given, or the pipeline's
// current one, so that the last change wins as in the Edit form.
func apiChangeDriver(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, version optional.Option[int64]) (*pipelineDriver, int64, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, 0, err
	}
	if version.Has() {
		return d, version.Value(), nil
	}
	t, err := anorak_model.GetTrigger(ctx, repo.ID, id)
	if errors.Is(err, util.ErrNotExist) {
		return nil, 0, errNoSuchPipeline
	}
	if err != nil {
		return nil, 0, err
	}
	apiChangeRead()
	return d, t.Version, nil
}

// apiChangeRead lets a test change the pipeline between a REST change's read of its version and its write.
var apiChangeRead = func() {}

// apiChange makes a REST change, and without a version given reads the pipeline's version again when another change
// lands between its read and its write, so the last change wins.
func apiChange(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, version optional.Option[int64], change func(d *pipelineDriver, v int64) (*agent.Pipeline, error)) (*agent.Pipeline, error) {
	for attempt := 1; ; attempt++ {
		d, v, err := apiChangeDriver(ctx, repo, doer, perm, id, version)
		if err != nil {
			return nil, err
		}
		p, err := change(d, v)
		var ae *AgentError
		if version.Has() || attempt == 3 || !errors.As(err, &ae) || ae.Status != http.StatusConflict {
			return p, err
		}
	}
}

// APIAddPipelineTrigger adds a trigger as add_pipeline_trigger does.
func APIAddPipelineTrigger(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, add agent.PipelineTriggerAddition, version optional.Option[int64]) (*agent.Pipeline, error) {
	return apiChange(ctx, repo, doer, perm, id, version, func(d *pipelineDriver, v int64) (*agent.Pipeline, error) {
		return d.addTrigger(ctx, id, add, v)
	})
}

// APIUpdatePipelineTrigger changes a trigger's settings as update_pipeline_trigger does.
func APIUpdatePipelineTrigger(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, eventType string, settings map[string]json.Value, version optional.Option[int64]) (*agent.Pipeline, error) {
	return apiChange(ctx, repo, doer, perm, id, version, func(d *pipelineDriver, v int64) (*agent.Pipeline, error) {
		return d.updateTrigger(ctx, id, eventType, settings, v)
	})
}

// APIRemovePipelineTrigger removes a trigger as remove_pipeline_trigger does.
func APIRemovePipelineTrigger(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, eventType string, version optional.Option[int64]) (*agent.Pipeline, error) {
	return apiChange(ctx, repo, doer, perm, id, version, func(d *pipelineDriver, v int64) (*agent.Pipeline, error) {
		return d.removeTrigger(ctx, id, eventType, v)
	})
}

// APIUpdatePipeline changes a pipeline's own fields as update_pipeline does.
func APIUpdatePipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, fields map[string]json.Value, version optional.Option[int64]) (*agent.Pipeline, error) {
	return apiChange(ctx, repo, doer, perm, id, version, func(d *pipelineDriver, v int64) (*agent.Pipeline, error) {
		return d.updateFields(ctx, id, fields, v)
	})
}

func apiRunnablePipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64) (*pipelineDriver, *anorak_model.Trigger, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, nil, err
	}
	t, err := d.runnable(ctx, id)
	return d, t, err
}

// APIPipelineRunPreview answers what a manual run would run now as run_pipeline's preview does, on ref (the default
// branch when empty) with the CI ref ciRef (the pipeline's own when empty).
func APIPipelineRunPreview(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, ref, ciRef string) (*agent.PipelineRunPreview, error) {
	d, t, err := apiRunnablePipeline(ctx, repo, doer, perm, id)
	if err != nil {
		return nil, err
	}
	return d.runPreview(ctx, t, ref, ciRef)
}

// APIRunPipeline starts a manual run as run_pipeline does, pinned to the commits and the version opts expects, when
// it gives them.
func APIRunPipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, opts api.RunPipelineOption) (*agent.PipelineRunStarted, error) {
	d, t, err := apiRunnablePipeline(ctx, repo, doer, perm, id)
	if err != nil {
		return nil, err
	}
	return d.startRun(ctx, t, opts.Ref, opts.CIRef, opts.Params, opts.ExpectedSHA, opts.ExpectedCISHA, optional.FromPtr(opts.ExpectedVersion))
}

// APICreatePipeline creates a pipeline from raw, create_pipeline's input, as Use a shared pipeline does: left-out
// triggers are copied from the pipeline file's on:.
func APICreatePipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, raw map[string]json.Value) (*agent.Pipeline, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	_, p, err := d.create(ctx, raw, false, "")
	return p, err
}

// APIDeletePipeline deletes a pipeline as Stop using does, at version when one is given.
func APIDeletePipeline(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, id int64, version optional.Option[int64]) error {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return err
	}
	return d.delete(ctx, id, version)
}
