// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
)

// EventSettings change an event's filters by name: a filter left out keeps its values, and one set to nil clears it,
// which for activity types means the event type's defaults.
type EventSettings map[EventFilter][]string

var eventFilterHints = map[EventFilter]string{
	FilterBranches: "to match every branch", FilterTags: "to match every tag", FilterPaths: "to match every path",
	FilterActivityTypes: "for the default activity types", FilterLabels: "to match every label", FilterCron: "to keep the schedule's",
	FilterReviewStates: "to match every review state", FilterPackageTypes: "to match every package type",
	FilterPackageNames: "to match every package", FilterPackageVersions: "to match every version",
	FilterMediaTypes: "to match every media type", FilterDriveKinds: "to match docs and artifacts",
	FilterCommands: "to match every comment", FilterTriggers: "to keep the triggers it waits for", FilterResults: "for success only",
	FilterEventTypes: "to match every event type", FilterIf: "to start whatever the event holds", FilterInputs: "to keep the settings' own values",
}

// ParseEventSettings reads settings as the pipeline tools give them, entries trimmed as in the Edit form. An empty list
// or entry is refused, since leaving the filter out (adding) or null (updating) is how to match everything.
func ParseEventSettings(raw map[string]json.Value, adding bool) (EventSettings, error) {
	if len(raw) == 0 && !adding {
		return nil, pipeline.FieldErrors{{Field: "settings", Message: "give at least one setting to change"}}
	}
	settings := EventSettings{}
	var errs pipeline.FieldErrors
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		filter, v := EventFilter(k), raw[k]
		hint, known := eventFilterHints[filter]
		var values []string
		switch {
		case !known:
			errs = append(errs, pipeline.FieldError{Field: "settings." + k, Message: "is not a trigger setting"})
		case v.Kind() == 'n':
			settings[filter] = nil
		case json.Unmarshal(v, &values) != nil:
			errs = append(errs, pipeline.FieldError{Field: "settings." + k, Message: "must be a list of strings, or null"})
		case len(values) == 0 || slices.ContainsFunc(values, func(e string) bool { return strings.TrimSpace(e) == "" }):
			how := "leave it out"
			if !adding {
				how = "pass null"
			}
			errs = append(errs, pipeline.FieldError{Field: "settings." + k, Message: fmt.Sprintf("is empty: %s %s", how, hint)})
		default:
			for i := range values {
				values[i] = strings.TrimSpace(values[i])
			}
			settings[filter] = values
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return settings, nil
}

// apply refuses a null for a filter ev's type doesn't have, which validation would otherwise pass as no filter.
func (s EventSettings) apply(ev *anorak_model.EventConfig) error {
	et := GetEventType(ev.Type)
	var errs pipeline.FieldErrors
	for _, filter := range slices.Sorted(maps.Keys(s)) {
		values := s[filter]
		if values == nil && et != nil && !et.TakesFilter(filter) {
			errs = append(errs, pipeline.FieldError{Field: "settings." + string(filter), Message: "is not allowed for " + et.Name})
			continue
		}
		switch filter {
		case FilterBranches:
			ev.Branches = values
		case FilterTags:
			ev.Tags = values
		case FilterPaths:
			ev.Paths = values
		case FilterActivityTypes:
			ev.ActivityTypes = values
		case FilterLabels:
			ev.Labels = values
		case FilterCron:
			ev.Cron = values
		case FilterReviewStates:
			ev.ReviewStates = values
		case FilterPackageTypes:
			ev.PackageTypes = values
		case FilterPackageNames:
			ev.PackageNames = values
		case FilterPackageVersions:
			ev.PackageVersions = values
		case FilterMediaTypes:
			ev.MediaTypes = values
		case FilterDriveKinds:
			ev.DriveKinds = values
		case FilterCommands:
			ev.Commands = values
		case FilterTriggers:
			ev.Triggers = values
		case FilterResults:
			ev.Results = values
		case FilterEventTypes:
			ev.EventTypes = values
		case FilterIf:
			if len(values) > 1 {
				errs = append(errs, pipeline.FieldError{Field: "settings.if", Message: "is one condition: join them with &&"})
			}
			ev.If = strings.Join(values, " && ")
		case FilterInputs:
			ev.Inputs = values
		}
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// triggerAt reads the trigger, refused with ErrTriggerChanged unless it is still at version, before any check that
// would otherwise judge another trigger than the approved one.
func triggerAt(ctx context.Context, repo *repo_model.Repository, id, version int64) (*anorak_model.Trigger, error) {
	t, err := anorak_model.GetTrigger(ctx, repo.ID, id)
	if err == nil && t.Version != version {
		err = ErrTriggerChanged
	}
	return t, err
}

// onlyEvent is the index of the trigger's one event of a type. A type stored twice is edited with the whole form.
func onlyEvent(t *anorak_model.Trigger, eventType string) (int, error) {
	i, n := -1, 0
	for j, ev := range t.Events {
		if ev.Type == eventType {
			i, n = j, n+1
		}
	}
	switch n {
	case 0:
		return 0, pipeline.FieldErrors{{Field: "trigger_id", Message: "the pipeline has no " + eventType + " trigger"}}
	case 1:
		return i, nil
	}
	return 0, pipeline.FieldErrors{{Field: "trigger_id", Message: fmt.Sprintf("the pipeline has %d %s triggers: edit it with Change pipeline on its page", n, eventType)}}
}

// AddTriggerEvent adds an event of a type the trigger doesn't have, in the registry's order, through UpdateTrigger.
func AddTriggerEvent(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, eventType string, settings EventSettings, version int64) (*anorak_model.Trigger, error) {
	t, err := triggerAt(ctx, repo, id, version)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool { return ev.Type == eventType }) {
		return nil, pipeline.FieldErrors{{Field: "type", Message: fmt.Sprintf("%s already has a %s trigger: change it with update_pipeline_trigger", t.Name, eventType)}}
	}
	order := func(typ string) int {
		return indexOr(slices.IndexFunc(eventTypes, func(et *EventType) bool { return et.Name == typ }), len(eventTypes))
	}
	opts := TriggerOptionsOf(t)
	at := indexOr(slices.IndexFunc(opts.Events, func(ev *anorak_model.EventConfig) bool { return order(ev.Type) > order(eventType) }), len(opts.Events))
	ev := &anorak_model.EventConfig{Type: eventType}
	if err := settings.apply(ev); err != nil {
		return nil, err
	}
	opts.Events = slices.Insert(slices.Clone(opts.Events), at, ev)
	return saveTriggerEvent(ctx, repo, by, t.ID, opts, at)
}

// indexOr is the index i, or otherwise when it was not found.
func indexOr(i, otherwise int) int {
	if i < 0 {
		return otherwise
	}
	return i
}

// UpdateTriggerEvent changes the filters of the trigger's one event of a type through UpdateTrigger.
func UpdateTriggerEvent(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, eventType string, settings EventSettings, version int64) (*anorak_model.Trigger, error) {
	t, err := triggerAt(ctx, repo, id, version)
	if err != nil {
		return nil, err
	}
	i, err := onlyEvent(t, eventType)
	if err != nil {
		return nil, err
	}
	opts := TriggerOptionsOf(t)
	opts.Events = slices.Clone(opts.Events)
	ev := *opts.Events[i]
	if err := settings.apply(&ev); err != nil {
		return nil, err
	}
	opts.Events[i] = &ev
	return saveTriggerEvent(ctx, repo, by, t.ID, opts, i)
}

// saveTriggerEvent saves opts, whose event i changed. The rest was saved before, so its errors say where they are.
func saveTriggerEvent(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, opts TriggerOptions, i int) (*anorak_model.Trigger, error) {
	if ev := opts.Events[i]; ev.Type == "schedule" && len(ev.Cron) == 0 {
		return nil, pipeline.FieldErrors{{Field: "settings", Message: "a schedule needs at least one cron expression"}}
	}
	t, err := updateTrigger(ctx, repo, by, id, opts, true)
	errs, ok := errors.AsType[pipeline.FieldErrors](err)
	if !ok {
		return t, err
	}
	named := make(pipeline.FieldErrors, len(errs))
	for n, e := range errs {
		j, rest, isEvent := cutEventField(e.Field)
		switch {
		case isEvent && j == i && rest == "type":
			e.Field = "type"
		case isEvent && j == i:
			e.Field = strings.TrimSuffix("settings."+rest, ".")
		case isEvent && j < len(opts.Events):
			e = pipeline.FieldError{Message: fmt.Sprintf("the pipeline's stored %s trigger: %s", opts.Events[j].Type, pipeline.FieldError{Field: rest, Message: e.Message}.Error())}
		case e.Field == "params" || strings.HasPrefix(e.Field, "params.") || triggerToolFields[e.Field] != "":
			e.Field = cmp.Or(triggerToolFields[e.Field], e.Field)
			e.Message += " (the pipeline's source or its pipeline files changed since it was saved: fix it with update_pipeline)"
		}
		named[n] = e
	}
	return t, named
}

// cutEventField splits a field like events[2].branches[0] into 2 and branches[0].
func cutEventField(field string) (int, string, bool) {
	inner, ok := strings.CutPrefix(field, "events[")
	if !ok {
		return 0, "", false
	}
	n, rest, ok := strings.Cut(inner, "]")
	i, err := strconv.Atoi(n)
	if !ok || err != nil {
		return 0, "", false
	}
	return i, strings.TrimPrefix(rest, "."), true
}

func renameFieldErrors(err error, rename func(string) string) error {
	errs, ok := errors.AsType[pipeline.FieldErrors](err)
	if !ok {
		return err
	}
	renamed := make(pipeline.FieldErrors, len(errs))
	for i, e := range errs {
		renamed[i] = pipeline.FieldError{Field: rename(e.Field), Message: e.Message}
	}
	return renamed
}

// TriggerFields change a trigger's own fields: a nil field keeps its value.
type TriggerFields struct {
	Name        *string
	Enabled     *bool
	CIRepo      *string // a full name
	CIRefType   *anorak_model.CIRefType
	CIRef       *string
	AskUpdates  *bool
	Pipelines   *string
	CancelOlder *bool
	Params      map[string]any // replaces them all, empty to clear them
}

func (f TriggerFields) onlyEnabled() bool {
	return f.Name == nil && f.CIRepo == nil && f.CIRefType == nil && f.CIRef == nil && f.AskUpdates == nil && f.Pipelines == nil && f.CancelOlder == nil && f.Params == nil
}

// ParseTriggerFields reads fields as update_pipeline gives them, in read_pipeline's shape. null is refused, so that
// echoing a read back can't clear what it didn't show, and manual is the workflow_dispatch trigger.
func ParseTriggerFields(raw map[string]json.Value) (TriggerFields, error) {
	var f TriggerFields
	var errs pipeline.FieldErrors
	decode := func(field string, v json.Value, into any) bool {
		switch {
		case v.Kind() == 'n':
			errs = append(errs, pipeline.FieldError{Field: field, Message: "can't be null: leave it out to keep it"})
		case json.Unmarshal(v, into) != nil:
			errs = append(errs, pipeline.FieldError{Field: field, Message: "has the wrong type"})
		default:
			return true
		}
		return false
	}
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		switch v := raw[k]; k {
		case "name":
			decode(k, v, &f.Name)
		case "enabled":
			decode(k, v, &f.Enabled)
		case "cancel_older":
			decode(k, v, &f.CancelOlder)
		case "params":
			if decode(k, v, &f.Params) && f.Params == nil {
				f.Params = map[string]any{}
			}
		case "source":
			var source map[string]json.Value
			decode(k, v, &source)
			for _, sk := range slices.Sorted(maps.Keys(source)) {
				switch sv, field := source[sk], "source."+sk; sk {
				case "repo":
					decode(field, sv, &f.CIRepo)
				case "ref_type":
					decode(field, sv, &f.CIRefType)
				case "ref":
					decode(field, sv, &f.CIRef)
				case "ask_updates":
					decode(field, sv, &f.AskUpdates)
				case "pipelines":
					decode(field, sv, &f.Pipelines)
				default:
					errs = append(errs, pipeline.FieldError{Field: field, Message: "is not part of a source"})
				}
			}
		case "manual":
			errs = append(errs, pipeline.FieldError{Field: k, Message: "add or remove the workflow_dispatch trigger with add_pipeline_trigger or remove_pipeline_trigger"})
		default:
			errs = append(errs, pipeline.FieldError{Field: k, Message: "is not a field update_pipeline changes"})
		}
	}
	if len(errs) == 0 && f.onlyEnabled() && f.Enabled == nil {
		errs = append(errs, pipeline.FieldError{Field: "fields", Message: "give at least one field to change"})
	}
	if len(errs) > 0 {
		return f, errs
	}
	return f, nil
}

// triggerToolFields name the trigger form's fields as the pipeline tools do.
var triggerToolFields = map[string]string{"ci_repo_id": "source.repo", "ci_ref_type": "source.ref_type", "ci_ref": "source.ref", "ask_updates": "source.ask_updates", "pipelines": "source.pipelines"}

// UpdateTriggerFields enables or disables as the On switch does when f sets only enabled, so the version stays.
func UpdateTriggerFields(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, f TriggerFields, version int64) (*anorak_model.Trigger, error) {
	if f.onlyEnabled() && f.Enabled != nil {
		return setTriggerEnabled(ctx, repo, by, id, *f.Enabled, &version)
	}
	t, err := triggerAt(ctx, repo, id, version)
	if err != nil {
		return nil, err
	}
	opts := TriggerOptionsOf(t)
	if f.CIRepo != nil {
		visible, err := ListVisiblePipelineRepos(ctx, repo)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), *f.CIRepo) })
		if i < 0 {
			return nil, pipeline.FieldErrors{{Field: "source.repo", Message: strconv.Quote(*f.CIRepo) + " is not a pipeline repository this repository may use"}}
		}
		opts.CIRepoID = visible[i].ID
	}
	setIf(&opts.Name, f.Name)
	setIf(&opts.Enabled, f.Enabled)
	setIf(&opts.CIRefType, f.CIRefType)
	setIf(&opts.CIRef, f.CIRef)
	setIf(&opts.AskUpdates, f.AskUpdates)
	setIf(&opts.Pipelines, f.Pipelines)
	setIf(&opts.CancelOlder, f.CancelOlder)
	if f.Params != nil {
		opts.Params = f.Params
	}
	// params left out are kept, so the new files must still declare them
	sourceChanged := opts.CIRepoID != t.CIRepoID || opts.CIRefType != t.CIRefType || opts.CIRef != t.CIRef || opts.Pipelines != pipeline.FormatStages(t.Stages)
	t, err = updateTrigger(ctx, repo, by, id, opts, f.Enabled == nil)
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok && sourceChanged && f.Params == nil {
		for i, e := range errs {
			if strings.HasPrefix(e.Field, "params") {
				errs[i].Message += " (the source changed: pass params to replace them)"
			}
		}
	}
	return t, renameFieldErrors(err, func(field string) string { return cmp.Or(triggerToolFields[field], field) })
}

