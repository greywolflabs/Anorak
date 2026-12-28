// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/actions/jobparser"

	"go.yaml.in/yaml/v4"
)

// onFilterKeys are the keys of a copyable event's on: mapping. workflow_dispatch's inputs are params, and schedule is a list.
var onFilterKeys = map[string][]string{
	"push":                {"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore"},
	"pull_request":        {"types", "branches", "branches-ignore", "paths", "paths-ignore"},
	"pull_request_review": {"types"},
	"create":              {"branches", "branches-ignore", "tags", "tags-ignore"},
	"delete":              {"branches", "branches-ignore", "tags", "tags-ignore"},
	"release":             {"types"},
	"registry_package":    {"types"},
	"issues":              {"types"},
	"issue_comment":       {"types"},
	"repository_dispatch": {"types"},
}

// fileFilterKeys are the keys a pipeline file's on: adds to an event's for what Actions can't say: Anorak's filters, by
// their API names, and branches and paths on reviews.
var fileFilterKeys = map[string][]string{
	"pull_request":        {"labels"},
	"pull_request_review": {"review_states", "branches", "branches-ignore", "paths", "paths-ignore"},
	"registry_package":    {"package_types", "package_names", "package_versions"},
	"drive":               {"types", "paths", "paths-ignore", "media_types", "drive_kinds"},
	"issues":              {"labels"},
	"issue_comment":       {"commands"},
	"workflow_run":        {"triggers", "results"},
	"repository_dispatch": {"branches", "branches-ignore"},
}

// onNote is one thing of on: that isn't copied as it is. Blocking ones make a pipeline file's start rule unusable: the
// file says something its rule would drop or run more broadly; the others are events that can't start a pipeline.
type onNote struct {
	Text     string
	Blocking bool
}

// onEventValues are the condition and settings of a pipeline file's event, which Actions' on: has no words for.
type onEventValues struct {
	cond   string
	inputs []string
}

// takeEventValues reads and takes a pipeline file's if: and inputs: out of an event's mapping, so what is left reads as
// Actions' on:. The node itself stays as it is.
func takeEventValues(et *EventType, value *yaml.Node) (rest *yaml.Node, values onEventValues, _ error) {
	if et == nil || !et.TakesFilter(FilterIf) || value.Kind != yaml.MappingNode {
		return value, values, nil
	}
	left := *value
	left.Content = nil
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, v := value.Content[i], scalarOrMap(value.Content[i+1])
		switch key.Value {
		case "if":
			if v.Kind != yaml.ScalarNode {
				return nil, values, errors.New("if must be a condition, like github.event.sender_can_write")
			}
			values.cond = strings.TrimSpace(v.Value)
			if err := checkFilterValue(et, FilterIf, values.cond); err != nil {
				return nil, values, fmt.Errorf("if: %w", err)
			}
		case "inputs":
			if v.Kind != yaml.MappingNode {
				return nil, values, errors.New("inputs must be a mapping of settings to values")
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				name, input := v.Content[j].Value, scalarOrMap(v.Content[j+1])
				if input.Kind != yaml.ScalarNode {
					return nil, values, fmt.Errorf("inputs.%s must be one value", name)
				}
				text := input.Value
				if input.ShortTag() == "!!null" {
					text = ""
				}
				entry := name + "=" + strings.TrimSpace(text)
				if err := checkFilterValue(et, FilterInputs, entry); err != nil {
					return nil, values, fmt.Errorf("inputs: %w", err)
				}
				values.inputs = append(values.inputs, entry)
			}
		default:
			left.Content = append(left.Content, value.Content[i], value.Content[i+1])
		}
	}
	return &left, values, nil
}

