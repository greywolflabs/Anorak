// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/convert"
)

// Drive triggers: each write to a repo's Drive records its
// changes in its own transaction, and once the Drive has been quiet for driveQuiet, or driveMaxWait after the first
// change, each drive trigger runs once with the files it matches (TJ, issue 748 3a).

const driveEvent = "drive"

const drivePayloadMax = 1000 // files a run's payload lists; total counts them all

var (
	driveQuiet   = 30 * time.Second
	driveMaxWait = 5 * time.Minute
	driveNow     = time.Now
	driveAfter   = time.AfterFunc

	// only the web server runs triggers, so a command such as the wiki conversion records nothing it would leave waiting
	driveSignalsOn atomic.Bool

	driveTimers = struct {
		sync.Mutex
		m map[int64]*driveTimer
	}{m: map[int64]*driveTimer{}}
)

type driveTimer struct {
	timer *time.Timer
	first time.Time
}

// StartDriveTriggers lets Drive writes record their changes, and arms the flush of changes a restart left waiting.
func StartDriveTriggers(ctx context.Context) error {
	driveSignalsOn.Store(true)
	repos, err := anorak_model.DriveChangeRepos(ctx)
	if err != nil {
		return err
	}
	for _, id := range repos {
		armDriveFlush(id, driveNow())
	}
	return nil
}

// driveChange is a change of doc, as it is in the write's transaction.
func driveChange(doc *anorak_model.Doc, activity string) *anorak_model.DriveChange {
	return &anorak_model.DriveChange{
		DocID: doc.ID, Kind: doc.Kind, TaskID: doc.TaskID, Activity: activity, Path: doc.Path().String(),
		MediaType: doc.MediaType, Size: doc.Size, Revision: doc.Revisions,
	}
}

// recordDriveChanges records a write's changes in its transaction when the repo has a drive trigger, reporting whether
// it did, so the caller arms the flush once that commits.
func recordDriveChanges(ctx context.Context, d Drive, w DocWriter, changes ...*anorak_model.DriveChange) (bool, error) {
	if len(changes) == 0 || d.Person != nil || !driveSignalsOn.Load() {
		return false, nil
	}
	if has, err := anorak_model.HasEventTrigger(ctx, d.Repo.ID, "drive"); err != nil || !has {
		return false, err
	}
	cause, err := writerCauseRun(ctx, w.Task)
	if err != nil {
		return false, err
	}
	for _, c := range changes {
		c.RepoID, c.DoerID, c.CauseRunID = d.Repo.ID, w.Doer.ID, cause
	}
	return true, db.Insert(ctx, changes)
}

