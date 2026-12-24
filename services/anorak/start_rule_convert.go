// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	files_service "gitea.dev/services/repository/files"
)

// ConvertTriggersOptions are what the one-time convert works on: the code repos (none for every one whose own store
// became a pipeline repository), whether it writes, and as whom it commits.
type ConvertTriggersOptions struct {
	Repos []*repo_model.Repository
	Write bool
	Doer  *user_model.User
}

// ConvertTotals counts what a convert did, or a dry run would do.
type ConvertTotals struct{ Converted, Left, Starting int }

// ConvertTriggers writes each trigger of a repository's former own store (converted at upgrade, converted_from) into its
// pipeline file once, as a start rule: its
// events into on:, its name and cancel-older into anorak:, one commit per store, then marks the trigger owned by the
// file. A trigger it can't express stays as it is and is listed with why, as are files whose on: starts them for the
// first time once the store's start rules are synced. A dry run writes nothing and prints each file's new on:.
func ConvertTriggers(ctx context.Context, opts ConvertTriggersOptions, out io.Writer) (*ConvertTotals, error) {
	totals := &ConvertTotals{}
	codes := opts.Repos
	if len(codes) == 0 {
		ids, err := anorak_model.ListConvertedFrom(ctx)
		if err != nil {
			return nil, err
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if code := repos[id]; code != nil {
				codes = append(codes, code)
			}
		}
	}
	for _, code := range codes {
		store, err := anorak_model.ConvertedStoreOf(ctx, code.ID)
		if err != nil {
			return nil, err
		}
		if store == nil || store.IsEmpty {
			continue
		}
		if err := convertStore(ctx, opts, code, store, out, totals); err != nil {
			return nil, fmt.Errorf("%s: %w", code.FullName(), err)
		}
	}
	fmt.Fprintf(out, "%d converted, %d left as they are, %d files start running once synced\n", totals.Converted, totals.Left, totals.Starting)
	return totals, nil
}

// convertedFile is a file's new content and the triggers it now holds the start rule of.
type convertedFile struct {
	content []byte
	trigger *anorak_model.Trigger
	written bool // the file already says it, as after a run that stopped before marking the trigger
}

func convertStore(ctx context.Context, opts ConvertTriggersOptions, code, store *repo_model.Repository, out io.Writer, totals *ConvertTotals) error {
	head, err := ResolveCIRef(ctx, store, anorak_model.CIRefBranch, "")
	if err != nil {
		return err
	}
	triggers, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		return err
	}
	line := func(t *anorak_model.Trigger, file, what string) {
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", code.FullName(), t.Name, file, what)
	}
	files := map[string]*convertedFile{}
	owned := map[string]bool{} // files already starting on events, from an earlier run or the sync
	for _, t := range triggers {
		startsOnEvents := slices.ContainsFunc(t.Events, func(e *anorak_model.EventConfig) bool { return e.Type != "workflow_dispatch" })
		if t.CIRepoID == store.ID && t.IsFileOwned() && startsOnEvents { // a row with only ▶ Run now takes the trigger's events
			owned[t.File] = true
		}
	}
	for _, t := range triggers {
		if t.CIRepoID != store.ID || t.IsFileOwned() {
			continue
		}
		file := t.PipelineFile()
		left := func(why string) {
			line(t, file, "left as it is: "+why)
			totals.Left++
		}
		switch {
		case file == "":
			left("it runs several files")
			continue
		case !FollowsProduction(t, store):
			left("it runs a tag or another branch")
			continue
		case files[file] != nil || owned[file]:
			left("a second trigger on the same file")
			continue
		}
		content, err := ReadPipelineSource(ctx, store, head, file)
		if errors.Is(err, util.ErrNotExist) {
			left("its file is gone")
			continue
		} else if err != nil {
			left(err.Error())
			continue
		}
		p, err := pipeline.ParseFile(file, content)
		if err != nil {
			left("its file doesn't read as a pipeline: " + err.Error())
			continue
		}
		if !paramsAreDefaults(t.Params, p.Params) {
			left("its settings differ from the file's defaults")
			continue
		}
		written, err := writeStartRule(file, content, t)
		if err != nil {
			left(err.Error())
			continue
		}
		files[file] = &convertedFile{content: written, trigger: t, written: bytes.Equal(written, content)}
		line(t, file, "converted")
		if !opts.Write {
			fmt.Fprintf(out, "%s\n  posts anorak/%s, cancels older runs: %t\n", pipeline.PipelineOn.Read(written).Text, t.Name, t.CancelOlder)
		}
		totals.Converted++
	}

	newHead := head
	if opts.Write && len(files) > 0 {
		var changes []*files_service.ChangeRepoFile
		for _, path := range slices.Sorted(func(yield func(string) bool) {
			for p := range files {
				if !yield(p) {
					return
				}
			}
		}) {
			if files[path].written {
				continue
			}
			sha, err := PipelineFileBlobID(ctx, store, head, path)
			if err != nil {
				return err
			}
			changes = append(changes, &files_service.ChangeRepoFile{Operation: "update", TreePath: path, SHA: sha, ContentReader: bytes.NewReader(files[path].content)})
		}
		if len(changes) > 0 {
			res, err := files_service.ChangeRepoFiles(ctx, store, opts.Doer, &files_service.ChangeRepoFilesOptions{
				OldBranch: store.DefaultBranch, Message: "Write start rules into the pipeline files", Files: changes, LastCommitID: head,
			})
			if err != nil {
				return err
			}
			newHead = res.Commit.SHA
		}
		var failed error // the rest are still marked; a run again marks the ones left, their files already saying it
		for path, f := range files {
			o := TriggerOptionsOf(f.trigger)
			o.CIRef, o.Params, o.File = "", map[string]any{}, path
			if _, err := updateTrigger(ctx, code, TriggerChangeBy{Doer: opts.Doer, fromFile: true}, f.trigger.ID, o, true); err != nil && failed == nil {
				failed = fmt.Errorf("mark %s owned by %s: %w", f.trigger.Name, path, err)
			}
		}
		if failed != nil {
			return failed
		}
	}
	return listStarting(ctx, code, store, newHead, files, out, totals)
}

