// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineShared templates.TplName = "repo/pipelines/shared"

// sharedUseLink is a use's page in its code repo: a shared pipeline it uses, or an extra start rule of its own store.
func sharedUseLink(repo *repo_model.Repository, id int64) string {
	return repo.Link() + "/pipelines/shared/" + strconv.FormatInt(id, 10)
}

// usePageLink is where a trigger opens: an own pipeline's start rule on its Starts on page, any other on its use's page.
func usePageLink(ctx *context.Context, t *anorak_model.Trigger) string {
	if t.IsFileOwned() {
		return startRuleLink(ctx, t.File)
	}
	return sharedUseLink(ctx.Repo.Repository, t.ID)
}

// getPipelineUse is the use the path names; an own pipeline's start rule opens its Starts on page instead.
func getPipelineUse(ctx *context.Context) *anorak_model.Trigger {
	t := getPipelineTrigger(ctx)
	if t == nil {
		return nil
	}
	if t.IsFileOwned() {
		ctx.Redirect(startRuleLink(ctx, t.File))
		return nil
	}
	return t
}

// sharedUse is a use as its page shows it.
type sharedUse struct {
	Trigger   *anorak_model.Trigger
	CI        *repo_model.Repository // nil when its pipeline repo is no longer one the code repo may use
	Extra     bool                   // an extra start rule of the code repo's own store
	ReadCI    bool                   // the viewer reads the pipeline repo's code, so its graph shows
	File      string                 // "" for an older line of several files
	Files     string                 // that line, which no longer runs
	EditLink  string
	UsedBy    int
	CanEdit   bool
	CanRun    bool
	SourceErr string // why its version doesn't resolve
}

// sharedRefType is a choice of the card's Version.
type sharedRefType struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// sharedParam is a setting the use's pipeline takes, with the use's value.
type sharedParam struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Value       string   `json:"value"`
}

// sharedUseCard is what the card In this repo it starts on starts from.
type sharedUseCard struct {
	Version        int64             `json:"version"`
	OnLink         string            `json:"on_link"`
	SaveLink       string            `json:"save_link"`
	CanEdit        bool              `json:"can_edit"`
	EventsEditable bool              `json:"events_editable"`
	View           pipeline.OnView   `json:"view"`
	Events         []startsOnEvent   `json:"events"`
	Name           string            `json:"name"`
	CancelOlder    bool              `json:"cancel_older"`
	RefType        string            `json:"ref_type"`
	Ref            string            `json:"ref"`
	RefTypes       []sharedRefType   `json:"ref_types"`
	DefaultBranch  string            `json:"default_branch"`
	Branches       []string          `json:"branches"`
	Tags           []string          `json:"tags"`
	Params         []sharedParam     `json:"params"`
	ParamsKnown    bool              `json:"params_known"`  // the version resolved, so Params are the file's
	ParamsHidden   bool              `json:"params_hidden"` // only admins see a use's settings, as the Triggers page showed them
	On             bool              `json:"on"`
	SwitchLink     string            `json:"switch_link"` // enable or disable appended, as the Starts on page's switch
	Texts          map[string]string `json:"texts"`
}

// sharedTexts are the card's strings, each repo.pipelines_shared_<key>; the event cards' come from the Starts on page's.
var sharedTexts = []string{
	"version", "settings", "no_settings", "settings_unknown", "save", "saved", "save_note", "changed", "events_locked",
	"ref_default", "ref_branch", "ref_tag", "ref_newest_tag", "ref_pattern", "ref_pick", "name", "settings_hidden",
}

