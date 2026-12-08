// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/glob"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
)

// TriggerOptions are the fields a repo admin sets. Pipelines is the one pipeline file the trigger runs.
type TriggerOptions struct {
	Name        string
	CIRepoID    int64
	CIRefType   anorak_model.CIRefType
	CIRef       string
	AskUpdates  bool // only kept with CIRefVersion
	Pipelines   string
	Params      map[string]any
	Events      []*anorak_model.EventConfig
	Enabled     bool
	CancelOlder bool
	Version     int64  // the trigger's version these were read at, which an update must still find
	File        string // set only by the start rule sync: the own store's pipeline file the trigger is the start rule of
}

// TriggerChangeBy is who changes a trigger or starts one of its runs by hand, and the agent task they do it through.
type TriggerChangeBy struct {
	Doer      *user_model.User
	AgentTask int64                     // 0 for the UI
	fromFile  bool                      // the start rule sync, the only one that changes a pipeline file's start rule
	nobody    bool                      // no person brought the change: what depends on who is checked as an anonymous visitor
	offReason anorak_model.UseOffReason // Anorak turns a member use off, saying why
}

// saver is whose access validation checks, nil for nobody.
func (by TriggerChangeBy) saver() *user_model.User {
	if by.nobody {
		return nil
	}
	return by.Doer
}

// StartRuleInFileError refuses a change to a pipeline file's start rule anywhere but in its file; turning it on or off
// is the exception.
type StartRuleInFileError struct {
	File   string
	Delete bool
}

func (e *StartRuleInFileError) Error() string {
	if e.Delete {
		return fmt.Sprintf("this pipeline's start rule is in its file: remove on: from %s, or delete the pipeline", e.File)
	}
	return "this pipeline's start rule is in its file: edit on: in " + e.File
}

func (by TriggerChangeBy) history(t *anorak_model.Trigger, action anorak_model.TriggerHistoryAction, changes []anorak_model.TriggerFieldChange) *anorak_model.TriggerHistory {
	return &anorak_model.TriggerHistory{OwnerID: t.OwnerID, RepoID: t.RepoID, TriggerID: t.ID, Action: action, DoerID: by.Doer.ID, AgentTask: by.AgentTask, Changes: changes}
}

// CanEditTriggers reports whether perm allows adding, editing, enabling, disabling and deleting repo's triggers.
func CanEditTriggers(perm access_model.Permission, repo *repo_model.Repository) bool {
	return perm.IsAdmin() && !repo.IsArchived
}

func TriggerOptionsOf(t *anorak_model.Trigger) TriggerOptions {
	return TriggerOptions{
		Name: t.Name, CIRepoID: t.CIRepoID, CIRefType: t.CIRefType, CIRef: t.CIRef, AskUpdates: t.AskUpdates,
		Pipelines: pipeline.FormatStages(t.Stages), Params: t.Params, Events: t.Events, Enabled: t.Enabled, CancelOlder: t.CancelOlder,
		Version: t.Version, File: t.File,
	}
}

// CreateTrigger returns pipeline.FieldErrors if opts are invalid for repo.
func CreateTrigger(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, opts TriggerOptions) (*anorak_model.Trigger, error) {
	if !by.fromFile {
		opts.File = ""
	}
	opts = productionRef(ctx, opts)
	stages, events, err := validateTrigger(ctx, repo, by.saver(), 0, opts)
	if err != nil {
		return nil, err
	}
	t := &anorak_model.Trigger{OwnerID: repo.OwnerID, RepoID: repo.ID, CreatedBy: by.Doer.ID}
	setTriggerFields(t, opts, stages, events)
	after := triggerAuditFields(ctx, t)
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := anorak_model.InsertTrigger(ctx, t); err != nil {
			return err
		}
		return anorak_model.InsertTriggerHistory(ctx, by.history(t, anorak_model.TriggerHistoryCreate, triggerChanges(nil, after)))
	}); err != nil {
		return nil, err
	}
	action, meta := audit_model.RepositoryAnorakTriggerCreate, []any{"trigger", t.Name, "trigger_id", t.ID, "after", after}
	if by.AgentTask != 0 {
		action, meta = audit_model.RepositoryAnorakTriggerAgentCreate, append(meta, "agent_task", by.AgentTask)
	}
	audit.RecordAs(ctx, by.Doer, action, repo, meta...)
	linkTriggerCIRepo(ctx, by.Doer, repo, t.CIRepoID)
	return t, nil
}

