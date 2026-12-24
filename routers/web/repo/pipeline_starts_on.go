// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineStartsOn templates.TplName = "repo/pipelines/starts_on"

// startsOnSegment ends a workflow file's Starts on page address; a job ID can't start with ~.
const startsOnSegment = "~on"

// startsOnCardData is a workflow file's first card on its graph: what its on: says, and its page.
type startsOnCardData struct {
	Summary string `json:"summary"`
	Link    string `json:"link"`
	Action  string `json:"action"` // Edit or View
}

// startsOnCard is the card for a workflow file's, or a repository's own pipeline file's, content at a ref of the site.
func startsOnCard(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string, content []byte) startsOnCardData {
	action := ctx.Locale.TrString("repo.pipelines_starts_on_view")
	if siteEditingFor(ctx, site, ref, file).ReadOnly == "" {
		action = ctx.Locale.TrString("repo.pipelines_starts_on_edit")
	}
	var summary string
	if site.Workflows {
		summary = startsOnSummary(ctx, pipeline.ReadOn(content))
	} else { // the card names the events, as the mockup's; the list line and the page give their filters
		parts := []string{}
		for _, ev := range anorak_service.StartRuleOf(file, content).Events {
			if ev.Type != "workflow_dispatch" { // ▶ Run now runs every pipeline, so Run by hand says nothing
				parts = append(parts, eventLabel(ctx, ev.Type))
			}
		}
		summary = strings.Join(parts, " · ")
		if summary == "" {
			summary = ctx.Locale.TrString("repo.pipelines_files_starts_on_manual") // every pipeline file has a row
		}
	}
	return startsOnCardData{
		Summary: summary,
		Link:    site.Page("/"+util.PathEscapeSegments(file)+"/"+startsOnSegment, site.RefValues(ref.Type, ref.Name)),
		Action:  action,
	}
}

// startsOnSummary says in one line what starts a workflow: each event by the trigger form's name, with its branches or
// crons, then the events the page keeps as written.
func startsOnSummary(ctx *context.Context, v pipeline.OnView) string {
	var parts []string
	for _, ev := range v.Events {
		parts = append(parts, startLabel(ctx, ev.Name, ev.Fields["branches"], ev.Fields["tags"], ev.Fields["cron"]))
	}
	for _, k := range v.Kept {
		if !strings.Contains(k, ".") {
			parts = append(parts, k)
		}
	}
	if len(parts) == 0 {
		return ctx.Locale.TrString("repo.pipelines_starts_on_none")
	}
	return strings.Join(parts, " · ")
}

// startLabel is an event in a Starts on line: its name with its branches or crons, a push on tags as the tags.
func startLabel(ctx *context.Context, name string, branches, tags, cron []string) string {
	label := eventLabel(ctx, name)
	if detail := slices.Concat(branches, cron); len(detail) > 0 {
		label += ": " + strings.Join(detail, ", ")
	}
	if name != "push" || len(tags) == 0 {
		return label
	}
	tag := ctx.Locale.TrString("repo.pipelines_starts_on_tag", strings.Join(tags, ", "))
	if len(branches) == 0 {
		return tag
	}
	return label + " · " + tag
}

// eventLabel is an event type as the trigger form names it.
func eventLabel(ctx *context.Context, name string) string {
	if et := anorak_service.GetEventType(name); et != nil {
		return ctx.Locale.TrString(et.DisplayName)
	}
	return name
}

// eventsSummary is startsOnSummary for a start rule's events.
func eventsSummary(ctx *context.Context, events []*anorak_model.EventConfig) string {
	parts := make([]string, 0, len(events))
	for _, ev := range events {
		if ev.Type == "workflow_dispatch" {
			continue // ▶ Run now runs every pipeline, so Run by hand says nothing
		}
		parts = append(parts, startLabel(ctx, ev.Type, ev.Branches, ev.Tags, ev.Cron))
	}
	if len(parts) == 0 {
		return ctx.Locale.TrString("repo.pipelines_files_starts_on_manual") // every pipeline file has a row
	}
	return strings.Join(parts, " · ")
}