// PipelineSharedUse is a use's page in the code repo (scene 7 of the draft-promote mockup): the pipeline's graph,
// read-only, and the card of what starts it here, which belongs to this repo and saves at once.
func PipelineSharedUse(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	code := ctx.Repo.Repository
	ctx.Data["Title"] = t.Name
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	if !setSharedPageList(ctx) {
		return
	}
	use, ciPerm, ok := sharedUseOf(ctx, t)
	if !ok {
		return
	}
	ctx.Data["SharedUse"], ctx.Data["ListUse"] = use, t.ID
	ctx.Data["SharedUseLink"] = sharedUseLink(code, t.ID)

	var params []pipeline.Param
	var paramsKnown bool
	if use.CI != nil {
		source, errs, err := anorak_service.ResolveTriggerSource(ctx, code, anorak_service.TriggerOptionsOf(t))
		if err != nil {
			ctx.ServerError("ResolveTriggerSource", err)
			return
		}
		if len(errs) > 0 {
			use.SourceErr = errs[0].Message
		}
		params, paramsKnown = source.Params, source.Params != nil
		if use.ReadCI && use.File != "" && source.CommitSHA != "" && !setSharedGraph(ctx, use, ciPerm, source.CommitSHA) {
			return
		}
	}
	card, ok := sharedCardOf(ctx, t, use, params, paramsKnown)
	if !ok {
		return
	}
	b, err := json.Marshal(card)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["SharedCard"] = string(b)
	if !setWebhookPanel(ctx, code, t) {
		return
	}
	ctx.HTML(http.StatusOK, tplPipelineShared)
}

// setSharedPageList fills the list beside a use's page as the Pipelines page shows it.
func setSharedPageList(ctx *context.Context) bool {
	site, unreadable, ok := codePipelineSite(ctx)
	if !ok {
		return false
	}
	if site == nil {
		setFilesOnlyLine(ctx, unreadable)
		return setCodeWorkflowFiles(ctx, ctx.Repo.RepoLink+"/pipelines", "", url.Values{}, false)
	}
	ctx.Data["PipelineSite"] = site
	return setPageList(ctx, "") && setStoreFoot(ctx, site)
}

// sharedUseOf looks up what the use's page shows of its pipeline repo for the viewer: its name only when the code repo
// may still use it, as the Triggers page showed it, and its graph only to readers of its code.
func sharedUseOf(ctx *context.Context, t *anorak_model.Trigger) (*sharedUse, access_model.Permission, bool) {
	code := ctx.Repo.Repository
	use := &sharedUse{
		Trigger: t, File: t.PipelineFile(),
		CanEdit: ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, code),
		CanRun:  ctx.IsSigned && !code.IsArchived && anorak_service.CanRunTrigger(ctx.Repo.Permission, t),
	}
	if t.HasStageLine() {
		use.Files = pipeline.FormatStages(t.Stages)
	}
	visible, err := anorak_service.ListVisiblePipelineRepos(ctx, code)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return nil, access_model.Permission{}, false
	}
	var perm access_model.Permission
	if i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID }); i >= 0 {
		use.CI = visible[i]
		if perm, err = access_model.GetDoerRepoPermission(ctx, use.CI, ctx.Doer); err != nil {
			ctx.ServerError("GetDoerRepoPermission", err)
			return nil, perm, false
		}
		use.ReadCI = perm.CanRead(unit.TypeCode)
	}
	store, err := anorak_model.OwnStoreOf(ctx, code.ID)
	if err != nil {
		ctx.ServerError("OwnStoreOf", err)
		return nil, perm, false
	}
	use.Extra = store != nil && store.ID == t.CIRepoID
	switch {
	case use.CI == nil || !use.ReadCI:
	case use.Extra:
		if use.File != "" {
			use.EditLink = code.Link() + "/pipelines?file=" + url.QueryEscape(use.File)
		}
	default:
		q := url.Values{}
		switch t.CIRefType {
		case anorak_model.CIRefBranch, anorak_model.CIRefTag:
			if t.CIRef != "" {
				q.Set("ref_type", string(t.CIRefType))
				q.Set("ref", t.CIRef)
			}
		}
		if use.File != "" {
			q.Set("file", use.File)
		}
		use.EditLink = use.CI.Link() + "/pipelines"
		if len(q) > 0 {
			use.EditLink += "?" + q.Encode()
		}
		if use.File != "" {
			if use.UsedBy, err = anorak_service.UsedByRepos(ctx, ctx.Doer, use.CI, use.File); err != nil {
				ctx.ServerError("UsedByRepos", err)
				return nil, perm, false
			}
		}
	}
	return use, perm, true
}

