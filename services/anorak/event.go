// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	anorak_model "gitea.dev/models/anorak"
	packages_model "gitea.dev/models/packages"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/glob"
)

type EventFilter string

const (
	FilterBranches        EventFilter = "branches"
	FilterTags            EventFilter = "tags"
	FilterPaths           EventFilter = "paths"
	FilterActivityTypes   EventFilter = "activity_types"
	FilterLabels          EventFilter = "labels"
	FilterCron            EventFilter = "cron"
	FilterReviewStates    EventFilter = "review_states"
	FilterPackageTypes    EventFilter = "package_types"
	FilterPackageNames    EventFilter = "package_names"
	FilterPackageVersions EventFilter = "package_versions"
	FilterMediaTypes      EventFilter = "media_types"
	FilterDriveKinds      EventFilter = "drive_kinds"
	FilterCommands        EventFilter = "commands"
	FilterTriggers        EventFilter = "triggers"
	FilterResults         EventFilter = "results"
	FilterEventTypes      EventFilter = "event_types"

	// not filters of one type, but what every event with something to read takes: see TakesFilter
	FilterIf     EventFilter = "if"
	FilterInputs EventFilter = "inputs"
)

// RunResults are what the results filter takes: how a run ended.
var RunResults = []string{string(anorak_model.RunSuccess), string(anorak_model.RunFailure), string(anorak_model.RunCancelled)}

// maxEventTypeLen is the longest event_types entry, the length GitHub allows a repository_dispatch event_type.
const maxEventTypeLen = 100

// maxChainTriggers is how many triggers a workflow_run event may wait for.
const maxChainTriggers = 20

// DriveKinds are what the drive_kinds filter takes: a file people keep in the Drive, or one an agent task published.
var DriveKinds = []string{"doc", "artifact"}

// ReviewStates are the verdicts the review_states filter takes, as GitHub names them.
var ReviewStates = []string{"approved", "changes_requested", "commented"}

// EventType is a registry entry. Adding an event is a registry change, since triggers store events as JSON.
type EventType struct {
	Name                 string
	DisplayName          string // locale key
	Description          string // locale key
	Filters              []EventFilter
	ActivityTypes        []string // the ones Gitea Actions can match
	ActiveActivityTypes  []string // the ones matching is implemented for
	DefaultActivityTypes []string // stored when a config sets none
	Active               bool     // matching is implemented
}

// BeforePublishingEvent starts a pipeline that checks a push to GitHub before it goes.
const BeforePublishingEvent = "before_publishing"

