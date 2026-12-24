// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// EventConfig is one event that runs a trigger. Which fields a type allows is declared by the event registry in services/anorak.
// An empty pattern list matches everything.
type EventConfig struct {
	Type            string   `json:"type"`
	Branches        []string `json:"branches,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Paths           []string `json:"paths,omitempty"`
	ActivityTypes   []string `json:"activity_types,omitempty"`
	Labels          []string `json:"labels,omitempty"` // names, for the labeled and unlabeled activity types only
	Cron            []string `json:"cron,omitempty"`
	ReviewStates    []string `json:"review_states,omitempty"`
	PackageTypes    []string `json:"package_types,omitempty"`
	PackageNames    []string `json:"package_names,omitempty"`
	PackageVersions []string `json:"package_versions,omitempty"`
	MediaTypes      []string `json:"media_types,omitempty"` // drive: globs on a file's media type
	DriveKinds      []string `json:"drive_kinds,omitempty"` // drive: doc, artifact
	Commands        []string `json:"commands,omitempty"`    // issue_comment: globs on a comment's first line or its first word
	Triggers        []string `json:"triggers,omitempty"`    // workflow_run: a trigger of this repo by name, or of another as owner/repo/name
	Results         []string `json:"results,omitempty"`     // workflow_run: success, failure, cancelled
	EventTypes      []string `json:"event_types,omitempty"` // repository_dispatch: the event_type names a call may send
	If              string   `json:"if,omitempty"`          // a condition on the event: false runs nothing
	Inputs          []string `json:"inputs,omitempty"`      // the settings the event fills, as name=value
}

type CIRefType string

const (
	CIRefBranch    CIRefType = "branch"
	CIRefTag       CIRefType = "tag"
	CIRefNewestTag CIRefType = "newest_tag" // CIRef is a tag pattern
	CIRefVersion   CIRefType = "version"    // CIRef is a commit of the CI repo's default branch, following first parents
)

// UseOffReason is why Anorak turned a use of a member pipeline repo off.
type UseOffReason string

const (
	UseOffNotShared  UseOffReason = "not_shared"   // the pipeline repo no longer shares with members' own repos
	UseOffNoTeamRead UseOffReason = "no_team_read" // the code repo's owner no longer reads it through a team
)

// Trigger runs CI files from a ref of a CI repo for a code repo's events.
type Trigger struct {
	ID               int64              `xorm:"pk autoincr"`
	OwnerID          int64              `xorm:"INDEX NOT NULL"`
	RepoID           int64              `xorm:"INDEX NOT NULL"`
	Name             string             `xorm:"NOT NULL DEFAULT ''"` // unique per repo, checked by the service
	CIRepoID         int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	CIRefType        CIRefType          `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	CIRef            string             `xorm:"NOT NULL DEFAULT ''"`    // empty for a branch follows the CI repo's default branch
	AskUpdates       bool               `xorm:"NOT NULL DEFAULT false"` // a version: offer newer versions to the repo's admins
	Stages           [][]string         `xorm:"JSON TEXT"`
	Params           map[string]any     `xorm:"JSON TEXT"`
	Events           []*EventConfig     `xorm:"JSON TEXT"`
	Enabled          bool               `xorm:"NOT NULL DEFAULT true"`
	OffReason        UseOffReason       `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`  // why Anorak turned it off, '' when it didn't
	CancelOlder      bool               `xorm:"NOT NULL DEFAULT false"`           // a new automatic run cancels its older running ones of the same ref
	File             string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"` // the linked pipeline repo's file whose start rule this is, '' for a trigger set by hand
	Version          int64              `xorm:"NOT NULL DEFAULT 0"`               // moves at every edit of its fields but enabled, so a write built from an older read is refused
	ScheduleNextUnix timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`         // when its schedule events fire next, 0 for none or while disabled
	CreatedBy        int64              `xorm:"NOT NULL"`
	CreatedUnix      timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix      timeutil.TimeStamp `xorm:"updated"`
}

func (*Trigger) TableName() string {
	return "branci_trigger"
}

func init() {
	db.RegisterModel(new(Trigger))
}

func InsertTrigger(ctx context.Context, t *Trigger) error {
	return db.Insert(ctx, t)
}

// GetTrigger is scoped by repo so a repo admin cannot reach another repo's triggers.
func GetTrigger(ctx context.Context, repoID, id int64) (*Trigger, error) {
	t := &Trigger{}
	has, err := db.GetEngine(ctx).Where("id = ? AND repo_id = ?", id, repoID).Get(t)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return t, nil
}

// GetTriggersByIDs loads triggers by ID; missing ones are left out.
func GetTriggersByIDs(ctx context.Context, ids []int64) (map[int64]*Trigger, error) {
	out := make(map[int64]*Trigger, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	return out, db.GetEngine(ctx).In("id", ids).Find(&out)
}

// IsFileOwned reports whether the trigger is a pipeline file's start rule, which only its file changes.
func (t *Trigger) IsFileOwned() bool {
	return t.File != ""
}

// ListFileTriggers are the start rules of a pipeline repo's files, in the code repo repoID.
func ListFileTriggers(ctx context.Context, repoID, storeID int64) ([]*Trigger, error) {
	triggers := make([]*Trigger, 0, 8)
	return triggers, db.GetEngine(ctx).Where("repo_id = ? AND ci_repo_id = ? AND file <> ''", repoID, storeID).Asc("id").Find(&triggers)
}

func ListTriggers(ctx context.Context, repoID int64) ([]*Trigger, error) {
	triggers := make([]*Trigger, 0, 8)
	return triggers, db.GetEngine(ctx).Where("repo_id = ?", repoID).Asc("id").Find(&triggers)
}

// ListTriggersOfRepos are the triggers of the repos, by repo, in id order.
func ListTriggersOfRepos(ctx context.Context, repoIDs []int64) (map[int64][]*Trigger, error) {
	out := make(map[int64][]*Trigger, len(repoIDs))
	for chunk := range slices.Chunk(repoIDs, 500) {
		var triggers []*Trigger
		if err := db.GetEngine(ctx).In("repo_id", chunk).Asc("id").Find(&triggers); err != nil {
			return nil, err
		}
		for _, t := range triggers {
			out[t.RepoID] = append(out[t.RepoID], t)
		}
	}
	return out, nil
}

// ListOwnerTriggers are up to limit triggers of ownerID's repos, by repo.
func ListOwnerTriggers(ctx context.Context, ownerID int64, limit int) ([]*Trigger, error) {
	triggers := make([]*Trigger, 0, 8)
	return triggers, db.GetEngine(ctx).Where("owner_id = ?", ownerID).OrderBy("repo_id, name").Limit(limit).Find(&triggers)
}

// HasTriggerNamed reports whether repoID has a trigger named name.
func HasTriggerNamed(ctx context.Context, repoID int64, name string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "name": name}).Exist(new(Trigger))
}

func CountTriggers(ctx context.Context, repoID int64) (int64, error) {
	return db.GetEngine(ctx).Where("repo_id = ?", repoID).Count(new(Trigger))
}

func UpdateTrigger(ctx context.Context, t *Trigger, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(t.ID).Where("repo_id = ?", t.RepoID).Cols(cols...).Update(t)
	return err
}

// UpdateTriggerIfVersion writes cols and moves the version on, only while the stored trigger is at version, and reports
// whether it was.
func UpdateTriggerIfVersion(ctx context.Context, t *Trigger, version int64, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).ID(t.ID).Where("repo_id = ? AND version = ?", t.RepoID, version).Cols(cols...).Incr("version").Update(t)
	if err != nil || n == 0 {
		return false, err
	}
	t.Version = version + 1
	return true, nil
}

// LockTriggerVersion reads a trigger's version, and inside a transaction holds its row until the end, so no edit lands
// meanwhile.
func LockTriggerVersion(ctx context.Context, repoID, id int64) (int64, error) {
	if _, err := db.GetEngine(ctx).Exec("UPDATE branci_trigger SET version = version WHERE id = ? AND repo_id = ?", id, repoID); err != nil {
		return 0, err
	}
	t, err := GetTrigger(ctx, repoID, id)
	if err != nil {
		return 0, err
	}
	return t.Version, nil
}

// UpdateTriggerEnabledIfVersion writes t's enabled without moving the version, only while the stored trigger is at
// version and enabled the other way, and reports whether it was.
func UpdateTriggerEnabledIfVersion(ctx context.Context, t *Trigger, version int64) (bool, error) {
	// so that a match always changes the row, since MySQL counts only changed rows as affected
	n, err := db.GetEngine(ctx).ID(t.ID).Where("repo_id = ? AND version = ? AND enabled = ?", t.RepoID, version, !t.Enabled).Cols("enabled", "schedule_next_unix", "off_reason").Update(t)
	return n > 0, err
}

// ScheduleTriggersWithoutNext are the enabled triggers with a schedule event and no next run stored.
func ScheduleTriggersWithoutNext(ctx context.Context) ([]*Trigger, error) {
	var triggers []*Trigger
	return triggers, db.GetEngine(ctx).Where(builder.Eq{"enabled": true, "schedule_next_unix": 0}.And(builder.Like{"events", `"schedule"`})).
		OrderBy("id").Find(&triggers)
}

// HasEventTrigger reports whether the repo has an enabled trigger that may have an event of the type, a cheap check
// before an event that is frequent or costly to match.
func HasEventTrigger(ctx context.Context, repoID int64, event string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "enabled": true}.And(builder.Like{"events", `"` + event + `"`})).Exist(new(Trigger))
}

// ListChainTriggers are the enabled triggers of any repo that may wait for a trigger named name to finish a run.
func ListChainTriggers(ctx context.Context, name string) ([]*Trigger, error) {
	triggers := make([]*Trigger, 0, 4)
	return triggers, db.GetEngine(ctx).Where(builder.Eq{"enabled": true}.And(builder.Like{"events", `"workflow_run"`}, builder.Like{"events", name + `"`})).
		OrderBy("repo_id, id").Find(&triggers)
}