// setSharedGraph draws the use's pipeline file at commit, read-only, on the pipeline repo's own site, whose node pages
// its nodes open, with this use's run.
func setSharedGraph(ctx *context.Context, use *sharedUse, perm access_model.Permission, commit string) bool {
	site := &pipelineSite{Repo: use.CI, Perm: perm, Link: use.CI.Link() + "/pipelines"}
	listSite := ctx.Data["PipelineSite"]
	ctx.Data["PipelineSite"] = site // the graph and trace helpers read the site of the file they draw
	defer func() { ctx.Data["PipelineSite"] = listSite }()
	ref := anorak_service.PipelineRef{Type: "commit", Name: commit, Commit: commit}
	view, ok := readPipelineFileView(ctx, site, ref, use.File, nil, 0)
	if !ok {
		return false
	}
	ctx.Data["GraphFile"], ctx.Data["SharedFile"] = view, view
	ctx.Data["GraphNodeLink"] = site.Link + "/" + util.PathEscapeSegments(use.File) + "/{node}?" + site.RefQuery(ref.Type, ref.Name)
	runs, err := anorak_service.UseRun(ctx, ctx.Doer, ctx.Repo.Repository, use.CI, use.Trigger, ctx.FormInt64("run"))
	if errors.Is(err, util.ErrNotExist) && ctx.FormInt64("run") == 0 {
		return true // no run yet, or its latest is one nobody draws, like a debug run
	} else if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return false
	} else if err != nil {
		ctx.ServerError("UseRun", err)
		return false
	}
	ctx.Data["SelectedRuns"], ctx.Data["TracePicked"] = runs, ctx.FormInt64("run") != 0
	return setLastRunTrace(ctx, use.File, runs)
}

func sharedCardOf(ctx *context.Context, t *anorak_model.Trigger, use *sharedUse, params []pipeline.Param, paramsKnown bool) (*sharedUseCard, bool) {
	content, err := anorak_service.UseOnContent(t.Events)
	if err != nil {
		ctx.ServerError("UseOnContent", err)
		return nil, false
	}
	link := sharedUseLink(ctx.Repo.Repository, t.ID)
	card := &sharedUseCard{
		Version: t.Version, OnLink: link + "/on", SaveLink: link, CanEdit: use.CanEdit,
		EventsEditable: anorak_service.UseEventsEditable(t),
		View:           pipeline.PipelineOn.Read(content),
		Events:         startsOnEvents(ctx, pipeline.PipelineOn),
		Name:           t.Name, CancelOlder: t.CancelOlder,
		RefType: string(t.CIRefType), Ref: t.CIRef, ParamsKnown: paramsKnown,
		On: t.Enabled, SwitchLink: ctx.Repo.RepoLink + "/triggers/" + strconv.FormatInt(t.ID, 10) + "/",
		Branches: []string{}, Tags: []string{}, Params: sharedParams(params, t.Params),
		Texts: map[string]string{},
	}
	if !use.CanEdit { // the values are the admins' to see; the names come from a file only its readers see
		card.ParamsHidden, card.Params = true, []sharedParam{}
	}
	for _, rt := range []anorak_model.CIRefType{anorak_model.CIRefBranch, anorak_model.CIRefTag, anorak_model.CIRefNewestTag} {
		card.RefTypes = append(card.RefTypes, sharedRefType{Value: string(rt), Label: ctx.Locale.TrString("repo.pipelines_shared_ref_" + string(rt))})
	}
	if use.CI != nil {
		card.DefaultBranch = use.CI.DefaultBranch
		if use.CanEdit {
			if card.Branches, err = branchNames(ctx, use.CI.ID); err != nil {
				ctx.ServerError("FindBranchNames", err)
				return nil, false
			}
			if card.Tags, err = repo_model.GetTagNamesByRepoID(ctx, use.CI.ID); err != nil {
				ctx.ServerError("GetTagNamesByRepoID", err)
				return nil, false
			}
		}
	}
	for _, k := range startsOnTexts {
		card.Texts[k] = ctx.Locale.TrString("repo.pipelines_starts_on_" + k)
	}
	for _, k := range sharedTexts {
		card.Texts[k] = ctx.Locale.TrString("repo.pipelines_shared_" + k)
	}
	return card, true
}

