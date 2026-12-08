// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The cards of the pipeline tools: each reads the pipeline, the commits or the pull request as its preview does, and
// pins the change at what it read.

var cardTriggerSettingNames = []string{"branches", "tags", "paths", "activity_types", "labels", "cron", "review_states", "package_types", "package_names", "package_versions", "media_types", "drive_kinds", "commands", "triggers", "results", "event_types"}

// cardTriggerSettingHints say what a null setting means, as the change's refusal of an empty one does.
var cardTriggerSettingHints = map[string]string{
	"branches": "to match every branch", "tags": "to match every tag", "paths": "to match every path",
	"activity_types": "for the default activity types", "labels": "to match every label", "cron": "to keep the schedule's", "review_states": "to match every review state",
	"package_types": "to match every package type", "package_names": "to match every package", "package_versions": "to match every version",
	"media_types": "to match every media type", "drive_kinds": "to match docs and artifacts", "commands": "to match every comment", "triggers": "to keep the triggers it waits for", "results": "for success only",
	"event_types": "to match every event type",
}

var cardTriggerTypeRe = regexp.MustCompile(`^[a-z_]{1,64}$`)

func cardSettingsOf(t agent.PipelineTrigger) map[string][]string {
	return map[string][]string{
		"branches": t.Branches, "tags": t.Tags, "paths": t.Paths, "activity_types": t.ActivityTypes, "labels": t.Labels, "cron": t.Cron, "review_states": t.ReviewStates,
		"package_types": t.PackageTypes, "package_names": t.PackageNames, "package_versions": t.PackageVersions,
		"media_types": t.MediaTypes, "drive_kinds": t.DriveKinds, "commands": t.Commands, "triggers": t.Triggers, "results": t.Results, "event_types": t.EventTypes,
	}
}

