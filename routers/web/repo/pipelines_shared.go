// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"html/template"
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
	"gitea.dev/modules/base"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineShared templates.TplName = "repo/pipelines/shared"

// sharedUseLink is a use's page in its code repo: a shared pipeline it uses.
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
	ReadCI    bool                   // the viewer reads the pipeline repo's code, so its graph shows
	File      string                 // "" for an older line of several files
	Files     string                 // that line, which no longer runs
	FileLink  string                 // the file's page in its pipeline repo at the ref the use runs, for readers of that repo
	UsedBy    int
	CanEdit   bool
	CanRun    bool
	SourceErr string // why its version doesn't resolve
}

// sharedUpdate is what a pinned use's pipeline repo promoted since its version.
type sharedUpdate struct {
	From  sharedVersion   `json:"from"`
	To    sharedVersion   `json:"to"`
	Newer []sharedVersion `json:"newer"`
}

// sharedVersion is a version of the use's pipeline repo as the card names it.
type sharedVersion struct {
	Commit   string `json:"commit"`
	Number   int    `json:"number"`
	Note     string `json:"note"`
	By       string `json:"by,omitempty"`
	WhenUnix int64  `json:"when_unix"`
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
	View           *pipeline.OnView  `json:"view"`
	Events         []startsOnEvent   `json:"events"`
	Name           string            `json:"name"`
	CancelOlder    bool              `json:"cancel_older"`
	RefType        string            `json:"ref_type"`
	Ref            string            `json:"ref"`
	AskUpdates     bool              `json:"ask_updates"`
	CIName         string            `json:"ci_name"`
	Production     *sharedVersion    `json:"production,omitempty"` // production's newest version, to readers of the pipeline repo
	Pinned         *sharedVersion    `json:"pinned,omitempty"`     // the version a pinned use runs, to them
	HistoryLink    string            `json:"history_link,omitempty"`
	Update         *sharedUpdate     `json:"update,omitempty"` // newer versions a pinned use doesn't run, to readers of the pipeline repo
	UpdateLink     string            `json:"update_link"`
	OpenUpdate     bool              `json:"open_update,omitempty"` // ?update=1, as Home's line links it
	OpenTry        bool              `json:"open_try,omitempty"`    // ?try=1 too: Home's Try it first, which lands on the try
	Params         []sharedParam     `json:"params"`
	ParamsKnown    bool              `json:"params_known"`  // the version resolved, so Params are the file's
	ParamsHidden   bool              `json:"params_hidden"` // only admins see a use's settings, as the Triggers page showed them
	On             bool              `json:"on"`
	SwitchLink     string            `json:"switch_link"` // enable or disable appended, as the Starts on page's switch
	ChangeLink     string            `json:"change_link"`
	ActivityLink   string            `json:"activity_link"`
	StopLink       string            `json:"stop_link"`               // the use's delete; on its linked file's page the switch to the file's own start rule
	OwnRuleLink    string            `json:"own_rule_link,omitempty"` // that file's own Starts on page, there
	Texts          map[string]string `json:"texts"`
}

// sharedTexts are the card's strings, each repo.pipelines_shared_<key>; the event cards' come from the Starts on page's.
var sharedTexts = []string{
	"settings", "settings_unknown", "save", "saved", "changed", "events_locked", "name", "settings_hidden",
	"runs_here", "tab_starts_on", "tab_status", "change", "activity", "stop_using", "own_rule",
	"updates", "updates_auto", "updates_ask", "updates_stay", "updates_auto_hint", "updates_ask_hint", "updates_stay_hint",
	"updates_stay_unknown", "updates_ask_hint_unknown", "updates_stay_hint_unknown",
	"updates_tag", "updates_pattern", "updates_now", "updates_promoted", "updates_promoted_by", "updates_gone", "version_history",
	"update_one", "update_many", "update_since", "update_version", "update_to", "update_see", "update_heading", "update_new_file", "update_deleted",
	"update_renamed_from", "update_no_newline", "update_too_large", "update_more", "update_new_setting", "update_live", "update_go", "cancel",
	"update_try", "update_try_again", "update_try_on", "update_try_branches", "update_try_pulls", "update_try_tags", "update_trying",
	"update_tried", "update_try_success", "update_try_failure", "update_try_cancelled", "update_try_running", "update_open_run",
}

