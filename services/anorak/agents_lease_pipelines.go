// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
)

var (
	errNoSuchPipeline = agentErr(http.StatusNotFound, "not_found", "no such pipeline")
	errCIRepoPipeline = agentErr(http.StatusForbidden, "refused", "this repository is a pipeline repository: it uses no shared pipelines; a pipeline file here runs here when its anorak: block says runs-here: true, which you change in the file on your task's branch")
)

// pipelineDriver is as whom an attempt's pipeline tools act: its turn's driver, with their permission now.
type pipelineDriver struct {
	repo   *repo_model.Repository
	driver *user_model.User
	perm   access_model.Permission
	task   int64 // the task's index
	taskID int64
	mode   agent.Phase
	branch string // the task's, with the commit it was created at, as its row has them now
	base   string
	lease  *leaseDriver // nil for the REST API's
	ciRepo bool         // a pipeline repo, whose pipelines are only its runs-here files' start rules
}

// leaseDriver is an attempt's turn's driver, with their permission on the repo now, while the attempt holds its lease
// and the driver can still sign in, never the credential owner or the host.
type leaseDriver struct {
	repo   *repo_model.Repository
	task   *anorak_model.AgentTask
	turn   *anorak_model.AgentTurn
	driver *user_model.User
	perm   access_model.Permission
}

func leaseTurnDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*leaseDriver, error) {
	repo, task, turn, err := leaseCurrentTurn(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	driver, err := user_model.GetUserByID(ctx, turn.Identity.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return nil, errFenced
	}
	if err != nil {
		return nil, err
	}
	if task.DriverID != driver.ID || !driver.IsActive || driver.ProhibitLogin {
		return nil, agentErr(http.StatusForbidden, "refused", "the turn's driver can no longer act on this repository")
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, agentErr(http.StatusForbidden, "refused", "%s can't read this repository's code", driver.Name)
	}
	return &leaseDriver{repo: repo, task: task, turn: turn, driver: driver, perm: perm}, nil
}

// leasePipelineDriver is the attempt's turn's driver, as leaseTurnDriver, in a repo with pipelines of its own.
func leasePipelineDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*pipelineDriver, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	ci, err := anorak_model.IsPipelineRepo(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	task := d.task
	return &pipelineDriver{repo: d.repo, driver: d.driver, perm: d.perm, task: task.Index, taskID: task.ID, mode: d.turn.Mode, branch: task.Branch, base: task.BranchSHA, lease: d, ciRepo: ci}, nil
}

// trigger is one of the repo's pipelines by id; errNoSuchPipeline for none, and in a pipeline repo for a trigger that
// isn't a runs-here file's start rule.
func (d *pipelineDriver) trigger(ctx context.Context, id int64) (*anorak_model.Trigger, error) {
	t, err := anorak_model.GetTrigger(ctx, d.repo.ID, id)
	if errors.Is(err, util.ErrNotExist) || err == nil && !runnableIn(t, d.repo, d.ciRepo) {
		return nil, errNoSuchPipeline
	}
	return t, err
}

// pipelineView is what a pipeline's answer reads besides the trigger: the CI repos the repo may use and the latest runs.
type pipelineView struct {
	repo    *repo_model.Repository
	ciRepos map[int64]string
	latest  map[int64]*anorak_model.Run
}

func newPipelineView(ctx context.Context, repo *repo_model.Repository) (*pipelineView, error) {
	visible, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, err
	}
	latest, err := anorak_model.LatestRuns(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	v := &pipelineView{repo: repo, ciRepos: make(map[int64]string, len(visible)), latest: latest}
	for _, r := range visible {
		v.ciRepos[r.ID] = r.FullName()
	}
	return v, nil
}

func (v *pipelineView) summary(t *anorak_model.Trigger, settings bool) agent.PipelineSummary {
	s := agent.PipelineSummary{
		ID: t.ID, Name: t.Name, Enabled: t.Enabled, OffReason: string(t.OffReason), StartRuleFile: t.File, Kind: util.Iif(t.File != "", "own", "shared"),
		Source:   agent.PipelineSource{RefType: string(t.CIRefType), Ref: t.CIRef, AskUpdates: t.AskUpdates, Pipelines: pipeline.FormatStages(t.Stages), File: t.PipelineFile()},
		Triggers: make([]agent.PipelineTrigger, 0, len(t.Events)),
	}
	if name, ok := v.ciRepos[t.CIRepoID]; ok {
		s.Source.Repo = new(name)
	}
	for _, ev := range t.Events {
		tr := agent.PipelineTrigger{ID: ev.Type, Type: ev.Type}
		if settings {
			tr.Branches, tr.Tags, tr.Paths, tr.ActivityTypes, tr.Labels, tr.Cron, tr.ReviewStates = ev.Branches, ev.Tags, ev.Paths, ev.ActivityTypes, ev.Labels, ev.Cron, ev.ReviewStates
			tr.PackageTypes, tr.PackageNames, tr.PackageVersions = ev.PackageTypes, ev.PackageNames, ev.PackageVersions
			tr.MediaTypes, tr.DriveKinds, tr.Commands, tr.Triggers, tr.Results, tr.EventTypes = ev.MediaTypes, ev.DriveKinds, ev.Commands, ev.Triggers, ev.Results, ev.EventTypes
			tr.If, tr.Inputs = eventIfList(ev), ev.Inputs
		}
		s.Triggers = append(s.Triggers, tr)
	}
	if r := v.latest[t.ID]; r != nil {
		s.LastRun = &agent.PipelineRunRef{ID: r.ID, Status: string(r.Status), URL: v.repo.HTMLURL() + "/triggers/runs/" + strconv.FormatInt(r.ID, 10)}
	}
	return s
}

// eventIfList is an event's condition in the list shape every trigger setting has.
func eventIfList(ev *anorak_model.EventConfig) []string {
	if ev.If == "" {
		return nil
	}
	return []string{ev.If}
}

// AgentLeasePipelines lists the attempt's repo's pipelines as its Pipelines list shows them to the turn's driver.
func AgentLeasePipelines(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*agent.PipelineList, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	return d.list(ctx)
}

func (d *pipelineDriver) list(ctx context.Context) (*agent.PipelineList, error) {
	triggers, err := ListTriggers(ctx, d.repo)
	if err != nil {
		return nil, err
	}
	view, err := newPipelineView(ctx, d.repo)
	if err != nil {
		return nil, err
	}
	list := &agent.PipelineList{Pipelines: make([]agent.PipelineSummary, 0, len(triggers))}
	for _, t := range triggers {
		if runnableIn(t, d.repo, d.ciRepo) {
			list.Pipelines = append(list.Pipelines, view.summary(t, false))
		}
	}
	return list, nil
}

// AgentLeasePipeline reads one of the attempt's repo's pipelines for the turn's driver, its params only for a driver
// who may run or edit it.
func AgentLeasePipeline(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64) (*agent.Pipeline, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	return d.read(ctx, id)
}

func (d *pipelineDriver) read(ctx context.Context, id int64) (*agent.Pipeline, error) {
	t, err := d.trigger(ctx, id)
	if err != nil {
		return nil, err
	}
	return d.pipeline(ctx, t)
}

// pipelineHistoryShown is how many of a pipeline's latest history entries read_pipeline answers.
const pipelineHistoryShown = 10

func (d *pipelineDriver) pipeline(ctx context.Context, t *anorak_model.Trigger) (*agent.Pipeline, error) {
	view, err := newPipelineView(ctx, d.repo)
	if err != nil {
		return nil, err
	}
	entries, err := db.Find[anorak_model.TriggerHistory](ctx, anorak_model.FindTriggerHistoryOptions{
		ListOptions: db.ListOptions{Page: 1, PageSize: pipelineHistoryShown}, RepoID: d.repo.ID, TriggerID: t.ID,
	})
	if err != nil {
		return nil, err
	}
	p := &agent.Pipeline{
		PipelineSummary: view.summary(t, true), Version: t.Version, Manual: IsManualTrigger(t), CancelOlder: t.CancelOlder,
		CanEdit: CanEditTriggers(d.perm, d.repo), CanRun: !d.repo.IsArchived && CanRunTrigger(d.perm),
		History: make([]agent.PipelineChange, 0, len(entries)),
	}
	if p.CanEdit || p.CanRun {
		p.Params = paramsOrEmpty(t.Params)
	} else {
		for i := range p.Triggers {
			p.Triggers[i].Inputs = nil // they fill the params
		}
	}
	for _, e := range entries {
		doer := user_model.NewGhostUser()
		if _, u, err := user_model.GetPossibleUserByID(ctx, e.DoerID); err == nil && u != nil {
			doer = u
		}
		c := agent.PipelineChange{Action: string(e.Action), At: e.CreatedUnix.AsTime().UTC(), Doer: doer.Name, Task: e.AgentTask, RunID: e.RunID, Fields: []string{}}
		for _, f := range e.Changes {
			c.Fields = append(c.Fields, f.Field) // the values stay with the History page, which hides them by viewer
		}
		p.History = append(p.History, c)
	}
	return p, nil
}

// leaseChangeDriver is as whom an attempt changes its repo's pipelines: the turn's driver, in a build turn, once its
// runner had the driver approve the change.
func leaseChangeDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*pipelineDriver, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if d.mode.ReadOnly() {
		return nil, agentErr(http.StatusForbidden, "refused", "this turn changes nothing: pipelines change only in build turns")
	}
	return d, nil
}

