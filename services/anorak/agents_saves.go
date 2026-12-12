// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"xorm.io/builder"
)

const (
	agentSaveTokenTTL = 10 * time.Minute
	// AgentSaveUploadDeadline bounds how long one upload may take to arrive.
	AgentSaveUploadDeadline = time.Hour
	// agentSaveClaimAge is how long an upload may hold its claim before the sweep reclaims its object. An upload slower
	// than that is refused at completion, and the host uploads again.
	agentSaveClaimAge = 2 * AgentSaveUploadDeadline
	// agentSaveVerifyParallel bounds the uploads verified at once; more are refused, to be retried.
	agentSaveVerifyParallel = 2
	agentSaveVerifyTimeout  = 30 * time.Minute
)

var agentSaveVerifySlots = make(chan struct{}, agentSaveVerifyParallel)

var (
	errSaveNotFound     = agentErr(http.StatusNotFound, "not_found", "no such save")
	errSaveToken        = agentErr(http.StatusForbidden, "invalid_token", "the save token is wrong or expired; the next heartbeat brings a new one")
	errSaveCancelled    = agentErr(http.StatusGone, "cancelled", "the save was cancelled: its repository was deleted or its host removed")
	errSaveSuperseded   = agentErr(http.StatusGone, "cancelled", "a newer save of the same workspace replaced this one")
	errSaveConflict     = agentErr(http.StatusConflict, "save_conflict", "the save is already complete with a different bundle or manifest")
	errSaveTasksFirst   = agentErr(http.StatusUnprocessableEntity, "invalid", "freeze the save's tasks before uploading it or resolving it as empty")
	errSaveBusy         = agentErr(http.StatusServiceUnavailable, "busy", "the server is checking other uploads, try again later")
	errSaveCheckTimeout = agentErr(http.StatusServiceUnavailable, "busy", "checking the bundle took too long, try again later")
	errSaveReclaimed    = agentErr(http.StatusServiceUnavailable, "busy", "the upload took too long and was reclaimed, upload it again")
	errSaveNoEvidence   = errors.New("the host has no evidence of work for that person in that repository")
	errSaveRepoDeleted  = errors.New("the repository was deleted, so its workspaces go without a save")
	errSaveBadArguments = errors.New("an invalid save subject, reason or task list")
)

func errSaveOversized() *AgentError {
	return agentErr(http.StatusRequestEntityTooLarge, "oversized", "a saved bundle is at most %d bytes", setting.AnorakAgents.SavedWorkMaxSize)
}

// EnsureAgentSave returns the save of a workspace or mirror a host reported, creating it the first time the server
// tells the host to save it. Only the server's evidence that the host was given work for that person in that repo
// allows one, and never for a deleted repo. A save asked for again is the same save, with its first reason.
func EnsureAgentSave(ctx context.Context, host *anorak_model.AgentRunner, r agent.WorkspaceReport, reason agent.SaveReason, tasks []int64) (*anorak_model.AgentSave, error) {
	if !agent.ValidSaveSubject(r) || reason == agent.SaveCleared {
		return nil, errSaveBadArguments
	}
	return ensureAgentSave(ctx, host, agent.InventoryEntry{WorkspaceReport: r}, reason, tasks, nil)
}

// ensureAgentSave is EnsureAgentSave for any entry, a cleared one too. A clear of an attempt higher than the save of
// the entry's replaces it, in the same transaction, with a new save under a new operation; supersede names another
// save of the host's this one replaces, such as one a quarantined folder carried from the workspace it was.
func ensureAgentSave(ctx context.Context, host *anorak_model.AgentRunner, e agent.InventoryEntry, reason agent.SaveReason, tasks []int64, supersede *anorak_model.AgentSave) (*anorak_model.AgentSave, error) {
	r, cleared := e.WorkspaceReport, reason == agent.SaveCleared
	_, maxTasks := agent.SaveBounds(reason)
	if cleared != (e.Clear != nil) || cleared && !agent.ValidClearedSubject(r) || !reason.Valid() || len(tasks) > maxTasks || slices.ContainsFunc(tasks, func(t int64) bool { return t <= 0 }) {
		return nil, errSaveBadArguments
	}
	var attempt int64
	if cleared {
		attempt = e.Clear.Attempt
	}
	key := anorak_model.AgentSaveEntryKey(host.ID, e)
	if current, has, err := anorak_model.GetAgentSaveBySubject(ctx, key); err != nil || has && answers(current, reason, attempt) {
		return current, err // a lower attempt is a late heartbeat's
	}
	var current, replaced, save *anorak_model.AgentSave
	var err error
	for range 2 { // again once when a concurrent lower attempt inserted first
		current, replaced, save, err = insertAgentSave(ctx, host, e, key, attempt, reason, tasks, supersede)
		if err == nil || errors.Is(err, errSaveNoEvidence) || errors.Is(err, errSaveRepoDeleted) {
			break
		}
		again, has, rerr := anorak_model.GetAgentSaveBySubject(ctx, key)
		if rerr == nil && has && answers(again, reason, attempt) {
			return again, nil // another process created it first
		}
		if rerr != nil || !has {
			break
		}
	}
	if err != nil || save == current {
		return save, err
	}
	for _, old := range []*anorak_model.AgentSave{current, replaced} {
		if old != nil && old.State == anorak_model.SavePending {
			publishSaveHints(old) // its tasks no longer wait for it
		}
	}
	publishSaveHints(save)
	return save, nil
}