// UpdateTrigger replaces every field in opts, so params are always validated against the files opts selects. It returns
// pipeline.FieldErrors if opts are invalid, and ErrTriggerChanged once the trigger moved past opts.Version.
func UpdateTrigger(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, opts TriggerOptions) (*anorak_model.Trigger, error) {
	if _, err := anorak_model.GetTrigger(ctx, repo.ID, id); err != nil {
		return nil, err
	}
	return updateTrigger(ctx, repo, by, id, opts, false)
}

// triggerFields are the columns of the fields a repo admin sets, and the next scheduled run they decide.
var triggerFields = []string{"name", "ci_repo_id", "ci_ref_type", "ci_ref", "ask_updates", "stages", "params", "events", "enabled", "off_reason", "cancel_older", "file", "schedule_next_unix"}

// updateTrigger is UpdateTrigger, which leaves enabled as the trigger has it then when keepEnabled is set.
func updateTrigger(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, opts TriggerOptions, keepEnabled bool) (*anorak_model.Trigger, error) {
	opts = productionRef(ctx, opts)
	stages, events, err := validateTrigger(ctx, repo, by.saver(), id, opts) // reads git, so not in the transaction
	if err != nil {
		return nil, err
	}
	var t *anorak_model.Trigger
	var changes []anorak_model.TriggerFieldChange
	var prevCIRepoID int64
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := anorak_model.LockTriggerVersion(ctx, repo.ID, id); err != nil { // an enable meanwhile would leave the next run computed for the old state
			return err
		}
		if t, err = anorak_model.GetTrigger(ctx, repo.ID, id); err != nil {
			return err
		}
		prevCIRepoID = t.CIRepoID
		if t.Version != opts.Version {
			return ErrTriggerChanged
		}
		if !by.fromFile {
			opts.File = t.File
		}
		before := triggerAuditFields(ctx, t)
		cols := triggerFields
		if keepEnabled {
			opts.Enabled = t.Enabled // enabling doesn't move the version, so a change that doesn't set it mustn't undo one
			cols = slices.DeleteFunc(slices.Clone(cols), func(c string) bool { return c == "enabled" })
		}
		storedNext := t.ScheduleNextUnix
		setTriggerFields(t, opts, stages, events)
		if changes = triggerChanges(before, triggerAuditFields(ctx, t)); len(changes) == 0 {
			t.ScheduleNextUnix = storedNext
			return nil // nor moves the version, which would refuse other approved changes for nothing
		}
		if t.IsFileOwned() && !by.fromFile && slices.ContainsFunc(changes, func(c anorak_model.TriggerFieldChange) bool { return c.Field != "enabled" }) {
			return &StartRuleInFileError{File: t.File}
		}
		ok, err := anorak_model.UpdateTriggerIfVersion(ctx, t, opts.Version, cols...)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTriggerChanged
		}
		if !HasWebhookEvent(t) {
			if err := anorak_model.DeleteTriggerWebhook(ctx, t.ID); err != nil { // its URL stops working with the event
				return err
			}
		}
		return anorak_model.InsertTriggerHistory(ctx, by.history(t, anorak_model.TriggerHistoryUpdate, changes))
	}); err != nil {
		return nil, err
	}
	recordTriggerUpdate(ctx, by, repo, t, changes)
	if len(changes) > 0 && !t.IsFileOwned() {
		forgetStartRules(ctx, prevCIRepoID, t.CIRepoID)
		refreshUseOffer(ctx, t)
	}
	if t.CIRepoID != prevCIRepoID { // other edits keep a link someone removed removed
		linkTriggerCIRepo(ctx, by.Doer, repo, t.CIRepoID)
		unlinkUnusedCIRepo(ctx, by.Doer, repo, prevCIRepoID)
	}
	return t, nil
}

// ErrTriggerChanged refuses a change built from a trigger that was edited before it was saved.
var ErrTriggerChanged = errors.New("the trigger changed since it was read")