// change makes a change to one of the repo's pipelines as the driver and answers the pipeline as read_pipeline does.
func (d *pipelineDriver) change(ctx context.Context, id int64, change func(by TriggerChangeBy) (*anorak_model.Trigger, error)) (*agent.Pipeline, error) {
	if !CanEditTriggers(d.perm, d.repo) {
		return nil, agentErr(http.StatusForbidden, "refused", "%s can't edit this repository's pipelines: that needs a repository admin", d.driver.Name)
	}
	if _, err := d.trigger(ctx, id); err != nil {
		return nil, err
	}
	t, err := change(TriggerChangeBy{Doer: d.driver, AgentTask: d.task})
	if errors.Is(err, util.ErrNotExist) {
		return nil, errNoSuchPipeline
	}
	if errors.Is(err, ErrTriggerChanged) {
		if d.task == 0 { // a REST change, which no approval card read
			return nil, agentErr(http.StatusConflict, "conflict", "the pipeline is no longer at that version: read it again")
		}
		return nil, agentErr(http.StatusConflict, "conflict", "the pipeline changed since you approved: ask again")
	}
	if errs, ok := errors.AsType[pipeline.FieldErrors](err); ok {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", errs.Error())
	}
	if inFile, ok := errors.AsType[*StartRuleInFileError](err); ok {
		return nil, inFileErr(d, inFile)
	}
	if off, ok := errors.AsType[*UseOffError](err); ok {
		return nil, agentErr(http.StatusUnprocessableEntity, "use_off", "it can't be turned on: %s", off.Error())
	}
	if err != nil {
		return nil, err
	}
	return d.pipeline(ctx, t)
}

// AgentLeaseRemovePipelineTrigger removes a pipeline's trigger of one type, with the pipeline at version expect, the
// one its approval card read.
func AgentLeaseRemovePipelineTrigger(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, eventType string, expect int64) (*agent.Pipeline, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "remove_pipeline_trigger")
	}
	if err != nil {
		return nil, err
	}
	return d.removeTrigger(ctx, id, eventType, expect)
}

func (d *pipelineDriver) removeTrigger(ctx context.Context, id int64, eventType string, expect int64) (*agent.Pipeline, error) {
	return d.change(ctx, id, func(by TriggerChangeBy) (*anorak_model.Trigger, error) {
		return RemoveTriggerEvent(ctx, d.repo, by, id, eventType, expect)
	})
}

// AgentLeaseAddPipelineTrigger adds a trigger of a type the pipeline doesn't have, at version expect.
func AgentLeaseAddPipelineTrigger(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, add agent.PipelineTriggerAddition, expect int64) (*agent.Pipeline, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "add_pipeline_trigger")
	}
	if err != nil {
		return nil, err
	}
	return d.addTrigger(ctx, id, add, expect)
}

func (d *pipelineDriver) addTrigger(ctx context.Context, id int64, add agent.PipelineTriggerAddition, expect int64) (*agent.Pipeline, error) {
	return d.change(ctx, id, func(by TriggerChangeBy) (*anorak_model.Trigger, error) {
		settings, err := ParseEventSettings(add.Settings, true)
		if err != nil {
			return nil, err
		}
		return AddTriggerEvent(ctx, d.repo, by, id, add.Type, settings, expect)
	})
}