// writerCauseRun is the run whose agent node is task, 0 for a person's task or none.
func writerCauseRun(ctx context.Context, task *anorak_model.AgentTask) (int64, error) {
	if task == nil || task.NodeRunID == 0 {
		return 0, nil
	}
	f, err := anorak_model.GetRunFileByActionRun(ctx, task.NodeRunID)
	if errors.Is(err, util.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return f.RunID, nil
}

// noteDriveChange arms the repo's flush driveQuiet from now, but no later than driveMaxWait after its burst began.
func noteDriveChange(repoID int64) {
	now := driveNow()
	driveTimers.Lock()
	first := now
	if t := driveTimers.m[repoID]; t != nil {
		first = t.first
	}
	driveTimers.Unlock()
	armDriveFlushFrom(repoID, earlier(now.Add(driveQuiet), first.Add(driveMaxWait)), first)
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func armDriveFlush(repoID int64, due time.Time) { armDriveFlushFrom(repoID, due, due) }

func armDriveFlushFrom(repoID int64, due, first time.Time) {
	driveTimers.Lock()
	defer driveTimers.Unlock()
	if t := driveTimers.m[repoID]; t != nil {
		t.timer.Stop()
		first = t.first
	}
	t := &driveTimer{first: first}
	t.timer = driveAfter(max(due.Sub(driveNow()), 0), func() {
		driveTimers.Lock()
		if driveTimers.m[repoID] == t {
			delete(driveTimers.m, repoID)
		}
		driveTimers.Unlock()
		ctx := graceful.GetManager().ShutdownContext()
		if err := flushDriveChanges(ctx, repoID); err != nil && ctx.Err() == nil {
			log.Error("%s drive triggers of repo %d: %v", logPrefix, repoID, err)
		}
	})
	driveTimers.m[repoID] = t
}

// flushDriveChanges runs the repo's drive triggers for its waiting changes once its Drive is quiet, or arms the flush
// again for when it will be. The changes are claimed before they run, so a failure after the claim loses them rather
// than running them twice; a change committed after they were read waits for the next flush.
func flushDriveChanges(ctx context.Context, repoID int64) error {
	var claimed []*anorak_model.DriveChange
	err := globallock.LockAndDo(ctx, "anorak_drive_changes_"+strconv.FormatInt(repoID, 10), func(ctx context.Context) error {
		changes, err := anorak_model.ListDriveChanges(ctx, repoID)
		if err != nil || len(changes) == 0 {
			return err
		}
		first := changes[0].CreatedUnix.AsTime()
		due := earlier(changes[len(changes)-1].CreatedUnix.AsTime().Add(driveQuiet), first.Add(driveMaxWait))
		if driveNow().Before(due) {
			armDriveFlushFrom(repoID, due, first)
			return nil
		}
		if ok, err := claimDriveChanges(ctx, changes); err != nil {
			return err
		} else if !ok {
			armDriveFlush(repoID, driveNow().Add(driveQuiet)) // what's left after another instance's claim
			return nil
		}
		claimed = changes
		return nil
	})
	if err != nil || len(claimed) == 0 {
		return err
	}
	return matchDriveChanges(ctx, repoID, claimed)
}

// claimDriveChanges deletes changes, reporting whether all of them were still there, else deleting none: with several
// instances, whose globallock may be their own, each change runs once, in the flush that deleted it.
func claimDriveChanges(ctx context.Context, changes []*anorak_model.DriveChange) (bool, error) {
	errClaimed := errors.New("claimed elsewhere")
	err := db.WithTx(ctx, func(ctx context.Context) error {
		ids := make([]int64, len(changes))
		for i, c := range changes {
			ids[i] = c.ID
		}
		if n, err := anorak_model.DeleteDriveChangesByID(ctx, ids); err != nil {
			return err
		} else if n != int64(len(ids)) {
			return errClaimed
		}
		return nil
	})
	if errors.Is(err, errClaimed) {
		return false, nil
	}
	return err == nil, err
}

// driveEventFile is one file of a drive event, as its payload lists it.
type driveEventFile struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Activity  string `json:"activity"`
	Kind      string `json:"kind"`
	Task      int64  `json:"task,omitempty"` // an artifact's task number
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	Revision  int    `json:"revision,omitempty"`
	OnShare   bool   `json:"on_share,omitempty"` // found on the Drive's share, not written through Anorak

	taskID  int64
	doers   []int64 // who changed it, in order
	causes  []int64 // the runs whose agent nodes changed it
	lastRow int64
}

// foldDriveChanges turns a burst's changes into what each file went through, in the order the files first changed: an
// upload and its later changes are one upload, a file uploaded and deleted is nothing, a deleted file is deleted where
// it was before the burst, and moves fold into one move from there, beside one change of its content.
func foldDriveChanges(changes []*anorak_model.DriveChange) []*driveEventFile {
	type state struct {
		created, deleted, changed bool
		start                     string
		last                      *anorak_model.DriveChange
		file                      *driveEventFile
	}
	var order []int64
	states := map[int64]*state{}
	for _, c := range changes {
		s := states[c.DocID]
		if s == nil {
			s = &state{start: c.Path, file: &driveEventFile{Kind: string(c.Kind), taskID: c.TaskID}}
			switch c.Activity {
			case "uploaded":
				s.created = true
			case "moved":
				s.start = c.OldPath
			}
			states[c.DocID], order = s, append(order, c.DocID)
		}
		switch c.Activity {
		case "changed":
			s.changed = true
		case "deleted":
			s.deleted = true
		}
		if c.Activity != "deleted" || s.last == nil {
			s.last = c
		}
		f := s.file
		f.Path, f.lastRow = c.Path, c.ID
		f.OnShare = f.OnShare || c.OnShare
		f.doers = append(f.doers, c.DoerID)
		if c.CauseRunID != 0 {
			f.causes = append(f.causes, c.CauseRunID)
		}
	}
	var files []*driveEventFile
	for _, id := range order {
		s := states[id]
		f := s.file
		f.MediaType, f.Size, f.Revision = s.last.MediaType, s.last.Size, s.last.Revision
		switch {
		case s.created && s.deleted:
			continue
		case s.created:
			f.Activity = "uploaded"
		case s.deleted:
			f.Activity, f.Path, f.Revision = "deleted", s.start, 0
		default:
			if f.Path != s.start {
				moved := *f
				moved.Activity, moved.OldPath = "moved", s.start
				files = append(files, &moved)
			}
			if !s.changed {
				continue
			}
			f.Activity = "changed"
		}
		files = append(files, f)
	}
	return files
}

// matchDriveConfig reports whether ev runs for f.
func matchDriveConfig(ev *anorak_model.EventConfig, f *driveEventFile) bool {
	paths := []string{f.Path}
	if f.OldPath != "" {
		paths = append(paths, f.OldPath)
	}
	return ev.Type == driveEvent && slices.Contains(ev.ActivityTypes, f.Activity) &&
		(len(ev.DriveKinds) == 0 || slices.Contains(ev.DriveKinds, f.Kind)) &&
		matchPatterns(ev.Paths, paths...) && matchPatterns(ev.MediaTypes, f.MediaType)
}

// matchDriveChanges runs each of the repo's drive triggers once, on the default branch's head with no commit status,
// with the files it matches.
func matchDriveChanges(ctx context.Context, repoID int64, changes []*anorak_model.DriveChange) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	isPipelineRepo, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		return err
	}
	if changes, err = keepShareChanges(ctx, repo, changes); err != nil {
		return err
	}
	files := foldDriveChanges(changes)
	if len(files) == 0 {
		return nil
	}
	sha, ok := defaultBranchHead(ctx, repo, driveEvent)
	if !ok {
		return nil
	}
	if err := fillDriveTasks(ctx, repo, files); err != nil {
		return err
	}
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		return err
	}
	ciRepos, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return err
	}
	people := map[int64]*user_model.User{}
	person := func(id int64) (*user_model.User, error) {
		if u, ok := people[id]; ok {
			return u, nil
		}
		u, err := user_model.GetUserByID(ctx, id)
		if user_model.IsErrUserNotExist(err) {
			u, err = nil, nil
		}
		people[id] = u
		return u, err
	}
	ref := git.RefNameFromBranch(repo.DefaultBranch)
	for _, t := range triggers {
		if !t.Enabled || !runnableIn(t, repo, isPipelineRepo) {
			continue
		}
		var matched []*driveEventFile
		for _, f := range files {
			if slices.ContainsFunc(t.Events, func(ev *anorak_model.EventConfig) bool { return matchDriveConfig(ev, f) }) {
				matched = append(matched, f)
			}
		}
		configs := matchingEvents(t.Events, func(ev *anorak_model.EventConfig) bool {
			return slices.ContainsFunc(matched, func(f *driveEventFile) bool { return matchDriveConfig(ev, f) })
		})
		if len(matched) == 0 {
			continue
		}
		e := &matchEvent{typ: driveEvent, sha: sha, noStatus: true, history: driveHistory(matched)}
		var doer *user_model.User
		var lastRow int64
		var causes []int64
		for _, f := range matched {
			for i, id := range f.doers {
				u, err := person(id)
				if err != nil {
					return err
				} else if u == nil {
					continue
				}
				if f.lastRow > lastRow && i == len(f.doers)-1 {
					doer, lastRow = u, f.lastRow
				}
				if !e.needApproval {
					if e.needApproval, err = writeNeedsApproval(ctx, repo, u); err != nil {
						return err
					}
				}
			}
			causes = append(causes, f.causes...)
		}
		if cause := deepestRun(ctx, causes); cause != 0 {
			e.cause = func() (int64, error) { return cause, nil }
		}
		req := &RunRequest{Doer: doer, Ref: ref, CommitSHA: sha, Payload: drivePayloadFunc(ctx, repo, doer, matched), NeedApproval: e.needApproval}
		start := startOf(ctx, repo, req, driveEvent, configs)
		if start == nil || fillRequest(ctx, req, repo, t, driveEvent, ciRepos) {
			continue
		}
		start.apply(req)
		guardLoops(ctx, repo, e, []*RunRequest{req})
		req.NoStatus, req.History = true, eventHistory(req, e)
		executeRun(ctx, req)
	}
	return nil
}