// RemoveTriggerEvent removes the trigger's one event of a type through UpdateTrigger, refused with ErrTriggerChanged
// unless the trigger is still at version. A type stored twice is edited with the whole form, and the last event can't
// go, as the form refuses both.
func RemoveTriggerEvent(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, eventType string, version int64) (*anorak_model.Trigger, error) {
	t, err := triggerAt(ctx, repo, id, version)
	if err != nil {
		return nil, err
	}
	return removeTriggerEvent(ctx, repo, by, t, eventType)
}

func removeTriggerEvent(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, t *anorak_model.Trigger, eventType string) (*anorak_model.Trigger, error) {
	i, err := onlyEvent(t, eventType)
	if err != nil {
		return nil, err
	}
	opts := TriggerOptionsOf(t)
	opts.Events = slices.Delete(slices.Clone(opts.Events), i, i+1)
	return updateTrigger(ctx, repo, by, t.ID, opts, true)
}

// triggerAuditFields are the fields a repo admin sets, as the audit log shows them.
func triggerAuditFields(ctx context.Context, t *anorak_model.Trigger) map[string]string {
	ciRepo := strconv.FormatInt(t.CIRepoID, 10)
	if r, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID); err == nil {
		ciRepo = r.FullName()
	}
	params, _ := json.Marshal(t.Params)
	events, _ := json.Marshal(t.Events)
	return map[string]string{
		"name": t.Name, "ci_repo": ciRepo, "ci_ref_type": string(t.CIRefType), "ci_ref": t.CIRef, "ask_updates": strconv.FormatBool(t.AskUpdates),
		"pipelines": pipeline.FormatStages(t.Stages), "params": string(params), "events": string(events), "enabled": strconv.FormatBool(t.Enabled),
		"cancel_older": strconv.FormatBool(t.CancelOlder), "file": t.File,
	}
}

// triggerChanges are the fields whose values differ, by name. before is nil for a new trigger.
func triggerChanges(before, after map[string]string) []anorak_model.TriggerFieldChange {
	var changes []anorak_model.TriggerFieldChange
	for _, k := range slices.Sorted(maps.Keys(after)) {
		if before[k] != after[k] {
			changes = append(changes, anorak_model.TriggerFieldChange{Field: k, Before: before[k], After: after[k]})
		}
	}
	return changes
}

// recordTriggerUpdate audits the fields that changed, with their values before and after, under its own action when an
// agent task made the change. A save that changed nothing is not recorded.
func recordTriggerUpdate(ctx context.Context, by TriggerChangeBy, repo *repo_model.Repository, t *anorak_model.Trigger, changes []anorak_model.TriggerFieldChange) {
	if len(changes) == 0 {
		return
	}
	changedBefore, changedAfter := map[string]string{}, map[string]string{}
	described := make([]string, 0, len(changes))
	for _, c := range changes {
		changedBefore[c.Field], changedAfter[c.Field] = c.Before, c.After
		described = append(described, fmt.Sprintf("%s %q → %q", c.Field, c.Before, c.After))
	}
	meta := []any{"trigger", t.Name, "trigger_id", t.ID, "changes", strings.Join(described, ", "), "before", changedBefore, "after", changedAfter}
	action := audit_model.RepositoryAnorakTriggerUpdate
	if by.AgentTask != 0 {
		action, meta = audit_model.RepositoryAnorakTriggerAgentUpdate, append(meta, "agent_task", by.AgentTask)
	}
	audit.RecordAs(ctx, by.Doer, action, repo, meta...)
}

func setTriggerFields(t *anorak_model.Trigger, opts TriggerOptions, stages [][]string, events []*anorak_model.EventConfig) {
	t.Name, t.CIRepoID, t.CIRefType, t.CIRef = opts.Name, opts.CIRepoID, opts.CIRefType, opts.CIRef
	t.AskUpdates = opts.AskUpdates && opts.CIRefType == anorak_model.CIRefVersion
	t.Stages, t.Params, t.Events, t.Enabled, t.CancelOlder, t.File = stages, paramsOrEmpty(opts.Params), events, opts.Enabled, opts.CancelOlder, opts.File
	if t.Enabled {
		t.OffReason = ""
	}
	setScheduleNext(t)
}