var eventTypes = []*EventType{
	{
		Name:        "push",
		DisplayName: "repo.settings.pipelines_event_push",
		Description: "repo.settings.pipelines_event_push_desc",
		Filters:     []EventFilter{FilterBranches, FilterTags, FilterPaths},
		Active:      true,
	},
	{
		Name:        "pull_request",
		DisplayName: "repo.settings.pipelines_event_pull_request",
		Description: "repo.settings.pipelines_event_pull_request_desc",
		Filters:     []EventFilter{FilterActivityTypes, FilterLabels, FilterBranches, FilterPaths},
		ActivityTypes: []string{
			"opened", "edited", "closed", "reopened", "synchronize", "assigned", "unassigned",
			"labeled", "unlabeled", "milestoned", "demilestoned", "review_requested", "review_request_removed",
		},
		ActiveActivityTypes: []string{
			"opened", "edited", "closed", "reopened", "synchronize", "assigned", "unassigned",
			"labeled", "unlabeled", "milestoned", "demilestoned", "review_requested", "review_request_removed",
		},
		DefaultActivityTypes: []string{"opened", "synchronize", "reopened"},
		Active:               true,
	},
	{
		Name:                 "pull_request_review",
		DisplayName:          "repo.settings.pipelines_event_pull_request_review",
		Description:          "repo.settings.pipelines_event_pull_request_review_desc",
		Filters:              []EventFilter{FilterActivityTypes, FilterReviewStates, FilterBranches, FilterPaths},
		ActivityTypes:        []string{"submitted", "edited", "dismissed"},
		ActiveActivityTypes:  []string{"submitted", "edited", "dismissed"},
		DefaultActivityTypes: []string{"submitted"},
		Active:               true,
	},
	{
		Name:        "create",
		DisplayName: "repo.settings.pipelines_event_create",
		Description: "repo.settings.pipelines_event_create_desc",
		Filters:     []EventFilter{FilterBranches, FilterTags},
		Active:      true,
	},
	{
		Name:        "delete",
		DisplayName: "repo.settings.pipelines_event_delete",
		Description: "repo.settings.pipelines_event_delete_desc",
		Filters:     []EventFilter{FilterBranches, FilterTags},
		Active:      true,
	},
	{
		Name:        "workflow_dispatch",
		DisplayName: "repo.settings.pipelines_event_workflow_dispatch",
		Description: "repo.settings.pipelines_event_workflow_dispatch_desc",
		Active:      true,
	},
	{
		Name:        "schedule",
		DisplayName: "repo.settings.pipelines_event_schedule",
		Description: "repo.settings.pipelines_event_schedule_desc",
		Filters:     []EventFilter{FilterCron},
		Active:      true,
	},
	{
		Name:                 "release",
		DisplayName:          "repo.settings.pipelines_event_release",
		Description:          "repo.settings.pipelines_event_release_desc",
		Filters:              []EventFilter{FilterActivityTypes},
		ActivityTypes:        []string{"published", "edited", "deleted", "prereleased", "released"},
		ActiveActivityTypes:  []string{"published", "edited", "deleted", "prereleased", "released"},
		DefaultActivityTypes: []string{"published"},
		Active:               true,
	},
	{
		Name:                 "registry_package",
		DisplayName:          "repo.settings.pipelines_event_registry_package",
		Description:          "repo.settings.pipelines_event_registry_package_desc",
		Filters:              []EventFilter{FilterActivityTypes, FilterPackageTypes, FilterPackageNames, FilterPackageVersions},
		ActivityTypes:        []string{"published", "deleted"},
		ActiveActivityTypes:  []string{"published", "deleted"},
		DefaultActivityTypes: []string{"published"},
		Active:               true,
	},
	{
		Name:                 "drive",
		DisplayName:          "repo.settings.pipelines_event_drive",
		Description:          "repo.settings.pipelines_event_drive_desc",
		Filters:              []EventFilter{FilterActivityTypes, FilterDriveKinds, FilterPaths, FilterMediaTypes},
		ActivityTypes:        []string{"uploaded", "changed", "moved", "deleted"},
		ActiveActivityTypes:  []string{"uploaded", "changed", "moved", "deleted"},
		DefaultActivityTypes: []string{"uploaded", "changed"},
		Active:               true,
	},
	{
		Name:        "issues",
		DisplayName: "repo.settings.pipelines_event_issues",
		Description: "repo.settings.pipelines_event_issues_desc",
		Filters:     []EventFilter{FilterActivityTypes, FilterLabels},
		ActivityTypes: []string{
			"opened", "edited", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled", "milestoned", "demilestoned",
		},
		ActiveActivityTypes: []string{
			"opened", "edited", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled", "milestoned", "demilestoned",
		},
		DefaultActivityTypes: []string{"opened"},
		Active:               true,
	},
	{
		Name:                 "issue_comment",
		DisplayName:          "repo.settings.pipelines_event_issue_comment",
		Description:          "repo.settings.pipelines_event_issue_comment_desc",
		Filters:              []EventFilter{FilterActivityTypes, FilterCommands},
		ActivityTypes:        []string{"created", "edited", "deleted"},
		ActiveActivityTypes:  []string{"created", "edited", "deleted"},
		DefaultActivityTypes: []string{"created"},
		Active:               true,
	},
	{
		Name:        "workflow_run",
		DisplayName: "repo.settings.pipelines_event_workflow_run",
		Description: "repo.settings.pipelines_event_workflow_run_desc",
		Filters:     []EventFilter{FilterTriggers, FilterResults},
		Active:      true,
	},
	{
		Name:        BeforePublishingEvent, // only Publish starts it, for every ref it is about to send
		DisplayName: "repo.settings.pipelines_event_before_publishing",
		Description: "repo.settings.pipelines_event_before_publishing_desc",
		Active:      true,
	},
	{
		Name:        webhookEvent,
		DisplayName: "repo.settings.pipelines_event_repository_dispatch",
		Description: "repo.settings.pipelines_event_repository_dispatch_desc",
		Filters:     []EventFilter{FilterEventTypes, FilterBranches},
		Active:      true,
	},
}

// PackageTypes are the package_types filter's names: the registry types packages are published to.
func PackageTypes() []string {
	names := make([]string, len(packages_model.TypeList))
	for i, t := range packages_model.TypeList {
		names[i] = string(t)
	}
	return names
}

// ActivityTypeNotActive reports whether name does not run yet on an active event type. An inactive event type is flagged as a whole.
func (et *EventType) ActivityTypeNotActive(name string) bool {
	return et.Active && !slices.Contains(et.ActiveActivityTypes, name)
}

func EventTypes() []*EventType {
	return eventTypes
}