// insertAgentSave makes the entry's save in one transaction: under the evidence fence it reads the subject's current
// save again, answering it for an attempt no higher than its own, and otherwise supersedes it for a new one, and
// supersede too while it is still the workspace's own save. It answers the saves it replaced and the one it answers.
func insertAgentSave(ctx context.Context, host *anorak_model.AgentRunner, e agent.InventoryEntry, key string, attempt int64, reason agent.SaveReason, tasks []int64, supersede *anorak_model.AgentSave) (current, replaced, save *anorak_model.AgentSave, err error) {
	r := e.WorkspaceReport
	save = &anorak_model.AgentSave{
		Operation: newAgentID(), SubjectKey: key, RepoID: r.Repo, HostID: host.ID, UserID: r.Person,
		OSUser: r.OSUser, OSUID: r.OSUID, Kind: r.Kind, Task: r.Task, Gen: r.Gen, Quarantine: e.Quarantine, Attempt: attempt,
		Reason: reason, Tasks: slices.Compact(slices.Sorted(slices.Values(tasks))), State: anorak_model.SavePending,
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		// the fence first, so a repo deletion either waits for this save and cancels it, or is seen here
		if ok, err := anorak_model.FenceAgentSave(ctx, host.ID, r.Repo, r.Person); err != nil || !ok {
			if err == nil {
				err = errSaveNoEvidence
				if evidence, has, _ := anorak_model.GetAgentHostWorkspace(ctx, host.ID, r.Repo, r.Person); has && evidence.RepoDeleted {
					err = errSaveRepoDeleted
				}
			}
			return err
		}
		cur, has, err := anorak_model.GetAgentSaveBySubject(ctx, key)
		if err != nil {
			return err
		}
		if has && answers(cur, reason, attempt) { // made meanwhile, under the same fence
			current, save = cur, cur
			return nil
		}
		if has {
			current = cur
		}
		repo, err := repo_model.GetRepositoryByID(ctx, r.Repo)
		if repo_model.IsErrRepoNotExist(err) {
			return errSaveRepoDeleted
		}
		if err != nil {
			return err
		}
		if r.Person == 0 && !IsPersonHost(host) && !hostLevelFits(host, repo) {
			return errSaveNoEvidence // a save of no one's only while the repo is within the host's scope
		}
		// a retiring host's record already accounted for as gone gets no save, as a late heartbeat may ask
		if resolved, err := anorak_model.AgentHostRetirementResolved(ctx, host.ID, retirementSubjectKey(e.Identity())); err != nil || resolved {
			return cmpErr(err, errSaveNoEvidence)
		}
		if supersede != nil { // only the workspace's own save as it stands under the fence, never another subject's
			again, has, err := anorak_model.GetAgentSaveBySubject(ctx, anorak_model.AgentSaveSubjectKey(host.ID, r))
			if err != nil {
				return err
			}
			replaced = nil
			if has && again.ID == supersede.ID {
				replaced = again
			}
		}
		for _, old := range []*anorak_model.AgentSave{current, replaced} {
			if old != nil && old.HostID == host.ID {
				if err := anorak_model.SupersedeAgentSave(ctx, old); err != nil {
					return err
				}
			}
		}
		save.OwnerID = repo.OwnerID
		return db.Insert(ctx, save)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return current, replaced, save, nil
}

// answers reports whether a subject's current save stands for a save asked for with that reason and attempt: any save
// for one not cleared, only a clear's of at least the attempt for a clear, as the folder changed since any other.
func answers(current *anorak_model.AgentSave, reason agent.SaveReason, attempt int64) bool {
	return reason != agent.SaveCleared || current.Reason == agent.SaveCleared && attempt <= current.Attempt
}

// taskRefsFrozen reports whether every task a save's refs/anorak/saved/task-<n>/ refs name is one of its frozen tasks.
func taskRefsFrozen(refs []agent.SavedRef, tasks []int64) bool {
	for _, r := range refs {
		rest, ok := strings.CutPrefix(r.Name, "refs/anorak/saved/task-")
		if !ok {
			continue
		}
		n, _, _ := strings.Cut(rest, "/")
		task, err := strconv.ParseInt(n, 10, 64)
		if _, found := slices.BinarySearch(tasks, task); err != nil || !found {
			return false
		}
	}
	return true
}

// clearedSaveFits checks, in a save's transaction, what a save of no one's stands on beyond its fence: its repo still
// within the host's scope.
func clearedSaveFits(ctx context.Context, host *anorak_model.AgentRunner, save *anorak_model.AgentSave) (bool, error) {
	if save.UserID != 0 || IsPersonHost(host) {
		return true, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, save.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return false, nil
	}
	return err == nil && hostLevelFits(host, repo), err
}

// checkSaveTasks checks a host's task list for a save: within the save's bounds, task numbers only, and for a save of
// no one's at least one, each an index the repo has given out.
func checkSaveTasks(ctx context.Context, save *anorak_model.AgentSave, tasks []int64) error {
	_, maxTasks := agent.SaveBounds(save.Reason)
	if len(tasks) > maxTasks || slices.ContainsFunc(tasks, func(t int64) bool { return t <= 0 }) {
		return invalidSave("a save names at most %d tasks, each a task number", maxTasks)
	}
	if save.UserID != 0 {
		return nil
	}
	top, err := anorak_model.AgentTaskMaxIndex(ctx, save.RepoID)
	if err != nil {
		return err
	}
	if len(tasks) == 0 || tasks[len(tasks)-1] > top {
		return invalidSave("a save of no one's names at least one of the repository's tasks, and only those")
	}
	return nil
}

func agentSaveTokenMAC(host *anorak_model.AgentRunner, operation string, expires int64) []byte {
	key := sha256.Sum256([]byte("anorak-agents-save-token\x00" + setting.SecretKey))
	mac := hmac.New(sha256.New, key[:])
	_, _ = fmt.Fprintf(mac, "%d\x00%s\x00%s\x00%d", host.ID, host.TokenHash, operation, expires)
	return mac.Sum(nil)
}

// AgentSaveToken is the token a host uploads one save with. It is bound to the host's credentials and the operation,
// and expires after agentSaveTokenTTL; every heartbeat that asks for the save brings a new one.
func AgentSaveToken(host *anorak_model.AgentRunner, operation string, now time.Time) string {
	expires := now.Add(agentSaveTokenTTL).Unix()
	return "anorak-save-" + strconv.FormatInt(expires, 10) + "-" + hex.EncodeToString(agentSaveTokenMAC(host, operation, expires))
}

func checkAgentSaveToken(host *anorak_model.AgentRunner, operation, token string, now time.Time) bool {
	rest, ok := strings.CutPrefix(token, "anorak-save-")
	exp, mac, ok2 := strings.Cut(rest, "-")
	expires, err := strconv.ParseInt(exp, 10, 64)
	want, err2 := hex.DecodeString(mac)
	return ok && ok2 && err == nil && err2 == nil && now.Unix() < expires && hmac.Equal(want, agentSaveTokenMAC(host, operation, expires))
}

// AgentSaveUpload is one upload of a save. Parts reads the body's manifest and returns the bundle after it, and is
// called only once the request's credentials and headers are accepted.
type AgentSaveUpload struct {
	Token    string
	Checksum string // the bundle's SHA-256, lowercase hex
	Size     int64
	Parts    func() (manifest []byte, bundle io.Reader, err error)
}

func invalidSave(format string, args ...any) *AgentError {
	return agentErr(http.StatusUnprocessableEntity, "invalid", format, args...)
}

func parseSaveManifest(b []byte, save *anorak_model.AgentSave) (*agent.SaveManifest, error) {
	if len(b) > agent.MaxSaveManifestBytes && save.Reason != agent.SaveCleared {
		return nil, invalidSave("a manifest is at most %d bytes", agent.MaxSaveManifestBytes)
	}
	var m agent.SaveManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, invalidSave("the manifest isn't JSON")
	}
	if err := m.ValidateFor(save.Kind, save.Reason); err != nil {
		return nil, invalidSave("%v", err)
	}
	return &m, nil
}