// cardTriggerSettings are a trigger's settings as its card shows them, empty when it has none.
func cardTriggerSettings(settings map[string][]string) string {
	var parts []string
	for _, name := range cardTriggerSettingNames {
		if len(settings[name]) > 0 {
			parts = append(parts, name+" "+strings.Join(settings[name], ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// cardSettings are a tool's trigger settings by name, nil for a null one, which clears it, refused as the change refuses
// them so that the driver isn't asked about a call that can only fail.
func cardSettings(raw map[string]json.Value, adding bool) (map[string][]string, error) {
	settings := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var values []string
		v := raw[name]
		switch {
		case !slices.Contains(cardTriggerSettingNames, name):
			return nil, cardInvalid("%s is not a trigger setting: give %s", name, strings.Join(cardTriggerSettingNames, ", "))
		case v.Kind() == 'n':
		case json.Unmarshal(v, &values) != nil:
			return nil, cardInvalid("settings.%s: must be a list of strings, or null", name)
		case len(values) == 0 || slices.ContainsFunc(values, func(e string) bool { return strings.TrimSpace(e) == "" }):
			how := "pass null"
			if adding {
				how = "leave it out"
			}
			return nil, cardInvalid("settings.%s: is empty: %s %s", name, how, cardTriggerSettingHints[name])
		default:
			for i := range values {
				values[i] = strings.TrimSpace(values[i])
			}
		}
		settings[name] = values
	}
	return settings, nil
}

func cardList(values []string) string {
	if len(values) == 0 {
		return "none"
	}
	return strings.Join(values, ", ")
}

func cardJSON(v any) string {
	b, _ := json.MarshalDeterministic(v)
	return string(b)
}

func cardSHA(sha string) string { return sha[:min(len(sha), 7)] }

// cardJSONType is whether after, as JSON decodes it, has before's field type: strings but for the booleans and params.
func cardJSONType(before, after any) bool {
	switch before.(type) {
	case bool:
		_, ok := after.(bool)
		return ok
	case map[string]any:
		_, ok := after.(map[string]any)
		return ok
	}
	_, ok := after.(string)
	return ok
}

// cardPipelineChanges are what update_pipeline's fields change, for its card, and why they can't be asked about.
func cardPipelineChanges(p *agent.Pipeline, fields map[string]json.Value) ([]string, error) {
	params := p.Params
	if params == nil {
		params = map[string]any{}
	}
	old := map[string]any{"name": p.Name, "enabled": p.Enabled, "cancel_older": p.CancelOlder, "params": params}
	sources := map[string]any{"repo": p.Source.Repo, "ref_type": p.Source.RefType, "ref": p.Source.Ref, "ask_updates": p.Source.AskUpdates, "pipelines": p.Source.Pipelines}
	var changes []string
	change := func(field string, before any, raw json.Value) error {
		var after any
		if json.Unmarshal(raw, &after) == nil && after == nil {
			return cardInvalid("%s: can't be null: leave it out to keep it", field)
		}
		if !cardJSONType(before, after) {
			return cardInvalid("%s: has the wrong type", field)
		}
		changes = append(changes, fmt.Sprintf("%s %s → %s", field, cardJSON(before), cardJSON(after)))
		if s, ok := after.(string); ok && field == "name" && s != p.Name {
			changes[len(changes)-1] += fmt.Sprintf(" (its required check anorak/%s becomes anorak/%s)", p.Name, s)
		}
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		var source map[string]json.Value
		switch {
		case k == "manual":
			return nil, cardInvalid("add or remove the workflow_dispatch trigger with add_pipeline_trigger or remove_pipeline_trigger")
		case k == "source" && fields[k].Kind() == 'n':
			return nil, cardInvalid("source: can't be null: leave it out to keep it")
		case k == "source" && json.Unmarshal(fields[k], &source) != nil:
			return nil, cardInvalid("source: has the wrong type")
		case k == "source":
			for _, sk := range slices.Sorted(maps.Keys(source)) {
				before, ok := sources[sk]
				if !ok {
					return nil, cardInvalid("source.%s is not part of a source: give repo, ref_type, ref, ask_updates or pipelines", sk)
				}
				if err := change("source."+sk, before, source[sk]); err != nil {
					return nil, err
				}
			}
		case old[k] != nil:
			if err := change(k, old[k], fields[k]); err != nil {
				return nil, err
			}
		default:
			return nil, cardInvalid("%s is not a field update_pipeline changes: give name, enabled, source, cancel_older or params", k)
		}
	}
	if len(changes) == 0 {
		return nil, cardInvalid("give at least one field to change")
	}
	return changes, nil
}

type pipelineChangeInput struct {
	PipelineID int64                 `json:"pipeline_id"`
	ID         int64                 `json:"id"` // update_pipeline's
	TriggerID  string                `json:"trigger_id"`
	Type       string                `json:"type"`
	Settings   map[string]json.Value `json:"settings"`
	Fields     map[string]json.Value `json:"fields"`
}

// pipelineChangeCard reads the pipeline a change names and pins the change at its version: words says what it changes,
// and the request's method, path below the pipeline and body.
func pipelineChangeCard(ctx context.Context, c *cardCall, input json.Value, bad string, words func(in *pipelineChangeInput, p *agent.Pipeline) (string, string, string, any, error)) (string, agent.LeaseRequest, error) {
	var in pipelineChangeInput
	if json.Unmarshal(input, &in) != nil || cmp.Or(in.PipelineID, in.ID) < 1 {
		return "", agent.LeaseRequest{}, cardInvalid("%s", bad)
	}
	in.PipelineID = cmp.Or(in.PipelineID, in.ID)
	p, err := AgentLeasePipeline(ctx, c.runner, c.attemptID, c.gen, in.PipelineID)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	summary, method, path, body, err := words(&in, p)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	req := agent.LeaseRequest{Method: method, Path: "/pipelines/" + strconv.FormatInt(p.ID, 10) + path, Query: map[string]string{"expect": strconv.FormatInt(p.Version, 10)}}
	if body != nil {
		if req.Body, err = json.Marshal(body); err != nil {
			return "", agent.LeaseRequest{}, err
		}
	}
	return summary, req, nil
}

func cardTrigger(in *pipelineChangeInput, p *agent.Pipeline) (agent.PipelineTrigger, error) {
	i := slices.IndexFunc(p.Triggers, func(t agent.PipelineTrigger) bool { return t.ID == in.TriggerID })
	if !cardTriggerTypeRe.MatchString(in.TriggerID) || i < 0 {
		return agent.PipelineTrigger{}, cardInvalid("pipeline #%d has no %s trigger", p.ID, in.TriggerID)
	}
	return p.Triggers[i], nil
}

func addTriggerCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	return pipelineChangeCard(ctx, c, input, "give the pipeline's id, the event type and its settings", func(in *pipelineChangeInput, p *agent.Pipeline) (string, string, string, any, error) {
		settings, err := cardSettings(in.Settings, true)
		if err != nil {
			return "", "", "", nil, err
		} else if !cardTriggerTypeRe.MatchString(in.Type) {
			return "", "", "", nil, cardInvalid("%q is not an event type", in.Type)
		}
		return fmt.Sprintf("Add a %s trigger%s to pipeline #%d %s", in.Type, cardTriggerSettings(settings), p.ID, p.Name), http.MethodPost, "/triggers", agent.PipelineTriggerAddition{Type: in.Type, Settings: in.Settings}, nil
	})
}

func updateTriggerCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	return pipelineChangeCard(ctx, c, input, "give the pipeline's id, the trigger's id and the settings to change", func(in *pipelineChangeInput, p *agent.Pipeline) (string, string, string, any, error) {
		t, err := cardTrigger(in, p)
		if err != nil {
			return "", "", "", nil, err
		}
		settings, err := cardSettings(in.Settings, false)
		if err != nil {
			return "", "", "", nil, err
		}
		var changes []string
		old := cardSettingsOf(t)
		for _, name := range cardTriggerSettingNames {
			if values, ok := settings[name]; ok {
				after := cardList(values)
				if name == "activity_types" && values == nil {
					after = "the defaults"
				}
				changes = append(changes, fmt.Sprintf("%s %s → %s", name, cardList(old[name]), after))
			}
		}
		if len(changes) == 0 {
			return "", "", "", nil, cardInvalid("give at least one setting to change")
		}
		return fmt.Sprintf("Change the %s trigger of pipeline #%d %s: %s", t.ID, p.ID, p.Name, strings.Join(changes, "; ")), http.MethodPatch, "/triggers/" + url.PathEscape(t.ID), in.Settings, nil
	})
}

func removeTriggerCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	return pipelineChangeCard(ctx, c, input, "give the pipeline's id and the trigger's id, its event type, as read_pipeline gave them", func(in *pipelineChangeInput, p *agent.Pipeline) (string, string, string, any, error) {
		t, err := cardTrigger(in, p)
		if err != nil {
			return "", "", "", nil, err
		}
		return fmt.Sprintf("Remove the %s trigger%s from pipeline #%d %s", t.ID, cardTriggerSettings(cardSettingsOf(t)), p.ID, p.Name), http.MethodDelete, "/triggers/" + url.PathEscape(t.ID), nil, nil
	})
}

func updatePipelineCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	return pipelineChangeCard(ctx, c, input, "give the pipeline's id and the fields to change", func(in *pipelineChangeInput, p *agent.Pipeline) (string, string, string, any, error) {
		changes, err := cardPipelineChanges(p, in.Fields)
		if err != nil {
			return "", "", "", nil, err
		}
		return fmt.Sprintf("Change pipeline #%d %s: %s", p.ID, p.Name, strings.Join(changes, "; ")), http.MethodPatch, "", in.Fields, nil
	})
}