// setScheduleNext counts from now, so a slot missed while disabled or before an edit never runs.
func setScheduleNext(t *anorak_model.Trigger) {
	t.ScheduleNextUnix = 0
	if t.Enabled {
		t.ScheduleNextUnix = scheduleNext(t.Events, time.Now())
	}
}

// ValidateTrigger returns pipeline.FieldErrors if opts are invalid for trigger id of repo (0 for a new one) saved by saver, without saving anything.
func ValidateTrigger(ctx context.Context, repo *repo_model.Repository, saver *user_model.User, id int64, opts TriggerOptions) error {
	_, _, err := validateTrigger(ctx, repo, saver, id, productionRef(ctx, opts))
	return err
}

func SetTriggerEnabled(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, enabled bool) error {
	_, err := setTriggerEnabled(ctx, repo, by, id, enabled, nil)
	return err
}

// setTriggerEnabled never moves the version, and with version set refuses a trigger that moved past it.
func setTriggerEnabled(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, enabled bool, version *int64) (*anorak_model.Trigger, error) {
	var t *anorak_model.Trigger
	var change anorak_model.TriggerFieldChange
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := anorak_model.LockTriggerVersion(ctx, repo.ID, id); err != nil { // so the next run is computed from the events an edit meanwhile saves
			return err
		}
		var err error
		if t, err = anorak_model.GetTrigger(ctx, repo.ID, id); err != nil {
			return err
		}
		if version != nil && t.Version != *version {
			return ErrTriggerChanged
		}
		if t.Enabled == enabled {
			return nil
		}
		if enabled && !t.IsFileOwned() {
			if err := checkMemberUseAllowed(ctx, repo, t); err != nil {
				return err
			}
		}
		t.Enabled, t.OffReason = enabled, util.Iif(enabled, "", by.offReason)
		setScheduleNext(t)
		if version == nil {
			if err := anorak_model.UpdateTrigger(ctx, t, "enabled", "off_reason", "schedule_next_unix"); err != nil {
				return err
			}
		} else if ok, err := anorak_model.UpdateTriggerEnabledIfVersion(ctx, t, *version); err != nil || !ok {
			return cmp.Or(err, ErrTriggerChanged)
		}
		change = anorak_model.TriggerFieldChange{Field: "enabled", Before: strconv.FormatBool(!enabled), After: strconv.FormatBool(enabled)}
		action := util.Iif(enabled, anorak_model.TriggerHistoryEnable, anorak_model.TriggerHistoryDisable)
		changes := []anorak_model.TriggerFieldChange{change}
		if t.OffReason != "" {
			changes = append(changes, anorak_model.TriggerFieldChange{Field: "off_reason", After: string(t.OffReason)})
		}
		return anorak_model.InsertTriggerHistory(ctx, by.history(t, action, changes))
	}); err != nil {
		return nil, err
	}
	if change.Field == "" {
		return t, nil
	}
	if by.AgentTask != 0 {
		recordTriggerUpdate(ctx, by, repo, t, []anorak_model.TriggerFieldChange{change})
	} else {
		action := util.Iif(enabled, audit_model.RepositoryAnorakTriggerEnable, audit_model.RepositoryAnorakTriggerDisable)
		meta := []any{"trigger", t.Name, "trigger_id", t.ID}
		if t.OffReason != "" {
			meta = append(meta, "off_reason", string(t.OffReason))
		}
		audit.RecordAs(ctx, by.Doer, action, repo, meta...)
	}
	if !t.IsFileOwned() {
		refreshUseOffer(ctx, t) // a use that's off asks nothing
	}
	return t, nil
}

// DeleteTrigger deletes the trigger's history with it: the page that showed it is gone, and the audit log keeps the delete.
func DeleteTrigger(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64) error {
	return deleteTrigger(ctx, repo, by, id, optional.None[int64]())
}