// AgentLeaseUpdatePipelineTrigger changes the settings of a pipeline's trigger of one type, at version expect.
func AgentLeaseUpdatePipelineTrigger(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, eventType string, settings map[string]json.Value, expect int64) (*agent.Pipeline, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "update_pipeline_trigger")
	}
	if err != nil {
		return nil, err
	}
	return d.updateTrigger(ctx, id, eventType, settings, expect)
}

func (d *pipelineDriver) updateTrigger(ctx context.Context, id int64, eventType string, settings map[string]json.Value, expect int64) (*agent.Pipeline, error) {
	return d.change(ctx, id, func(by TriggerChangeBy) (*anorak_model.Trigger, error) {
		s, err := ParseEventSettings(settings, false)
		if err != nil {
			return nil, err
		}
		return UpdateTriggerEvent(ctx, d.repo, by, id, eventType, s, expect)
	})
}

// AgentLeaseUpdatePipeline changes a pipeline's own fields, at version expect.
func AgentLeaseUpdatePipeline(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, fields map[string]json.Value, expect int64) (*agent.Pipeline, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil {
		err = checkLeaseTool(ctx, d.lease, attemptID, "update_pipeline")
	}
	if err != nil {
		return nil, err
	}
	return d.updateFields(ctx, id, fields, expect)
}

func (d *pipelineDriver) updateFields(ctx context.Context, id int64, fields map[string]json.Value, expect int64) (*agent.Pipeline, error) {
	return d.change(ctx, id, func(by TriggerChangeBy) (*anorak_model.Trigger, error) {
		f, err := ParseTriggerFields(fields)
		if err != nil {
			return nil, err
		}
		return UpdateTriggerFields(ctx, d.repo, by, id, f, expect)
	})
}

var errCIReposChanged = agentErr(http.StatusConflict, "conflict", "the pipeline repositories this repository may use changed since you approved: ask again")

// AgentLeaseCreatePipeline creates a pipeline from raw, create_pipeline's input, with its CI repository expectRepo,
// the one its approval card named; with check, it only validates it and answers what it would be created from.
func AgentLeaseCreatePipeline(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, raw map[string]json.Value, check bool, expectRepo string) (*agent.PipelineCreateCheck, *agent.Pipeline, error) {
	d, err := leaseChangeDriver(ctx, runner, attemptID, gen)
	if err == nil && !check {
		err = checkLeaseTool(ctx, d.lease, attemptID, "create_pipeline")
	}
	if err != nil {
		return nil, nil, err
	}
	return d.create(ctx, raw, check, expectRepo)
}

