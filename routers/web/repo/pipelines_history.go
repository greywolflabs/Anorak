// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineHistory templates.TplName = "repo/pipelines/history"

type pipelineHistoryRow struct {
	Entry   *anorak_model.TriggerHistory
	Doer    *user_model.User
	Changes []pipelineHistoryChange
}

type pipelineHistoryChange struct {
	anorak_model.TriggerFieldChange
	Hidden bool // the viewer may not see its values, as the Triggers page doesn't show them
}

// PipelineTriggerHistory lists a trigger's changes, the runs started by hand and the runs no commit status points to, newest first.
func PipelineTriggerHistory(ctx *context.Context) {
	t := getPipelineTrigger(ctx)
	if t == nil {
		return
	}
	opts := anorak_model.FindTriggerHistoryOptions{
		ListOptions: db.ListOptions{Page: max(ctx.FormInt("page"), 1), PageSize: 50},
		RepoID:      ctx.Repo.Repository.ID,
		TriggerID:   t.ID,
	}
	entries, total, err := db.FindAndCount[anorak_model.TriggerHistory](ctx, opts)
	if err != nil {
		ctx.ServerError("FindAndCount", err)
		return
	}
	ciRepos, err := anorak_service.ListVisiblePipelineRepos(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return
	}
	visible := make(map[string]bool, len(ciRepos))
	for _, r := range ciRepos {
		visible[r.FullName()] = true
	}
	canRun := ctx.IsSigned && !ctx.Repo.Repository.IsArchived && anorak_service.CanRunTrigger(ctx.Repo.Permission)
	seeParams := canRun || ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, ctx.Repo.Repository)

	var runIDs []int64
	for _, e := range entries {
		if e.RunID != 0 {
			runIDs = append(runIDs, e.RunID)
		}
	}
	if !setPipelineRunLinks(ctx, runIDs) {
		return
	}
	users := map[int64]*user_model.User{}
	rows := make([]*pipelineHistoryRow, 0, len(entries))
	for _, e := range entries {
		if users[e.DoerID] == nil {
			_, users[e.DoerID], _ = user_model.GetPossibleUserByID(ctx, e.DoerID)
			if users[e.DoerID] == nil {
				users[e.DoerID] = user_model.NewGhostUser()
			}
		}
		row := &pipelineHistoryRow{Entry: e, Doer: users[e.DoerID]}
		for _, c := range e.Changes {
			hidden := !seeParams && (c.Field == "params" || c.Field == "events" && strings.Contains(c.Before+c.After, `"inputs":[`)) ||
				c.Field == "ci_repo" && (c.Before != "" && !visible[c.Before] || c.After != "" && !visible[c.After])
			row.Changes = append(row.Changes, pipelineHistoryChange{TriggerFieldChange: c, Hidden: hidden})
		}
		rows = append(rows, row)
	}

	ctx.Data["Title"] = ctx.Tr("repo.pipelines_history_title", t.Name)
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	ctx.Data["Trigger"], ctx.Data["UsePageLink"] = t, usePageLink(ctx, t)
	ctx.Data["Entries"] = rows
	ctx.Data["CanReadAgents"] = anorak_service.CanReadAgents(ctx, ctx.Repo.Permission)
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(total).PerPageLimit(opts.PageSize).CurPage(opts.Page).Build()
	ctx.HTML(http.StatusOK, tplPipelineHistory)
}
