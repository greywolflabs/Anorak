// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

// fleetEditorTexts are the Fleet editor's texts, each actions.fleet.editor.<name>
var fleetEditorTexts = []string{
	"add_label", "add_package", "add_ref", "add_repo", "add_secret", "add_template", "add_template_card", "any_ref", "branch", "cache",
	"cache_hint", "cache_none", "cancel", "changes", "changes_label", "changes_one", "close", "containerfile", "containerfile_note",
	"count_of", "cpu_one", "cpus", "cpus_label", "delete", "delete_folder", "deleted_file", "dialog_title", "discard", "edit_error",
	"events", "fewer", "fix_first", "form_tab", "from", "image", "image_hint", "labels", "lifetime", "memory", "merge_applies",
	"merge_confirm", "merge_notes", "more", "name", "name_invalid", "name_taken", "new", "new_file", "new_template", "open",
	"opened_after", "opened_before", "opening", "packages", "packages_label", "packages_one", "refs", "refs_hint", "remove", "repos", "resources",
	"restricted", "restricted_hint", "restricted_title", "run", "run_hint", "save", "secrets", "stale", "count_rule",
	"templates_title", "title", "too_many", "total_label", "total_of", "was", "yaml_only", "yaml_tab", "fleet_yaml_title", "fleet_broken",
	"fleet_fix", "edit_failed", "retry", "drop_edit", "flushing", "draft_moved", "try_it", "prefill_split", "prefill_wait",
}

// FleetEdit opens the Fleet editor on the fleet files at the fleet repository's default branch
func FleetEdit(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("actions.fleet")
	ctx.Data["PageIsAdminFleet"] = true
	ctx.Data["PageIsAdminFleetEdit"] = true
	repo, gone, err := anorak_service.FleetRepo(ctx)
	if err != nil {
		ctx.ServerError("FleetRepo", err)
		return
	}
	repos, err := anorak_model.ListPipelineRepos(ctx)
	if err != nil {
		ctx.ServerError("ListPipelineRepos", err)
		return
	}
	ctx.Data["CIRepos"] = repos
	ctx.Data["FleetRepo"] = repo
	ctx.Data["FleetRepoGone"] = gone
	if off := shared_anorak.AddRunnersOff(ctx); repo != nil && repo.IsEmpty && (off != "" || runners.Enabled()) { // a pull request needs a first commit, which Add runners makes
		ctx.Data["FleetRepoEmpty"] = true
		if off != "" {
			ctx.Data["AddRunnersOff"] = off
		} else {
			ctx.Data["AddRunners"] = shared_anorak.AddRunnersData(ctx)
		}
		ctx.HTML(http.StatusOK, tplFleetEdit)
		return
	}
	ed, err := anorak_service.ReadFleetEditor(ctx)
	if errors.Is(err, util.ErrNotExist) {
		ctx.HTML(http.StatusOK, tplFleetEdit)
		return
	} else if err != nil {
		ctx.ServerError("ReadFleetEditor", err)
		return
	}
	ctx.Data["FleetEditCommit"] = ed.Commit
	ctx.Data["FleetEditShort"] = shortSHA(ed.Commit)
	texts := make(map[string]string, len(fleetEditorTexts))
	for _, name := range fleetEditorTexts {
		texts[name] = ctx.Locale.TrString("actions.fleet.editor." + name)
	}
	data, err := json.Marshal(map[string]any{
		"editor":       ed,
		"edit_link":    setting.AppSubURL + "/-/admin/actions/fleet/edit",
		"propose_link": setting.AppSubURL + "/-/admin/actions/fleet/propose",
		"try_link":     util.Iif(runners.Enabled(), setting.AppSubURL+"/-/admin/actions/fleet", ""), // the Status tab, where Try opens
		"events":       runnerfleet.Events,
		"texts":        texts,
	})
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["FleetEditor"] = string(data)
	ctx.HTML(http.StatusOK, tplFleetEdit)
}

type fleetEditRequest struct {
	File    string                       `json:"file"`
	Content string                       `json:"content"`
	Ops     []anorak_service.FleetEditOp `json:"ops"`
}

// FleetEditPost applies the Fleet editor's changes to a draft of one fleet file and answers it with its problems.
// Nothing is written.
func FleetEditPost(ctx *context.Context) {
	var req fleetEditRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return
	}
	res, err := anorak_service.ApplyFleetEdits(req.File, []byte(req.Content), req.Ops)
	if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	ctx.JSON(http.StatusOK, res)
}

type fleetProposeRequest struct {
	RepoID    int64                       `json:"repo_id"`
	Branch    string                      `json:"branch"`
	Files     []shared_anorak.ProposeFile `json:"files"`
	Check     bool                        `json:"check"`
	NewBranch string                      `json:"new_branch"`
	Title     string                      `json:"title"`
}

// FleetProposePost turns the Fleet editor's draft into a pull request to the fleet repository's default branch: with
// check, it checks the files and answers the Save dialog's suggestions and apply notes; else it writes one commit by
// the admin on a new branch and opens the pull request. It never merges: a site admin's merge then applies.
func FleetProposePost(ctx *context.Context) {
	var req fleetProposeRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the proposal is too large or isn't JSON")
		return
	}
	in := &anorak_service.FleetProposalInput{
		Doer: ctx.Doer, RepoID: req.RepoID, Branch: req.Branch, Files: shared_anorak.ProposalFiles(req.Files), NewBranch: req.NewBranch, Title: req.Title,
	}
	var out any
	var err error
	if req.Check {
		out, err = anorak_service.CheckFleetProposal(ctx, in)
	} else {
		out, err = anorak_service.ProposeFleet(ctx, in)
	}
	shared_anorak.AnswerProposal(ctx, out, err)
}