// sharedParams are the settings a use's pipeline takes, with the use's values, else the defaults.
func sharedParams(params []pipeline.Param, values map[string]any) []sharedParam {
	out := make([]sharedParam, 0, len(params))
	for _, f := range pipelineParamFields(params, values) {
		out = append(out, sharedParam{Name: f.Name, Type: string(f.Type), Description: f.Description, Required: f.Required, Choices: f.Choices, Value: f.Value})
	}
	return out
}

// sharedSaveRequest is a save of the card's Version, Settings, name and newer-run choice; check only resolves the
// version and answers the settings it takes.
type sharedSaveRequest struct {
	Version     int64             `json:"version"`
	Name        string            `json:"name"`
	CancelOlder bool              `json:"cancel_older"`
	RefType     string            `json:"ref_type"`
	Ref         string            `json:"ref"`
	Params      map[string]string `json:"params"`
	Check       bool              `json:"check"`
}

// PipelineSharedUsePost saves the card's Version and Settings at once, as the use belongs to the repository.
func PipelineSharedUsePost(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	var req sharedSaveRequest
	if err := json.NewDecoder(ctx.Req.Body).Decode(&req); err != nil {
		ctx.JSONError(err.Error())
		return
	}
	opts := anorak_service.TriggerOptionsOf(t)
	opts.Version, opts.Name, opts.CancelOlder = req.Version, req.Name, req.CancelOlder
	opts.CIRefType, opts.CIRef = anorak_model.CIRefType(req.RefType), req.Ref
	opts.Params = map[string]any{}
	for k, v := range req.Params {
		if v != "" { // an empty field is left out, so a default or "is required" applies
			opts.Params[k] = v
		}
	}
	if req.Check {
		source, errs, err := anorak_service.ResolveTriggerSource(ctx, ctx.Repo.Repository, opts)
		if err != nil {
			ctx.ServerError("ResolveTriggerSource", err)
			return
		}
		ctx.JSON(http.StatusOK, map[string]any{"params": sharedParams(source.Params, opts.Params), "params_known": source.Params != nil, "errors": sharedFieldErrors(errs)})
		return
	}
	saved, err := anorak_service.UpdateTrigger(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t.ID, opts)
	if !sharedSaveAnswer(ctx, t, err) {
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"version": saved.Version, "name": saved.Name})
}

// sharedOnRequest is an edit of the card's events, made on its on: as the Starts on form makes it.
type sharedOnRequest struct {
	Version int64                     `json:"version"`
	OnOps   []anorak_service.OnEditOp `json:"on_ops"`
}

// PipelineSharedUseOnPost saves an edit of a use's events at once and answers them as the form draws them.
func PipelineSharedUseOnPost(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	var req sharedOnRequest
	if err := json.NewDecoder(ctx.Req.Body).Decode(&req); err != nil {
		ctx.JSONError(err.Error())
		return
	}
	saved, err := anorak_service.EditUseEvents(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t.ID, req.Version, req.OnOps)
	if !sharedSaveAnswer(ctx, t, err) {
		return
	}
	content, err := anorak_service.UseOnContent(saved.Events)
	if err != nil {
		ctx.ServerError("UseOnContent", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"version": saved.Version, "on": pipeline.PipelineOn.Read(content)})
}