// PipelineSharedUse is the page of a use in the code repo (mockup one-row-per-file.html, scene 5): its pipeline's page as
// every pipeline has it, read-only at the version the use runs, with the This repo tab. The use that stands in for a
// linked pipeline repository's file opens on that file's page instead.
func PipelineSharedUse(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	if page, ok := foldedUsePage(ctx, t); !ok {
		return
	} else if page != "" {
		ctx.Redirect(page)
		return
	}
	ctx.Data["Title"] = util.IfZero(t.PipelineFile(), t.Name)
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	if !setSharedPageList(ctx) {
		return
	}
	ctx.Data["ListUse"] = t.ID
	use, ciPerm, commit, ok := setUseTab(ctx, t, "")
	if !ok {
		return
	}
	if use.ReadCI && use.File != "" && commit != "" && !setSharedGraph(ctx, use, ciPerm, commit) {
		return
	}
	ctx.HTML(http.StatusOK, tplPipelineShared)
}

// foldedUseOf is the use the page of file on a code repo's site shows in place of the file's own start rule.
func foldedUseOf(ctx *context.Context, site *pipelineSite, file string) (*anorak_model.Trigger, bool) {
	if site.Code == nil {
		return nil, true
	}
	triggers, err := anorak_model.ListTriggers(ctx, site.Code.ID)
	if err != nil {
		ctx.ServerError("ListTriggers", err)
		return nil, false
	}
	t := anorak_service.FoldedUse(triggers, site.Repo, file)
	if t == nil {
		return nil, true
	}
	if may, _, err := anorak_service.CanUsePipelineRepo(ctx, site.Code, site.Repo); err != nil {
		ctx.ServerError("CanUsePipelineRepo", err)
		return nil, false
	} else if !may {
		return nil, true // one it may no longer use keeps its own page, which says so
	}
	return t, true
}

// foldedUsePage is the page of its file that t opens on when it is that file's folded use, in a linked pipeline repo the
// doer reads, with the run, update and try its own address asked for; "" for any other use, which has its own page.
func foldedUsePage(ctx *context.Context, t *anorak_model.Trigger) (string, bool) {
	links, _, err := codeLinks(ctx)
	if err != nil {
		ctx.ServerError("codeLinks", err)
		return "", false
	}
	i := slices.IndexFunc(links, func(l codeLink) bool { return l.Repo.ID == t.CIRepoID })
	if i < 0 {
		return "", true
	}
	site := &pipelineSite{Repo: links[i].Repo, Code: ctx.Repo.Repository}
	if use, ok := foldedUseOf(ctx, site, t.PipelineFile()); !ok || use == nil || use.ID != t.ID {
		return "", ok
	}
	q := url.Values{"ci": {links[i].Repo.FullName()}, "file": {t.PipelineFile()}}
	for _, k := range []string{"run", "update", "try"} {
		if v := ctx.FormString(k); v != "" {
			q.Set(k, v)
		}
	}
	if ctx.FormBool("update") {
		q.Set("tab", "repo")
	}
	return ctx.Repo.RepoLink + "/pipelines?" + q.Encode(), true
}

// useStartsOnCard is the graph's Starts on card on a use's page: what starts it in this repository, set on This repo.
func useStartsOnCard(ctx *context.Context, t *anorak_model.Trigger) *startsOnCardData {
	action := "repo.pipelines_starts_on_view"
	if ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, ctx.Repo.Repository) {
		action = "repo.pipelines_starts_on_edit"
	}
	return &startsOnCardData{Summary: eventsSummary(ctx, t.Events), Link: "#pb-pane-repo", Action: ctx.Locale.TrString(action)}
}