func sameManifest(a, b *agent.SaveManifest) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

func agentSaveReceipt(save *anorak_model.AgentSave) *agent.SaveReceipt {
	return &agent.SaveReceipt{Operation: save.Operation, SavedID: save.ID, Checksum: save.Checksum}
}

// canonicalTasks is a task list sorted, without repeats, as a save keeps it.
func canonicalTasks(tasks []int64) []int64 {
	return slices.Compact(slices.Sorted(slices.Values(tasks)))
}

// saveForHost checks a save call's token and finds the save, which must be the host's.
func saveForHost(ctx context.Context, host *anorak_model.AgentRunner, operation, token string) (*anorak_model.AgentSave, error) {
	if !checkAgentSaveToken(host, operation, token, time.Now()) {
		return nil, errSaveToken
	}
	save, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	if err != nil {
		return nil, err
	}
	if !has || save.HostID != host.ID {
		return nil, errSaveNotFound
	}
	return save, nil
}

// FreezeAgentSaveTasks records the tasks a host's save names, which the host sends once it stops using what it saves
// and before it exports it. The first list freezes them: the same list again is answered the same, any other is
// refused, and the manifest of the upload must name exactly them.
func FreezeAgentSaveTasks(ctx context.Context, host *anorak_model.AgentRunner, operation, token string, tasks []int64) error {
	tasks = canonicalTasks(tasks)
	if len(tasks) > agent.MaxClearedSaveTasks || slices.ContainsFunc(tasks, func(t int64) bool { return t <= 0 }) {
		return invalidSave("a save names at most %d tasks, each a task number", agent.MaxClearedSaveTasks)
	}
	save, err := saveForHost(ctx, host, operation, token)
	if err != nil {
		return err
	}
	if err := checkSaveTasks(ctx, save, tasks); err != nil {
		return err
	}
	answer := func(save *anorak_model.AgentSave) error {
		switch {
		case save.State == anorak_model.SaveCancelled:
			return errSaveCancelled
		case save.State == anorak_model.SaveSuperseded:
			return errSaveSuperseded
		case save.TasksFrozen && slices.Equal(save.Tasks, tasks):
			return nil
		}
		return errSaveConflict
	}
	if save.TasksFrozen || save.State != anorak_model.SavePending {
		return answer(save)
	}
	frozen, err := db.WithTx2(ctx, func(ctx context.Context) (bool, error) {
		if ok, err := anorak_model.FenceAgentSave(ctx, save.HostID, save.RepoID, save.UserID); err != nil || !ok {
			return false, err
		}
		if ok, err := clearedSaveFits(ctx, host, save); err != nil || !ok {
			return false, err
		}
		return anorak_model.FreezeAgentSaveTasks(ctx, save, tasks)
	})
	if err != nil {
		return err
	}
	if frozen { // the tasks it no longer names lose it too
		publishStateHint(save.RepoID, slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(save.Tasks), tasks...))))...)
		return nil
	}
	now, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	if err != nil {
		return err
	}
	if !has || now.State == anorak_model.SavePending && !now.TasksFrozen {
		return errSaveCancelled // the fence refused: its repo was deleted or its host removed
	}
	return answer(now)
}