// deleteTrigger is DeleteTrigger, which returns ErrTriggerChanged and deletes nothing once the trigger moved past
// expect, when given.
func deleteTrigger(ctx context.Context, repo *repo_model.Repository, by TriggerChangeBy, id int64, expect optional.Option[int64]) error {
	var t *anorak_model.Trigger
	var before map[string]string
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if expect.Has() {
			if version, err := anorak_model.LockTriggerVersion(ctx, repo.ID, id); err != nil {
				return err
			} else if version != expect.Value() {
				return ErrTriggerChanged
			}
		}
		var err error
		if t, err = anorak_model.GetTrigger(ctx, repo.ID, id); err != nil {
			return err
		}
		if t.IsFileOwned() && !by.fromFile {
			return &StartRuleInFileError{File: t.File, Delete: true}
		}
		before = triggerAuditFields(ctx, t)
		if err := anorak_model.DeleteTrigger(ctx, repo.ID, id); err != nil {
			return err
		}
		return anorak_model.DeleteTriggerHistory(ctx, repo.ID, id)
	}); err != nil {
		return err
	}
	audit.RecordAs(ctx, by.Doer, audit_model.RepositoryAnorakTriggerDelete, repo, "trigger", t.Name, "trigger_id", t.ID, "before", before)
	unlinkUnusedCIRepo(ctx, by.Doer, repo, t.CIRepoID)
	if !t.IsFileOwned() {
		forgetStartRules(ctx, t.CIRepoID)
	}
	return nil
}

// forgetStartRules has the next sync of these pipeline repos read their files again, after a trigger made by hand that
// ran one of their files changed or went: it may have kept that file from getting its start rule.
func forgetStartRules(ctx context.Context, ciRepoIDs ...int64) {
	for _, id := range ciRepoIDs {
		if err := anorak_model.SetStartRulesCommit(ctx, id, ""); err != nil {
			log.Error("%s SetStartRulesCommit(%d): %v", logPrefix, id, err)
		}
	}
}

func ListTriggers(ctx context.Context, repo *repo_model.Repository) ([]*anorak_model.Trigger, error) {
	return anorak_model.ListTriggers(ctx, repo.ID)
}

func paramsOrEmpty(params map[string]any) map[string]any {
	if params == nil {
		return map[string]any{}
	}
	return params
}

