// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type SaveState string

const (
	SavePending   SaveState = "pending"   // waiting for the host's upload
	SaveComplete  SaveState = "complete"  // the bundle is stored, and the save is immutable
	SaveCancelled SaveState = "cancelled" // its repo was deleted or, still pending, its host forgotten: no upload is taken
	// SaveEmpty is a save the host found nothing to save in: resolved, with no bundle, never listed.
	SaveEmpty SaveState = "empty"
	// SaveSuperseded is a pending save a newer save of the same subject replaced, when its host's admin cleared it again:
	// no upload or empty resolution is taken, nothing is removed for it, and it is never listed.
	SaveSuperseded SaveState = "superseded"
)

// AgentSave is one save of a workspace's or mirror's work to the server, created when the server first tells a host
// to save it, and complete once its bundle is stored. Its row ID is the saved work's ID. It outlives its host, and
// goes only with its repo.
type AgentSave struct {
	ID         int64               `xorm:"pk autoincr"`
	Operation  string              `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	SubjectKey string              `xorm:"UNIQUE NOT NULL"` // the workspace it saves, so asking again finds the same save
	OwnerID    int64               `xorm:"INDEX NOT NULL"`
	RepoID     int64               `xorm:"INDEX NOT NULL"`
	HostID     int64               `xorm:"INDEX NOT NULL"`
	UserID     int64               `xorm:"INDEX NOT NULL"` // the person whose work it is; 0 for a mirror no one could be told of
	OSUser     string              `xorm:"VARCHAR(32) NOT NULL"`
	OSUID      int                 `xorm:"NOT NULL"`
	Kind       agent.WorkspaceKind `xorm:"VARCHAR(16) NOT NULL"`
	Task       int64               `xorm:"NOT NULL DEFAULT 0"` // the task index, 0 for a project folder or mirror
	Gen        int64               `xorm:"NOT NULL"`
	Quarantine string              `xorm:"NOT NULL DEFAULT ''"` // the quarantined folder it saves, if it is one
	// Attempt is the clear that made it, 0 for any other save: a clear of a higher attempt replaces it.
	Attempt int64            `xorm:"NOT NULL DEFAULT 0"`
	Reason  agent.SaveReason `xorm:"VARCHAR(16) NOT NULL"`
	// Tasks are the indexes of the tasks the host knows used it: from its report, until the host freezes them before
	// it exports, after which the manifest must name exactly them.
	Tasks         []int64             `xorm:"JSON LONGTEXT"`
	TasksFrozen   bool                `xorm:"NOT NULL DEFAULT false"`
	State         SaveState           `xorm:"VARCHAR(16) INDEX NOT NULL"`
	Checksum      string              `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the bundle's SHA-256
	Size          int64               `xorm:"NOT NULL DEFAULT 0"`
	Manifest      *agent.SaveManifest `xorm:"JSON LONGTEXT"`
	StoragePath   string              `xorm:"NOT NULL DEFAULT ''"`
	CreatedUnix   timeutil.TimeStamp  `xorm:"created"`
	CompletedUnix timeutil.TimeStamp  `xorm:"NOT NULL DEFAULT 0"`
	CancelledUnix timeutil.TimeStamp  `xorm:"INDEX NOT NULL DEFAULT 0"`
	// NotifiedUnix is when workspace.saved was written to every task the manifest names: the scan for any still to
	// write reads only saves without it, while each event's own ID keeps it once per task.
	NotifiedUnix timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
}

func (*AgentSave) TableName() string { return "anorak_agent_save" }