func GetEventType(name string) *EventType {
	i := slices.IndexFunc(eventTypes, func(e *EventType) bool { return e.Name == name })
	if i < 0 {
		return nil
	}
	return eventTypes[i]
}

// normalizeEvents checks events against the registry and fills in default activity types. Fields are named like "events[0].branches[1]".
func normalizeEvents(events []*anorak_model.EventConfig) pipeline.FieldErrors {
	if len(events) == 0 {
		return pipeline.FieldErrors{{Field: "events", Message: "at least one event is required"}}
	}
	var errs pipeline.FieldErrors
	var crons []string
	cronField := ""
	for i, ev := range events {
		field := fmt.Sprintf("events[%d]", i)
		et := GetEventType(ev.Type)
		if et == nil {
			errs = append(errs, pipeline.FieldError{Field: field + ".type", Message: fmt.Sprintf("unknown event type %q", ev.Type)})
			continue
		}
		set := map[EventFilter][]string{
			FilterBranches: ev.Branches, FilterTags: ev.Tags, FilterPaths: ev.Paths,
			FilterActivityTypes: ev.ActivityTypes, FilterLabels: ev.Labels, FilterCron: ev.Cron, FilterReviewStates: ev.ReviewStates,
			FilterPackageTypes: ev.PackageTypes, FilterPackageNames: ev.PackageNames, FilterPackageVersions: ev.PackageVersions,
			FilterMediaTypes: ev.MediaTypes, FilterDriveKinds: ev.DriveKinds, FilterCommands: ev.Commands,
			FilterTriggers: ev.Triggers, FilterResults: ev.Results, FilterEventTypes: ev.EventTypes, FilterInputs: ev.Inputs,
		}
		if ev.If != "" {
			set[FilterIf] = []string{ev.If}
		}
		for _, filter := range eventFilters {
			values, filterField := set[filter], field+"."+string(filter)
			if !et.TakesFilter(filter) {
				if len(values) > 0 {
					errs = append(errs, pipeline.FieldError{Field: filterField, Message: "is not allowed for " + et.Name})
				}
				continue
			}
			for j, v := range values {
				if err := checkFilterValue(et, filter, v); err != nil {
					at := fmt.Sprintf("%s[%d]", filterField, j)
					if filter == FilterIf { // there is only one
						at = filterField
					}
					errs = append(errs, pipeline.FieldError{Field: at, Message: err.Error()})
				}
			}
		}
		if err := checkEventInputNames(ev.Inputs); err != nil {
			errs = append(errs, pipeline.FieldError{Field: field + ".inputs", Message: err.Error()})
		}
		if et.Name == "schedule" && len(ev.Cron) == 0 {
			errs = append(errs, pipeline.FieldError{Field: field + ".cron", Message: "at least one cron expression is required"})
		} else if et.Name == "schedule" {
			crons, cronField = append(crons, ev.Cron...), field+".cron"
		}
		if len(ev.ActivityTypes) == 0 {
			ev.ActivityTypes = slices.Clone(et.DefaultActivityTypes)
		}
		if et.Name == "workflow_run" {
			if len(ev.Triggers) == 0 {
				errs = append(errs, pipeline.FieldError{Field: field + ".triggers", Message: "pick at least one trigger to wait for"})
			} else if len(ev.Triggers) > maxChainTriggers {
				errs = append(errs, pipeline.FieldError{Field: field + ".triggers", Message: fmt.Sprintf("at most %d triggers", maxChainTriggers)})
			}
			if len(ev.Results) == 0 {
				ev.Results = []string{string(anorak_model.RunSuccess)} // a trigger after a build shouldn't run on a failed one unless asked
			}
		}
		if len(ev.Labels) > 0 && slices.Contains(et.Filters, FilterLabels) && !slices.ContainsFunc(ev.ActivityTypes, IsLabelActivityType) {
			errs = append(errs, pipeline.FieldError{Field: field + ".labels", Message: "only filters the labeled and unlabeled activity types: select one of them"})
		}
	}
	if cronTooOften(crons, time.Now()) { // the entries of every schedule event run together
		errs = append(errs, pipeline.FieldError{Field: cronField, Message: errCronTooOften.Error()})
	}
	return errs
}

// eventFilters are every filter an event config can have, in the order errors list them.
var eventFilters = []EventFilter{
	FilterBranches, FilterTags, FilterPaths, FilterActivityTypes, FilterLabels, FilterCron, FilterReviewStates,
	FilterPackageTypes, FilterPackageNames, FilterPackageVersions, FilterMediaTypes, FilterDriveKinds, FilterCommands,
	FilterTriggers, FilterResults, FilterEventTypes, FilterIf, FilterInputs,
}