// DueScheduleTriggers are up to limit enabled triggers whose next scheduled run is at or before now, the most overdue
// first.
func DueScheduleTriggers(ctx context.Context, now timeutil.TimeStamp, limit int) ([]*Trigger, error) {
	triggers := make([]*Trigger, 0, 8)
	return triggers, db.GetEngine(ctx).Where(builder.Eq{"enabled": true}.And(builder.Gt{"schedule_next_unix": 0}, builder.Lte{"schedule_next_unix": now})).
		OrderBy("schedule_next_unix, id").Limit(limit).Find(&triggers)
}

// MoveScheduleNext stores next as t's next scheduled run, only while the stored trigger is still enabled, at t's version
// and at t's next run, and reports whether it was. next must differ from t's, as MySQL counts only changed rows.
func MoveScheduleNext(ctx context.Context, t *Trigger, next timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Table(t.TableName()).NoAutoTime().
		Where(builder.Eq{"id": t.ID, "enabled": true, "version": t.Version, "schedule_next_unix": t.ScheduleNextUnix}).
		Update(map[string]any{"schedule_next_unix": next})
	if err != nil || n == 0 {
		return false, err
	}
	t.ScheduleNextUnix = next
	return true, nil
}

func DeleteTrigger(ctx context.Context, repoID, id int64) error {
	n, err := db.GetEngine(ctx).Where("id = ? AND repo_id = ?", id, repoID).Delete(&Trigger{})
	if err == nil && n == 0 {
		return util.ErrNotExist
	} else if err != nil {
		return err
	}
	if err := DeleteTriggerWebhook(ctx, id); err != nil {
		return err
	}
	return DeletePipelineUpdate(ctx, id)
}
