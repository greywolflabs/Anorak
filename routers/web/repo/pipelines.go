// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web/middleware"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplPipelineTrigger templates.TplName = "repo/pipelines/trigger"
)

// MustNotBePipelineRepo hides the tab on CI repos, which hold what runs instead of running it.
func MustNotBePipelineRepo(ctx *context.Context) {
	if isPipelineRepo, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isPipelineRepo {
		ctx.NotFound(nil)
	}
}

// PipelineRepoRunsHere opens a trigger page in a pipeline repo only for one of its runs-here pipelines, or one of their
// runs; the triggers it had before it became one stay hidden, as MustNotBePipelineRepo hides them.
func PipelineRepoRunsHere(ctx *context.Context) {
	if isPipelineRepo, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isPipelineRepo {
		return
	}
	repo := ctx.Repo.Repository
	if runID := ctx.PathParamInt64("run_id"); runID > 0 {
		run, err := anorak_model.GetRunByRepo(ctx, repo.ID, runID)
		own := false
		if err == nil {
			own, err = anorak_service.OwnRunIn(ctx, repo, run, true)
		}
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			ctx.ServerError("OwnRunIn", err)
		} else if !own {
			ctx.NotFound(nil)
		}
		return
	}
	t, err := anorak_model.GetTrigger(ctx, repo.ID, ctx.PathParamInt64("id"))
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		ctx.ServerError("GetTrigger", err)
	} else if err != nil || !t.IsFileOwned() || t.CIRepoID != repo.ID {
		ctx.NotFound(nil)
	}
}

// oldTriggerPath matches the Triggers page's addresses that still have a page under /triggers.
var oldTriggerPath = regexp.MustCompile(`^(?:\d+/(?:edit|run|history)|runs(?:/\d+)?)$`)

// PipelinesRedirect keeps the tab's old URLs working, like stored commit status links, 302 as CI repos get the pipeline
// builder at /pipelines: Add Trigger's to Use a shared pipeline, those with a page left under /triggers there, the rest
// to the Pipelines page.
func PipelinesRedirect(ctx *context.Context) {
	if MustNotBePipelineRepo(ctx); ctx.Written() {
		return
	}
	link := ctx.Repo.RepoLink + "/pipelines"
	rest := ctx.PathParam("*")
	if slices.ContainsFunc(strings.Split(rest, "/"), func(seg string) bool { return seg == "." || seg == ".." }) {
		ctx.NotFound(nil) // no page of the tab has one
		return
	}
	switch {
	case rest == "new":
		link += "/shared/new"
	case oldTriggerPath.MatchString(rest):
		link = ctx.Repo.RepoLink + "/triggers/" + rest
	}
	redirectKeepingQuery(ctx, link)
}

// Pipelines keeps the old Triggers page's address: it opens the Pipelines page, query kept, as the move card's ?move=1.
func Pipelines(ctx *context.Context) {
	redirectKeepingQuery(ctx, ctx.Repo.RepoLink+"/pipelines")
}

// PipelineTriggerNewRedirect keeps Add Trigger's address: it opens Use a shared pipeline, prefill kept.
func PipelineTriggerNewRedirect(ctx *context.Context) {
	redirectKeepingQuery(ctx, ctx.Repo.RepoLink+"/pipelines/shared/new")
}

func redirectKeepingQuery(ctx *context.Context, link string) {
	if q := ctx.Req.URL.RawQuery; q != "" {
		link += "?" + q
	}
	ctx.Redirect(link, http.StatusFound)
}

// pipelineEventCard is one event type in the trigger form. Unselected cards keep the defaults a new selection starts with.
type pipelineEventCard struct {
	Type     *anorak_service.EventType
	Selected bool
	Config   *anorak_model.EventConfig
}

func (c *pipelineEventCard) HasFilter(filter string) bool {
	return c.Type.TakesFilter(anorak_service.EventFilter(filter))
}

func (c *pipelineEventCard) HasActivityType(name string) bool {
	return slices.Contains(c.Config.ActivityTypes, name)
}

// FiltersLabels reports whether the card's labels list applies: labeled or unlabeled is ticked.
func (c *pipelineEventCard) FiltersLabels() bool {
	return slices.ContainsFunc(c.Config.ActivityTypes, anorak_service.IsLabelActivityType)
}

// HasReviewState reports a ticked verdict; no review_states filter ticks them all.
func (c *pipelineEventCard) HasReviewState(name string) bool {
	return len(c.Config.ReviewStates) == 0 || slices.Contains(c.Config.ReviewStates, name)
}

func (c *pipelineEventCard) ReviewStates() []string {
	return anorak_service.ReviewStates
}

// HasDriveKind reports a ticked kind; no drive_kinds filter ticks both.
func (c *pipelineEventCard) HasDriveKind(name string) bool {
	return len(c.Config.DriveKinds) == 0 || slices.Contains(c.Config.DriveKinds, name)
}

func (c *pipelineEventCard) DriveKinds() []string {
	return anorak_service.DriveKinds
}

func (c *pipelineEventCard) HasResult(name string) bool {
	return slices.Contains(c.Config.Results, name)
}

func (c *pipelineEventCard) Results() []string {
	return anorak_service.RunResults
}

func (c *pipelineEventCard) SelectableActivityTypes() []string {
	return slices.DeleteFunc(slices.Clone(c.Type.ActivityTypes), c.Type.ActivityTypeNotActive)
}