func cardRef(ref string) string {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		return "tag " + tag
	}
	return ref
}

func runPipelineCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		ID     int64          `json:"id"`
		Draft  string         `json:"draft"`
		Repo   string         `json:"repo"`
		Ref    string         `json:"ref"`
		CIRef  string         `json:"ci_ref"`
		Params map[string]any `json:"params"`
	}
	if json.Unmarshal(input, &in) != nil || (in.ID < 1) == (in.Draft == "") {
		return "", agent.LeaseRequest{}, cardInvalid("give the id of a pipeline list_pipelines gave, or draft, a pipeline file of your draft; and a ref, a ci_ref and params if you need them")
	}
	if in.Draft != "" {
		p, err := AgentLeaseDraftRunPreview(ctx, c.runner, c.attemptID, c.gen, in.Repo, in.Draft, in.Ref)
		if err != nil {
			return "", agent.LeaseRequest{}, err
		}
		summary := fmt.Sprintf("Try draft %s (%s %s @ %s) on %s @ %s, as you: it posts no status", p.File, p.Repo, p.Branch, cardSHA(p.Head), cardRef(p.Ref), cardSHA(p.SHA))
		if len(in.Params) > 0 {
			summary += "; params " + cardJSON(in.Params)
		}
		body, err := json.Marshal(agent.DraftRunRequest{Repo: p.Repo, File: p.File, Ref: p.Ref, Params: in.Params, ExpectedHead: p.Head, ExpectedSHA: p.SHA})
		return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/draft-runs", Body: body}, err
	}
	p, err := AgentLeasePipelineRunPreview(ctx, c.runner, c.attemptID, c.gen, in.ID, in.Ref, in.CIRef)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	ciRef := p.CIRef
	if ciRef == p.CISHA { // a version names its commit
		ciRef = "version"
	}
	summary := fmt.Sprintf("Run pipeline #%d %s on %s @ %s (CI %s %s @ %s): pipelines %s", p.ID, p.Name, cardRef(p.Ref), cardSHA(p.SHA), p.CIRepo, ciRef, cardSHA(p.CISHA), p.Pipelines)
	params := maps.Clone(p.Params)
	if params == nil {
		params = map[string]any{}
	}
	maps.Copy(params, in.Params)
	if len(params) > 0 {
		summary += "; params " + cardJSON(params)
	}
	body, err := json.Marshal(agent.PipelineRunRequest{Ref: p.Ref, CIRef: p.CIRef, Params: in.Params, ExpectedSHA: p.SHA, ExpectedCISHA: p.CISHA, ExpectedVersion: p.Version})
	return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/pipelines/" + strconv.FormatInt(p.ID, 10) + "/runs", Body: body}, err
}

func createPipelineCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Name        string         `json:"name"`
		Enabled     *bool          `json:"enabled"`
		CancelOlder bool           `json:"cancel_older"`
		Params      map[string]any `json:"params"`
	}
	var raw map[string]json.Value
	if json.Unmarshal(input, &in) != nil || json.Unmarshal(input, &raw) != nil {
		return "", agent.LeaseRequest{}, cardInvalid("give the pipeline's name, source and triggers, as read_pipeline shows them, or leave triggers out to copy them from the on: of the first file")
	}
	check, _, err := AgentLeaseCreatePipeline(ctx, c.runner, c.attemptID, c.gen, maps.Clone(raw), true, "")
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	var ref string
	switch {
	case check.RefType == "branch" && check.Ref == "":
		ref = "production (" + check.DefaultBranch + ")"
	case check.RefType == "version":
		ref = "version " + cardSHA(check.Ref)
		if check.AskUpdates {
			ref += ", asking about newer ones"
		}
	case check.RefType == "newest_tag":
		ref = "newest tag"
		if check.Ref != "" {
			ref += " matching " + check.Ref
		}
	default:
		ref = check.RefType + " " + check.Ref
	}
	triggers := make([]string, 0, len(check.Triggers))
	additions := make([]agent.PipelineTriggerAddition, 0, len(check.Triggers))
	for _, t := range check.Triggers { // as the server resolved them, so a file that moves since can't change what is created
		settings := cardSettingsOf(t)
		text := cardTriggerSettings(settings)
		switch {
		case t.Type == "workflow_dispatch":
			text = " (manual: code writers may run it)"
		case text == "":
			text = " (no filters: every " + t.Type + " event)"
		}
		triggers = append(triggers, t.Type+text)
		add := agent.PipelineTriggerAddition{Type: t.Type}
		for name, values := range settings {
			if len(values) > 0 {
				if add.Settings == nil {
					add.Settings = map[string]json.Value{}
				}
				add.Settings[name], _ = json.Marshal(values)
			}
		}
		additions = append(additions, add)
	}
	from := ""
	if check.TriggersFrom != "" {
		from = " from the on: of " + check.TriggersFrom
	}
	summary := fmt.Sprintf("Create pipeline %s: pipelines %s from %s %s; triggers%s %s", in.Name, check.Pipelines, check.Repo, ref, from, strings.Join(triggers, ", "))
	if len(check.Warnings) > 0 {
		summary += "; " + strings.Join(check.Warnings, "; ")
	}
	if len(in.Params) > 0 {
		summary += "; params " + cardJSON(in.Params)
	}
	if in.CancelOlder {
		summary += "; cancels older runs"
	}
	if in.Enabled != nil && !*in.Enabled {
		summary += "; disabled"
	}
	if raw["triggers"], err = json.Marshal(additions); err != nil {
		return "", agent.LeaseRequest{}, err
	}
	body, err := json.Marshal(raw)
	return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/pipelines", Query: map[string]string{"expect_repo": check.Repo}, Body: body}, err
}

