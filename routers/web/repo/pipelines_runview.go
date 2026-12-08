// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unit"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// setPipelineRunLinks gives each run a link to the Actions run that shows it, or its own address, which explains why
// there is none, when it has none left or the viewer can't read Actions.
func setPipelineRunLinks(ctx *context.Context, runIDs []int64) bool {
	links := map[int64]string{}
	if ctx.Repo.Permission.CanRead(unit.TypeActions) {
		var err error
		if links, err = anorak_service.RunActionLinks(ctx, ctx.Repo.Repository, runIDs); err != nil {
			ctx.ServerError("RunActionLinks", err)
			return false
		}
	}
	for _, id := range runIDs {
		if links[id] == "" {
			links[id] = anorak_service.RunLink(ctx.Repo.Repository, id)
		}
	}
	ctx.Data["RunLinks"] = links
	return true
}

// PipelineRunView opens a run on the Actions run page that shows it. The address stays, since commit statuses, agents and
// older pages link it. A run with no Actions run left, or a viewer who can't read Actions, gets the Triggers page with
// the run's status.
func PipelineRunView(ctx *context.Context) {
	run, err := anorak_model.GetRunByRepo(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("run_id"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetRunByRepo", err)
		return
	}
	if ctx.Repo.Permission.CanRead(unit.TypeActions) {
		link, ok, err := anorak_service.RunActionLink(ctx, ctx.Repo.Repository, run)
		if err != nil {
			ctx.ServerError("RunActionLink", err)
			return
		} else if ok {
			ctx.Redirect(link)
			return
		}
	}
	status := ctx.Locale.TrString("actions.status." + string(run.Status))
	if run.Message != "" {
		ctx.Flash.Warning(ctx.Tr("repo.pipelines_run_no_actions_run_message", run.TriggerName, run.ID, status, run.Message))
	} else {
		ctx.Flash.Warning(ctx.Tr("repo.pipelines_run_no_actions_run", run.TriggerName, run.ID, status))
	}
	ctx.Redirect(ctx.Repo.RepoLink + "/pipelines/runs")
}