func (c *pipelineEventCard) InactiveActivityTypes() []string {
	return slices.DeleteFunc(slices.Clone(c.Type.ActivityTypes), func(name string) bool { return !c.Type.ActivityTypeNotActive(name) })
}

func pipelineEventCards(events []*anorak_model.EventConfig) []*pipelineEventCard {
	cards := make([]*pipelineEventCard, 0, len(anorak_service.EventTypes()))
	for _, et := range anorak_service.EventTypes() {
		card := &pipelineEventCard{Type: et, Config: &anorak_model.EventConfig{Type: et.Name, ActivityTypes: slices.Clone(et.DefaultActivityTypes)}}
		if slices.Contains(et.Filters, anorak_service.FilterResults) {
			card.Config.Results = []string{string(anorak_model.RunSuccess)}
		}
		if i := slices.IndexFunc(events, func(ev *anorak_model.EventConfig) bool { return ev.Type == et.Name }); i >= 0 {
			card.Selected, card.Config = true, events[i]
		} else if et.Name == "workflow_dispatch" {
			continue // ▶ Run now runs every pipeline: Run by hand is no longer offered, and a use that has it keeps it
		} else if et.Name == anorak_service.BeforePublishingEvent {
			continue // only a pipeline file has it: Publish starts it
		}
		cards = append(cards, card)
	}
	return cards
}

// pipelineSourceKey identifies what the params section was rendered for. It is hex, since it round-trips through an HTML
// attribute, where a browser replaces control characters such as the NUL separator.
func pipelineSourceKey(opts anorak_service.TriggerOptions) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%s\x00%s", opts.CIRepoID, opts.CIRefType, opts.CIRef, strings.Join(strings.Fields(opts.Pipelines), " ")))
	return hex.EncodeToString(sum[:])
}

// pipelineEventsTouched is the events_key of a New form posted from a tab opened before the form had one, which no events hash to.
const pipelineEventsTouched = "touched"

