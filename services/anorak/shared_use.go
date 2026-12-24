// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"go.yaml.in/yaml/v4"
)

// A use is a trigger a person set up by hand: a shared pipeline the repository uses, or an extra start rule on its own
// store that the convert left. Its page edits its events with the Starts on form, through a small on: document.

// UseOnContent writes a use's events as the on: of a document the Starts on form edits as it edits a pipeline file's.
func UseOnContent(events []*anorak_model.EventConfig) ([]byte, error) {
	return writeOnEvents([]byte("name: use\n"), events) // a block mapping: the editor refuses flow style
}

// UseOnView is a use's events as the Starts on form shows them. on: has each event once, so with one stored twice they
// are read one by one.
func UseOnView(events []*anorak_model.EventConfig) (*pipeline.OnView, error) {
	content, err := UseOnContent(events)
	if err != nil {
		return nil, err
	}
	view := pipeline.PipelineOn.Read(content)
	types := container.Set[string]{}
	for _, ev := range events {
		types.Add(ev.Type)
	}
	if len(types) == len(events) {
		return &view, nil
	}
	view.Events = nil
	for _, ev := range events {
		if content, err = UseOnContent([]*anorak_model.EventConfig{ev}); err != nil {
			return nil, err
		}
		view.Events = append(view.Events, pipeline.PipelineOn.Read(content).Events...)
	}
	return &view, nil
}

// UseEventsOf reads a use's events back from such a document, with why they can't be saved.
func UseEventsOf(content []byte) ([]*anorak_model.EventConfig, []string) {
	var doc struct {
		On yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, []string{err.Error()}
	}
	events, notes := readOn(&doc.On, true)
	var problems []string
	for _, n := range notes {
		if n.Blocking {
			problems = append(problems, n.Text)
		}
	}
	for _, e := range normalizeEvents(events) {
		problems = append(problems, eventFieldName(e.Field, events)+": "+e.Message)
	}
	return events, problems
}

// UseEventsEditable reports whether the Starts on form can edit a use's events: written as on: and read back they are
// exactly the stored ones, which an event stored twice, or a filter on: can't say, never are.
func UseEventsEditable(t *anorak_model.Trigger) bool {
	seen := map[string]bool{}
	for _, ev := range t.Events {
		if seen[ev.Type] {
			return false
		}
		seen[ev.Type] = true
	}
	content, err := UseOnContent(t.Events)
	if err != nil {
		return false
	}
	back, problems := UseEventsOf(content)
	return len(problems) == 0 && sameEvents(t.Events, back)
}

// sameEvents reports whether two lists hold the same events, whatever their order: on: reads back in its own order.
func sameEvents(a, b []*anorak_model.EventConfig) bool {
	byType := func(events []*anorak_model.EventConfig) string {
		sorted := slices.SortedFunc(slices.Values(events), func(x, y *anorak_model.EventConfig) int { return strings.Compare(x.Type, y.Type) })
		out, _ := json.Marshal(sorted)
		return string(out)
	}
	return len(a) == len(b) && byType(a) == byType(b)
}

// EditUseEvents applies the Starts on form's edits to a use's events and saves them, refused with ErrTriggerChanged
// unless the use is still at version. A pipeline's own start rule changes in its file.
func EditUseEvents(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id, version int64, ops []OnEditOp) (*anorak_model.Trigger, error) {
	t, err := triggerAt(ctx, repo, id, version)
	if err != nil {
		return nil, err
	}
	if t.IsFileOwned() {
		return nil, &StartRuleInFileError{File: t.File}
	}
	if !UseEventsEditable(t) {
		return nil, util.NewInvalidArgumentErrorf("on: can't say exactly what its events do: change them with Change pipeline")
	}
	for _, op := range ops {
		if op.Op == "set_anorak" || strings.HasSuffix(op.Op, "_input") {
			return nil, util.NewInvalidArgumentErrorf("a shared pipeline's events change here; its name and settings change on its card")
		}
	}
	content, err := UseOnContent(t.Events)
	if err != nil {
		return nil, err
	}
	if content, err = ApplyOnEditsTo(pipeline.PipelineOn, content, ops); err != nil {
		return nil, util.NewInvalidArgumentErrorf("%s", err.Error())
	}
	events, problems := UseEventsOf(content)
	if len(problems) > 0 {
		return nil, util.NewInvalidArgumentErrorf("%s", strings.Join(problems, "; "))
	}
	opts := TriggerOptionsOf(t)
	opts.Events = events
	t, err = UpdateTrigger(ctx, repo, by, id, opts)
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		return nil, util.NewInvalidArgumentErrorf("%s", errs.Error())
	}
	return t, err
}

// UseRun is a run of the use as its page draws it: run id when it is one of the use's runs, else its latest; ErrNotExist when
// it has none the doer may see. A run of another use of the same file never shows on this one's graph.
func UseRun(ctx context.Context, doer *user_model.User, code, ci *repo_model.Repository, t *anorak_model.Trigger, run int64) (*PipelineFileRuns, error) {
	if run == 0 {
		latest, err := anorak_model.LatestShownRuns(ctx, code.ID)
		if err != nil {
			return nil, err
		}
		if latest[t.ID] == nil {
			return nil, util.ErrNotExist
		}
		run = latest[t.ID].ID
	}
	r, err := anorak_model.GetRun(ctx, run)
	if err != nil {
		return nil, err
	}
	if r.TriggerID != t.ID {
		return nil, util.ErrNotExist
	}
	return PickedPipelineRun(ctx, doer, ci, code, t.PipelineFile(), run)
}

// FoldedUse picks, from a code repository's triggers in id order, the use that file's page shows in place of the file's
// own start rule: the oldest one that keeps the linked pipeline repository ci's file from getting its row; nil for none.
func FoldedUse(triggers []*anorak_model.Trigger, ci *repo_model.Repository, file string) *anorak_model.Trigger {
	if file == "" {
		return nil
	}
	for _, t := range triggers {
		if blocksFile(t, ci) == file {
			return t
		}
	}
	return nil
}

// UsedByRepos counts the repositories doer can read whose triggers run file of ci.
func UsedByRepos(ctx context.Context, doer *user_model.User, ci *repo_model.Repository, file string) (int, error) {
	used, err := TriggersUsingCIRepo(ctx, doer, ci)
	if err != nil {
		return 0, err
	}
	repos := map[int64]bool{}
	for _, u := range used {
		if slices.Contains(u.Files(), file) {
			repos[u.Repo.ID] = true
		}
	}
	return len(repos), nil
}