// labelStarts names the event types of what Promote changes in what starts a file's pipeline, for the dialog.
func labelStarts(ctx *context.Context, f anorak_service.ProposalFileCheck) {
	if s := f.StartsOn; s != nil {
		labelEvents(ctx, s.Added, s.Removed, s.Changed)
		s.Summary = eventsSummary(ctx, s.Events)
	}
	if s := f.StartsIn; s != nil {
		labelEvents(ctx, s.Added, s.Removed, s.Changed)
		s.Summary = eventsSummary(ctx, s.Events)
	}
}

// labelEvents names event types in place.
func labelEvents(ctx *context.Context, lists ...[]string) {
	for _, list := range lists {
		for i, t := range list {
			list[i] = eventLabel(ctx, t)
		}
	}
}

// fileStemOf is a pipeline file's name without its folder and extension, as the builder names a pipeline.
func fileStemOf(file string) string {
	return strings.TrimSuffix(strings.TrimSuffix(path.Base(file), ".yaml"), ".yml")
}

// startsOnSpec is what a file's Starts on page edits in repo: a workflow's on:, or the start rule of a repository's own
// pipeline file; nil for a file that has no such page.
func startsOnSpec(ctx *context.Context, repo *repo_model.Repository, file string) *pipeline.OnSpec {
	switch {
	case anorak_service.IsWorkflowFilePath(file):
		return pipeline.WorkflowOn
	case !pipeline.IsPipelinePath(file) || pipeline.IsNodeFilePath(file) || pipeline.IsMCPServerPath(file):
		return nil
	}
	if is, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || !is {
		return nil
	}
	return pipeline.PipelineOn
}

// startRuleHome is where the site's pipeline files' start rules live: on a code repo's tab that repo, which links the
// site's pipeline repo, or on a shared pipeline repo's own tab the repo itself (shared), which runs a file only when it
// says runs-here; nil for a site without.
func (s *pipelineSite) startRuleHome() (_ *repo_model.Repository, shared bool) {
	switch {
	case s.Workflows:
		return nil, false
	case s.Code != nil:
		return s.Code, false
	}
	return s.Repo, true
}

// startRuleView is a pipeline file's start rule as its Starts on page shows it.
type startRuleView struct {
	Status      string   `json:"status"`
	CancelOlder bool     `json:"cancel_older"`
	Problems    []string `json:"problems,omitempty"`
	Notes       []string `json:"notes,omitempty"`
	Shared      bool     `json:"shared,omitempty"`    // a shared pipeline repo's file: it runs there only with runs-here
	RunsHere    bool     `json:"runs_here,omitempty"` // as the file says it
	UsedBy      int      `json:"used_by,omitempty"`   // the other repositories the viewer can read that use it
	UsedByLink  string   `json:"used_by_link,omitempty"`
	Here        string   `json:"here,omitempty"`      // the shared pipeline repo's full name
	RunsLink    string   `json:"runs_link,omitempty"` // its Runs page
}

// startRuleViewOf is a pipeline file's start rule; in a pipeline repo its problems matter only once it runs there.
func startRuleViewOf(_ *context.Context, file string, content []byte, shared bool) *startRuleView {
	r := anorak_service.StartRuleOf(file, content)
	if shared && !r.RunsHere {
		r.Problems = nil
	}
	return &startRuleView{Status: r.Name, CancelOlder: r.CancelOlder, Problems: r.Problems, Notes: r.Notes, Shared: shared, RunsHere: r.RunsHere}
}

// startsOnSwitch is a pipeline's On switch: its start rule's trigger, turned on or off at once by repository admins.
type startsOnSwitch struct {
	On      bool   `json:"on"`
	Can     bool   `json:"can"`
	Pending bool   `json:"pending,omitempty"` // not in production yet: it goes on when promoted
	Link    string `json:"link,omitempty"`    // the trigger's page, enable and disable appended
	Also    string `json:"also,omitempty"`    // a trigger made by hand that runs the file, which keeps its own start rule from being made
}