// EmptyAgentSave resolves a host's save as having nothing to save, once its tasks are frozen. Asking again is answered
// the same; a save completed with a bundle, or cancelled, is refused.
func EmptyAgentSave(ctx context.Context, host *anorak_model.AgentRunner, operation, token string) (*agent.SaveReceipt, error) {
	save, err := saveForHost(ctx, host, operation, token)
	if err != nil {
		return nil, err
	}
	answer := func(save *anorak_model.AgentSave) (*agent.SaveReceipt, error) {
		switch save.State {
		case anorak_model.SaveEmpty:
			return &agent.SaveReceipt{Operation: save.Operation, Empty: true}, nil
		case anorak_model.SaveComplete:
			return nil, errSaveConflict
		}
		return nil, errSaveCancelled
	}
	if save.State != anorak_model.SavePending {
		return answer(save)
	}
	if !save.TasksFrozen {
		return nil, errSaveTasksFirst
	}
	emptied, err := db.WithTx2(ctx, func(ctx context.Context) (bool, error) {
		if ok, err := anorak_model.FenceAgentSave(ctx, save.HostID, save.RepoID, save.UserID); err != nil || !ok {
			return false, err
		}
		if ok, err := clearedSaveFits(ctx, host, save); err != nil || !ok {
			return false, err
		}
		return anorak_model.EmptyAgentSave(ctx, save)
	})
	if err != nil {
		return nil, err
	}
	if emptied {
		publishSaveHints(save)
		return &agent.SaveReceipt{Operation: save.Operation, Empty: true}, nil
	}
	now, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	if err != nil || !has {
		return nil, cmp.Or[error](err, errSaveCancelled)
	}
	return answer(now) // still pending means the fence refused, which answers cancelled
}

