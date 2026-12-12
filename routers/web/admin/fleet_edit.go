// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

// fleetEditorTexts are the Fleet editor's texts, each actions.fleet.editor.<name>
var fleetEditorTexts = []string{
	"add_label", "add_package", "add_ref", "add_repo", "add_secret", "add_template", "add_template_card", "any_ref", "cache",
	"cache_hint", "cache_none", "cancel", "changes", "changes_one", "close", "containerfile", "containerfile_note",
	"count_of", "cpu_one", "cpus", "cpus_label", "delete", "delete_folder", "deleted_file", "discard", "edit_error",
	"events", "fewer", "fix_first", "form_tab", "from", "image", "image_hint", "labels", "lifetime", "memory",
	"more", "name", "name_invalid", "name_taken", "new", "new_file", "new_template", "packages", "packages_label", "packages_one", "refs", "refs_hint", "remove", "repos", "resources",
	"restricted", "restricted_hint", "restricted_title", "run", "run_hint", "secrets", "stale", "count_rule",
	"templates_title", "too_many", "total_label", "total_of", "was", "yaml_only", "yaml_tab", "fleet_yaml_title", "fleet_broken",
	"fleet_fix", "edit_failed", "retry", "drop_edit", "flushing", "prefill_split", "prefill_wait",
	"save_draft", "saving", "draft_label", "task_draft_label", "draft_saved", "draft_changes_one", "draft_changes", "try_draft",
	"discard_draft", "discard_draft_title", "discard_draft_lost", "discard_task_draft", "discarding", "production_moved", "update_draft",
	"update_save_first", "update_title", "update_pick", "keep_mine", "use_production", "in_production", "version_n", "promoted",
	"promoted_by", "promoted_by_you", "promote", "promote_title", "promote_go", "promote_here", "promote_ask", "promoting",
	"promote_note", "becomes", "restore_hint", "capacity_ok", "limits_ok", "review_one", "review_many",
	"review_ask", "review_none", "review_waiting_none", "review_waiting_one", "review_waiting_two", "review_waiting_many",
	"review_changes", "review_blocked", "review_approved", "open_review", "read_only_production", "open_draft",
	"read_only_task", "leave_unsaved", "binary", "draft_changed", "card_moved", "new_tag", "try_started", "history",
}

// fleetEditBar is what the Edit tab's bar shows about the version on the page and where its buttons go
type fleetEditBar struct {
	On              string                      `json:"on"` // production, draft (the doer's own) or task (an agent task's)
	Branch          string                      `json:"branch"`
	Head            string                      `json:"head,omitempty"` // "" without a draft
	ProductionMoved bool                        `json:"production_moved,omitempty"`
	SavedUnix       int64                       `json:"saved_unix,omitempty"`
	Changes         []string                    `json:"changes"` // the files the draft changes against production
	Pull            *fleetBarPull               `json:"pull,omitempty"`
	Review          *anorak_service.DraftReview `json:"review,omitempty"`
	Task            *fleetBarTask               `json:"task,omitempty"`
	CanSave         bool                        `json:"can_save"`            // the page's edits save into this draft
	ReadOnly        string                      `json:"read_only,omitempty"` // production (the doer has a draft) or task (someone else drives it)
	Version         int                         `json:"version,omitempty"`   // production's
	PromotedUnix    int64                       `json:"promoted_unix,omitempty"`
	PromotedBy      string                      `json:"promoted_by,omitempty"`
	PromotedByYou   bool                        `json:"promoted_by_you,omitempty"`
	DraftLink       string                      `json:"draft_link"` // the doer's own draft
	ProductionLink  string                      `json:"production_link"`
	PageLink        string                      `json:"page_link"`              // this version's page, which a save comes back to
	HistoryLink     string                      `json:"history_link,omitempty"` // "" before production has a version
}

type fleetBarPull struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
}