// setUseTab fills the This repo tab of t's page: the card of what this repository decides about it, its notes and its
// webhook address. ownRule is the file's own Starts on page on the page of the linked file t stands in for, where Stop
// using leaves the file to that rule. It returns the commit t runs, "" when it doesn't resolve.
func setUseTab(ctx *context.Context, t *anorak_model.Trigger, ownRule string) (_ *sharedUse, _ access_model.Permission, commit string, _ bool) {
	code := ctx.Repo.Repository
	use, ciPerm, ok := sharedUseOf(ctx, t)
	if !ok {
		return nil, ciPerm, "", false
	}
	ctx.Data["SharedUse"], ctx.Data["SharedUseOff"], ctx.Data["UseFolded"] = use, useOffText(ctx, t.OffReason), ownRule != ""
	ctx.Data["StartsOnLine"] = eventsSummary(ctx, t.Events)
	ctx.Data["UseTabOpen"] = ctx.FormString("tab") == "repo" || ctx.FormBool("update")

	var params []pipeline.Param
	var paramsKnown bool
	if use.CI != nil {
		source, errs, err := anorak_service.ResolveTriggerSource(ctx, code, anorak_service.TriggerOptionsOf(t))
		if err != nil {
			ctx.ServerError("ResolveTriggerSource", err)
			return nil, ciPerm, "", false
		}
		if len(errs) > 0 {
			use.SourceErr = errs[0].Message
		}
		params, paramsKnown, commit = source.Params, source.Params != nil, source.CommitSHA
	}
	card, ok := sharedCardOf(ctx, t, use, params, paramsKnown)
	if !ok {
		return nil, ciPerm, "", false
	}
	link := sharedUseLink(code, t.ID)
	card.StopLink = fmt.Sprintf("%s/triggers/%d/delete", code.Link(), t.ID)
	if ownRule != "" {
		card.StopLink, card.OwnRuleLink = link+"/to-linked", ownRule
	}
	b, err := json.Marshal(card)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return nil, ciPerm, "", false
	}
	ctx.Data["SharedCard"] = string(b)
	if use.ReadCI && ownRule == "" { // on its linked file's page the file's own chips say them
		ctx.Data["UseRuns"] = useRunsChip(ctx, t, use.CI, card, commit)
	}
	if card.Update != nil {
		ctx.Data["UseUpdate"] = card.Update.To.Number
	}
	return use, ciPerm, commit, setWebhookPanel(ctx, code, t)
}

// useRunsChip says in the head of a use's own page which version of its pipeline the read-only graph shows.
func useRunsChip(ctx *context.Context, t *anorak_model.Trigger, ci *repo_model.Repository, card *sharedUseCard, commit string) template.HTML {
	switch {
	case t.CIRefType == anorak_model.CIRefVersion && card.Pinned != nil:
		return ctx.Locale.Tr("repo.pipelines_shared_runs_version", card.Pinned.Number)
	case anorak_service.FollowsProduction(t, ci) && card.Production != nil:
		return ctx.Locale.Tr("repo.pipelines_shared_runs_version", card.Production.Number)
	case anorak_service.FollowsProduction(t, ci):
		return ctx.Locale.Tr("repo.pipelines_shared_runs_branch", ci.DefaultBranch)
	case t.CIRefType == anorak_model.CIRefTag:
		return ctx.Locale.Tr("repo.pipelines_shared_runs_tag", t.CIRef)
	case t.CIRefType == anorak_model.CIRefNewestTag:
		return ctx.Locale.Tr("repo.pipelines_shared_runs_newest_tag", t.CIRef)
	case t.CIRefType == anorak_model.CIRefBranch:
		return ctx.Locale.Tr("repo.pipelines_shared_runs_branch", t.CIRef)
	case commit != "":
		return ctx.Locale.Tr("repo.pipelines_shared_runs_commit", base.ShortSha(commit))
	}
	return ""
}

// setSharedPageList fills the list beside a use's page as the Pipelines page shows it.
func setSharedPageList(ctx *context.Context) bool {
	site, unreadable, ok := codePipelineSite(ctx)
	if !ok {
		return false
	}
	if site == nil {
		return setFilesOnlyLine(ctx, unreadable) && setCodeWorkflowFiles(ctx, ctx.Repo.RepoLink+"/pipelines", "", url.Values{}, false)
	}
	ctx.Data["PipelineSite"] = site
	return setPageList(ctx, "")
}