func setIf[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

// resolveCIRepo is the CI repository repo may use by its full name, or when name is empty the one it links to or the
// only one it may use.
func resolveCIRepo(ctx context.Context, repo *repo_model.Repository, name string) (*repo_model.Repository, error) {
	visible, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, err
	}
	if name == "" {
		links, err := anorak_model.ListCILinks(ctx, repo.ID)
		if err != nil {
			return nil, err
		}
		if len(links) == 1 {
			return links[0], nil
		}
		if len(visible) == 1 {
			return visible[0], nil
		}
		names := make([]string, len(visible))
		for i, r := range visible {
			names[i] = r.FullName()
		}
		if len(names) == 0 {
			return nil, pipeline.FieldErrors{{Field: "source.repo", Message: "this repository may use no pipeline repository"}}
		}
		return nil, pipeline.FieldErrors{{Field: "source.repo", Message: "give one of " + strings.Join(names, ", ")}}
	}
	i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), name) })
	if i < 0 {
		return nil, pipeline.FieldErrors{{Field: "source.repo", Message: strconv.Quote(name) + " is not a pipeline repository this repository may use"}}
	}
	return visible[i], nil
}

// ParseNewTrigger reads a pipeline as create_pipeline gives it, in read_pipeline's shape, with the New form's defaults,
// and its CI repository. null is refused but inside a trigger's settings, where it means no filter, as when adding one.
// With fill, triggers may be left out or null, so the caller copies them from the file's on:; Events is then nil.
func ParseNewTrigger(ctx context.Context, repo *repo_model.Repository, raw map[string]json.Value, fill bool) (TriggerOptions, *repo_model.Repository, error) {
	opts := TriggerOptions{CIRefType: anorak_model.CIRefBranch, Enabled: true, Params: map[string]any{}}
	var errs pipeline.FieldErrors
	decode := func(field string, v json.Value, into any) bool {
		switch {
		case v.Kind() == 'n':
			errs = append(errs, pipeline.FieldError{Field: field, Message: "can't be null: leave it out for the default"})
		case json.Unmarshal(v, into) != nil:
			errs = append(errs, pipeline.FieldError{Field: field, Message: "has the wrong type"})
		default:
			return true
		}
		return false
	}
	var ciRepo string
	hasPipelines := false
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		switch v := raw[k]; k {
		case "name":
			decode(k, v, &opts.Name)
		case "enabled":
			decode(k, v, &opts.Enabled)
		case "cancel_older":
			decode(k, v, &opts.CancelOlder)
		case "params":
			if decode(k, v, &opts.Params) && opts.Params == nil {
				opts.Params = map[string]any{}
			}
		case "source":
			var source map[string]json.Value
			decode(k, v, &source)
			for _, sk := range slices.Sorted(maps.Keys(source)) {
				switch sv, field := source[sk], "source."+sk; sk {
				case "repo":
					decode(field, sv, &ciRepo)
				case "ref_type":
					decode(field, sv, &opts.CIRefType)
				case "ref":
					decode(field, sv, &opts.CIRef)
				case "ask_updates":
					decode(field, sv, &opts.AskUpdates)
				case "pipelines":
					hasPipelines = true
					decode(field, sv, &opts.Pipelines)
				default:
					errs = append(errs, pipeline.FieldError{Field: field, Message: "is not part of a source"})
				}
			}
		case "triggers":
			if fill && v.Kind() == 'n' {
				continue
			}
			var triggers []map[string]json.Value
			if decode(k, v, &triggers) {
				var triggerErrs pipeline.FieldErrors
				opts.Events, triggerErrs = parseNewTriggers(triggers)
				errs = append(errs, triggerErrs...)
			}
		case "manual":
			errs = append(errs, pipeline.FieldError{Field: k, Message: "add a workflow_dispatch trigger to make it manual"})
		default:
			errs = append(errs, pipeline.FieldError{Field: k, Message: "is not a field create_pipeline takes"})
		}
	}
	if _, ok := raw["name"]; !ok {
		errs = append(errs, pipeline.FieldError{Field: "name", Message: "is required"})
	}
	if !hasPipelines {
		errs = append(errs, pipeline.FieldError{Field: "source.pipelines", Message: "is required: the one pipeline file to run, like ci/build.yml"})
	}
	if v, ok := raw["triggers"]; !(fill && (!ok || v.Kind() == 'n')) && (!ok || len(opts.Events) == 0 && !slices.ContainsFunc(errs, func(e pipeline.FieldError) bool { return e.Field == "triggers" })) {
		errs = append(errs, pipeline.FieldError{Field: "triggers", Message: "give at least one"})
	}
	if len(errs) > 0 {
		return opts, nil, errs
	}
	ci, err := resolveCIRepo(ctx, repo, ciRepo)
	if err != nil {
		return opts, nil, err
	}
	opts.CIRepoID = ci.ID
	return opts, ci, nil
}