type ciChangeInput struct {
	Repo  string `json:"repo"`
	Title string `json:"title"`
}

func decodeCIChange(input json.Value) (ciChangeInput, error) {
	var in ciChangeInput
	if json.Unmarshal(input, &in) != nil {
		return in, cardInvalid("give repo, a pipeline repository this repository links to, or leave it out for its own pipeline store")
	}
	return in, nil
}

func cardCommits(commits int, files []string) string {
	if commits == 1 {
		return "1 commit: " + strings.Join(files, ", ")
	}
	return fmt.Sprintf("%d commits: %s", commits, strings.Join(files, ", "))
}

func startCIChangeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	in, err := decodeCIChange(input)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	words := "Start a branch for a pipeline change in " + in.Repo
	if in.Repo == "" {
		if in.Repo, err = OwnStoreName(ctx, c.d.repo); err != nil {
			return "", agent.LeaseRequest{}, err
		}
		words = "Start a branch for a pipeline change in " + in.Repo + ", this repository's pipeline store"
	}
	body, err := json.Marshal(map[string]string{"repo": in.Repo}) // the store's name this turn's git token reaches
	return words, agent.LeaseRequest{Method: http.MethodPost, Path: "/ci-branches", Body: body}, err
}

func proposeCIChangeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	in, err := decodeCIChange(input)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	check, _, err := AgentLeaseProposeCIChange(ctx, c.runner, c.attemptID, c.gen, in.Repo, "", "", true)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	body, err := json.Marshal(map[string]string{"repo": check.Repo, "title": in.Title, "at": check.At}) // the card's repository, even when the call named none
	return fmt.Sprintf("Ready to promote: %s in %s (%s)", check.Branch, check.Repo, cardCommits(check.Commits, check.Files)),
		agent.LeaseRequest{Method: http.MethodPost, Path: "/ci-changes", Body: body}, err
}

func mergeCIChangeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	in, err := decodeCIChange(input)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	check, _, err := AgentLeaseMergeCIChange(ctx, c.runner, c.attemptID, c.gen, in.Repo, agent.CIMergeCard{}, true)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	body, err := json.Marshal(map[string]any{"repo": check.Repo, "number": check.Number, "base": check.BaseBranch, "head": check.Head})
	return fmt.Sprintf("Promote to production: %s @ %s in %s (%s): %s", check.Branch, cardSHA(check.Head), check.Repo, cardCommits(check.Commits, check.Files), check.URL),
		agent.LeaseRequest{Method: http.MethodPost, Path: "/ci-merges", Body: body}, err
}

func proposeRunnerChangeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in agent.RunnerChange
	if json.Unmarshal(input, &in) != nil || len(in.Templates)+len(in.Counts) == 0 {
		return "", agent.LeaseRequest{}, cardInvalid("give templates, file texts by template name (null removes one), or counts, runners by template name, or both")
	}
	change := &agent.RunnerChange{Templates: in.Templates, Counts: in.Counts, Title: in.Title}
	check, _, err := AgentLeaseProposeRunnerChange(ctx, c.runner, c.attemptID, c.gen, change, true)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	parts := make([]string, 0, len(check.Files))
	for _, f := range check.Files {
		part := cmp.Or(map[string]string{"create": "adds", "delete": "removes"}[f.Op], "changes") + " " + f.Path
		if strings.HasSuffix(f.Path, "/fleet.yaml") && len(check.Counts) > 0 {
			part += " (" + strings.Join(check.Counts, ", ") + ")"
		}
		parts = append(parts, part)
	}
	summary := fmt.Sprintf("Open a pull request in %s from %s to %s: %q: %s.", check.Repo, check.Branch, check.BaseBranch, check.Title, strings.Join(parts, "; "))
	if before := slices.Concat(check.ApplyNotes, check.ApplyConfirms); len(before) > 0 {
		summary += " Before it applies: " + strings.Join(before, "; ") + "."
	}
	expect := check.Expect
	body, err := json.Marshal(agent.RunnerChange{Templates: in.Templates, Counts: in.Counts, Title: check.Title, NewBranch: check.Branch, Expect: &expect})
	return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/runner-changes", Body: body}, err
}

func testNodeCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		RunID        int64  `json:"run_id"`
		ActionsRunID int64  `json:"actions_run_id"`
		File         string `json:"file"`
		Node         string `json:"node"`
		CIRef        string `json:"ci_ref"`
		Kind         string `json:"kind"`
		Step         int    `json:"step"`
	}
	if json.Unmarshal(input, &in) != nil || in.Node == "" || (in.RunID == 0) == (in.ActionsRunID == 0) || in.Kind != "" && in.Kind != "node" && in.Kind != "upto" {
		return "", agent.LeaseRequest{}, cardInvalid("give node, and run_id (a pipeline run list_pipeline_runs gave) or actions_run_id and file; kind is node or upto with step")
	}
	start := agent.NodeTestStart{Run: in.RunID, ActionsRun: in.ActionsRunID, File: in.File, Node: in.Node, CIRef: in.CIRef, Kind: in.Kind, Step: in.Step}
	p, err := AgentLeaseNodeTestPreview(ctx, c.runner, c.attemptID, c.gen, start)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	from := "run " + strconv.FormatInt(p.SourceRun, 10)
	if p.SourceActionRun != 0 {
		from = "Actions run " + strconv.FormatInt(p.SourceActionRun, 10)
	}
	at := p.RefType + " " + p.Ref
	if p.RefType == "commit" {
		at = "the commit " + from + " ran"
	}
	what := "node " + p.Node
	if in.Kind == "upto" {
		what = fmt.Sprintf("steps 1 to %d of node %s", in.Step, p.Node)
	}
	start.CISHA = p.CISHA
	body, err := json.Marshal(start)
	return fmt.Sprintf("Test %s of %s (%s, %s @ %s) in %s, given the needs and inputs it had in %s: it runs as you, with %s's Actions secrets", what, p.File, p.CIRepo, at, cardSHA(p.CISHA), p.Repo, from, p.Repo),
		agent.LeaseRequest{Method: http.MethodPost, Path: "/node-tests", Body: body}, err
}

func testMCPServerCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Server string `json:"server"`
		CIRepo string `json:"ci_repo"`
		CIRef  string `json:"ci_ref"`
	}
	if json.Unmarshal(input, &in) != nil || in.Server == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give server, the server's name or its file such as mcp/github.yaml")
	}
	file := in.Server
	if !strings.Contains(file, "/") {
		file = "mcp/" + strings.TrimSuffix(file, ".yaml") + ".yaml"
	}
	p, err := AgentLeaseMCPTestPreview(ctx, c.runner, c.attemptID, c.gen, in.CIRepo, file, in.CIRef)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	if p.Program && !p.Allowed {
		return "", agent.LeaseRequest{}, cardInvalid("%s starts a program on the agent host that the driver hasn't allowed as it reads at %s: ask them to allow it on the server's page", p.File, p.Ref)
	}
	reach := "sign in to " + p.Host
	switch {
	case p.Program:
		reach = "start `" + p.Host + "` on the agent host in your account"
	case p.AsYou:
		reach += " with your own connection"
	}
	if len(p.Secrets) > 0 {
		reach += " with the Actions secrets " + strings.Join(p.Secrets, ", ")
	}
	body, err := json.Marshal(map[string]string{"ci_repo": p.CIRepo, "file": file, "ci_sha": p.CISHA})
	return fmt.Sprintf("Test MCP server %s of %s (%s @ %s): %s and list its tools; nothing is saved or called", p.File, p.CIRepo, p.Ref, cardSHA(p.CISHA), reach),
		agent.LeaseRequest{Method: http.MethodPost, Path: "/mcp-test", Body: body}, err
}

func linkPipelineRepoCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in struct {
		Repo   string `json:"repo"`
		Unlink bool   `json:"unlink"`
	}
	if json.Unmarshal(input, &in) != nil || in.Repo == "" {
		return "", agent.LeaseRequest{}, cardInvalid("give repo, the pipeline repository's full name")
	}
	links, s, err := AgentLeasePipelineLinks(ctx, c.runner, c.attemptID, c.gen, in.Repo)
	if err != nil {
		return "", agent.LeaseRequest{}, err
	}
	switch {
	case s == nil:
		return "", agent.LeaseRequest{}, cardInvalid("the server didn't read that repository")
	case in.Unlink && !s.Linked:
		return "", agent.LeaseRequest{}, cardInvalid("%s isn't linked", s.Repo)
	case in.Unlink && s.OwnStore:
		return "", agent.LeaseRequest{}, cardInvalid("%s is this repository's own pipeline store, which stays linked", s.Repo)
	case !in.Unlink && s.Linked:
		return "", agent.LeaseRequest{}, cardInvalid("%s is linked already", s.Repo)
	case !in.Unlink && !slices.Contains(links.Linkable, s.Repo):
		return "", agent.LeaseRequest{}, cardInvalid("%s isn't a pipeline repository this repository may link; it may link: %s", s.Repo, strings.Join(links.Linkable, ", "))
	}
	summary := fmt.Sprintf("Link pipeline repository %s: this repository's triggers may use its pipeline files, and its agent tasks may push their own branch there", s.Repo)
	if in.Unlink {
		summary = fmt.Sprintf("Unlink pipeline repository %s: triggers that use it keep running", s.Repo)
	}
	body, err := json.Marshal(agent.PipelineLinkChange{Repo: s.Repo, Unlink: in.Unlink, RepoID: s.RepoID, Linked: s.Linked})
	return summary, agent.LeaseRequest{Method: http.MethodPost, Path: "/pipeline-links", Body: body}, err
}