func (d *pipelineDriver) create(ctx context.Context, raw map[string]json.Value, check bool, expectRepo string) (*agent.PipelineCreateCheck, *agent.Pipeline, error) {
	if d.ciRepo {
		return nil, nil, errCIRepoPipeline
	}
	if !CanEditTriggers(d.perm, d.repo) {
		return nil, nil, agentErr(http.StatusForbidden, "refused", "%s can't create this repository's pipelines: that needs a repository admin", d.driver.Name)
	}
	invalid := func(err error) error {
		if errs, ok := errors.AsType[pipeline.FieldErrors](renameFieldErrors(err, newTriggerField)); ok {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", errs.Error())
		}
		return err
	}
	// a check and a REST create copy left-out triggers from the file's on:, an agent's create stores the card's
	fill := check || d.task == 0
	if v, ok := raw["triggers"]; ok && v.Kind() == 'n' && d.task == 0 {
		return nil, nil, invalid(pipeline.FieldErrors{{Field: "triggers", Message: "can't be null: leave it out to copy the pipeline file's on:"}})
	}
	opts, ci, err := ParseNewTrigger(ctx, d.repo, raw, fill)
	if err != nil {
		return nil, nil, invalid(err)
	}
	var triggersFrom string
	var warnings []string
	if fill && opts.Events == nil {
		source, sourceErrs, err := ResolveTriggerSource(ctx, d.repo, opts)
		if err != nil {
			return nil, nil, err
		} else if len(sourceErrs) > 0 {
			return nil, nil, invalid(sourceErrs)
		} else if len(source.Events) == 0 {
			return nil, nil, invalid(pipeline.FieldErrors{{Field: "events", Message: "give at least one: " + source.EventsFrom + " has no triggers in its on: to copy"}})
		}
		opts.Events, triggersFrom, warnings = source.Events, source.EventsFrom, source.EventsNotCopied
	}
	if check {
		c := &agent.PipelineCreateCheck{Repo: ci.FullName(), RefType: string(opts.CIRefType), Ref: opts.CIRef, AskUpdates: opts.AskUpdates && opts.CIRefType == anorak_model.CIRefVersion, DefaultBranch: ci.DefaultBranch, TriggersFrom: triggersFrom, Warnings: warnings}
		stages, events, err := validateTrigger(ctx, d.repo, d.driver, 0, opts)
		if err != nil {
			return nil, nil, invalid(err)
		}
		c.Pipelines = pipeline.FormatStages(stages)
		for _, ev := range events {
			c.Triggers = append(c.Triggers, agent.PipelineTrigger{
				ID: ev.Type, Type: ev.Type, Branches: ev.Branches, Tags: ev.Tags, Paths: ev.Paths, ActivityTypes: ev.ActivityTypes, Labels: ev.Labels, Cron: ev.Cron, ReviewStates: ev.ReviewStates,
				PackageTypes: ev.PackageTypes, PackageNames: ev.PackageNames, PackageVersions: ev.PackageVersions,
				MediaTypes: ev.MediaTypes, DriveKinds: ev.DriveKinds, Commands: ev.Commands, Triggers: ev.Triggers, Results: ev.Results, EventTypes: ev.EventTypes, If: eventIfList(ev), Inputs: ev.Inputs,
			})
		}
		return c, nil, nil
	}
	if expectRepo != "" && !strings.EqualFold(expectRepo, ci.FullName()) {
		return nil, nil, errCIReposChanged
	}
	t, err := CreateTrigger(ctx, d.repo, TriggerChangeBy{Doer: d.driver, AgentTask: d.task}, opts)
	if err != nil {
		return nil, nil, invalid(err)
	}
	p, err := d.pipeline(ctx, t)
	if err == nil {
		p.Warnings = warnings
	}
	return nil, p, err
}

// delete deletes a pipeline as Stop using does, at version expect when one is given.
func (d *pipelineDriver) delete(ctx context.Context, id int64, expect optional.Option[int64]) error {
	if !CanEditTriggers(d.perm, d.repo) {
		return agentErr(http.StatusForbidden, "refused", "%s can't delete this repository's pipelines: that needs a repository admin", d.driver.Name)
	}
	if _, err := d.trigger(ctx, id); err != nil {
		return err
	}
	err := deleteTrigger(ctx, d.repo, TriggerChangeBy{Doer: d.driver, AgentTask: d.task}, id, expect)
	switch {
	case errors.Is(err, util.ErrNotExist):
		return errNoSuchPipeline
	case errors.Is(err, ErrTriggerChanged):
		return agentErr(http.StatusConflict, "conflict", "the pipeline is no longer at that version: read it again")
	}
	if inFile, ok := errors.AsType[*StartRuleInFileError](err); ok {
		return inFileErr(d, inFile)
	}
	return err
}

// inFileErr refuses a change to a start rule that lives in its file: an agent changes the file on its pipeline branch.
func inFileErr(d *pipelineDriver, e *StartRuleInFileError) error {
	if d.task == 0 { // REST
		return agentErr(http.StatusUnprocessableEntity, "in_file", "%s, in your draft", e.Error())
	}
	if d.ciRepo {
		return agentErr(http.StatusUnprocessableEntity, "in_file", "this pipeline's start rule is in its file: change on: (or anorak.runs-here) in %s on your task's branch and open its pull request; turning it on or off (enabled) still works here", e.File)
	}
	if e.Delete {
		return agentErr(http.StatusUnprocessableEntity, "in_file", "this pipeline's start rule is in its file: remove on: from %s, or the file, on your pipeline branch (start_pipeline_change), then call propose_pipeline_change", e.File)
	}
	return agentErr(http.StatusUnprocessableEntity, "in_file", "this pipeline's start rule is in its file: edit on: in %s on your pipeline branch (start_pipeline_change), then call propose_pipeline_change; turning it on or off (enabled) still works here", e.File)
}