type fleetBarTask struct {
	Agent string `json:"agent"`
	Title string `json:"title"`
	Link  string `json:"link"`
}

// fleetDraftChoice is one of the Production / Your draft switch's drafts
type fleetDraftChoice struct {
	Name string // a task's title; "" for the doer's own draft
	Link string
	On   bool
}

const fleetEditLink = "/-/admin/actions/fleet/edit"

func fleetTaskDraftLink(branch string) string {
	return setting.AppSubURL + fleetEditLink + "?draft=" + url.QueryEscape(branch)
}

// FleetEdit opens the Fleet editor on the doer's draft when they have one, else on production (?on=production opens
// production either way, ?draft= an agent task's draft). Without a fleet repository yet it is empty: its first save
// makes it.
func FleetEdit(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("actions.fleet")
	ctx.Data["PageIsAdminFleet"] = true
	ctx.Data["PageIsAdminFleetEdit"] = true
	repo, gone, err := anorak_service.FleetRepo(ctx)
	if err != nil {
		ctx.ServerError("FleetRepo", err)
		return
	}
	if !setFleetHeader(ctx, repo, gone) {
		return
	}
	branch := ctx.FormString("draft")
	d, err := anorak_service.ReadFleetDraft(ctx, ctx.Doer, branch)
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(err)
		return
	} else if err != nil {
		ctx.ServerError("ReadFleetDraft", err)
		return
	}
	ed, prod := d.Editor, (*anorak_service.FleetEditor)(nil)
	onProduction := branch == "" && (ctx.FormString("on") == "production" || !d.Draft.Exists())
	if branch != "" && !d.Draft.Exists() {
		ctx.Redirect(setting.AppSubURL + fleetEditLink) // promoted or discarded since the link was made
		return
	}
	if onProduction && d.Draft.Exists() || !onProduction {
		if prod, err = anorak_service.ReadFleetEditor(ctx); err != nil {
			ctx.ServerError("ReadFleetEditor", err)
			return
		}
		if onProduction {
			ed, prod = prod, nil
		}
	}
	bar, err := newFleetBar(ctx, d, branch, onProduction)
	if err != nil {
		ctx.ServerError("newFleetBar", err)
		return
	}
	if !setFleetDraftSwitch(ctx, d, bar) {
		return
	}
	ctx.Data["FleetEditCommit"] = ed.Commit
	ctx.Data["FleetEditShort"] = shortSHA(ed.Commit)
	texts := make(map[string]string, len(fleetEditorTexts))
	for _, name := range fleetEditorTexts {
		texts[name] = ctx.Locale.TrString("actions.fleet.editor." + name)
	}
	page := map[string]any{
		"editor":       ed,
		"production":   prod,
		"bar":          bar,
		"edit_link":    setting.AppSubURL + fleetEditLink,
		"draft_link":   setting.AppSubURL + "/-/admin/actions/fleet/draft",
		"promote_link": setting.AppSubURL + "/-/admin/actions/fleet/promote",
		"status_link":  setting.AppSubURL + "/-/admin/actions/fleet",
		"events":       runnerfleet.Events,
		"texts":        texts,
	}
	if runners.Enabled() {
		if page["try"], err = fleetTryData(ctx); err != nil {
			ctx.ServerError("fleetTryData", err)
			return
		}
	}
	data, err := json.Marshal(page)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["FleetEditor"] = string(data)
	ctx.HTML(http.StatusOK, tplFleetEdit)
}