// sharedUseOf looks up what the use's page shows of its pipeline repo for the viewer: its name only when the code repo
// may still use it, as the Triggers page showed it, and its graph only to readers of its code.
func sharedUseOf(ctx *context.Context, t *anorak_model.Trigger) (*sharedUse, access_model.Permission, bool) {
	code := ctx.Repo.Repository
	use := &sharedUse{
		Trigger: t, File: t.PipelineFile(),
		CanEdit: ctx.IsSigned && anorak_service.CanEditTriggers(ctx.Repo.Permission, code),
		CanRun:  ctx.IsSigned && !code.IsArchived && anorak_service.CanRunTrigger(ctx.Repo.Permission),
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
	use.CanRun = use.CanRun && use.CI != nil // a run of a pipeline repo it may no longer use would only fail
	switch {
	case use.CI == nil || !use.ReadCI:
	default:
		q := url.Values{}
		switch t.CIRefType {
		case anorak_model.CIRefTag:
			q.Set("ref_type", string(t.CIRefType))
			q.Set("ref", t.CIRef)
		case anorak_model.CIRefVersion:
			q.Set("ref_type", "commit")
			q.Set("ref", t.CIRef)
		}
		if use.File != "" {
			q.Set("file", use.File)
		}
		use.FileLink = use.CI.Link() + "/pipelines"
		if len(q) > 0 {
			use.FileLink += "?" + q.Encode()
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
// its nodes open, with this use's run, and fills the Details side beside it.
func setSharedGraph(ctx *context.Context, use *sharedUse, perm access_model.Permission, commit string) bool {
	site := &pipelineSite{Repo: use.CI, Perm: perm, Link: use.CI.Link() + "/pipelines"}
	listSite := ctx.Data["PipelineSite"]
	ctx.Data["PipelineSite"] = site // the graph and trace helpers read the site of the file they draw
	defer func() { ctx.Data["PipelineSite"] = listSite }()
	ref := anorak_service.PipelineRef{Type: "commit", Name: commit, Commit: commit}
	view, ok := readPipelineFileView(ctx, site, ref, use.File, nil, 0, useStartsOnCard(ctx, use.Trigger))
	if !ok {
		return false
	}
	ctx.Data["GraphFile"], ctx.Data["PipelineFile"] = view, view
	ctx.Data["DetailsSite"], ctx.Data["DetailsRef"] = site, ref
	ctx.Data["GraphNodeLink"] = site.Link + "/" + util.PathEscapeSegments(use.File) + "/{node}?" + site.RefQuery(ref.Type, ref.Name)
	started := &anorak_service.PipelineFileTrigger{Repo: ctx.Repo.Repository, Trigger: use.Trigger, CanRun: use.CanRun}
	for _, ev := range use.Trigger.Events {
		if et := anorak_service.GetEventType(ev.Type); et != nil && !slices.Contains(started.Events, et) {
			started.Events = append(started.Events, et)
		}
	}
	triggers := []*anorak_service.PipelineFileTrigger{started}
	if use.CanRun {
		ctx.Data["RunnableTriggers"] = runNowItems(ctx, use.CI, triggers)
	}
	runs, err := anorak_service.UseRun(ctx, ctx.Doer, ctx.Repo.Repository, use.CI, use.Trigger, ctx.FormInt64("run"))
	if errors.Is(err, util.ErrNotExist) && ctx.FormInt64("run") == 0 {
		ctx.Data["SelectedRuns"] = &anorak_service.PipelineFileRuns{Triggers: triggers} // no run yet, or its latest is one nobody draws, like a debug run
		return true
	} else if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return false
	} else if err != nil {
		ctx.ServerError("UseRun", err)
		return false
	}
	runs.Triggers = triggers
	ctx.Data["SelectedRuns"], ctx.Data["TracePicked"] = runs, ctx.FormInt64("run") != 0
	return setLastRunTrace(ctx, use.File, runs)
}

func sharedCardOf(ctx *context.Context, t *anorak_model.Trigger, use *sharedUse, params []pipeline.Param, paramsKnown bool) (*sharedUseCard, bool) {
	events := t.Events
	if !use.CanEdit { // what an event fills the settings with is as much the admins' to see as the settings
		events = make([]*anorak_model.EventConfig, len(t.Events))
		for i, ev := range t.Events {
			shown := *ev
			shown.Inputs = nil
			events[i] = &shown
		}
	}
	view, err := anorak_service.UseOnView(events)
	if err != nil {
		ctx.ServerError("UseOnView", err)
		return nil, false
	}
	link := sharedUseLink(ctx.Repo.Repository, t.ID)
	card := &sharedUseCard{
		Version: t.Version, OnLink: link + "/on", SaveLink: link, CanEdit: use.CanEdit,
		EventsEditable: anorak_service.UseEventsEditable(t),
		View:           view,
		Events:         startsOnEvents(ctx, pipeline.PipelineOn),
		Name:           t.Name, CancelOlder: t.CancelOlder,
		RefType: string(t.CIRefType), Ref: t.CIRef, AskUpdates: t.AskUpdates, ParamsKnown: paramsKnown,
		On: t.Enabled, SwitchLink: ctx.Repo.RepoLink + "/triggers/" + strconv.FormatInt(t.ID, 10) + "/",
		ChangeLink: link + "/edit", ActivityLink: ctx.Repo.RepoLink + "/triggers/" + strconv.FormatInt(t.ID, 10) + "/history",
		Params: sharedParams(params, t.Params), UpdateLink: link + "/update", OpenUpdate: ctx.FormBool("update"), OpenTry: ctx.FormBool("try"),
		Texts: map[string]string{},
	}
	if !use.CanEdit { // the values are the admins' to see; the names come from a file only its readers see
		card.ParamsHidden, card.Params = true, []sharedParam{}
	}
	if use.CI != nil && use.ReadCI { // its versions' notes and people are the pipeline repo's
		card.CIName = use.CI.FullName()
		card.HistoryLink = use.CI.Link() + "/pipelines/history"
		if use.File != "" {
			card.HistoryLink += "?file=" + url.QueryEscape(use.File)
		}
		production, err := anorak_service.ProductionVersion(ctx, use.CI)
		if err != nil {
			ctx.ServerError("ProductionVersion", err)
			return nil, false
		}
		card.Production = sharedVersionOf(production)
		if t.CIRefType == anorak_model.CIRefVersion {
			pinned, err := anorak_service.VersionAt(ctx, use.CI, t.CIRef)
			if err != nil && !errors.Is(err, util.ErrNotExist) {
				ctx.ServerError("VersionAt", err)
				return nil, false
			}
			card.Pinned = sharedVersionOf(pinned)
			u, err := anorak_service.PendingUseUpdate(ctx, use.CI, t)
			if err != nil {
				ctx.ServerError("PendingUseUpdate", err)
				return nil, false
			}
			if u.Pending() {
				card.Update = sharedUpdateOf(u)
			}
		}
	}
	for _, k := range startsOnTexts {
		card.Texts[k] = ctx.Locale.TrString("repo.pipelines_starts_on_" + k)
	}
	for _, k := range sharedTexts {
		card.Texts[k] = ctx.Locale.TrString("repo.pipelines_shared_" + k)
	}
	card.Texts["manual_only"] = ctx.Locale.TrString("repo.pipelines_files_starts_on_manual")
	return card, true
}

func sharedUpdateOf(u anorak_service.UseUpdate) *sharedUpdate {
	out := &sharedUpdate{From: *sharedVersionOf(u.From), To: *sharedVersionOf(u.To), Newer: make([]sharedVersion, 0, len(u.Newer))}
	for _, v := range u.Newer {
		out.Newer = append(out.Newer, *sharedVersionOf(v))
	}
	return out
}

func sharedVersionOf(v *anorak_service.Version) *sharedVersion {
	if v == nil {
		return nil
	}
	return &sharedVersion{Commit: v.Commit, Number: v.Number, Note: v.Note, By: v.ByName, WhenUnix: v.When.Unix()}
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
	Ref         string            `json:"ref"` // for a version, "" pins production's newest
	AskUpdates  bool              `json:"ask_updates"`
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
	opts.CIRefType, opts.CIRef, opts.AskUpdates = anorak_model.CIRefType(req.RefType), req.Ref, req.AskUpdates
	if opts.CIRefType == anorak_model.CIRefVersion && opts.CIRef == "" {
		if ci, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID); err == nil {
			opts.CIRef, _ = anorak_service.ResolveCIRef(ctx, ci, anorak_model.CIRefBranch, "") // a repo gone or empty refuses below
		} else if !repo_model.IsErrRepoNotExist(err) {
			ctx.ServerError("GetRepositoryByID", err)
			return
		}
	}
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
	answer := map[string]any{"version": saved.Version, "name": saved.Name, "ref": saved.CIRef}
	if saved.CIRefType == anorak_model.CIRefVersion {
		if pinned, ok := readablePinned(ctx, saved); !ok {
			return
		} else if pinned != nil {
			answer["pinned"] = pinned
		}
	}
	ctx.JSON(http.StatusOK, answer)
}

// readablePinned is the version a pinned use runs, nil to whom can't read its pipeline repo's code.
func readablePinned(ctx *context.Context, t *anorak_model.Trigger) (*sharedVersion, bool) {
	ci, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, true
	} else if err != nil {
		ctx.ServerError("GetRepositoryByID", err)
		return nil, false
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, ci, ctx.Doer)
	if err != nil {
		ctx.ServerError("GetDoerRepoPermission", err)
		return nil, false
	}
	if !perm.CanRead(unit.TypeCode) {
		return nil, true
	}
	v, err := anorak_service.VersionAt(ctx, ci, t.CIRef)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		ctx.ServerError("VersionAt", err)
		return nil, false
	}
	return sharedVersionOf(v), true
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
	view, err := anorak_service.UseOnView(saved.Events)
	if err != nil {
		ctx.ServerError("UseOnView", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"version": saved.Version, "on": view})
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
		view, cerr := anorak_service.UseOnView(current.Events)
		if cerr != nil {
			ctx.ServerError("UseOnView", cerr)
			return false
		}
		ctx.JSON(http.StatusConflict, map[string]any{
			"errorMessage": ctx.Locale.TrString("repo.pipelines_shared_changed"), "version": current.Version, "on": view,
			"name": current.Name, "cancel_older": current.CancelOlder, "ref_type": current.CIRefType, "ref": current.CIRef, "ask_updates": current.AskUpdates, "params": current.Params,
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

// PipelineSharedUseUpdate answers the update dialog of a pinned use: what production changes in its pipeline since
// its version, and the settings production takes with the use's values, those its version didn't take marked new.
func PipelineSharedUseUpdate(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	use, _, ok := sharedUseOf(ctx, t)
	if !ok {
		return
	}
	if use.CI == nil || !use.ReadCI || t.CIRefType != anorak_model.CIRefVersion {
		ctx.JSONErrorNotFound()
		return
	}
	u, err := anorak_service.PendingUseUpdate(ctx, use.CI, t)
	if err != nil {
		ctx.ServerError("PendingUseUpdate", err)
		return
	} else if !u.Pending() {
		ctx.JSONErrorNotFound()
		return
	}
	files, more, err := anorak_service.UseUpdateFiles(ctx, use.CI, t, u.From.Commit, u.To.Commit)
	if err != nil {
		ctx.ServerError("UseUpdateFiles", err)
		return
	}
	at := func(commit string) []pipeline.Param {
		opts := anorak_service.TriggerOptionsOf(t)
		opts.CIRef = commit
		source, _, err := anorak_service.ResolveTriggerSource(ctx, ctx.Repo.Repository, opts)
		if err != nil {
			ctx.ServerError("ResolveTriggerSource", err)
			return nil
		}
		return source.Params
	}
	before := at(u.From.Commit)
	if ctx.Written() {
		return
	}
	after := at(u.To.Commit)
	if ctx.Written() {
		return
	}
	added := []string{}
	for _, p := range after {
		if !slices.ContainsFunc(before, func(b pipeline.Param) bool { return b.Name == p.Name }) {
			added = append(added, p.Name)
		}
	}
	answer := map[string]any{
		"update": sharedUpdateOf(u), "files": files, "more": more,
		"params": sharedParams(after, t.Params), "params_known": after != nil, "new_params": added,
	}
	if ok := setUpdateTry(ctx, t, u.To.Commit, answer); !ok {
		return
	}
	ctx.JSON(http.StatusOK, answer)
}

// setUpdateTry adds Try it first to the update dialog's answer: what it can run on and the doer's latest try of the
// offered version, or why the doer can't try it.
func setUpdateTry(ctx *context.Context, t *anorak_model.Trigger, to string, answer map[string]any) bool {
	code := ctx.Repo.Repository
	if err := anorak_service.TryAccessOf(ctx, ctx.Doer, code); err != nil {
		if refused, ok := errors.AsType[*anorak_service.TryError](err); ok {
			answer["try_refused"] = refused.Message
			return true
		}
		ctx.ServerError("TryAccessOf", err)
		return false
	}
	branches, tags, pulls, err := anorak_service.UpdateTryRefs(ctx, code)
	if err != nil {
		ctx.ServerError("UpdateTryRefs", err)
		return false
	}
	answer["try_link"] = sharedUseLink(code, t.ID) + "/update/try"
	answer["try_refs"] = map[string]any{"branches": branches, "tags": tags, "pulls": pulls}
	last, err := anorak_model.LatestUpdateTry(ctx, t.ID, ctx.Doer.ID, to)
	if err != nil {
		ctx.ServerError("LatestUpdateTry", err)
		return false
	}
	if last != nil {
		answer["try"] = updateTryOf(code, last)
	}
	return true
}

// updateTry is a try's line in the update dialog.
type updateTry struct {
	RunID  int64  `json:"run_id"`
	Status string `json:"status"`
	Ref    string `json:"ref"`
	Link   string `json:"link"`
}

func updateTryOf(code *repo_model.Repository, r *anorak_model.Run) updateTry {
	return updateTry{RunID: r.ID, Status: string(r.Status), Ref: git.RefName(r.Ref).ShortName(), Link: fmt.Sprintf("%s/triggers/runs/%d", code.Link(), r.ID)}
}

// updateTryRequest is Try it first: the code ref, settings for this run, and the offered commit the dialog showed.
type updateTryRequest struct {
	Ref    string            `json:"ref"`
	Params map[string]string `json:"params"`
	To     string            `json:"to"`
}

// PipelineSharedUseUpdateTry runs a pinned use's offered version once on a ref, as the doer, posting no status.
func PipelineSharedUseUpdateTry(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	var req updateTryRequest
	if err := json.NewDecoder(ctx.Req.Body).Decode(&req); err != nil {
		ctx.JSONError(err.Error())
		return
	}
	params := map[string]any{}
	for k, v := range req.Params {
		if v != "" {
			params[k] = v
		}
	}
	run, err := anorak_service.StartUpdateTry(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, t, anorak_service.UpdateTryOptions{Ref: git.RefName(req.Ref), Params: params, To: req.To})
	if err != nil {
		answerTry(ctx, nil, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"try": updateTryOf(ctx.Repo.Repository, run)})
}

// PipelineSharedUseUpdateDismiss puts the use's offer off for the doer until a newer version is offered: "not now" on
// its Needs you line.
func PipelineSharedUseUpdateDismiss(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	if err := anorak_service.DismissUseUpdate(ctx, ctx.Doer, ctx.Repo.Repository, t.ID); errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("DismissUseUpdate", err)
		return
	}
	ctx.JSONOK()
}

// useOffText says why Anorak turned a member use off, "" when it didn't.
func useOffText(ctx *context.Context, reason anorak_model.UseOffReason) string {
	switch reason {
	case "":
		return ""
	case anorak_model.UseOffNoTeamRead:
		return ctx.Locale.TrString("repo.pipelines_shared_off_no_team_read", ctx.Repo.Repository.OwnerName)
	default:
		return ctx.Locale.TrString("repo.pipelines_shared_off_not_shared")
	}
}

// PipelineSharedUseToLinkedPost stops a use of a linked pipeline repository's file, so the file gets its linked row
// here and starts as its Starts on says. Its runs stay.
func PipelineSharedUseToLinkedPost(ctx *context.Context) {
	err := anorak_service.SwitchUseToLinked(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.PathParamInt64("id"))
	switch {
	case errors.Is(err, util.ErrNotExist):
		ctx.NotFound(nil)
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, anorak_service.ErrTriggerChanged):
		ctx.JSONError(err.Error())
	case err != nil:
		ctx.ServerError("SwitchUseToLinked", err)
	default:
		ctx.Flash.Success(ctx.Tr("repo.pipelines_starts_in_switched"))
		ctx.JSONOK()
	}
}