// startsOnSwitchOf is the On switch of a pipeline file in its start rule's home, and its start rule's trigger, nil
// before it's in production. A shared pipeline repo's other triggers never run, so they keep nothing from being made.
func startsOnSwitchOf(ctx *context.Context, site *pipelineSite, home *repo_model.Repository, file string) (*startsOnSwitch, *anorak_model.Trigger, error) {
	sw := &startsOnSwitch{Can: anorak_service.CanEditTriggers(ctx.Repo.Permission, home), Pending: true}
	triggers, err := anorak_model.ListTriggers(ctx, home.ID)
	if err != nil {
		return nil, nil, err
	}
	var owned *anorak_model.Trigger
	for _, t := range triggers {
		switch {
		case t.CIRepoID != site.Repo.ID || t.PipelineFile() != file:
		case t.IsFileOwned():
			sw.On, sw.Pending, sw.Link, owned = t.Enabled, false, fmt.Sprintf("%s/triggers/%d/", home.Link(), t.ID), t
		case sw.Also == "" && home.ID != site.Repo.ID:
			sw.Also = t.Name
		}
	}
	return sw, owned, nil
}

// startsOnFieldOptions are the values a field's chips are picked from, beside activity types.
func startsOnFieldOptions(key string) []string {
	switch key {
	case "review_states":
		return anorak_service.ReviewStates
	case "package_types":
		return anorak_service.PackageTypes()
	case "drive_kinds":
		return anorak_service.DriveKinds
	case "results":
		return anorak_service.RunResults
	}
	return nil
}

// startsOnEvent is an event the page offers, with its fields and activity types.
type startsOnEvent struct {
	Name       string          `json:"name"`
	Label      string          `json:"label"`
	Fields     []startsOnField `json:"fields"`
	Activities []string        `json:"activities,omitempty"`
	// a pipeline's event: what its condition reads, and what of it may fill a setting; none for a schedule
	Cond []startsOnCondField `json:"cond,omitempty"`
	From []startsOnFillField `json:"from,omitempty"`
}

type startsOnCondField struct {
	Key   string                  `json:"key"`
	Label string                  `json:"label"`
	Kind  pipeline.EventFieldKind `json:"kind"`
}

type startsOnFillField struct {
	Expr  string `json:"expr"`
	Label string `json:"label"`
	Warn  string `json:"warn,omitempty"` // whose text it is when that may be somebody outside: comment, issue, pull or commit
}

type startsOnField struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Empty   string   `json:"empty"`             // what no values means
	Options []string `json:"options,omitempty"` // the values it takes, when it takes only some
}

// startsOnEvents are the events a Starts on form offers for spec, with their fields.
func startsOnEvents(ctx *context.Context, spec *pipeline.OnSpec) []startsOnEvent {
	events := make([]startsOnEvent, 0, len(spec.Events))
	for _, name := range spec.Events {
		ev := startsOnEvent{Name: name, Label: name}
		if et := anorak_service.GetEventType(name); et != nil {
			ev.Label, ev.Activities = ctx.Locale.TrString(et.DisplayName), et.ActivityTypes
		}
		for _, key := range spec.Fields(name) {
			locale := "repo.pipelines_starts_on_field_" + key
			if key == "types" && name == "repository_dispatch" {
				locale = "repo.pipelines_starts_on_field_event_types" // a webhook's types are the event_type names a call sends
			}
			ev.Fields = append(ev.Fields, startsOnField{
				Key: key, Label: ctx.Locale.TrString(locale), Empty: ctx.Locale.TrString(locale + "_empty"),
				Options: startsOnFieldOptions(key),
			})
		}
		if spec.File {
			for _, f := range pipeline.EventFields(name) {
				label := ctx.Locale.TrString("repo.pipelines_starts_on_from_" + f.Key)
				if f.Cond {
					ev.Cond = append(ev.Cond, startsOnCondField{f.Key, label, f.Kind})
				}
				if f.Fill {
					ev.From = append(ev.From, startsOnFillField{f.Expr, label, f.From})
				}
			}
		}
		events = append(events, ev)
	}
	return events
}

// startsOnEditorData is what the Starts on page's form starts from.
type startsOnEditorData struct {
	pipelineEditing
	View       pipeline.OnView   `json:"view"`
	Rule       *startRuleView    `json:"rule,omitempty"`      // a pipeline file's start rule
	Switch     *startsOnSwitch   `json:"switch,omitempty"`    // and its On switch
	StartsIn   []startsInRow     `json:"starts_in,omitempty"` // the code repositories linking its pipeline repository
	Events     []startsOnEvent   `json:"events"`
	InputTypes []string          `json:"input_types"`
	FileLink   string            `json:"file_link"`
	Texts      map[string]string `json:"texts"`
}