// newFleetBar fills the bar of the Edit tab on production (onProduction) or the draft d
func newFleetBar(ctx *context.Context, d *anorak_service.FleetDraft, branch string, onProduction bool) (*fleetEditBar, error) {
	b := &fleetEditBar{
		On: "draft", Branch: d.Draft.Branch, Changes: []string{},
		DraftLink: setting.AppSubURL + fleetEditLink, ProductionLink: setting.AppSubURL + fleetEditLink + "?on=production",
	}
	b.PageLink = b.DraftLink
	switch {
	case onProduction && d.Draft.Exists():
		b.On, b.ReadOnly, b.PageLink = "production", "production", b.ProductionLink
	case onProduction:
		b.On, b.CanSave = "production", true
	case branch != "":
		b.On, b.PageLink = "task", fleetTaskDraftLink(branch)
		b.CanSave = d.Task.DriverID == ctx.Doer.ID
		if !b.CanSave {
			b.ReadOnly = "task"
		}
	default:
		b.CanSave = true
	}
	if d.Draft.Exists() {
		b.Head, b.ProductionMoved, b.SavedUnix = d.Draft.Head, d.Draft.ProductionMoved(), int64(d.Draft.SavedUnix)
		for _, c := range d.Draft.Changes {
			b.Changes = append(b.Changes, c.Path)
		}
	}
	if d.Pull != nil {
		b.Pull = &fleetBarPull{Number: d.Pull.Index, URL: d.Repo.Link() + "/pulls/" + strconv.FormatInt(d.Pull.Index, 10)}
		b.Review = d.Review
	}
	if d.Task != nil {
		b.Task = &fleetBarTask{Agent: anorak_service.TaskAgentName(d.Task), Title: d.Task.Title}
		if repo, err := repo_model.GetRepositoryByID(ctx, d.Task.RepoID); err == nil {
			b.Task.Link = repo.Link() + "/agents/" + strconv.FormatInt(d.Task.Index, 10)
		} else if !repo_model.IsErrRepoNotExist(err) {
			return nil, err
		}
	}
	if v, _ := ctx.Data["FleetVersion"].(*anorak_service.Version); v != nil {
		b.Version, b.PromotedUnix, b.PromotedBy, b.HistoryLink = v.Number, v.When.Unix(), v.ByName, setting.AppSubURL+fleetHistoryLink
		if v.Agent != "" {
			b.PromotedBy = ctx.Locale.TrString("repo.pipelines_versions_agent_for", v.Agent, v.ByName)
		}
		b.PromotedByYou = v.Agent == "" && v.By != nil && v.By.ID == ctx.Doer.ID
	}
	return b, nil
}

// setFleetDraftSwitch gives the Edit tab the Production / Your draft switch when the doer has a draft or an agent task
// has one with changes, as the pipeline pages do
func setFleetDraftSwitch(ctx *context.Context, d *anorak_service.FleetDraft, bar *fleetEditBar) bool {
	var choices []fleetDraftChoice
	ownExists := bar.On != "task" && d.Draft.Exists()
	if bar.On == "task" { // the page is on a task's draft: the doer's own is read apart
		if d.Repo != nil {
			own, err := anorak_service.FleetDraftAt(ctx, d.Repo, anorak_service.OwnDraft(ctx.Doer.ID).Branch)
			if err != nil {
				ctx.ServerError("FleetDraftAt", err)
				return false
			}
			ownExists = own.Exists()
		}
	}
	if ownExists {
		choices = append(choices, fleetDraftChoice{Link: bar.DraftLink, On: bar.On == "draft"})
	}
	for _, t := range d.TaskDrafts {
		shown := bar.On == "task" && t.Branch == bar.Branch
		if !shown {
			td, err := anorak_service.FleetDraftAt(ctx, d.Repo, t.Branch)
			if err != nil {
				log.Error("fleet task draft %s: %v", t.Branch, err)
				continue
			} else if len(td.Changes) == 0 {
				continue
			}
		}
		choices = append(choices, fleetDraftChoice{Name: t.Task.Title, Link: fleetTaskDraftLink(t.Branch), On: shown})
	}
	if len(choices) > 0 {
		ctx.Data["FleetDraftSwitch"] = map[string]any{"OnProduction": bar.On == "production", "ProductionLink": bar.ProductionLink, "Choices": choices}
	}
	return true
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