// beforeSaveComplete lets a test act between storing a bundle and completing its save.
var beforeSaveComplete func()

// UploadAgentSave stores a host's bundle for one of its saves and completes the save. It checks the bundle's size and
// checksum, and that its refs are exactly the manifest's, before the save is complete. A complete save is immutable:
// the same bundle and manifest again get the stored receipt, anything else is refused.
func UploadAgentSave(ctx context.Context, host *anorak_model.AgentRunner, operation string, up AgentSaveUpload) (*agent.SaveReceipt, error) {
	receipt, err := uploadAgentSave(ctx, host, operation, up)
	if err == nil { // the receipt stands whatever this does; reconciliation writes what it misses
		if save, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation); err != nil || !has {
			log.Error("%s agents note saved work %s: %v", logPrefix, operation, err)
		} else if err := notifyAgentSave(ctx, save); err != nil {
			log.Error("%s agents note saved work %d: %v", logPrefix, save.ID, err)
		}
	}
	return receipt, err
}

func uploadAgentSave(ctx context.Context, host *anorak_model.AgentRunner, operation string, up AgentSaveUpload) (*agent.SaveReceipt, error) {
	if !checkAgentSaveToken(host, operation, up.Token, time.Now()) {
		return nil, errSaveToken
	}
	save, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	if err != nil {
		return nil, err
	}
	if !has || save.HostID != host.ID {
		return nil, errSaveNotFound
	}
	switch {
	case save.State == anorak_model.SaveCancelled:
		return nil, errSaveCancelled
	case save.State == anorak_model.SaveSuperseded:
		return nil, errSaveSuperseded
	case save.State == anorak_model.SaveEmpty:
		return nil, errSaveConflict // resolved with nothing to save
	case save.State == anorak_model.SavePending && !save.TasksFrozen:
		return nil, errSaveTasksFirst
	}
	if len(up.Checksum) != 64 || strings.ContainsFunc(up.Checksum, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') }) || up.Size <= 0 {
		return nil, invalidSave("the bundle's checksum is its lowercase SHA-256 and its size is positive")
	}
	if save.State == anorak_model.SavePending {
		if up.Size > setting.AnorakAgents.SavedWorkMaxSize {
			return nil, errSaveOversized()
		}
		select {
		case agentSaveVerifySlots <- struct{}{}:
			defer func() { <-agentSaveVerifySlots }()
		default:
			return nil, errSaveBusy
		}
	}
	rawManifest, bundle, err := up.Parts()
	if err != nil {
		return nil, invalidSave("%v", err)
	}
	manifest, err := parseSaveManifest(rawManifest, save)
	if err != nil {
		return nil, err
	}
	if save.State == anorak_model.SaveComplete {
		if save.Checksum == up.Checksum && sameManifest(save.Manifest, manifest) {
			return agentSaveReceipt(save), nil
		}
		return nil, errSaveConflict
	}
	if !slices.Equal(canonicalTasks(manifest.Tasks), save.Tasks) {
		return nil, errSaveConflict // the manifest must name exactly the tasks the host froze
	}
	if save.UserID == 0 && !taskRefsFrozen(manifest.Refs, save.Tasks) {
		return nil, invalidSave("a ref names a task the save's frozen tasks don't") // no one's: tasks of the repo only
	}

	// each upload writes its own object, so one that fails never deletes another's
	path := save.StoragePrefix() + up.Checksum + "-" + hex.EncodeToString(util.CryptoRandomBytes(8)) + ".bundle"
	if err := storeAgentSaveBundle(ctx, save, path, up, manifest, bundle); err != nil {
		return nil, err
	}
	save.Checksum, save.Size, save.Manifest, save.StoragePath = up.Checksum, up.Size, manifest, path
	if beforeSaveComplete != nil {
		beforeSaveComplete()
	}
	var reclaimed bool
	done, err := db.WithTx2(ctx, func(ctx context.Context) (bool, error) {
		if claimed, err := anorak_model.ClaimAgentSaveUpload(ctx, path, 0); err != nil || !claimed {
			reclaimed = err == nil
			return false, err
		}
		if ok, err := anorak_model.FenceAgentSave(ctx, save.HostID, save.RepoID, save.UserID); err != nil || !ok {
			return false, err
		}
		if ok, err := clearedSaveFits(ctx, host, save); err != nil || !ok {
			return false, err
		}
		return anorak_model.CompleteAgentSave(ctx, save)
	})
	if reclaimed {
		return nil, errSaveReclaimed // the sweep owns the object now
	}
	if err != nil || done {
		if err != nil {
			return nil, err // the update may have committed, so the object stays
		}
		return agentSaveReceipt(save), nil
	}
	// another upload completed it first, or its repo was deleted; this upload's claim is spent, so its object is its own
	removeAgentSaveObject(path)
	now, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	if err != nil {
		return nil, err
	}
	switch {
	case has && now.State == anorak_model.SaveEmpty:
		return nil, errSaveConflict
	case !has || now.State != anorak_model.SaveComplete: // cancelled, or still pending because the fence refused
		return nil, errSaveCancelled
	case now.Checksum == up.Checksum && sameManifest(now.Manifest, manifest):
		return agentSaveReceipt(now), nil
	}
	return nil, errSaveConflict
}