// listStarting lists the store's files whose on: starts them and that no trigger runs: the sync makes their start
// rules, which start running then.
func listStarting(ctx context.Context, code, store *repo_model.Repository, head string, converted map[string]*convertedFile, out io.Writer, totals *ConvertTotals) error {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, store)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, head)
	if err != nil {
		return err
	}
	rules, _, err := readStartRules(ctx, gitRepo, commit)
	if err != nil {
		return err
	}
	triggers, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		return err
	}
	for _, p := range slices.Sorted(func(yield func(string) bool) {
		for p := range rules {
			if !yield(p) {
				return
			}
		}
	}) {
		if !rules[p].Starts() || converted[p] != nil || slices.ContainsFunc(triggers, func(t *anorak_model.Trigger) bool {
			return t.CIRepoID == store.ID && t.PipelineFile() == p
		}) {
			continue
		}
		fmt.Fprintf(out, "%s\t-\t%s\tstarts running once synced: its on: has events and no trigger runs it\n", code.FullName(), p)
		totals.Starting++
	}
	return nil
}

// paramsAreDefaults reports whether a trigger's settings are all the file's defaults, which a start rule runs with.
func paramsAreDefaults(values map[string]any, params []pipeline.Param) bool {
	for name, v := range values {
		i := slices.IndexFunc(params, func(p pipeline.Param) bool { return p.Name == name })
		if i < 0 {
			continue // a value the file no longer declares isn't given to it
		}
		if !params[i].HasDefault || fmt.Sprint(v) != params[i].Default {
			return false
		}
	}
	return true
}

