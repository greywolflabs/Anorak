// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const fleetTrialsLink = "/-/admin/actions/fleet/trials"

// fleetTryTexts are the Try dialog's texts, each actions.fleet.try.<name>
var fleetTryTexts = []string{"title", "branch", "template", "job", "job_hint", "head", "changed", "rerun", "cancel", "start", "no_branches", "no_jobs", "reading"}

// fleetTryData is what the Try dialog starts from; ?try=<branch>&template=<name>, as the editor's Try it link has
// them, opens it with those filled in
func fleetTryData(ctx *context.Context) (string, error) {
	texts := make(map[string]string, len(fleetTryTexts)+1)
	for _, name := range fleetTryTexts {
		texts[name] = ctx.Locale.TrString("actions.fleet.try." + name)
	}
	texts["note"] = ctx.Locale.TrString("actions.fleet.trials_note")
	data := map[string]any{"link": setting.AppSubURL + fleetTrialsLink, "texts": texts}
	if branch := ctx.FormString("try"); branch != "" {
		data["open"] = map[string]string{"branch": branch, "template": ctx.FormString("template")}
	}
	out, err := json.Marshal(data)
	return string(out), err
}

// trialWebError answers a trial call's error as the Try dialog shows it, true when there was one
func trialWebError(ctx *context.Context, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, util.ErrNotExist):
		ctx.JSONErrorNotFound(err.Error())
	case errors.Is(err, util.ErrPermissionDenied):
		ctx.JSON(http.StatusForbidden, map[string]string{"errorMessage": err.Error()})
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.JSON(http.StatusUnprocessableEntity, map[string]string{"errorMessage": err.Error()})
	default:
		ctx.ServerError("fleet trial", err)
	}
	return true
}

type fleetTrialBranchJSON struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

// FleetTrialBranches answers the fleet repository's branches the Try dialog offers, newest first
func FleetTrialBranches(ctx *context.Context) {
	branches, err := anorak_service.FleetTrialBranches(ctx)
	if trialWebError(ctx, err) {
		return
	}
	out := make([]fleetTrialBranchJSON, 0, len(branches))
	for _, b := range branches {
		out = append(out, fleetTrialBranchJSON{Name: b.Name, Commit: shortSHA(b.Commit)})
	}
	ctx.JSON(http.StatusOK, map[string]any{"branches": out})
}

// FleetTrialTemplates answers a branch's templates at its head, the changed ones first, and that head, at which the
// dialog then reads the jobs
func FleetTrialTemplates(ctx *context.Context) {
	head, templates, err := anorak_service.FleetTrialTemplates(ctx, ctx.FormString("branch"))
	if trialWebError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"commit": head, "templates": templates})
}

type fleetTrialJobJSON struct {
	ID    int64       `json:"id"`
	Name  string      `json:"name"`
	Where string      `json:"where"`
	Link  string      `json:"link"`
	Dot   string      `json:"dot"`
	State string      `json:"state"`
	Rerun bool        `json:"rerun"`
	Hints []fleetHint `json:"hints"`
}

// FleetTrialJobs answers the jobs a branch's template could try at the commit its templates were read at, which Start
// sends
func FleetTrialJobs(ctx *context.Context) {
	head, _, jobs, err := anorak_service.FleetTrialJobs(ctx, ctx.FormString("branch"), ctx.FormString("commit"), ctx.FormString("template"))
	if trialWebError(ctx, err) {
		return
	}
	l := ctx.Locale
	out := make([]fleetTrialJobJSON, 0, len(jobs))
	for _, j := range jobs {
		job := j.Job
		row := fleetTrialJobJSON{ID: job.ID, Name: job.Name, Rerun: j.Rerun, Hints: []fleetHint{}}
		if job.Run != nil && job.Run.Repo != nil {
			row.Where, row.Link = fmt.Sprintf("%s #%d", job.Run.Repo.FullName(), job.Run.Index), job.Run.Link()
		}
		for _, h := range j.Hints {
			row.Hints = append(row.Hints, splitHint(h))
		}
		if j.Rerun {
			at := job.Stopped
			if at == 0 {
				at = job.Updated
			}
			row.State = l.TrString("actions.fleet.try.done", job.Status.String(), shortSince(l, time.Since(at.AsTime())))
			switch job.Status {
			case actions_model.StatusSuccess:
				row.Dot = "fl-d-ok"
			case actions_model.StatusFailure:
				row.Dot = "fl-d-fail"
			default:
				row.Dot = "fl-d-none"
			}
		} else {
			row.Dot, row.State = "fl-d-wait", l.TrString("actions.fleet.try.waiting", shortSince(l, time.Since(job.Created.AsTime())))
		}
		out = append(out, row)
	}
	ctx.JSON(http.StatusOK, map[string]any{"commit": head, "jobs": out})
}

type fleetTrialStartRequest struct {
	Branch   string `json:"branch"`
	Commit   string `json:"commit"`
	Template string `json:"template"`
	JobID    int64  `json:"job_id"`
}

// FleetTrialStartPost starts a trial at the branch head the dialog's job list was read at
func FleetTrialStartPost(ctx *context.Context) {
	var req fleetTrialStartRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return
	}
	t, err := anorak_service.StartFleetTrial(ctx, ctx.Doer, anorak_service.FleetTrialStart{Branch: req.Branch, Commit: req.Commit, Template: req.Template, JobID: req.JobID})
	if trialWebError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusCreated, map[string]int64{"id": t.ID})
}

// FleetTrialStopPost stops an active trial
func FleetTrialStopPost(ctx *context.Context) {
	t, err := anorak_service.StopFleetTrial(ctx, ctx.Doer, ctx.PathParamInt64("id"))
	if trialWebError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, map[string]int64{"id": t.ID})
}