// storeAgentSaveBundle stages the bundle in a temporary file, keeps it only if it is self-contained, lists exactly the
// manifest's refs, has the size and checksum the host declared, and git can fetch every object it advertises, and then
// stores it at path, durably, before its save may be completed.
func storeAgentSaveBundle(ctx context.Context, save *anorak_model.AgentSave, path string, up AgentSaveUpload, manifest *agent.SaveManifest, bundle io.Reader) error {
	dir, cleanup, err := setting.AppDataTempDir("anorak-saved-work").MkdirTempRandom("upload")
	if err != nil {
		return err
	}
	defer cleanup()
	staged := filepath.Join(dir, "bundle")
	f, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	var readErr error
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(readerFunc(func(p []byte) (int, error) {
		k, err := bundle.Read(p)
		if err != nil && err != io.EOF {
			readErr = err
		}
		return k, err
	}), up.Size+1))
	switch {
	case readErr != nil:
		return invalidSave("the upload broke off: %v", readErr)
	case err != nil:
		return err
	case n > setting.AnorakAgents.SavedWorkMaxSize:
		return errSaveOversized()
	case n != up.Size || hex.EncodeToString(hash.Sum(nil)) != up.Checksum:
		return invalidSave("the bundle doesn't match its declared size and checksum")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	refs, objectFormat, headerLen, err := agent.ReadBundleHeader(f)
	if err != nil {
		return invalidSave("%v", err)
	}
	if !agent.SameRefs(refs, manifest.Refs) {
		return invalidSave("the bundle's refs aren't the manifest's")
	}
	if _, err := f.Seek(headerLen, io.SeekStart); err != nil {
		return err
	}
	checkCtx, cancel := context.WithTimeout(ctx, agentSaveVerifyTimeout) // the whole check, the pack walk included
	defer cancel()
	if err := agent.CheckPackSizes(checkCtx, f, map[string]int{"sha1": 20, "sha256": 32}[objectFormat], setting.AnorakAgents.SavedWorkMaxObjectSize); err != nil {
		if checkCtx.Err() != nil {
			return errSaveCheckTimeout
		}
		if errors.Is(err, agent.ErrPackObjectTooLarge) {
			return agentErr(http.StatusRequestEntityTooLarge, "oversized", "%v; SAVED_WORK_MAX_OBJECT_SIZE allows larger ones", err)
		}
		return invalidSave("%v", err)
	}
	if err := verifyAgentSaveBundle(checkCtx, dir, staged, objectFormat); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := db.Insert(ctx, &anorak_model.AgentSaveUpload{SaveID: save.ID, Path: path}); err != nil {
		return err
	}
	_, err = storage.AnorakSavedWork.Save(path, f, n)
	if err == nil {
		err = storage.Sync(storage.AnorakSavedWork, path)
	}
	if err != nil {
		if claimed, _ := anorak_model.ClaimAgentSaveUpload(ctx, path, 0); claimed {
			removeAgentSaveObject(path)
		} // otherwise the sweep reclaimed it, and deletes it
		return err
	}
	return nil
}