// pipelineEventsKey identifies events as the form posts them back: trimmed, without empty rows, activity types in any order.
func pipelineEventsKey(events []*anorak_model.EventConfig) string {
	clean := func(vs []string) []string {
		var out []string
		for _, v := range vs {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	normalized := make([]*anorak_model.EventConfig, len(events))
	for i, ev := range events {
		normalized[i] = &anorak_model.EventConfig{
			Type: ev.Type, Branches: clean(ev.Branches), Tags: clean(ev.Tags), Paths: clean(ev.Paths),
			ActivityTypes: slices.Sorted(slices.Values(clean(ev.ActivityTypes))), Labels: clean(ev.Labels), Cron: clean(ev.Cron),
			ReviewStates: slices.Sorted(slices.Values(clean(ev.ReviewStates))),
			PackageTypes: clean(ev.PackageTypes), PackageNames: clean(ev.PackageNames), PackageVersions: clean(ev.PackageVersions),
			MediaTypes: clean(ev.MediaTypes), DriveKinds: slices.Sorted(slices.Values(clean(ev.DriveKinds))), Commands: clean(ev.Commands),
			Triggers: clean(ev.Triggers), Results: slices.Sorted(slices.Values(clean(ev.Results))), EventTypes: clean(ev.EventTypes),
			If: strings.TrimSpace(ev.If), Inputs: clean(ev.Inputs),
		}
	}
	b, _ := json.Marshal(normalized)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// postedEventsBaseline is the New form's events_key, the events the server last put in the form, and events_from, the source they were filled from.
func postedEventsBaseline(ctx *context.Context) (string, string) {
	return cmp.Or(ctx.Req.PostForm.Get("events_key"), pipelineEventsTouched), ctx.Req.PostForm.Get("events_from")
}

// describePipelineEvents lists events with their filters, for a notice.
func describePipelineEvents(ctx *context.Context, events []*anorak_model.EventConfig) string {
	parts := make([]string, len(events))
	for i, ev := range events {
		parts[i] = ev.Type
		if et := anorak_service.GetEventType(ev.Type); et != nil {
			parts[i] = ctx.Locale.TrString(et.DisplayName)
		}
		var filters []string
		for _, f := range []struct {
			label  string
			values []string
		}{
			{"repo.settings.pipelines_activity_types", ev.ActivityTypes},
			{"repo.settings.pipelines_labels", ev.Labels},
			{"repo.settings.pipelines_review_states", ev.ReviewStates},
			{"repo.settings.pipelines_package_types", ev.PackageTypes},
			{"repo.settings.pipelines_package_names", ev.PackageNames},
			{"repo.settings.pipelines_package_versions", ev.PackageVersions},
			{"repo.settings.pipelines_drive_kinds", ev.DriveKinds},
			{"repo.settings.pipelines_media_types", ev.MediaTypes},
			{"repo.settings.pipelines_commands", ev.Commands},
			{"repo.settings.pipelines_chain_triggers", ev.Triggers},
			{"repo.settings.pipelines_results", ev.Results},
			{"repo.settings.pipelines_event_types", ev.EventTypes},
			{"repo.settings.pipelines_branches", ev.Branches},
			{"repo.settings.pipelines_tags", ev.Tags},
			{"repo.settings.pipelines_paths", ev.Paths},
			{"repo.settings.pipelines_cron", ev.Cron},
			{"repo.settings.pipelines_event_if", slices.DeleteFunc([]string{ev.If}, func(s string) bool { return s == "" })},
			{"repo.settings.pipelines_event_inputs", ev.Inputs},
		} {
			if len(f.values) > 0 {
				filters = append(filters, ctx.Locale.TrString(f.label)+": "+strings.Join(f.values, ", "))
			}
		}
		if len(filters) > 0 {
			parts[i] += " (" + strings.Join(filters, "; ") + ")"
		}
	}
	return strings.Join(parts, "; ")
}

// pipelineEventsNotice explains what the New form did with the events of the file it was refreshed for. It is empty when
// there is nothing to say: the source does not resolve, or its events are the ones in the form and nothing was left out.
func pipelineEventsNotice(ctx *context.Context, source *anorak_service.TriggerSource, filled bool, formEvents []*anorak_model.EventConfig) string {
	var sentences []string
	switch {
	case filled:
		sentences = append(sentences, ctx.Locale.TrString("repo.settings.pipelines_events_copied", source.EventsFrom))
	case len(source.Events) == 0:
		sentences = append(sentences, ctx.Locale.TrString("repo.settings.pipelines_events_none", source.EventsFrom))
	case pipelineEventsKey(source.Events) != pipelineEventsKey(formEvents):
		sentences = append(sentences, ctx.Locale.TrString("repo.settings.pipelines_events_kept", source.EventsFrom, describePipelineEvents(ctx, source.Events)))
	}
	if len(source.EventsNotCopied) > 0 {
		sentences = append(sentences, ctx.Locale.TrString("repo.settings.pipelines_events_not_copied", strings.Join(source.EventsNotCopied, "; ")))
	}
	return strings.Join(sentences, " ")
}

// parsePipelineTriggerForm reads the trigger form. The form has one card per event type, so events are in registry order.
func parsePipelineTriggerForm(form url.Values) (anorak_service.TriggerOptions, pipeline.FieldErrors) {
	var opts anorak_service.TriggerOptions
	var errs pipeline.FieldErrors
	opts.Name = strings.TrimSpace(form.Get("name"))
	opts.CIRepoID, _ = strconv.ParseInt(form.Get("ci_repo"), 10, 64)
	opts.CIRefType = anorak_model.CIRefType(form.Get("ci_ref_type"))
	opts.CIRef = strings.TrimSpace(form.Get("ci_ref"))
	opts.AskUpdates = form.Get("ask_updates") == "true"
	opts.Pipelines = strings.TrimSpace(form.Get("pipelines"))
	opts.Enabled = form.Get("enabled") == "on"
	opts.CancelOlder = form.Get("cancel_older") == "on"
	opts.Version, _ = strconv.ParseInt(form.Get("version"), 10, 64)
	for key, vs := range form {
		// the last value wins, so a checked boolean overrides its hidden "false"
		if name, ok := strings.CutPrefix(key, "params."); ok && name != "" && len(vs) > 0 && vs[len(vs)-1] != "" {
			if opts.Params == nil {
				opts.Params = map[string]any{}
			}
			opts.Params[name] = vs[len(vs)-1] // an empty field is left out, so a default or "is required" applies
		}
	}

	selected := form["events"]
	for _, et := range anorak_service.EventTypes() {
		if !slices.Contains(selected, et.Name) {
			continue
		}
		values := func(filter anorak_service.EventFilter) []string {
			var vs []string
			for _, v := range form[et.Name+"."+string(filter)] {
				if v = strings.TrimSpace(v); v != "" {
					vs = append(vs, v) // an empty row means nothing, so an empty list still matches everything
				}
			}
			return vs
		}
		ev := &anorak_model.EventConfig{
			Type:          et.Name,
			Branches:      values(anorak_service.FilterBranches),
			Tags:          values(anorak_service.FilterTags),
			Paths:         values(anorak_service.FilterPaths),
			ActivityTypes: values(anorak_service.FilterActivityTypes),
			Labels:        values(anorak_service.FilterLabels),
			Cron:          values(anorak_service.FilterCron),
			ReviewStates:  values(anorak_service.FilterReviewStates),

			PackageTypes:    values(anorak_service.FilterPackageTypes),
			PackageNames:    values(anorak_service.FilterPackageNames),
			PackageVersions: values(anorak_service.FilterPackageVersions),
			MediaTypes:      values(anorak_service.FilterMediaTypes),
			DriveKinds:      values(anorak_service.FilterDriveKinds),
			Commands:        values(anorak_service.FilterCommands),
			Triggers:        values(anorak_service.FilterTriggers),
			Results:         values(anorak_service.FilterResults),
			EventTypes:      values(anorak_service.FilterEventTypes),
			If:              strings.TrimSpace(form.Get(et.Name + "." + string(anorak_service.FilterIf))),
			Inputs:          values(anorak_service.FilterInputs),
		}
		if !slices.ContainsFunc(ev.ActivityTypes, anorak_service.IsLabelActivityType) {
			ev.Labels = nil // the list is hidden then, so it can't be what's meant
		}
		// the service stores defaults for none, but in the form unchecking every box is a mistake
		if len(et.ActivityTypes) > 0 && len(ev.ActivityTypes) == 0 {
			errs = append(errs, pipeline.FieldError{Field: fmt.Sprintf("events[%d].activity_types", len(opts.Events)), Message: "select at least one activity type"})
		}
		if slices.Contains(et.Filters, anorak_service.FilterReviewStates) {
			if len(ev.ReviewStates) == 0 {
				errs = append(errs, pipeline.FieldError{Field: fmt.Sprintf("events[%d].review_states", len(opts.Events)), Message: "select at least one review state"})
			} else if slices.Equal(slices.Sorted(slices.Values(ev.ReviewStates)), slices.Sorted(slices.Values(anorak_service.ReviewStates))) {
				ev.ReviewStates = nil // every verdict, stored as no filter
			}
		}
		if slices.Contains(et.Filters, anorak_service.FilterDriveKinds) {
			if len(ev.DriveKinds) == 0 {
				errs = append(errs, pipeline.FieldError{Field: fmt.Sprintf("events[%d].drive_kinds", len(opts.Events)), Message: "select docs, artifacts or both"})
			} else if len(ev.DriveKinds) == len(anorak_service.DriveKinds) {
				ev.DriveKinds = nil // both, stored as no filter
			}
		}
		if slices.Contains(et.Filters, anorak_service.FilterResults) && len(ev.Results) == 0 {
			errs = append(errs, pipeline.FieldError{Field: fmt.Sprintf("events[%d].results", len(opts.Events)), Message: "select at least one result"})
		}
		opts.Events = append(opts.Events, ev)
	}
	return opts, errs
}

var eventFieldRegexp = regexp.MustCompile(`^events\[(\d+)\](?:\.(\w+)(?:\[(\d+)\])?)?$`)

// pipelineTriggerFormErrors keys errors by where the form shows them: "name", "ci_repo", "ci_ref", "pipelines", a param field like "params.env", "params", "events",
// an event card like "push", one of its filters like "push.branches", or "" at the top.
func pipelineTriggerFormErrors(errs pipeline.FieldErrors, params []pipeline.Param, events []*anorak_model.EventConfig) map[string]string {
	byKey := map[string][]string{}
	for _, e := range errs {
		key, msg := "", e.Message
		switch {
		case e.Field == "name" || e.Field == "pipelines" || e.Field == "events" || e.Field == "params" || e.Field == "code_ref":
			key = e.Field
		case e.Field == "ci_repo_id":
			key = "ci_repo"
		case e.Field == "ci_ref" || e.Field == "ci_ref_type":
			key = "ci_ref"
		case strings.HasPrefix(e.Field, "params."):
			if name := e.Field[len("params."):]; slices.ContainsFunc(params, func(p pipeline.Param) bool { return p.Name == name }) {
				key = e.Field
			} else {
				key, msg = "params", name+": "+e.Message // the form has no field for it
			}
		default:
			if m := eventFieldRegexp.FindStringSubmatch(e.Field); m != nil {
				if i, _ := strconv.Atoi(m[1]); i < len(events) {
					key = events[i].Type
					if et := anorak_service.GetEventType(key); et != nil && et.TakesFilter(anorak_service.EventFilter(m[2])) {
						key += "." + m[2]
						if v := eventFilterValue(events[i], m[2], m[3]); v != "" {
							msg = strconv.Quote(v) + ": " + msg
						}
					} else if m[2] != "" {
						msg = m[2] + ": " + msg // the card has no input for this field
					}
				}
			}
		}
		if key == "" && e.Field != "" {
			msg = e.Field + ": " + msg
		}
		byKey[key] = append(byKey[key], msg)
	}
	result := make(map[string]string, len(byKey))
	for k, msgs := range byKey {
		result[k] = strings.Join(msgs, "; ")
	}
	return result
}

func eventFilterValue(ev *anorak_model.EventConfig, filter, index string) string {
	values := map[string][]string{
		string(anorak_service.FilterBranches): ev.Branches, string(anorak_service.FilterTags): ev.Tags, string(anorak_service.FilterPaths): ev.Paths,
		string(anorak_service.FilterActivityTypes): ev.ActivityTypes, string(anorak_service.FilterLabels): ev.Labels, string(anorak_service.FilterCron): ev.Cron,
		string(anorak_service.FilterReviewStates): ev.ReviewStates,
		string(anorak_service.FilterPackageTypes): ev.PackageTypes, string(anorak_service.FilterPackageNames): ev.PackageNames,
		string(anorak_service.FilterPackageVersions): ev.PackageVersions,
		string(anorak_service.FilterMediaTypes):      ev.MediaTypes,
		string(anorak_service.FilterDriveKinds):      ev.DriveKinds,
		string(anorak_service.FilterCommands):        ev.Commands,
		string(anorak_service.FilterTriggers):        ev.Triggers,
		string(anorak_service.FilterResults):         ev.Results,
		string(anorak_service.FilterEventTypes):      ev.EventTypes,
		string(anorak_service.FilterInputs):          ev.Inputs,
	}[filter]
	if i, err := strconv.Atoi(index); err == nil && i < len(values) {
		return values[i]
	}
	return ""
}

// pipelineParamField is one param in the trigger form, with the value to show: the saved or posted one, else the default.
type pipelineParamField struct {
	pipeline.Param
	Value string
}

func pipelineParamFields(params []pipeline.Param, values map[string]any) []*pipelineParamField {
	fields := make([]*pipelineParamField, len(params))
	for i, p := range params {
		fields[i] = &pipelineParamField{Param: p}
		if v, ok := values[p.Name]; ok && v != nil {
			fields[i].Value = fmt.Sprint(v)
		} else if p.HasDefault {
			fields[i].Value = p.Default
		}
	}
	return fields
}

func renderPipelineTriggerForm(ctx *context.Context, trigger *anorak_model.Trigger, opts anorak_service.TriggerOptions, errs pipeline.FieldErrors) {
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	ctx.Data["Trigger"] = trigger
	ctx.Data["FormCancel"] = ctx.Repo.RepoLink + "/pipelines"
	if trigger == nil {
		ctx.Data["Title"] = ctx.Tr("repo.settings.pipelines_new_trigger")
	} else {
		ctx.Data["Title"] = ctx.Tr("repo.settings.pipelines_edit_trigger")
		ctx.Data["FormCancel"] = sharedUseLink(ctx.Repo.Repository, trigger.ID)
		if !setWebhookPanel(ctx, ctx.Repo.Repository, trigger) {
			return
		}
	}

	ciRepos, ok := shareableRepos(ctx)
	if !ok {
		return
	}
	branches, err := branchNames(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("FindBranchNames", err)
		return
	}
	labels, err := labelNames(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("labelNames", err)
		return
	}

	var params []pipeline.Param
	if i := slices.IndexFunc(ciRepos, func(r *repo_model.Repository) bool { return r.ID == opts.CIRepoID }); i >= 0 {
		var ciRefs []string
		switch opts.CIRefType {
		case anorak_model.CIRefTag, anorak_model.CIRefNewestTag:
			if ciRefs, err = anorak_service.TagsNewestFirst(ctx, opts.CIRepoID); err != nil {
				ctx.ServerError("TagsNewestFirst", err)
				return
			}
		case anorak_model.CIRefVersion:
			ctx.Data["CIVersion"] = opts.CIRef[:min(len(opts.CIRef), 10)]
			if v, err := anorak_service.VersionAt(ctx, ciRepos[i], opts.CIRef); err == nil {
				ctx.Data["CIVersion"] = ctx.Locale.TrString("repo.settings.pipelines_ref_version", v.Number, v.Note)
			}
		}
		ctx.Data["CIDefaultBranch"] = ciRepos[i].DefaultBranch
		if opts.CIRefType == anorak_model.CIRefTag && opts.CIRef != "" && !slices.Contains(ciRefs, opts.CIRef) {
			ciRefs = slices.Insert(ciRefs, 0, opts.CIRef) // a saved ref that is gone stays shown, with its error
		}
		ctx.Data["CIRepoPicked"] = true
		ctx.Data["CIRefs"] = ciRefs
		source, _, err := anorak_service.ResolveTriggerSource(ctx, ctx.Repo.Repository, opts)
		if err != nil {
			ctx.ServerError("ResolveTriggerSource", err)
			return
		}
		params = source.Params
		stageLine := trigger != nil && trigger.HasStageLine() && opts.Pipelines == pipeline.FormatStages(trigger.Stages)
		if stageLine && !slices.ContainsFunc(errs, func(e pipeline.FieldError) bool { return e.Field == "pipelines" }) {
			errs = append(errs, pipeline.FieldError{Field: "pipelines", Message: ctx.Locale.TrString("repo.settings.pipelines_stage_line_pick")})
		}
		if source.CommitSHA != "" {
			files, err := anorak_service.ListPipelineFiles(ctx, ciRepos[i], source.CommitSHA)
			if err != nil {
				ctx.ServerError("ListPipelineFiles", err)
				return
			}
			// a stored stage line shows as nothing picked, and saving without a pick keeps it
			picked := opts.Pipelines == "" || slices.ContainsFunc(files.Files, func(f anorak_service.PipelineFile) bool { return f.Path == opts.Pipelines })
			ctx.Data["PipelineFolders"], ctx.Data["PipelineFilePicked"] = anorak_service.Folders(files.Files), picked && opts.Pipelines != ""
			ctx.Data["PipelineFilePicker"] = (picked || stageLine) && len(files.Files) > 0 && files.More == 0
			ctx.Data["PipelineFileTyped"] = files.More > 0
		}
	}

	ctx.Data["Opts"] = opts
	ctx.Data["CIRefIsPattern"] = opts.CIRefType == anorak_model.CIRefNewestTag
	ctx.Data["CIRefIsBranch"] = opts.CIRefType == anorak_model.CIRefBranch
	ctx.Data["CIRefIsVersion"] = opts.CIRefType == anorak_model.CIRefVersion
	ctx.Data["CIRepos"] = ciRepos
	links, err := anorak_model.ListCILinks(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("ListCILinks", err)
		return
	}
	linked := make([]int64, 0, len(links))
	for _, l := range links {
		linked = append(linked, l.ID)
	}
	ctx.Data["CILinkedIDs"] = linked
	refTypes := []anorak_model.CIRefType{anorak_model.CIRefBranch, anorak_model.CIRefTag, anorak_model.CIRefNewestTag}
	if opts.CIRefType == anorak_model.CIRefVersion { // picked on the pipeline's page, kept here
		refTypes = append(refTypes, anorak_model.CIRefVersion)
	}
	ctx.Data["CIRefTypes"] = refTypes
	ctx.Data["Branches"], ctx.Data["Labels"], ctx.Data["PackageTypes"] = branches, labels, anorak_service.PackageTypes()
	var triggerID int64
	if trigger != nil {
		triggerID = trigger.ID
	}
	if ctx.Data["ChainTriggers"], err = anorak_service.ChainTriggerChoices(ctx, ctx.Repo.Repository, ctx.Doer, triggerID); err != nil {
		ctx.ServerError("ChainTriggerChoices", err)
		return
	}
	ctx.Data["SourceKey"] = pipelineSourceKey(opts)
	ctx.Data["SourceResolved"] = params != nil
	ctx.Data["ParamFields"] = pipelineParamFields(params, opts.Params)
	if trigger == nil {
		if _, ok := ctx.Data["EventsKey"]; !ok {
			ctx.Data["EventsKey"], ctx.Data["EventsFrom"] = postedEventsBaseline(ctx)
		}
	}
	ctx.Data["EventCards"] = pipelineEventCards(opts.Events)
	ctx.Data["FormErrors"] = pipelineTriggerFormErrors(errs, params, opts.Events)
	ctx.HTML(http.StatusOK, tplPipelineTrigger)
}

func branchNames(ctx *context.Context, repoID int64) ([]string, error) {
	return git_model.FindBranchNames(ctx, git_model.FindBranchOptions{
		RepoID:          repoID,
		IsDeletedBranch: optional.Some(false),
		ListOptions:     db.ListOptionsAll,
	})
}

// labelNames are the names of the labels the repo's issues and pull requests can have: its own and its org's.
func labelNames(ctx *context.Context, repo *repo_model.Repository) ([]string, error) {
	labels, err := issues_model.GetLabelsByRepoID(ctx, repo.ID, "", db.ListOptionsAll)
	if err != nil {
		return nil, err
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if repo.Owner.IsOrganization() {
		orgLabels, err := issues_model.GetLabelsByOrgID(ctx, repo.OwnerID, "", db.ListOptionsAll)
		if err != nil {
			return nil, err
		}
		labels = append(labels, orgLabels...)
	}
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		if !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	return names, nil
}

// shareableRepos are the pipeline repos a use may run: those the repo may use.
func shareableRepos(ctx *context.Context) ([]*repo_model.Repository, bool) {
	ciRepos, err := anorak_service.ListVisiblePipelineRepos(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return nil, false
	}
	return ciRepos, true
}

// PipelineTriggerNew is Use a shared pipeline: the form of a new use, at /pipelines/shared/new.
func PipelineTriggerNew(ctx *context.Context) {
	opts := anorak_service.TriggerOptions{
		CIRefType: anorak_model.CIRefBranch,
		Enabled:   true,
		Events:    []*anorak_model.EventConfig{{Type: "push", Branches: []string{ctx.Repo.Repository.DefaultBranch}}},
	}
	ciRepos, ok := shareableRepos(ctx)
	if !ok {
		return
	}
	if id := ctx.FormInt64("ci_repo"); slices.ContainsFunc(ciRepos, func(r *repo_model.Repository) bool { return r.ID == id }) {
		opts.CIRepoID, opts.Pipelines = id, ctx.FormString("pipelines")
	} else if len(ciRepos) == 1 {
		opts.CIRepoID = ciRepos[0].ID
	}
	ctx.Data["EventsKey"], ctx.Data["EventsFrom"] = pipelineEventsKey(opts.Events), ""
	renderPipelineTriggerForm(ctx, nil, opts, nil)
}

func PipelineTriggerNewPost(ctx *context.Context) {
	opts, errs, ok := readPipelineTriggerForm(ctx)
	if !ok || refreshPipelineTriggerForm(ctx, nil, opts) {
		return
	}
	if len(errs) > 0 {
		if errs, ok = addServiceFieldErrors(ctx, 0, opts, errs); !ok {
			return
		}
	} else {
		t, err := anorak_service.CreateTrigger(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, opts)
		if errs = asFieldErrors(err); errs == nil {
			finishPipelineTriggerSave(ctx, t, err)
			return
		}
	}
	renderPipelineTriggerForm(ctx, nil, opts, errs)
}

func getPipelineTrigger(ctx *context.Context) *anorak_model.Trigger {
	t, err := anorak_model.GetTrigger(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("id"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return nil
	} else if err != nil {
		ctx.ServerError("GetTrigger", err)
		return nil
	}
	return t
}

// startRuleLink is the page of a pipeline file's start rule in the code repo's builder.
func startRuleLink(ctx *context.Context, file string) string {
	return ctx.Repo.RepoLink + "/pipelines/" + util.PathEscapeSegments(file) + "/" + startsOnSegment
}

func PipelineTriggerEdit(ctx *context.Context) {
	t := getPipelineTrigger(ctx)
	if t == nil {
		return
	}
	if t.IsFileOwned() { // its file is where it changes
		ctx.Redirect(startRuleLink(ctx, t.File))
		return
	}
	ctx.Redirect(sharedUseLink(ctx.Repo.Repository, t.ID))
}

// PipelineSharedUseEdit is the whole form of a use, Change pipeline on its page, for what its card doesn't change.
func PipelineSharedUseEdit(ctx *context.Context) {
	t := getPipelineUse(ctx)
	if t == nil {
		return
	}
	renderPipelineTriggerForm(ctx, t, anorak_service.TriggerOptionsOf(t), nil)
}

func PipelineTriggerEditPost(ctx *context.Context) {
	t := getPipelineTrigger(ctx)
	if t == nil {
		return
	}
	opts, errs, ok := readPipelineTriggerForm(ctx)
	if ok && t.HasStageLine() && opts.Pipelines == pipeline.FormatStages(t.Stages) {
		opts.Params = t.Params // the form shows no param fields for a stage line, so none were posted
	}
	if !ok || refreshPipelineTriggerForm(ctx, t, opts) {
		return
	}
	if len(errs) > 0 {
		if errs, ok = addServiceFieldErrors(ctx, t.ID, opts, errs); !ok {
			return
		}
	} else {
		saved, err := anorak_service.UpdateTrigger(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t.ID, opts)
		if errors.Is(err, anorak_service.ErrTriggerChanged) {
			errs = pipeline.FieldErrors{{Message: ctx.Locale.TrString("repo.settings.pipelines_trigger_changed")}}
		} else if inFile, ok := errors.AsType[*anorak_service.StartRuleInFileError](err); ok {
			errs = pipeline.FieldErrors{{Message: inFile.Error()}}
		} else if errs = asFieldErrors(err); errs == nil {
			finishPipelineTriggerSave(ctx, saved, err)
			return
		}
	}
	renderPipelineTriggerForm(ctx, t, opts, errs)
}

func readPipelineTriggerForm(ctx *context.Context) (anorak_service.TriggerOptions, pipeline.FieldErrors, bool) {
	if err := ctx.Req.ParseForm(); err != nil {
		ctx.HTTPError(http.StatusBadRequest, err.Error())
		return anorak_service.TriggerOptions{}, nil, false
	}
	opts, errs := parsePipelineTriggerForm(ctx.Req.PostForm)
	return opts, errs, true
}

// refreshPipelineTriggerForm re-renders the form without saving when the params were shown for another CI repo, ref or pipeline file than the one posted.
// Values the new files still declare are kept. On the New form, events the user hasn't touched are filled from the first file's on:, once per source.
func refreshPipelineTriggerForm(ctx *context.Context, trigger *anorak_model.Trigger, opts anorak_service.TriggerOptions) bool {
	refresh := ctx.Req.PostForm.Get("refresh") != ""
	sourceKey := pipelineSourceKey(opts)
	sourceChanged := ctx.Req.PostForm.Get("source_for") != sourceKey
	baseline, filledFrom := postedEventsBaseline(ctx)
	mayFill := trigger == nil && baseline == pipelineEventsKey(opts.Events) && filledFrom != sourceKey
	if !refresh && !sourceChanged && !mayFill {
		return false
	}
	source, errs, err := anorak_service.ResolveTriggerSource(ctx, ctx.Repo.Repository, opts)
	if err != nil {
		ctx.ServerError("ResolveTriggerSource", err)
		return true
	}
	if refresh && opts.CIRef == "" {
		errs = slices.DeleteFunc(errs, func(e pipeline.FieldError) bool { return e.Field == "ci_ref" }) // no tag is picked yet
	}
	resolved := len(errs) == 0 && source.Params != nil
	fill := mayFill && resolved && len(source.Events) > 0
	if !refresh && !sourceChanged && !fill {
		return false // the source still has nothing to fill, so the save goes ahead
	}
	var eventsNotice string
	if trigger == nil && resolved {
		eventsNotice = pipelineEventsNotice(ctx, source, fill, opts.Events)
	}
	if !refresh && resolved && len(source.Params) == 0 && len(opts.Params) == 0 && eventsNotice == "" {
		return false // files without params leave nothing to review, so the save goes ahead
	}
	if fill {
		opts.Events = source.Events
		ctx.Data["EventsKey"], ctx.Data["EventsFrom"] = pipelineEventsKey(source.Events), sourceKey
	}
	ctx.Data["EventsNotice"] = eventsNotice
	if source.Params != nil {
		var dropped []string
		for _, name := range slices.Sorted(maps.Keys(opts.Params)) {
			if !slices.ContainsFunc(source.Params, func(p pipeline.Param) bool { return p.Name == name }) {
				dropped = append(dropped, name)
				delete(opts.Params, name)
			}
		}
		if len(dropped) > 0 {
			ctx.Data["ParamsNotice"] = ctx.Tr("repo.settings.pipelines_params_dropped", strings.Join(dropped, ", "))
		} else if len(source.Params) > 0 {
			ctx.Data["ParamsNotice"] = ctx.Tr("repo.settings.pipelines_params_review")
		}
	}
	renderPipelineTriggerForm(ctx, trigger, opts, errs)
	return true
}

// addServiceFieldErrors adds the service's errors to the form's own, so one submit reports every problem.
func addServiceFieldErrors(ctx *context.Context, id int64, opts anorak_service.TriggerOptions, errs pipeline.FieldErrors) (pipeline.FieldErrors, bool) {
	err := anorak_service.ValidateTrigger(ctx, ctx.Repo.Repository, ctx.Doer, id, opts)
	if fieldErrs := asFieldErrors(err); fieldErrs != nil {
		for _, e := range fieldErrs {
			if !slices.ContainsFunc(errs, func(f pipeline.FieldError) bool { return f.Field == e.Field }) {
				errs = append(errs, e)
			}
		}
		return errs, true
	} else if err != nil {
		ctx.ServerError("ValidateTrigger", err)
		return nil, false
	}
	return errs, true
}

func asFieldErrors(err error) pipeline.FieldErrors {
	errs, _ := errors.AsType[pipeline.FieldErrors](err)
	return errs
}

// finishPipelineTriggerSave lands a saved use on its page.
func finishPipelineTriggerSave(ctx *context.Context, t *anorak_model.Trigger, err error) {
	if err != nil {
		ctx.ServerError("SaveTrigger", err)
		return
	}
	url, err := anorak_service.WebhookURLOnSave(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t)
	if err != nil {
		ctx.ServerError("WebhookURLOnSave", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.pipelines_trigger_saved"))
	if url != "" {
		ctx.Flash.Info(url)
	}
	ctx.Redirect(sharedUseLink(ctx.Repo.Repository, t.ID))
}

// webhookPanel is a pipeline's Webhook URL row, for repository admins: the URL in full once, from the flash a save or
// Regenerate left, else masked with who made it, or Create URL when it has none.
type webhookPanel struct {
	PostLink  string
	Masked    string
	CreatedBy *user_model.User
	Created   timeutil.TimeStamp
	New       string
	NewSaved  bool
}

// setWebhookPanel gives the page the Webhook URL row of t, a trigger of code, when t has the Webhook event and the
// viewer may make its URL.
func setWebhookPanel(ctx *context.Context, code *repo_model.Repository, t *anorak_model.Trigger) bool {
	if t == nil || !anorak_service.HasWebhookEvent(t) || !anorak_service.CanEditTriggers(ctx.Repo.Permission, code) {
		return true
	}
	panel := &webhookPanel{PostLink: fmt.Sprintf("%s/triggers/%d/webhook", code.Link(), t.ID)}
	if f, ok := ctx.Data["Flash"].(*middleware.Flash); ok && anorak_service.IsNewWebhookURL(f.InfoMsg) {
		panel.New, panel.NewSaved = f.InfoMsg, f.SuccessMsg != ""
		f.InfoMsg, f.SuccessMsg = "", "" // one notice, with its Copy button
	}
	w, err := anorak_model.GetTriggerWebhook(ctx, t.RepoID, t.ID)
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		ctx.ServerError("GetTriggerWebhook", err)
		return false
	} else if err == nil {
		panel.Masked, panel.Created = anorak_service.MaskedWebhookURL(w), w.CreatedUnix
		if _, u, err := user_model.GetPossibleUserByID(ctx, w.CreatedBy); err == nil {
			panel.CreatedBy = u
		}
	}
	ctx.Data["Webhook"] = panel
	return true
}

// PipelineTriggerWebhook gives a trigger a new webhook URL, which stops the old one working, and shows it once on the
// trigger's page.
func PipelineTriggerWebhook(ctx *context.Context) {
	t := getPipelineTrigger(ctx)
	if t == nil {
		return
	}
	url, err := anorak_service.NewWebhookURL(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, t)
	if errors.Is(err, anorak_service.ErrWebhookDisabled) {
		ctx.Flash.Error(ctx.Tr("repo.settings.pipelines_webhook_needs_event"))
	} else if err != nil {
		ctx.ServerError("NewWebhookURL", err)
		return
	} else {
		ctx.Flash.Info(url)
	}
	ctx.JSONRedirect(usePageLink(ctx, t))
}

func PipelineTriggerEnable(ctx *context.Context) {
	setPipelineTriggerEnabled(ctx, true)
}

func PipelineTriggerDisable(ctx *context.Context) {
	setPipelineTriggerEnabled(ctx, false)
}

func setPipelineTriggerEnabled(ctx *context.Context, enabled bool) {
	err := anorak_service.SetTriggerEnabled(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, ctx.PathParamInt64("id"), enabled)
	if off, ok := errors.AsType[*anorak_service.UseOffError](err); ok {
		ctx.Flash.Error(useOnRefused(ctx, off))
		ctx.JSONRedirect(sharedUseLink(ctx.Repo.Repository, ctx.PathParamInt64("id")))
		return
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("SetTriggerEnabled", err)
		return
	}
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/pipelines")
}

func PipelineTriggerDelete(ctx *context.Context) {
	err := anorak_service.DeleteTrigger(ctx, ctx.Repo.Repository, anorak_service.TriggerChangeBy{Doer: ctx.Doer}, ctx.PathParamInt64("id"))
	if inFile, ok := errors.AsType[*anorak_service.StartRuleInFileError](err); ok {
		ctx.Flash.Error(inFile.Error())
		ctx.JSONRedirect(ctx.Repo.RepoLink + "/pipelines")
		return
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("DeleteTrigger", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.pipelines_trigger_deleted"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/pipelines")
}

// useOnRefused says why a member use can't be turned on.
func useOnRefused(ctx *context.Context, off *anorak_service.UseOffError) string {
	if off.Reason == anorak_model.UseOffNoTeamRead {
		return ctx.Locale.TrString("repo.pipelines_shared_on_no_team_read", ctx.Repo.Repository.OwnerName)
	}
	return ctx.Locale.TrString("repo.pipelines_shared_on_not_shared")
}