// startsOnTexts are the page's strings, each repo.pipelines_starts_on_<key>; the save bar's come from the node page's.
var startsOnTexts = []string{
	"remove_x", "add", "add_event", "tag", "kept", "kept_note", "edit_as_text", "writes", "writes_note", "locked", "locked_field",
	"manual_hint", "input", "type", "required", "default", "options", "options_hint", "add_input", "input_name",
	"input_locked", "input_taken", "description", "no_inputs", "none", "unapplied", "gone", "add_an_event", "add_note",
	"status", "newer", "newer_cancel", "newer_both", "on", "off", "goes_on", "problems", "notes", "also", "nothing_run",
	"runs_here_on", "runs_here_runs", "runs_here_runs_link", "runs_here_off", "runs_here_also_1", "runs_here_also_n",
	"runs_here_count_1", "runs_here_count_n", "runs_here_used", "runs_here_unused", "runs_here_see",
	"starts_in", "starts_in_linked", "starts_in_this", "starts_in_none", "starts_in_pending", "starts_in_blocked",
	"starts_in_open", "starts_in_switch", "starts_in_switch_confirm", "starts_in_taken", "starts_in_error",
	"cond", "cond_always", "cond_add", "cond_note", "cond_can", "cond_cannot", "cond_write", "cond_admin", "cond_is", "cond_is_not", "cond_contains",
	"cond_yes", "cond_no", "cond_remove", "cond_n", "set", "set_default", "set_below", "set_empty", "set_fixed", "set_own",
	"set_warn_comment", "set_warn_issue", "set_warn_pull", "set_warn_commit",
}

// startsInRow is a code repository linking the pipeline file's repository, on its Starts in card.
type startsInRow struct {
	Repo     string `json:"repo"`
	Link     string `json:"link"`
	On       bool   `json:"on"`
	Can      bool   `json:"can"`                 // the viewer may switch it: an admin of that repository
	Switch   string `json:"switch,omitempty"`    // its row's address, enable and disable appended; "" before it has one
	Events   string `json:"events,omitempty"`    // what starts it there
	Off      string `json:"off,omitempty"`       // why Anorak turned it off
	Blocked  string `json:"blocked,omitempty"`   // a single-pipeline use of the file there, which keeps its row from being made
	UseLink  string `json:"use_link,omitempty"`  // that use's page
	ToLinked string `json:"to_linked,omitempty"` // the post that stops the use and makes the linked row, for admins
	Taken    string `json:"taken,omitempty"`     // the pipeline posting its status name there
	Error    string `json:"error,omitempty"`     // why its last sync failed
}