// AgentSaveUpload is one upload's claim on the object it writes, made before it writes. Completing the save and the
// sweep reclaiming the object each delete the claim first, so only one of them wins: a reclaimed object's save can't
// complete, and a completed save's object is never reclaimed.
type AgentSaveUpload struct {
	ID          int64              `xorm:"pk autoincr"`
	SaveID      int64              `xorm:"INDEX NOT NULL"`
	Path        string             `xorm:"UNIQUE NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
}

func (*AgentSaveUpload) TableName() string { return "anorak_agent_save_upload" }

func init() {
	db.RegisterModel(new(AgentSave))
	db.RegisterModel(new(AgentSaveUpload))
}

// ClaimAgentSaveUpload deletes an upload's claim, and reports whether this caller deleted it, and so owns its object.
func ClaimAgentSaveUpload(ctx context.Context, path string, before timeutil.TimeStamp) (bool, error) {
	cond := builder.Eq{"path": path}
	if before != 0 {
		return deleteClaims(ctx, builder.And(cond, builder.Lt{"created_unix": before}))
	}
	return deleteClaims(ctx, cond)
}

func deleteClaims(ctx context.Context, cond builder.Cond) (bool, error) {
	n, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentSaveUpload))
	return n == 1, err
}

// FindStaleAgentSaveUploads lists claims made before the time, or of saves that are cancelled or gone.
func FindStaleAgentSaveUploads(ctx context.Context, before timeutil.TimeStamp, limit int) ([]*AgentSaveUpload, error) {
	var rows []*AgentSaveUpload
	return rows, db.GetEngine(ctx).Where(builder.Lt{"created_unix": before}.Or(
		builder.NotIn("save_id", builder.Select("id").From("anorak_agent_save").Where(builder.NotIn("state", SaveCancelled, SaveSuperseded))))).
		OrderBy("id").Limit(limit).Find(&rows)
}

// AgentSaveUploadExists reports whether an object still has its upload's claim.
func AgentSaveUploadExists(ctx context.Context, path string) (bool, error) {
	return db.Exist[AgentSaveUpload](ctx, builder.Eq{"path": path})
}

// CompleteAgentSavePaths lists the objects complete saves name.
func CompleteAgentSavePaths(ctx context.Context) (map[string]bool, error) {
	var paths []string
	if err := db.GetEngine(ctx).Table(new(AgentSave)).Where("state = ?", SaveComplete).Cols("storage_path").Find(&paths); err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(paths))
	for _, p := range paths {
		set[p] = true
	}
	return set, nil
}

// AgentSaveSubjectKey names the workspace or mirror a save is of, on its host.
func AgentSaveSubjectKey(hostID int64, r agent.WorkspaceReport) string {
	return fmt.Sprintf("%d/%d/%d/%s/%d/%s/%d/%d", hostID, r.Repo, r.Person, r.OSUser, r.OSUID, r.Kind, r.Task, r.Gen)
}

// AgentSaveEntryKey names what a save is of, a quarantined folder apart from the workspace it was.
func AgentSaveEntryKey(hostID int64, e agent.InventoryEntry) string {
	key := AgentSaveSubjectKey(hostID, e.WorkspaceReport)
	if e.Quarantine != "" {
		key += "/q/" + e.Quarantine
	}
	return key
}

// SupersedeAgentSave moves a save's subject key aside, in the caller's transaction, so a newer save of the subject can
// take it, turning it superseded while still pending: its uploads are refused from then on, as a cancelled save's. A
// complete or empty save keeps its state, and stays listed.
func SupersedeAgentSave(ctx context.Context, save *AgentSave) error {
	save.SubjectKey = fmt.Sprintf("%s#%d", save.SubjectKey, save.ID)
	if _, err := db.GetEngine(ctx).ID(save.ID).Where("state <> ?", SavePending).Cols("subject_key").Update(save); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).ID(save.ID).Where("state = ?", SavePending).Cols("subject_key", "state").
		Update(&AgentSave{SubjectKey: save.SubjectKey, State: SaveSuperseded})
	return err
}

// StoragePrefix is where a save's bundles are kept in storage.AnorakSavedWork.
func (s *AgentSave) StoragePrefix() string { return s.Operation + "/" }

func GetAgentSaveByOperation(ctx context.Context, operation string) (*AgentSave, bool, error) {
	return db.Get[AgentSave](ctx, builder.Eq{"operation": operation})
}

func GetAgentSaveBySubject(ctx context.Context, key string) (*AgentSave, bool, error) {
	return db.Get[AgentSave](ctx, builder.Eq{"subject_key": key})
}

// CompleteAgentSave records a pending save's stored bundle, in the caller's transaction, which first claimed the
// upload. It reports false, changing nothing, when the save is no longer pending: another upload completed it, or its
// repo was deleted.
func CompleteAgentSave(ctx context.Context, save *AgentSave) (bool, error) {
	save.State, save.CompletedUnix = SaveComplete, timeutil.TimeStampNow()
	n, err := db.GetEngine(ctx).ID(save.ID).Where("state = ?", SavePending).
		Cols("state", "checksum", "size", "manifest", "storage_path", "completed_unix").Update(save)
	return n == 1, err
}

// FreezeAgentSaveTasks records a pending save's tasks, once, in the caller's transaction. It reports false, changing
// nothing, when they were frozen before or the save is no longer pending.
func FreezeAgentSaveTasks(ctx context.Context, save *AgentSave, tasks []int64) (bool, error) {
	n, err := db.GetEngine(ctx).ID(save.ID).Where("state = ? AND tasks_frozen = ?", SavePending, false).
		Cols("tasks", "tasks_frozen").Update(&AgentSave{Tasks: tasks, TasksFrozen: true})
	return n == 1, err
}

// EmptyAgentSave resolves a pending save as having nothing to save, in the caller's transaction. It reports false,
// changing nothing, when the save is no longer pending.
func EmptyAgentSave(ctx context.Context, save *AgentSave) (bool, error) {
	n, err := db.GetEngine(ctx).ID(save.ID).Where("state = ?", SavePending).
		Cols("state", "completed_unix").Update(&AgentSave{State: SaveEmpty, CompletedUnix: timeutil.TimeStampNow()})
	return n == 1, err
}

// cancelAgentSavesByRepo marks a deleted repo's saves cancelled, in the deletion's transaction.
func cancelAgentSavesByRepo(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentSave)).Where("repo_id = ? AND state <> ?", repoID, SaveCancelled).
		Update(map[string]any{"state": SaveCancelled, "cancelled_unix": timeutil.TimeStampNow()})
	return err
}

// VisibleAgentSavesCond selects a repo's complete saves a viewer may see, false for none: all of them for an admin of
// the site or the repo, a person's own while they can read the repo's code.
func VisibleAgentSavesCond(ctx context.Context, repoID, doerID int64, admin, readsCode bool) (builder.Cond, bool) {
	if doerID == 0 || !AgentsOn(ctx) {
		return nil, false
	}
	cond := builder.Eq{"repo_id": repoID, "state": SaveComplete}
	switch {
	case admin:
	case readsCode:
		cond["user_id"] = doerID
	default:
		return nil, false
	}
	return cond, true
}

// HasVisibleAgentSave reports whether the viewer may see at least one of the repo's saves.
func HasVisibleAgentSave(ctx context.Context, repoID, doerID int64, admin, readsCode bool) (bool, error) {
	cond, ok := VisibleAgentSavesCond(ctx, repoID, doerID, admin, readsCode)
	if !ok {
		return false, nil
	}
	return db.Exist[AgentSave](ctx, cond)
}

// AgentSaveRepoIDs are the repos the person has complete saves of.
func AgentSaveRepoIDs(ctx context.Context, userID int64) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(AgentSave)).Where(builder.Eq{"user_id": userID, "state": SaveComplete}).Distinct("repo_id").Find(&ids)
}

// FindUnnotifiedAgentSaves lists complete saves whose workspace.saved events aren't all written yet, the oldest
// first, in a repo or, for 0, anywhere, at most limit of them, or all for 0.
func FindUnnotifiedAgentSaves(ctx context.Context, repoID int64, limit int) ([]*AgentSave, error) {
	cond := builder.Eq{"state": SaveComplete, "notified_unix": 0}
	if repoID != 0 {
		cond["repo_id"] = repoID
	}
	sess := db.GetEngine(ctx).Where(cond).OrderBy("id")
	if limit > 0 {
		sess = sess.Limit(limit)
	}
	var saves []*AgentSave
	return saves, sess.Find(&saves)
}

// MarkAgentSaveNotified records that every workspace.saved event of the save is written.
func MarkAgentSaveNotified(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentSave)).ID(id).Update(map[string]any{"notified_unix": timeutil.TimeStampNow()})
	return err
}

// PendingAgentSavesOfTasks maps each of the repo's tasks to its saves still pending: those whose tasks name it.
func PendingAgentSavesOfTasks(ctx context.Context, repoID int64) (map[int64][]*AgentSave, error) {
	var saves []*AgentSave
	if err := db.GetEngine(ctx).Where("repo_id = ? AND state = ?", repoID, SavePending).OrderBy("id").Find(&saves); err != nil {
		return nil, err
	}
	byTask := map[int64][]*AgentSave{}
	for _, s := range saves {
		for _, index := range s.Tasks {
			byTask[index] = append(byTask[index], s)
		}
	}
	return byTask, nil
}

// CancelPendingAgentSavesOfHost cancels the saves of a host's work not uploaded yet, as forgetting it gives them up.
// Call it after deleting the host's evidence, so a completion racing it has either landed or is refused.
func CancelPendingAgentSavesOfHost(ctx context.Context, hostID int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentSave)).Where("host_id = ? AND state = ?", hostID, SavePending).
		Update(map[string]any{"state": SaveCancelled, "cancelled_unix": timeutil.TimeStampNow()})
	return err
}

// CancelOrphanedAgentSaves cancels the saves whose repo is gone, which a save created while its repo was being deleted
// can be.
func CancelOrphanedAgentSaves(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Table(new(AgentSave)).
		Where(builder.Neq{"state": SaveCancelled}.And(builder.NotIn("repo_id", builder.Select("id").From("repository")))).
		Update(map[string]any{"state": SaveCancelled, "cancelled_unix": timeutil.TimeStampNow()})
	return err
}

// FindCancelledAgentSaves lists cancelled saves after the given ID, whose bundles are to be deleted.
func FindCancelledAgentSaves(ctx context.Context, afterID int64, limit int) ([]*AgentSave, error) {
	var saves []*AgentSave
	return saves, db.GetEngine(ctx).Where("state = ? AND id > ?", SaveCancelled, afterID).OrderBy("id").Limit(limit).Find(&saves)
}