// verifyAgentSaveBundle fetches a staged bundle into a throwaway repository, which checks every object of its pack and
// that its refs' history is complete, and then runs fsck, which also refuses tree entries no working tree can hold.
// Nothing reaches the repo the work came from. Large objects are streamed, not held in memory.
func verifyAgentSaveBundle(ctx context.Context, dir, staged, objectFormat string) error {
	repo := filepath.Join(dir, "verify.git")
	if err := gitcmd.NewCommand("init", "--bare", "--quiet", "--template=").AddOptionValues("--object-format", objectFormat).AddDynamicArguments(repo).Run(ctx); err != nil {
		return err
	}
	run := func(cmd *gitcmd.Command) error {
		for _, kv := range [][2]string{
			{"core.bigFileThreshold", "16m"},
			{"core.deltaBaseCacheLimit", "16m"},
			{"pack.threads", "1"},
			{"gc.auto", "0"},
			{"maintenance.auto", "false"},
			{"core.hooksPath", os.DevNull},
			{"protocol.allow", "never"},
			{"protocol.file.allow", "always"},
			{"fetch.unpackLimit", "1"}, // keep the pack as it came, never loose objects expanded on disk
		} {
			cmd.AddConfig(kv[0], kv[1])
		}
		_, stderr, err := cmd.WithDir(repo).RunStdString(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return errSaveCheckTimeout
			}
			return invalidSave("git refuses the bundle: %s", strings.TrimSpace(stderr))
		}
		return nil
	}
	if err := run(gitcmd.NewCommand("fetch", "--quiet", "--no-tags", "--no-write-fetch-head").AddDynamicArguments(staged, "+refs/*:refs/*")); err != nil {
		return err
	}
	fsck := gitcmd.NewCommand("fsck", "--no-dangling", "--no-reflogs", "--no-progress")
	for _, id := range []string{"hasDot", "hasDotdot", "hasDotgit", "fullPathname", "emptyName"} {
		fsck.AddConfig("fsck."+id, "error")
	}
	return run(fsck)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func removeAgentSaveObject(path string) {
	if err := storage.AnorakSavedWork.Delete(path); err != nil {
		log.Warn("anorak: delete saved bundle %s: %v", path, err)
	}
}

// CanSeeAgentSave is the one check for listing, downloading and fetching saved work: the person who wrote it while
// they can read the repo's code, and the repo's admins (site admins, organization owners and admin teams, and
// collaborators with admin access).
func CanSeeAgentSave(ctx context.Context, doer *user_model.User, perm access_model.Permission, save *anorak_model.AgentSave) bool {
	if doer == nil || save.State != anorak_model.SaveComplete {
		return false
	}
	return (doer.IsAdmin || perm.IsAdmin() || doer.ID == save.UserID && perm.CanRead(unit_model.TypeCode)) && AgentsOn(ctx)
}

// maxAgentSavePage bounds a page of saved work.
const maxAgentSavePage = 50

// ListAgentSaves lists a page of the repo's complete saves the doer may see, newest first, those older than before
// when it isn't 0, at most limit; next is the before for the page after, 0 at the end.
func ListAgentSaves(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, before int64, limit int) (saves []*anorak_model.AgentSave, next int64, err error) {
	if doer == nil {
		return nil, 0, nil
	}
	return listAgentSaves(ctx, repo.ID, doer.ID, doer.IsAdmin || perm.IsAdmin(), perm.CanRead(unit_model.TypeCode), before, limit)
}

// listAgentSaves is ListAgentSaves for a viewer's ID and what they may see.
func listAgentSaves(ctx context.Context, repoID, viewerID int64, admin, readsCode bool, before int64, limit int) (saves []*anorak_model.AgentSave, next int64, err error) {
	cond, ok := anorak_model.VisibleAgentSavesCond(ctx, repoID, viewerID, admin, readsCode)
	if !ok {
		return nil, 0, nil
	}
	if before > 0 {
		cond = builder.And(cond, builder.Lt{"id": before})
	}
	if limit <= 0 || limit > maxAgentSavePage {
		limit = maxAgentSavePage
	}
	if err := db.GetEngine(ctx).Where(cond).OrderBy("id DESC").Limit(limit + 1).Find(&saves); err != nil {
		return nil, 0, err
	}
	if len(saves) > limit {
		saves, next = saves[:limit], saves[limit-1].ID
	}
	return saves, next, nil
}

// GetVisibleAgentSave is one of the repo's saves the doer may see; any other, of another repo too, is not found.
func GetVisibleAgentSave(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, id int64) (*anorak_model.AgentSave, error) {
	save, has, err := db.GetByID[anorak_model.AgentSave](ctx, id)
	if err != nil {
		return nil, err
	}
	if !has || save.RepoID != repo.ID || !CanSeeAgentSave(ctx, doer, perm, save) {
		return nil, errSaveNotFound
	}
	return save, nil
}