func scalarOrMap(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

// eventsFromOn converts a CI file's on: into trigger events, at most one per type, in registry order. It never matches
// more than the file asks for: an event that can't be copied as it is is left out whole, and the notes say what was left out.
func eventsFromOn(on *yaml.Node) ([]*anorak_model.EventConfig, []string) {
	return noteTexts(readOn(on, false))
}

// eventsFromFileOn is eventsFromOn for a pipeline file, with Anorak's own events and filters.
func eventsFromFileOn(on *yaml.Node) ([]*anorak_model.EventConfig, []string) {
	return noteTexts(readOn(on, true))
}

func noteTexts(configs []*anorak_model.EventConfig, notes []onNote) ([]*anorak_model.EventConfig, []string) {
	texts := make([]string, len(notes))
	for i, n := range notes {
		texts[i] = n.Text
	}
	return configs, texts
}

// readOn is eventsFromOn, which for a pipeline file (file) also reads Anorak's own events and filters and keeps
// workflow_call out of the notes, since it means other pipelines may call the file.
func readOn(on *yaml.Node, file bool) ([]*anorak_model.EventConfig, []onNote) {
	if on.Kind == 0 {
		return nil, nil
	}
	var parsed []*jobparser.Event
	var notes []onNote
	values := map[string]onEventValues{}
	note := func(blocking bool, text string) {
		notes = append(notes, onNote{Text: text, Blocking: file && blocking})
	}
	eventNote := func(name string) bool {
		if file && name == "workflow_call" {
			return true
		} else if n := onEventNote(name, file); n != "" {
			note(false, n)
			return true
		}
		return false
	}
	if on.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(on.Content); i += 2 {
			name, value := on.Content[i].Value, on.Content[i+1]
			if eventNote(name) {
				continue
			}
			if value.Kind == yaml.ScalarNode && value.ShortTag() != "!!null" || value.Kind == yaml.SequenceNode && name != "schedule" {
				note(true, name+" (unexpected value)") // ParseRawOn reads `push: main` as push on every branch
				continue
			}
			if file {
				var err error
				if value, values[name], err = takeEventValues(GetEventType(name), value); err != nil {
					note(true, fmt.Sprintf("%s (%v)", name, err))
					continue
				}
			}
			events, err := jobparser.ParseRawOn(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{on.Content[i], value}})
			if err != nil {
				note(true, fmt.Sprintf("%s (%v)", name, err))
				continue
			}
			parsed = append(parsed, events...)
		}
	} else {
		events, err := jobparser.ParseRawOn(on)
		if err != nil {
			return nil, []onNote{{Text: "on: " + err.Error(), Blocking: file}}
		}
		if on.Kind == yaml.ScalarNode && on.Value == "workflow_call" || on.Kind == yaml.SequenceNode && slices.ContainsFunc(on.Content, func(n *yaml.Node) bool { return n.Value == "workflow_call" }) {
			eventNote("workflow_call") // ParseRawOn drops it
		}
		for _, ev := range events {
			if !eventNote(ev.Name) {
				parsed = append(parsed, ev)
			}
		}
	}

	var configs []*anorak_model.EventConfig
	for _, ev := range parsed {
		if slices.ContainsFunc(configs, func(c *anorak_model.EventConfig) bool { return c.Type == ev.Name }) {
			note(true, ev.Name+" (listed twice, only the first is copied)")
			continue
		}
		config, text := eventFromOn(ev, file)
		if text != "" {
			note(true, text) // narrowed or left out: the file asks for more than its rule would run on
		}
		if config != nil {
			config.If, config.Inputs = values[ev.Name].cond, values[ev.Name].inputs
			configs = append(configs, config)
		}
	}
	registryIndex := func(name string) int {
		return slices.IndexFunc(eventTypes, func(et *EventType) bool { return et.Name == name })
	}
	slices.SortStableFunc(configs, func(a, b *anorak_model.EventConfig) int { return registryIndex(a.Type) - registryIndex(b.Type) })
	return configs, notes
}

// onEventNote is why an event of on: is not copied at all, or "" for one that may be. A pipeline file (file) may also
// have Anorak's own events.
func onEventNote(name string, file bool) string {
	switch name {
	case "push", "pull_request", "pull_request_review", "create", "delete", "release", "registry_package", "issues", "issue_comment", "schedule", "workflow_dispatch", webhookEvent:
		return ""
	case "drive", "workflow_run", BeforePublishingEvent:
		if file {
			return ""
		}
	}
	switch name {
	case "pull_request_target":
		return name + " (runs the base branch's file, unlike pull_request)"
	case "workflow_call":
		return name + " (only runs from another workflow)"
	case "drive":
		return name + " (add it on the shared pipeline's card in the repository using it: Actions has no Drive event)"
	case BeforePublishingEvent:
		return name + " (only a pipeline file can have it: Publish starts it)"
	case "workflow_run":
		return name + " (add Pipeline run finished on the shared pipeline's card in the repository using it and pick the pipelines: Anorak waits for pipelines, not workflows)"
	}
	return name + " (not a pipeline event)"
}