// sharedSaveAnswer answers a refused save: a use changed meanwhile with its current state, field errors by field.
func sharedSaveAnswer(ctx *context.Context, t *anorak_model.Trigger, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, anorak_service.ErrTriggerChanged) {
		current, gerr := anorak_model.GetTrigger(ctx, ctx.Repo.Repository.ID, t.ID)
		if gerr != nil {
			ctx.ServerError("GetTrigger", gerr)
			return false
		}
		content, cerr := anorak_service.UseOnContent(current.Events)
		if cerr != nil {
			ctx.ServerError("UseOnContent", cerr)
			return false
		}
		ctx.JSON(http.StatusConflict, map[string]any{
			"errorMessage": ctx.Locale.TrString("repo.pipelines_shared_changed"), "version": current.Version, "on": pipeline.PipelineOn.Read(content),
			"name": current.Name, "cancel_older": current.CancelOlder, "ref_type": current.CIRefType, "ref": current.CIRef, "params": current.Params,
		})
		return false
	}
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		ctx.JSON(http.StatusBadRequest, map[string]any{"errorMessage": errs.Error(), "errors": sharedFieldErrors(errs)})
		return false
	}
	if inFile, ok := errors.AsType[*anorak_service.StartRuleInFileError](err); ok {
		ctx.JSONError(inFile.Error())
		return false
	}
	if errors.Is(err, util.ErrInvalidArgument) {
		ctx.JSONError(err.Error())
		return false
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return false
	}
	ctx.ServerError("SaveUse", err)
	return false
}

// sharedFieldErrors keys errors by the card's fields: name, ci_ref, params.<name>, or "" for the rest.
func sharedFieldErrors(errs pipeline.FieldErrors) map[string]string {
	out := map[string]string{}
	for _, e := range errs {
		key := e.Field
		switch {
		case key == "name", key == "ci_ref", key == "ci_ref_type":
		case strings.HasPrefix(key, "params.") && key != "params.":
		default:
			key = ""
		}
		if out[key] == "" {
			out[key] = e.Message
		} else {
			out[key] += "; " + e.Message
		}
	}
	return out
}

// sharedRow is a use in the list's Shared section.
type sharedRow struct {
	ID     int64
	Name   string
	From   string // the pipeline repo, only while the code repo may use it, as the Triggers page named it
	Extra  string // an extra start rule: the own pipeline file it also starts
	Events string
	Dot    string
	Link   string
}

// setSharedRows fills the list's Shared section of a code repo: the pipelines it uses from pipeline repos, and the
// extra start rules of its own pipelines.
func setSharedRows(ctx *context.Context) bool {
	code := ctx.Repo.Repository
	triggers, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		ctx.ServerError("ListTriggers", err)
		return false
	}
	visible, err := anorak_service.ListVisiblePipelineRepos(ctx, code)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return false
	}
	store, err := anorak_model.OwnStoreOf(ctx, code.ID)
	if err != nil {
		ctx.ServerError("OwnStoreOf", err)
		return false
	}
	latest, err := anorak_model.LatestShownRuns(ctx, code.ID)
	if err != nil {
		ctx.ServerError("LatestRuns", err)
		return false
	}
	rows := []sharedRow{}
	for _, t := range triggers {
		if t.IsFileOwned() {
			continue
		}
		row := sharedRow{ID: t.ID, Name: t.Name, Events: eventsSummary(ctx, t.Events), Link: sharedUseLink(code, t.ID)}
		if store != nil && t.CIRepoID == store.ID {
			row.Extra = fileStemOf(t.PipelineFile())
		} else if i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID }); i >= 0 {
			row.From = visible[i].FullName()
		}
		if r := latest[t.ID]; r != nil {
			switch r.Status {
			case anorak_model.RunSuccess:
				row.Dot = "ok"
			case anorak_model.RunFailure, anorak_model.RunCancelled:
				row.Dot = "fail"
			default:
				row.Dot = "run"
			}
		}
		rows = append(rows, row)
	}
	ctx.Data["SharedRows"] = rows
	ctx.Data["CanUseShared"] = ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, code)
	return true
}