// shareConnectorWrites reports whether the person who connected a share may still write the repo's Drive, and if not,
// the trigger_paused text that says so.
func shareConnectorWrites(ctx context.Context, repo *repo_model.Repository, userID int64) (bool, string, error) {
	u, err := user_model.GetUserByID(ctx, userID)
	if err != nil && !user_model.IsErrUserNotExist(err) {
		return false, "", err
	}
	if u != nil && u.IsActive && !u.ProhibitLogin {
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
		if err != nil {
			return false, "", err
		} else if CanWriteDocs(perm, repo) {
			return true, "", nil
		}
	}
	name := "The person who connected the share"
	if u != nil {
		name = u.GetDisplayName()
	}
	return false, "Pipelines don't start for changes on the share: " + name + " no longer has write access. Reconnect as yourself in Storage.", nil
}

// keepShareChanges drops the changes found on the Drive's share whose doer, the person who connected it, is gone or may
// no longer write the repository's code, and pauses the share's triggers saying so; a change that passes resumes them.
func keepShareChanges(ctx context.Context, repo *repo_model.Repository, changes []*anorak_model.DriveChange) ([]*anorak_model.DriveChange, error) {
	allowed := map[int64]bool{}
	kept := make([]*anorak_model.DriveChange, 0, len(changes))
	paused, sent := "", false
	for _, c := range changes {
		if !c.OnShare {
			kept = append(kept, c)
			continue
		}
		ok, seen := allowed[c.DoerID]
		if !seen {
			var why string
			var err error
			if ok, why, err = shareConnectorWrites(ctx, repo, c.DoerID); err != nil {
				return nil, err
			}
			allowed[c.DoerID] = ok
			if !ok {
				paused = why
			}
		}
		if ok {
			kept, sent = append(kept, c), true
		}
	}
	if paused != "" || sent {
		if err := anorak_model.SetDriveStorageTriggerPaused(ctx, anorak_model.RepoDocScope(repo.ID), paused); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

// fillDriveTasks sets each artifact's task number.
func fillDriveTasks(ctx context.Context, repo *repo_model.Repository, files []*driveEventFile) error {
	var ids []int64
	for _, f := range files {
		if f.taskID != 0 {
			ids = append(ids, f.taskID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	tasks, err := anorak_model.GetAgentTasksByIDs(ctx, repo.ID, ids)
	if err != nil {
		return err
	}
	for _, f := range files {
		if t := tasks[f.taskID]; t != nil {
			f.Task = t.Index
		}
	}
	return nil
}

// deepestRun is the run of ids furthest down its chain, so the loop guard checks the strictest one. A run it can't read
// is answered, for the loop guard to refuse.
func deepestRun(ctx context.Context, ids []int64) int64 {
	var deepest int64
	depth := -1
	for _, id := range ids {
		run, err := anorak_model.GetRun(ctx, id)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return id
		}
		if run.Depth > depth {
			deepest, depth = id, run.Depth
		}
	}
	return deepest
}

// driveHistory is a drive run's History fields: how many files and the first few paths.
func driveHistory(files []*driveEventFile) []anorak_model.TriggerFieldChange {
	paths := make([]string, 0, 3)
	for _, f := range files[:min(len(files), 3)] {
		paths = append(paths, f.Path)
	}
	if len(files) > 3 {
		paths = append(paths, "…")
	}
	return []anorak_model.TriggerFieldChange{{Field: "files", After: strconv.Itoa(len(files))}, {Field: "paths", After: strings.Join(paths, ", ")}}
}

// drivePayload is the drive event's payload, which Anorak defines as Actions has no Drive event.
type drivePayload struct {
	Files        []*driveEventFile `json:"files"`
	Total        int               `json:"total"`
	Truncated    bool              `json:"truncated"`
	Repository   *api.Repository   `json:"repository"`
	Organization *api.Organization `json:"organization,omitempty"`
	Sender       *api.User         `json:"sender"`
}

func drivePayloadFunc(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, files []*driveEventFile) payloadFunc {
	return sync.OnceValues(func() (*EventPayload, error) {
		sender := doer
		if sender == nil {
			sender = user_model.NewActionsUser()
		}
		p := &drivePayload{
			Files: files[:min(len(files), drivePayloadMax)], Total: len(files), Truncated: len(files) > drivePayloadMax,
			Repository: convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
			Sender:     convert.ToUser(ctx, sender, nil),
		}
		if err := repo.LoadOwner(ctx); err != nil {
			return nil, err
		}
		if repo.Owner.IsOrganization() {
			p.Organization = convert.ToOrganization(ctx, organization.OrgFromUser(repo.Owner))
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		title := fmt.Sprintf("Drive: %d files changed", len(files))
		if len(files) == 1 {
			title = fmt.Sprintf("Drive: %s %s", files[0].Path, files[0].Activity)
		}
		return &EventPayload{HookEvent: webhook_module.HookEventType(driveEvent), TriggerEvent: driveEvent, Title: title, JSON: string(payload)}, nil
	})
}