// parseNewTriggers reads create_pipeline's triggers, one of each type, as the tools name a trigger by its type.
func parseNewTriggers(triggers []map[string]json.Value) ([]*anorak_model.EventConfig, pipeline.FieldErrors) {
	var errs pipeline.FieldErrors
	events := make([]*anorak_model.EventConfig, 0, len(triggers))
	for i, raw := range triggers {
		field := fmt.Sprintf("triggers[%d]", i)
		ev := &anorak_model.EventConfig{}
		var settings map[string]json.Value
		for _, k := range slices.Sorted(maps.Keys(raw)) {
			switch v := raw[k]; k {
			case "type":
				if json.Unmarshal(v, &ev.Type) != nil {
					errs = append(errs, pipeline.FieldError{Field: field + ".type", Message: "must be an event type"})
				}
			case "settings":
				if v.Kind() != 'n' && json.Unmarshal(v, &settings) != nil {
					errs = append(errs, pipeline.FieldError{Field: field + ".settings", Message: "must be an object"})
				}
			default:
				errs = append(errs, pipeline.FieldError{Field: field + "." + k, Message: "is not part of a trigger"})
			}
		}
		if ev.Type == "" {
			errs = append(errs, pipeline.FieldError{Field: field + ".type", Message: "is required"})
		} else if slices.ContainsFunc(events, func(e *anorak_model.EventConfig) bool { return e.Type == ev.Type }) {
			errs = append(errs, pipeline.FieldError{Field: field + ".type", Message: "there is already a " + ev.Type + " trigger: give one of each type"})
		}
		s, err := ParseEventSettings(settings, true)
		if err == nil {
			err = s.apply(ev)
		}
		if settingErrs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
			for _, e := range settingErrs {
				errs = append(errs, pipeline.FieldError{Field: field + "." + e.Field, Message: e.Message})
			}
		}
		events = append(events, ev)
	}
	return events, errs
}

// newTriggerField names a field of the New form's validation as create_pipeline does.
func newTriggerField(field string) string {
	if field == "events" {
		return "triggers"
	}
	if i, rest, ok := cutEventField(field); ok {
		if rest == "type" {
			return fmt.Sprintf("triggers[%d].type", i)
		}
		return strings.TrimSuffix(fmt.Sprintf("triggers[%d].settings.%s", i, rest), ".")
	}
	return cmp.Or(triggerToolFields[field], field)
}