// startsInRows lists the code repositories store's file starts in, for the Starts in card.
func startsInRows(ctx *context.Context, store *repo_model.Repository, file string, rule *startRuleView) ([]startsInRow, error) {
	repos, err := anorak_service.StartsIn(ctx, ctx.Doer, store, file, rule.Status)
	if err != nil {
		return nil, err
	}
	rows := make([]startsInRow, 0, len(repos))
	for _, in := range repos {
		row := startsInRow{Repo: in.Repo.FullName(), Link: in.Repo.Link(), Can: in.CanEdit, Error: in.Error}
		switch {
		case in.Row != nil:
			row.On, row.Switch, row.Events = in.Row.Enabled, fmt.Sprintf("%s/triggers/%d/", in.Repo.Link(), in.Row.ID), eventsSummary(ctx, in.Row.Events)
			switch in.Row.OffReason {
			case "":
			case anorak_model.UseOffNoTeamRead:
				row.Off = ctx.Locale.TrString("repo.pipelines_shared_off_no_team_read", in.Repo.OwnerName)
			default:
				row.Off = ctx.Locale.TrString("repo.pipelines_shared_off_not_shared")
			}
		case in.Blocked != nil:
			row.Blocked, row.UseLink = in.Blocked.Name, sharedUseLink(in.Repo, in.Blocked.ID)
			if in.CanEdit {
				row.ToLinked = fmt.Sprintf("%s/pipelines/shared/%d/to-linked", in.Repo.Link(), in.Blocked.ID)
			}
		default:
			row.Taken = in.Taken
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// PipelineStartsOn is a workflow file's Starts on page, its on: as a form of events, or a repository's own pipeline
// file's, its start rule; code writers edit it on a branch, as the rest of the file.
func PipelineStartsOn(ctx *context.Context, file string) {
	site := pipelineSiteOf(ctx)
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	if file, ok = pipelineFileParam(ctx, file); !ok {
		return
	}
	spec := startsOnSpec(ctx, site.Repo, file)
	if site.Workflows {
		if _, ok := activeWorkflowEntry(ctx, site, ref, file); !ok {
			return
		}
	} else if home, _ := site.startRuleHome(); spec != pipeline.PipelineOn || home == nil {
		ctx.NotFound(nil)
		return
	}
	view, ok := readPipelineFileView(ctx, site, ref, file, nil, 0, nil)
	if !ok {
		return
	}
	if view.Missing {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines_starts_on")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	setPipelineRef(ctx, ref)
	ctx.Data["PipelineFile"] = view
	if view.TooLarge {
		ctx.HTML(http.StatusOK, tplPipelineStartsOn)
		return
	}
	data := startsOnEditorData{
		pipelineEditing: siteEditingFor(ctx, site, ref, file),
		View:            spec.Read(view.Content),
		InputTypes:      pipeline.DispatchInputTypes,
		FileLink:        site.FileLink(ref.Type, ref.Name, file),
		Texts:           map[string]string{},
	}
	blob, ok := pipelineBlob(ctx, site, ref, view)
	if !ok {
		return
	}
	data.Content, data.Blob = string(view.Content), blob
	if spec.File {
		ctx.Data["StartsOnPipeline"] = fileStemOf(file)
		home, shared := site.startRuleHome()
		data.Rule = startRuleViewOf(ctx, file, view.Content, shared)
		var owned *anorak_model.Trigger
		var err error
		if data.Switch, owned, err = startsOnSwitchOf(ctx, site, home, file); err != nil {
			ctx.ServerError("startsOnSwitchOf", err)
			return
		}
		if site.Code == nil { // on a code repo's tab the page is about that repo alone
			if data.StartsIn, err = startsInRows(ctx, site.Repo, file, data.Rule); err != nil {
				ctx.ServerError("startsInRows", err)
				return
			}
		}
		if shared {
			if owned == nil && !data.Rule.RunsHere { // other repositories start it: it has no switch here
				data.Switch = nil
			}
			runs, err := anorak_service.ListPipelineFileRuns(ctx, ctx.Doer, site.Repo, nil, []string{file})
			if err != nil {
				ctx.ServerError("ListPipelineFileRuns", err)
				return
			}
			data.Rule.UsedBy, data.Rule.UsedByLink = usedBy(site.Repo, runs[file]), site.Repo.Link()+"/pipelines/used-by"
			data.Rule.Here, data.Rule.RunsLink = site.Repo.FullName(), site.Repo.Link()+"/pipelines/runs"
		}
		if !setWebhookPanel(ctx, home, owned) {
			return
		}
	}
	data.Events = startsOnEvents(ctx, spec)
	for _, k := range nodeEditorTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	for _, k := range canvasTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_canvas_" + k)
	}
	for _, k := range startsOnTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_starts_on_" + k)
	}
	data.Texts["edit_in_yaml"] = ctx.Locale.TrString("repo.pipelines_node_edit_yaml")
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["StartsOnEditor"] = string(b)
	ctx.Data["StartsOnBack"] = site.FileLink(ref.Type, ref.Name, file)
	ctx.Data["StartsOnVisual"] = data.View.Locked == ""
	ctx.HTML(http.StatusOK, tplPipelineStartsOn)
}

// startsOnPath reports whether a Pipelines tab path is a workflow file's Starts on page, and its file.
func startsOnPath(rest string) (string, bool) {
	file, ok := strings.CutSuffix(rest, "/"+startsOnSegment)
	return file, ok && anorak_service.IsWorkflowFilePath(file)
}

// pipelineStartsOnPath reports whether a Pipelines tab path is a pipeline file's Starts on page, and its file.
func pipelineStartsOnPath(rest string) (string, bool) {
	file, ok := strings.CutSuffix(rest, "/"+startsOnSegment)
	return file, ok && path.Clean(file) == file && pipeline.IsPipelinePath(file) && !pipeline.IsNodeFilePath(file) && !pipeline.IsMCPServerPath(file)
}