var errCronTooOften = errors.New("runs more often than every 5 minutes")

// IsLabelActivityType reports whether a labels filter narrows the activity type; the event's other types ignore it.
func IsLabelActivityType(name string) bool {
	return name == "labeled" || name == "unlabeled"
}

func checkFilterValue(et *EventType, filter EventFilter, v string) error {
	switch filter {
	case FilterActivityTypes:
		if !slices.Contains(et.ActivityTypes, v) {
			return fmt.Errorf("unsupported activity type %q", v)
		} else if et.ActivityTypeNotActive(v) {
			return fmt.Errorf("activity type %q is not active yet", v)
		}
	case FilterLabels:
		if strings.TrimSpace(v) == "" {
			return errors.New("label name is empty")
		}
	case FilterReviewStates:
		if !slices.Contains(ReviewStates, v) {
			return fmt.Errorf("unknown review state %q, one of %s", v, strings.Join(ReviewStates, ", "))
		}
	case FilterPackageTypes:
		if !slices.Contains(PackageTypes(), v) {
			return fmt.Errorf("unknown package type %q, one of %s", v, strings.Join(PackageTypes(), ", "))
		}
	case FilterDriveKinds:
		if !slices.Contains(DriveKinds, v) {
			return fmt.Errorf("unknown kind %q, one of %s", v, strings.Join(DriveKinds, ", "))
		}
	case FilterCommands:
		if strings.TrimSpace(v) == "" {
			return errors.New("command is empty")
		} else if _, err := glob.Compile(v); err != nil {
			return fmt.Errorf("invalid pattern: %w", err)
		}
	case FilterTriggers:
		if _, _, err := ParseChainSource(v); err != nil {
			return err
		}
	case FilterResults:
		if !slices.Contains(RunResults, v) {
			return fmt.Errorf("unknown result %q, one of %s", v, strings.Join(RunResults, ", "))
		}
	case FilterIf:
		return checkEventCond(v)
	case FilterInputs:
		_, _, err := ParseEventInput(v)
		return err
	case FilterEventTypes:
		if v == "" || len(v) > maxEventTypeLen || strings.ContainsFunc(v, unicode.IsSpace) {
			return fmt.Errorf("%q is not an event type: 1 to %d characters, no spaces", v, maxEventTypeLen)
		}
	case FilterCron:
		s, err := parseCron(v)
		if err != nil {
			return fmt.Errorf("invalid cron expression: %w", err)
		} else if s.Next(time.Now()).IsZero() {
			return errors.New("never runs")
		}
	default:
		if v == "" {
			return errors.New("pattern is empty")
		}
		if _, err := glob.CompileWorkflow(v); err != nil {
			return fmt.Errorf("invalid pattern: %w", err)
		}
	}
	return nil
}

// MatchCommand reports whether a comment's first line is one of patterns: each is a glob whose * matches any text,
// tried on the whole line and on its first word, so "/deploy" answers "/deploy staging". No patterns match every comment.
func MatchCommand(patterns []string, line string) bool {
	if len(patterns) == 0 {
		return true
	}
	word, _ := splitCommand(line)
	return slices.ContainsFunc(patterns, func(p string) bool {
		g, err := glob.Compile(p)
		return err == nil && (g.Match(line) || g.Match(word))
	})
}

// commentCommand is a comment's first line, trimmed, which the commands filter matches.
func commentCommand(body string) string {
	line, _, _ := strings.Cut(body, "\n")
	return strings.TrimSpace(line)
}

// splitCommand is a command line's first word and the rest of it, trimmed.
func splitCommand(line string) (name, args string) {
	i := strings.IndexFunc(line, unicode.IsSpace)
	if i < 0 {
		return line, ""
	}
	return line[:i], strings.TrimSpace(line[i:])
}

// ParseChainSource splits a triggers entry into the repo's full name, empty for the trigger's own repo, and the trigger's name.
func ParseChainSource(v string) (repo, name string, _ error) {
	parts := strings.Split(strings.TrimSpace(v), "/")
	switch {
	case len(parts) == 1:
		name = parts[0]
	case len(parts) == 3 && parts[0] != "" && parts[1] != "":
		repo, name = parts[0]+"/"+parts[1], parts[2]
	default:
		return "", "", fmt.Errorf("%q is not a trigger name or owner/repo/name", v)
	}
	if !triggerNameRegexp.MatchString(name) {
		return "", "", fmt.Errorf("%q is not a trigger name", name)
	}
	return repo, name, nil
}