var triggerNameRegexp = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`) // it names the status context anorak/<name>

// validateTrigger returns the stages and the events with defaults filled in, or pipeline.FieldErrors.
func validateTrigger(ctx context.Context, repo *repo_model.Repository, saver *user_model.User, id int64, opts TriggerOptions) ([][]string, []*anorak_model.EventConfig, error) {
	var errs pipeline.FieldErrors
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		return nil, nil, err
	}
	if !triggerNameRegexp.MatchString(opts.Name) {
		errs = append(errs, pipeline.FieldError{Field: "name", Message: "must be 1 to 64 letters, digits, dots, dashes or underscores, starting with a letter or digit"})
	} else if slices.ContainsFunc(triggers, func(t *anorak_model.Trigger) bool { return t.ID != id && t.Name == opts.Name }) {
		errs = append(errs, pipeline.FieldError{Field: "name", Message: "another trigger has this name"})
	}

	events := make([]*anorak_model.EventConfig, len(opts.Events))
	for i, ev := range opts.Events {
		events[i] = &anorak_model.EventConfig{}
		if ev != nil {
			*events[i] = *ev // a copy, so filling in defaults leaves the caller's opts alone
		}
	}
	errs = append(errs, normalizeEvents(events)...)
	chainErrs, err := checkChainSources(ctx, repo, saver, triggers, id, opts.Name, events)
	if err != nil {
		return nil, nil, err
	}
	errs = append(errs, chainErrs...)

	// only a new or changed line, so a trigger saved before the rule can still be edited and disabled
	stored := slices.IndexFunc(triggers, func(t *anorak_model.Trigger) bool { return t.ID == id })
	unchanged := stored >= 0 && strings.TrimSpace(opts.Pipelines) == pipeline.FormatStages(triggers[stored].Stages)
	stageLine := unchanged && triggers[stored].HasStageLine() // it can't run, so its files and params aren't checked
	if stages, err := pipeline.ParseStages(opts.Pipelines); !unchanged && err == nil && stages != nil && !isOnePipelineFile(opts.Pipelines) {
		errs = append(errs, pipeline.FieldError{Field: "pipelines", Message: errOnePipelineFile}) // a value that doesn't parse says why below
	}
	source, sourceErrs, err := ResolveTriggerSource(ctx, repo, opts)
	if err != nil {
		return nil, nil, err
	}
	if refErr, refused, err := checkUseRef(ctx, source, opts); err != nil {
		return nil, nil, err
	} else if refused { // says what to pick instead of why the ref doesn't resolve
		sourceErrs = append(slices.DeleteFunc(sourceErrs, func(e pipeline.FieldError) bool { return e.Field == "ci_ref" }), refErr)
	}
	for _, e := range sourceErrs {
		if !slices.Contains(errs, e) && !(stageLine && e.Field == "pipelines") {
			errs = append(errs, e)
		}
	}
	if stageLine {
		if len(errs) > 0 {
			return nil, nil, errs
		}
		return triggers[stored].Stages, events, nil
	}
	if source.Params != nil {
		if paramErrs, ok := errors.AsType[pipeline.FieldErrors](pipeline.ValidateParams(source.Params, opts.Params)); ok {
			for _, e := range paramErrs {
				errs = append(errs, pipeline.FieldError{Field: "params." + e.Field, Message: e.Message})
			}
		}
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	return source.Stages, events, nil
}

// productionRef reads a branch naming the pipeline repo's default branch as production, which follows it even after
// the default branch changes.
func productionRef(ctx context.Context, opts TriggerOptions) TriggerOptions {
	if opts.CIRefType != anorak_model.CIRefBranch || opts.CIRef == "" {
		return opts
	}
	if ci, err := repo_model.GetRepositoryByID(ctx, opts.CIRepoID); err == nil && ci.DefaultBranch == opts.CIRef {
		opts.CIRef = ""
	}
	return opts
}

// checkUseRef refuses what a trigger may no longer follow: a named branch, since a pipeline repo's branches are
// drafts and production is its default branch, and a commit that isn't one of its versions.
func checkUseRef(ctx context.Context, source *TriggerSource, opts TriggerOptions) (pipeline.FieldError, bool, error) {
	switch {
	case opts.CIRefType == anorak_model.CIRefBranch && opts.CIRef != "":
		return pipeline.FieldError{Field: "ci_ref", Message: "a pipeline follows production, a version or a tag, not a branch"}, true, nil
	case opts.CIRefType != anorak_model.CIRefVersion || source.CommitSHA == "":
		return pipeline.FieldError{}, false, nil
	}
	if _, err := VersionAt(ctx, source.CIRepo, source.CommitSHA); errors.Is(err, util.ErrNotExist) {
		return pipeline.FieldError{Field: "ci_ref", Message: "pick one of the pipeline repo's versions"}, true, nil
	} else if err != nil {
		return pipeline.FieldError{}, false, err
	}
	return pipeline.FieldError{}, false, nil
}

// checkChainSources checks the triggers a workflow_run event waits for: one of repo's other triggers, or a trigger of
// another repo whose code saver can read, the issue's rule. It
// stores repo's own as bare names and the others under their repo's full name.
func checkChainSources(ctx context.Context, repo *repo_model.Repository, saver *user_model.User, own []*anorak_model.Trigger, id int64, name string, events []*anorak_model.EventConfig) (pipeline.FieldErrors, error) {
	var errs pipeline.FieldErrors
	for i, ev := range events {
		for j, v := range ev.Triggers {
			field := fmt.Sprintf("events[%d].triggers[%d]", i, j)
			repoName, trigger, err := ParseChainSource(v)
			if err != nil {
				continue // normalizeEvents reports it
			}
			if repoName == "" || strings.EqualFold(repoName, repo.FullName()) {
				if trigger == name {
					errs = append(errs, pipeline.FieldError{Field: field, Message: "a trigger can't wait for itself"})
				} else if !slices.ContainsFunc(own, func(t *anorak_model.Trigger) bool { return t.ID != id && t.Name == trigger }) {
					errs = append(errs, pipeline.FieldError{Field: field, Message: "this repository has no trigger " + trigger})
				}
				ev.Triggers[j] = trigger
				continue
			}
			source, err := readableChainRepo(ctx, saver, repoName)
			if err != nil && !errors.Is(err, util.ErrNotExist) {
				return nil, err
			}
			var has bool
			if err == nil {
				if has, err = anorak_model.HasTriggerNamed(ctx, source.ID, trigger); err != nil {
					return nil, err
				}
			}
			if !has { // one message for a missing repo, one saver can't read and a missing trigger, so private names don't leak
				errs = append(errs, pipeline.FieldError{Field: field, Message: fmt.Sprintf("no trigger %s that you can read", v)})
				continue
			}
			ev.Triggers[j] = source.FullName() + "/" + trigger
		}
	}
	return errs, nil
}

// readableChainRepo is the repo named owner/name when u can read its code, else a util.ErrNotExist.
func readableChainRepo(ctx context.Context, u *user_model.User, fullName string) (*repo_model.Repository, error) {
	owner, name, _ := strings.Cut(fullName, "/")
	r, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) || err == nil && u == nil {
		return nil, util.ErrNotExist
	} else if err != nil {
		return nil, err
	}
	if ok, err := canReadCode(ctx, r, u); err != nil {
		return nil, err
	} else if !ok {
		return nil, util.ErrNotExist
	}
	return r, nil
}

// canReadCode reports whether u can read r's code.
func canReadCode(ctx context.Context, r *repo_model.Repository, u *user_model.User) (bool, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, r, u)
	if err != nil {
		return false, err
	}
	return perm.CanRead(unit_model.TypeCode), nil
}

// errOnePipelineFile refuses a new or changed pipelines value that isn't one pipeline file.
const errOnePipelineFile = "a trigger runs one pipeline file; call the others from it"

// isOnePipelineFile reports whether a pipelines value is one pipeline file, or empty for pipeline.DefaultFile.
func isOnePipelineFile(v string) bool {
	v = strings.TrimSpace(v)
	return v == "" || !strings.ContainsAny(v, " \t\r\n[]") && pipeline.IsPipelinePath(v)
}

// TriggerSource is what a trigger's CI repo, ref and pipeline file resolve to now.
type TriggerSource struct {
	CIRepo    *repo_model.Repository
	CommitSHA string
	Stages    [][]string       // the one file, as the stored line holds it
	Params    []pipeline.Param // nil until the file is found and parsed
	// the file's on: as trigger events, set once it parses
	Events          []*anorak_model.EventConfig
	EventsFrom      string
	EventsNotCopied []string
}

// ResolveTriggerSource reads opts' file at the CI ref's current commit. What cannot be resolved is reported as pipeline.FieldErrors on
// ci_repo_id, ci_ref_type, ci_ref, pipelines or params, and the error is for anything else. A line of several files, which
// a trigger saved before stage lines went may hold, resolves only its CI ref.
func ResolveTriggerSource(ctx context.Context, repo *repo_model.Repository, opts TriggerOptions) (*TriggerSource, pipeline.FieldErrors, error) {
	source := &TriggerSource{}
	var errs pipeline.FieldErrors
	stages, err := pipeline.ParseStages(opts.Pipelines)
	if err != nil {
		errs = append(errs, pipeline.FieldError{Field: "pipelines", Message: err.Error()})
	}
	source.Stages = stages

	visible, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	if i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == opts.CIRepoID }); i >= 0 {
		source.CIRepo = visible[i]
	} else {
		return source, append(errs, pipeline.FieldError{Field: "ci_repo_id", Message: "select a pipeline repo"}), nil // same for a missing and an invisible repo, so other owners' repo IDs don't leak
	}

	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, source.CIRepo)
	if err != nil {
		return nil, nil, err
	}
	defer closer.Close()
	sha, refErr, err := resolveCIRef(ctx, gitRepo, opts.CIRefType, opts.CIRef, source.CIRepo.DefaultBranch)
	if err != nil {
		return nil, nil, err
	}
	if refErr != nil || len(errs) > 0 {
		if refErr != nil {
			errs = append(errs, *refErr)
		}
		return source, errs, nil
	}
	source.CommitSHA = sha

	if len(stages) != 1 || len(stages[0]) != 1 {
		return source, pipeline.FieldErrors{{Field: "pipelines", Message: errOnePipelineFile}}, nil
	}
	path := stages[0][0]
	commit, err := gitRepo.GetCommit(ctx, sha)
	if err != nil {
		return nil, nil, err
	}
	content, err := commit.GetFileContent(ctx, gitRepo, path, 0)
	if git.IsErrNotExist(err) {
		return source, pipeline.FieldErrors{{Field: "pipelines", Message: path + " is not in the pipeline repo at this ref"}}, nil
	} else if err != nil {
		return nil, nil, err
	}
	p, err := pipeline.ParseFile(path, []byte(content))
	if err != nil {
		return source, pipeline.FieldErrors{{Field: "pipelines", Message: path + ": " + err.Error()}}, nil
	}
	source.Events, source.EventsNotCopied = eventsFromFileOn(&p.On)
	source.EventsFrom, source.Params = path, p.Params
	if source.Params == nil {
		source.Params = []pipeline.Param{}
	}
	return source, nil, nil
}

// ResolveCIRef returns the commit a CI ref points to now, or why it does not resolve.
func ResolveCIRef(ctx context.Context, ciRepo *repo_model.Repository, refType anorak_model.CIRefType, ref string) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	sha, refErr, err := resolveCIRef(ctx, gitRepo, refType, ref, ciRepo.DefaultBranch)
	if err == nil && refErr != nil {
		err = refErr
	}
	return sha, err
}

// resolveCIRef resolves ref in a CI repo whose default branch is defaultBranch, which an empty branch ref follows.
func resolveCIRef(ctx context.Context, gitRepo *git.Repository, refType anorak_model.CIRefType, ref, defaultBranch string) (string, *pipeline.FieldError, error) {
	fieldErr := func(msg string, args ...any) (string, *pipeline.FieldError, error) {
		return "", &pipeline.FieldError{Field: "ci_ref", Message: fmt.Sprintf(msg, args...)}, nil
	}
	if refType == anorak_model.CIRefBranch && ref == "" {
		ref = defaultBranch
	}
	if ref == "" {
		return fieldErr("is required")
	}
	switch refType {
	case anorak_model.CIRefBranch:
		sha, err := gitRepo.GetBranchCommitID(ctx, ref)
		if git.IsErrNotExist(err) {
			return fieldErr("branch %s does not exist", ref)
		}
		return sha, nil, err
	case anorak_model.CIRefTag:
		sha, err := gitRepo.GetTagCommitID(ctx, ref)
		if git.IsErrNotExist(err) {
			return fieldErr("tag %s does not exist", ref)
		}
		return sha, nil, err
	case anorak_model.CIRefVersion:
		if _, err := git.NewIDFromString(ref); err != nil {
			return fieldErr("is not a commit")
		}
		commit, err := gitRepo.GetCommit(ctx, ref)
		if git.IsErrNotExist(err) {
			return fieldErr("version %s no longer exists", ref[:min(len(ref), 10)])
		} else if err != nil {
			return "", nil, err
		}
		return commit.ID.String(), nil, nil
	case anorak_model.CIRefNewestTag:
		if _, err := glob.CompileWorkflow(ref); err != nil {
			return fieldErr("invalid pattern: %v", err)
		}
		newest, ok, err := newestTag(ctx, gitRepo, ref)
		if err != nil {
			return "", nil, err
		} else if !ok {
			return fieldErr("no release tag matches %s", ref)
		}
		sha, err := gitRepo.GetTagCommitID(ctx, newest)
		return sha, nil, err
	}
	return "", &pipeline.FieldError{Field: "ci_ref_type", Message: "select production, a version, a tag or the newest tag"}, nil
}

// newestTag is the highest release tag matching a valid pattern, if any does.
func newestTag(ctx context.Context, gitRepo *git.Repository, pattern string) (string, bool, error) {
	g, err := glob.CompileWorkflow(pattern)
	if err != nil {
		return "", false, nil //nolint:nilerr // the trigger form reports the pattern
	}
	var tags []string
	if _, err := gitRepo.WalkReferences(ctx, git.ObjectTag, 0, 0, func(_, refName string) error {
		tags = append(tags, git.RefName(refName).TagName())
		return nil
	}); err != nil {
		return "", false, err
	}
	newest, ok := pipeline.NewestTag(tags, g.Match)
	return newest, ok, nil
}