// writeStartRule writes a trigger's events, name and cancel-older into a pipeline file: its other start events go
// (they were only suggestions), workflow_call stays, and so does a workflow_dispatch with inputs. The file must read back
// as exactly that start rule.
func writeStartRule(file string, content []byte, t *anorak_model.Trigger) ([]byte, error) {
	spec := pipeline.PipelineOn
	view := spec.Read(content)
	if view.Locked != "" {
		return nil, errors.New("its on: can't be edited here: " + view.Locked)
	}
	content, err := writeOnEvents(content, t.Events)
	if err != nil {
		return nil, err
	}
	for _, ev := range spec.Read(content).Events {
		if !slices.ContainsFunc(t.Events, func(c *anorak_model.EventConfig) bool { return c.Type == ev.Name }) {
			if content, err = spec.RemoveEvent(content, ev.Name); err != nil {
				return nil, err
			}
		}
	}
	if !slices.ContainsFunc(t.Events, func(c *anorak_model.EventConfig) bool { return c.Type == dispatchEvent }) {
		i := slices.IndexFunc(pipeline.WorkflowOn.Read(content).Events, func(ev pipeline.OnEvent) bool { return ev.Name == dispatchEvent })
		if i >= 0 && len(pipeline.WorkflowOn.Read(content).Events[i].Inputs) == 0 {
			if content, err = pipeline.WorkflowOn.RemoveEvent(content, dispatchEvent); err != nil {
				return nil, err
			}
		}
	}
	status := t.Name
	if status == fileStem(file) {
		status = ""
	}
	if content, err = pipeline.SetAnorakBlock(content, pipeline.AnorakBlock{Status: status, CancelOlder: t.CancelOlder}); err != nil {
		return nil, err
	}
	rule := StartRuleOf(file, content)
	want, _ := json.Marshal(t.Events)
	got, _ := json.Marshal(rule.Events)
	if len(rule.Problems) > 0 || string(want) != string(got) || rule.Name != t.Name || rule.CancelOlder != t.CancelOlder {
		return nil, fmt.Errorf("the file can't say exactly what the trigger does (%s)", cmpOrString(rule.Problems, string(got)))
	}
	return content, nil
}

// writeOnEvents writes events into a pipeline file's on:, each afresh (without -ignore twins) but workflow_dispatch,
// which keeps its inputs; types that are the event's defaults are left out.
func writeOnEvents(content []byte, events []*anorak_model.EventConfig) ([]byte, error) {
	var err error
	for _, ev := range events {
		spec := pipeline.PipelineOn
		if slices.Contains(spec.Hidden, ev.Type) {
			spec = pipeline.WorkflowOn // kept as written, though the Starts on page doesn't offer it
		}
		if ev.Type != "workflow_dispatch" {
			if content, err = spec.RemoveEvent(content, ev.Type); err != nil {
				return nil, err
			}
		}
		if content, err = spec.AddEvent(content, ev.Type); err != nil {
			return nil, err
		}
		for _, field := range spec.Fields(ev.Type) {
			values := eventField(ev, field)
			if field == "types" && slices.Equal(values, onDefaultTypes(GetEventType(ev.Type))) {
				values = nil
			}
			if content, err = spec.SetField(content, ev.Type, field, values); err != nil {
				return nil, err
			}
		}
		if content, err = pipeline.SetEventIf(content, ev.Type, ev.If); err != nil {
			return nil, err
		}
		for _, entry := range ev.Inputs {
			name, value, err := ParseEventInput(entry)
			if err != nil {
				return nil, err
			}
			if content, err = pipeline.SetEventInput(content, ev.Type, name, value); err != nil {
				return nil, err
			}
		}
	}
	return content, nil
}

func cmpOrString(problems []string, fallback string) string {
	if len(problems) > 0 {
		return problems[0]
	}
	return fallback
}

// eventField is an event's values for a field of on:, by the file's name for it.
func eventField(ev *anorak_model.EventConfig, field string) []string {
	switch field {
	case "branches":
		return ev.Branches
	case "tags":
		return ev.Tags
	case "paths":
		return ev.Paths
	case "types":
		if ev.Type == webhookEvent {
			return ev.EventTypes // Actions' types of repository_dispatch are its event_type names
		}
		return ev.ActivityTypes
	case "labels":
		return ev.Labels
	case "cron":
		return ev.Cron
	case "review_states":
		return ev.ReviewStates
	case "package_types":
		return ev.PackageTypes
	case "package_names":
		return ev.PackageNames
	case "package_versions":
		return ev.PackageVersions
	case "media_types":
		return ev.MediaTypes
	case "drive_kinds":
		return ev.DriveKinds
	case "commands":
		return ev.Commands
	case "triggers":
		return ev.Triggers
	case "results":
		return ev.Results
	}
	return nil
}