// eventFromOn converts one event of on:, or returns nil and why not. The note may also come with an event whose
// activity types were narrowed. A pipeline file (file) also has the keys of fileFilterKeys.
func eventFromOn(ev *jobparser.Event, file bool) (*anorak_model.EventConfig, string) {
	et := GetEventType(ev.Name)
	config := &anorak_model.EventConfig{Type: ev.Name}
	acts := ev.Acts()
	switch ev.Name {
	case "workflow_dispatch":
		return config, ""
	case webhookEvent:
		for _, t := range acts["types"] {
			if err := checkFilterValue(et, FilterEventTypes, t); err != nil {
				return nil, fmt.Sprintf("%s (types %q: %v)", ev.Name, t, err)
			}
			if !slices.Contains(config.EventTypes, t) {
				config.EventTypes = append(config.EventTypes, t)
			}
		}
	case "schedule":
		if len(acts) > 0 {
			return nil, "schedule (must be a list of cron entries)"
		}
		for _, s := range ev.Schedules() {
			if s["cron"] == "" {
				return nil, "schedule (an entry has no cron)"
			}
			config.Cron = append(config.Cron, s["cron"])
		}
		if len(config.Cron) == 0 {
			return nil, "schedule (no cron)"
		}
	}
	keys := onFilterKeys[ev.Name]
	if file {
		keys = slices.Concat(keys, fileFilterKeys[ev.Name])
	}
	for _, key := range slices.Sorted(maps.Keys(acts)) {
		if !slices.Contains(keys, key) {
			return nil, fmt.Sprintf("%s (%s is not supported)", ev.Name, key)
		}
	}
	if slices.Contains(et.Filters, FilterBranches) {
		config.Branches = onPatterns(acts, "branches", true)
	}
	if slices.Contains(et.Filters, FilterTags) {
		config.Tags = onPatterns(acts, "tags", true)
	}
	if slices.Contains(et.Filters, FilterPaths) {
		config.Paths = onPatterns(acts, "paths", false)
	}

	var note string
	if slices.Contains(et.Filters, FilterActivityTypes) {
		types, ok := acts["types"]
		if !ok {
			types = onDefaultTypes(et)
		}
		var dropped []string
		for _, t := range types {
			if ev.Name == "release" && t == "updated" {
				t = "edited" // as Gitea Actions names it
			}
			if !slices.Contains(et.ActiveActivityTypes, t) {
				dropped = append(dropped, t)
			} else if !slices.Contains(config.ActivityTypes, t) {
				config.ActivityTypes = append(config.ActivityTypes, t)
			}
		}
		slices.SortFunc(config.ActivityTypes, func(a, b string) int {
			return slices.Index(et.ActivityTypes, a) - slices.Index(et.ActivityTypes, b)
		})
		if len(config.ActivityTypes) == 0 { // none would store the defaults
			if len(dropped) == 0 {
				return nil, ev.Name + " (no types)"
			}
			return nil, fmt.Sprintf("%s (types %s don't run pipelines)", ev.Name, strings.Join(dropped, ", "))
		}
		if len(dropped) > 0 {
			note = fmt.Sprintf("%s types %s", ev.Name, strings.Join(dropped, ", "))
		}
	}

	if file {
		config.Labels, config.ReviewStates, config.Commands = acts["labels"], acts["review_states"], acts["commands"]
		config.PackageTypes, config.PackageNames, config.PackageVersions = acts["package_types"], acts["package_names"], acts["package_versions"]
		config.MediaTypes, config.DriveKinds = acts["media_types"], acts["drive_kinds"]
		config.Triggers, config.Results = acts["triggers"], acts["results"]
	}
	for _, f := range []struct {
		filter EventFilter
		values []string
	}{
		{FilterBranches, config.Branches},
		{FilterTags, config.Tags},
		{FilterPaths, config.Paths},
		{FilterCron, config.Cron},
		{FilterLabels, config.Labels},
		{FilterReviewStates, config.ReviewStates},
		{FilterCommands, config.Commands},
		{FilterPackageTypes, config.PackageTypes},
		{FilterPackageNames, config.PackageNames},
		{FilterPackageVersions, config.PackageVersions},
		{FilterMediaTypes, config.MediaTypes},
		{FilterDriveKinds, config.DriveKinds},
		{FilterTriggers, config.Triggers},
		{FilterResults, config.Results},
	} {
		for _, v := range f.values {
			if err := checkFilterValue(et, f.filter, v); err != nil {
				return nil, fmt.Sprintf("%s (%s %q: %v)", ev.Name, f.filter, v, err)
			}
		}
	}
	if config.Type == "schedule" && cronTooOften(config.Cron, time.Now()) {
		return nil, fmt.Sprintf("%s (%v)", ev.Name, errCronTooOften)
	}
	return config, note
}

// onDefaultTypes are the activity types an event of on: without types runs on.
func onDefaultTypes(et *EventType) []string {
	switch et.Name {
	case "release", "pull_request_review", "registry_package", "issues", "issue_comment":
		return et.ActiveActivityTypes // Actions runs these without types on all of them
	}
	return et.DefaultActivityTypes
}

// onPatterns turns an include list and its -ignore list into one list, where a later "!pattern" excludes. For branches and
// tags, a key set even to an empty list keeps the other ref type from matching, as in Actions, so it becomes "**".
func onPatterns(acts map[string][]string, key string, isRef bool) []string {
	include, hasInclude := acts[key]
	ignore, hasIgnore := acts[key+"-ignore"]
	patterns := slices.Clone(include)
	if len(patterns) == 0 && (len(ignore) > 0 || isRef && (hasInclude || hasIgnore)) {
		patterns = []string{"**"}
	}
	for _, p := range ignore {
		patterns = append(patterns, "!"+p)
	}
	if len(patterns) == 0 {
		return nil
	}
	return patterns
}