// OpenAgentSaveBundle opens a complete save's bundle from its storage, to stream it.
func OpenAgentSaveBundle(save *anorak_model.AgentSave) (storage.Object, error) {
	return storage.AnorakSavedWork.Open(save.StoragePath)
}

// sweepAgentSaves cancels the saves of repos that are gone; reclaims the objects of uploads that held their claim too
// long or whose save is cancelled or gone; deletes cancelled saves' bundles and then their rows; and deletes any other
// stored bundle that neither a claim nor a complete save holds: one left by a failed delete or a write that landed
// late. Failures are retried on the next run.
func sweepAgentSaves(ctx context.Context) error {
	if err := anorak_model.CancelOrphanedAgentSaves(ctx); err != nil {
		return err
	}
	before := timeutil.TimeStamp(time.Now().Add(-agentSaveClaimAge).Unix())
	for {
		claims, err := anorak_model.FindStaleAgentSaveUploads(ctx, before, 100)
		if err != nil || len(claims) == 0 {
			if err != nil {
				return err
			}
			break
		}
		for _, c := range claims {
			n, err := db.GetEngine(ctx).ID(c.ID).Delete(new(anorak_model.AgentSaveUpload))
			if err != nil {
				return err
			}
			if n == 1 {
				removeAgentSaveObject(c.Path)
			}
		}
	}
	for after := int64(0); ; {
		saves, err := anorak_model.FindCancelledAgentSaves(ctx, after, 100)
		if err != nil {
			return err
		}
		if len(saves) == 0 {
			break
		}
		for _, save := range saves {
			after = save.ID
			if !deleteUnheldAgentSaveObjects(ctx, save.StoragePrefix(), nil) {
				continue
			}
			if claimed, err := db.Exist[anorak_model.AgentSaveUpload](ctx, builder.Eq{"save_id": save.ID}); err != nil || claimed {
				if err != nil {
					return err
				}
				continue // an upload began after the reclaim above; the next run reclaims it
			}
			if _, err := db.GetEngine(ctx).ID(save.ID).Where("state = ?", anorak_model.SaveCancelled).Delete(new(anorak_model.AgentSave)); err != nil {
				return err
			}
		}
	}
	complete, err := anorak_model.CompleteAgentSavePaths(ctx)
	if err != nil {
		return err
	}
	deleteUnheldAgentSaveObjects(ctx, "", complete)
	return nil
}

// deleteUnheldAgentSaveObjects deletes the stored bundles under prefix that no upload's claim and no complete save
// holds, and reports whether every one it looked at was kept or went. Only saved bundles' paths are looked at, never the
// storage's own files, such as local storage's temporary ones. Known lists objects complete saves named before
// the walk, which needs no further look. The claim is looked at before the save: an upload deletes its claim in the
// transaction that completes its save, so a missing claim and then a save that doesn't name the object mean nothing
// can hold it any more.
func deleteUnheldAgentSaveObjects(ctx context.Context, prefix string, known map[string]bool) bool {
	var paths []string
	if err := storage.AnorakSavedWork.IterateObjects(prefix, func(path string, _ storage.Object) error {
		if operation, name, _ := strings.Cut(path, "/"); !known[path] && uuid.Validate(operation) == nil && strings.HasSuffix(name, ".bundle") && !strings.Contains(name, "/") {
			paths = append(paths, path)
		}
		return nil
	}); err != nil {
		log.Warn("anorak: list saved bundles under %q: %v", prefix, err)
		return false
	}
	ok := true
	for _, path := range paths {
		held, err := agentSaveObjectHeld(ctx, path)
		if err != nil {
			log.Warn("anorak: look up the saved bundle %s: %v", path, err)
			ok = false
			continue
		}
		if held {
			continue
		}
		if err := storage.AnorakSavedWork.Delete(path); err != nil {
			log.Warn("anorak: delete the saved bundle %s: %v", path, err)
			ok = false
		}
	}
	return ok
}

func agentSaveObjectHeld(ctx context.Context, path string) (bool, error) {
	if claimed, err := anorak_model.AgentSaveUploadExists(ctx, path); err != nil || claimed {
		return claimed, err
	}
	operation, _, _ := strings.Cut(path, "/")
	save, has, err := anorak_model.GetAgentSaveByOperation(ctx, operation)
	return has && save.State == anorak_model.SaveComplete && save.StoragePath == path, err
}
