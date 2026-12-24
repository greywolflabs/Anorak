// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// RecordState is where a workspace stands in the host's record.
type RecordState string

const (
	// StateCreating is a folder being made: nothing of the person's is in it yet, so it can be made again.
	StateCreating RecordState = "creating"
	StateReady    RecordState = "ready"
	// StateChanging is a clean folder being moved to Target from Start, which is finished only from a state the
	// change can leave.
	StateChanging RecordState = "changing"
	// StateRecoveryRequired is a folder the host can't safely recover: it is left as it is until the host's admin
	// checks it.
	StateRecoveryRequired RecordState = "recovery_required"
	// StateRemoving is a folder being removed for Reason; a restart finishes it.
	StateRemoving RecordState = "removing"
	// StateRefused is a mirror record kept only to report why prepare refused to make the mirror; no folder of the
	// person's is behind it, so it is no evidence of whose the OS user's folders are.
	StateRefused RecordState = "refused"
)

// UnattributedPerson and UnattributedUID key the record of a mirror whose records don't agree on whose it is.
const (
	UnattributedPerson = 0
	UnattributedUID    = -1
)

// Key names one of a person's workspaces. The OS user is part of it, so remapping a person to another OS user starts
// new records and leaves the old ones as they are.
type Key struct {
	Person int64               `json:"person"`
	OSUser string              `json:"os_user"`
	UID    int                 `json:"uid"`
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task,omitempty"` // 0 for a project folder
}

// Position is a folder's HEAD: a commit, on a branch or detached.
type Position struct {
	Commit string `json:"commit"`
	Branch string `json:"branch,omitempty"`
}

// Record is the host's record of one workspace. The runner keeps it, outside every sandbox, so nothing an agent
// writes changes it.
type Record struct {
	Key
	Gen      int64       `json:"gen"` // rises each time a folder is made at the key's path, never reused
	State    RecordState `json:"state"`
	Start    *Position   `json:"start,omitempty"`  // changing: where it began
	Target   *Position   `json:"target,omitempty"` // creating and changing: where it goes
	LastBase string      `json:"last_base,omitempty"`
	// Rewound is the tip of commits the server's branch dropped that the folder still holds.
	Rewound string `json:"rewound,omitempty"`
	// KeptAdded are its added repos' folders made again, and where their earlier copies' work was kept, told every turn.
	KeptAdded []runner.KeptWork `json:"kept_added,omitempty"`
	LastTask  int64             `json:"last_task,omitempty"` // a project folder's task that held it last; 0 when a terminal made it
	Attempt   string            `json:"attempt,omitempty"`
	LeaseGen  int64             `json:"lease_gen,omitempty"`
	Turn      string            `json:"turn,omitempty"`
	// Execs are the executions started in the folder, recorded before each starts, whose programs may still run
	// until the launcher confirms them gone: the workspace's hold.
	Execs []string `json:"execs,omitempty"`
	// Reason is why a removing folder goes; NoSave is set for one nothing of the person's reached.
	Reason agent.RemovalReason `json:"reason,omitempty"`
	NoSave bool                `json:"no_save,omitempty"`
	// Tasks are the tasks whose attempts used the folder, added before each runs; a save names them.
	Tasks   []int64        `json:"tasks,omitempty"`
	Blocker *agent.Blocker `json:"blocker,omitempty"`
	// Save is the server's save of this generation, once bound: the folder takes no new turn from then on.
	Save *SaveBinding `json:"save,omitempty"`
	// Removal is the server's word to remove it, kept before anything is removed.
	Removal *Removal `json:"removal,omitempty"`
	// Terminal is the folder's terminal window, while its launcher may run. Unlike Execs, it holds no turn back.
	Terminal *TerminalWindow `json:"terminal,omitempty"`
	Clear    *ClearState     `json:"clear,omitempty"`
	// App is the folder's app run, from before its launcher starts. Like Terminal, it holds no turn back.
	App *AppRun `json:"app,omitempty"`
	// AppsBefore are the ended runs App replaced, newest first: each until the server confirmed it, and the newest
	// always, with their output.
	AppsBefore []*AppRun `json:"apps_before,omitempty"`
	// Session is the engine's session the folder's last turn ended, for its next turn to continue; every turn that
	// prepares the folder takes it first.
	Session *runner.KeptSession `json:"session,omitzero"`
}

// appRuns are the record's app runs, its current one first.
func (r *Record) appRuns() []*AppRun {
	if r.App == nil {
		return r.AppsBefore
	}
	return append([]*AppRun{r.App}, r.AppsBefore...)
}

// ClearState is the host's admin's clear of a blocked entry (agent-runner clear), kept on its record once the runner
// takes the request, so it outlasts a restart: the entry is saved to the server and goes on that save's receipt.
type ClearState struct {
	Request string `json:"request,omitempty"` // the request being carried out; empty once it ended
	// Attempt rises each time the clear needs a new save on the server, never falling, so a late answer for an earlier
	// one is told apart.
	Attempt int64 `json:"attempt"`
	// Dropped are the operations of the saves a later attempt replaced, which never bind again.
	Dropped []string `json:"dropped,omitempty"`
}

// clearing reports whether a record carries a clear the runner is carrying out.
func clearing(c *ClearState) bool { return c != nil && c.Request != "" }

// Removal is the server's word to remove a workspace, mirror or quarantined folder: for its deleted repo, or for a
// save the server confirmed, with the receipt it holds. It is kept on the record before anything goes, so a restart
// finishes it, and outlasts a downgrade: the server said so already.
type Removal struct {
	Reason      agent.RemovalReason `json:"reason"`
	Operation   string              `json:"operation,omitempty"`
	Disposition *agent.SaveReceipt  `json:"disposition,omitempty"`
}

func (r *Removal) equal(o *Removal) bool {
	return r.Reason == o.Reason && r.Operation == o.Operation && (r.Disposition == nil) == (o.Disposition == nil) &&
		(r.Disposition == nil || *r.Disposition == *o.Disposition)
}

// SavePhase is where a bound save stands, kept on the record apart from its state.
type SavePhase = agent.SavePhase

const (
	SavePhaseDraining       = agent.SavePhaseDraining
	SavePhaseArtifactReady  = agent.SavePhaseArtifactReady
	SavePhaseEmptyPending   = agent.SavePhaseEmptyPending
	SavePhaseReceiptDurable = agent.SavePhaseReceiptDurable
	SavePhaseEmptyDurable   = agent.SavePhaseEmptyDurable
)

// SaveBinding is a save the server asked for, bound to one generation of a workspace or mirror. Its operation never
// changes; the save's token stays with the runner.
type SaveBinding struct {
	Operation string           `json:"operation"`
	Reason    agent.SaveReason `json:"reason"`
	Phase     SavePhase        `json:"phase"`
	// Tasks are frozen once the folder is drained, sent to the server before the export, and named by the manifest.
	Tasks       []int64 `json:"tasks,omitempty"`
	TasksFrozen bool    `json:"tasks_frozen,omitempty"`
	TasksSent   bool    `json:"tasks_sent,omitempty"`
	// Artifact is the published bundle, once artifact_ready.
	Artifact *SaveArtifact `json:"artifact,omitempty"`
	// Receipt is the server's, once receipt_durable or empty_durable.
	Receipt *agent.SaveReceipt `json:"receipt,omitempty"`
	// Rechecked is a clear's save whose folder was found quiet after its export was published: only then is it uploaded.
	Rechecked bool `json:"rechecked,omitempty"`
	// Quarantine is the quarantined folder a cleared save was bound to as itself, never one it carried from the
	// workspace it was: only such a save's receipt removes a quarantined folder.
	Quarantine string `json:"quarantine,omitempty"`
}

// SaveArtifact is a bundle published in the spool, with what the upload sends alongside it.
type SaveArtifact struct {
	File     string              `json:"file"` // relative to the spool
	Size     int64               `json:"size"`
	Checksum string              `json:"checksum"` // SHA-256, lowercase hex
	Manifest *agent.SaveManifest `json:"manifest"`
}

// MirrorKey names a person's mirror of a repo, which their workspaces there are made from. Like a workspace's key, it
// includes the OS user and its UID.
type MirrorKey struct {
	Person int64  `json:"person"`
	OSUser string `json:"os_user"`
	UID    int    `json:"uid"`
	Repo   int64  `json:"repo"`
}

// Mirror is the key of the mirror a workspace is made from.
func (k Key) Mirror() MirrorKey {
	return MirrorKey{Person: k.Person, OSUser: k.OSUser, UID: k.UID, Repo: k.Repo}
}

// MirrorRecord is the host's record of a person's mirror of a repo. Its tasks stay after the workspaces that used it
// go, so a save of the mirror names every task the host knows used it.
type MirrorRecord struct {
	MirrorKey
	Gen     int64          `json:"gen"` // from the workspace generations, allocated when the record is made
	State   RecordState    `json:"state"`
	Tasks   []int64        `json:"tasks,omitempty"`
	Blocker *agent.Blocker `json:"blocker,omitempty"`
	Save    *SaveBinding   `json:"save,omitempty"`
	Removal *Removal       `json:"removal,omitempty"`
	Clear   *ClearState    `json:"clear,omitempty"`
}

// addTask adds a task to a sorted list of tasks, once.
func addTask(tasks []int64, task int64) []int64 {
	if i, found := slices.BinarySearch(tasks, task); !found && task > 0 {
		return slices.Insert(tasks, i, task)
	}
	return tasks
}

// Damaged is the record of a quarantined folder, kept until the host's admin removes it.
type Damaged struct {
	Key
	Gen  int64  `json:"gen"`
	Path string `json:"path"`
	Head string `json:"head,omitempty"` // the commit its HEAD named, kept under refs/anorak/saved
	// Save is the binding of the workspace this folder was when it was quarantined, kept so the save isn't lost, until
	// the host's admin clears the folder: then it is the save of the folder itself (Quarantine set), exported whole.
	Save *SaveBinding `json:"save,omitempty"`
	// Removal is the server's word for its deleted repo, or for its own cleared save.
	Removal *Removal `json:"removal,omitempty"`
	// Tasks are the workspace's when it was quarantined, which the folder's save names.
	Tasks   []int64        `json:"tasks,omitempty"`
	Blocker *agent.Blocker `json:"blocker,omitempty"` // its own save's, beside being quarantined
	Clear   *ClearState    `json:"clear,omitempty"`
}

// ownSave is a quarantined folder's save of itself, nil while it has none: a save it carried from the workspace it
// was is never driven, and goes when the folder's own binds.
func (d *Damaged) ownSave() *SaveBinding {
	if d.Save != nil && d.Save.Quarantine == filepath.Base(d.Path) {
		return d.Save
	}
	return nil
}

// records keeps the host's workspace records in a directory of the runner's. Every write is synced, with its
// directory, before the change it allows begins.
type records struct {
	dir string
	mu  sync.Mutex
	// gone keeps a tombstone of each record before it goes, once a retirement is journaled
	gone func(runner.Tombstone) error
	// drop is held to drop a record, and alone to attach the journal, so no record goes unseen while it attaches
	drop sync.RWMutex
}

// basisOf is why a record that goes may count as gone: its save's kept removal names the receipt, a deleted repo's
// needs no save, and anything else went with no save of it under way.
func basisOf(removal *Removal, reason agent.RemovalReason) (agent.RemovalBasis, *agent.SaveReceipt) {
	switch {
	case removal != nil && removal.Reason == agent.RemovalSaved:
		return agent.BasisSaved, removal.Disposition
	case removal != nil && removal.Reason == agent.RemovalRepoDeleted, reason == agent.RemovalRepoDeleted:
		return agent.BasisRepoDeleted, nil
	}
	return agent.BasisConfirmedAbsent, nil
}

func (r *records) tombstone(e runner.InventoryEntry, removal *Removal, reason agent.RemovalReason) error {
	r.mu.Lock()
	gone := r.gone
	r.mu.Unlock()
	if gone == nil {
		return nil
	}
	basis, d := basisOf(removal, reason)
	return gone(runner.Tombstone{Entry: e, Basis: basis, Disposition: d})
}

func (r *records) path(k Key) string {
	return filepath.Join(r.dir, fmt.Sprintf("%d-%s-%d-%d-%s-%d.json", k.Person, k.OSUser, k.UID, k.Repo, k.Kind, k.Task))
}

func (r *records) load(k Key) (*Record, bool, error) {
	b, err := os.ReadFile(r.path(k))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, false, fmt.Errorf("the record of a workspace is damaged: %w", err)
	}
	if rec.Key != k {
		return nil, false, fmt.Errorf("the record at %s is another workspace's", r.path(k))
	}
	return &rec, true, nil
}

// list is every workspace record, damaged ones aside.
func (r *records) list() ([]*Record, error) {
	entries, err := os.ReadDir(r.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []*Record
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "damaged-") || strings.HasPrefix(name, "mirror-") || isAddedRecord(name) || strings.HasPrefix(name, ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(r.dir, name))
		if err != nil {
			return nil, err
		}
		var rec Record
		if err := json.Unmarshal(b, &rec); err != nil || r.path(rec.Key) != filepath.Join(r.dir, name) {
			return nil, fmt.Errorf("the workspace record %s is damaged", name)
		}
		all = append(all, &rec)
	}
	return all, nil
}

func (r *records) mirrorPath(k MirrorKey) string {
	return filepath.Join(r.dir, fmt.Sprintf("mirror-%d-%s-%d-%d.json", k.Person, k.OSUser, k.UID, k.Repo))
}

func (r *records) loadMirror(k MirrorKey) (*MirrorRecord, bool, error) {
	b, err := os.ReadFile(r.mirrorPath(k))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var rec MirrorRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.MirrorKey != k {
		return nil, false, fmt.Errorf("the mirror record at %s is damaged", r.mirrorPath(k))
	}
	return &rec, true, nil
}

func (r *records) saveMirror(rec *MirrorRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return r.write(r.mirrorPath(rec.MirrorKey), b)
}

// listMirrors is every mirror record.
func (r *records) listMirrors() ([]*MirrorRecord, error) {
	matches, err := filepath.Glob(filepath.Join(r.dir, "mirror-*.json"))
	if err != nil {
		return nil, err
	}
	all := make([]*MirrorRecord, 0, len(matches))
	for _, path := range matches {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var rec MirrorRecord
		if err := json.Unmarshal(b, &rec); err != nil || r.mirrorPath(rec.MirrorKey) != path {
			return nil, fmt.Errorf("the mirror record %s is damaged", filepath.Base(path))
		}
		all = append(all, &rec)
	}
	return all, nil
}

// removeMirror forgets a mirror's record, after its tombstone; reason is a deleted repo's when its removal is.
func (r *records) removeMirror(k MirrorKey, reason agent.RemovalReason) error {
	r.drop.RLock()
	defer r.drop.RUnlock()
	if m, has, err := r.loadMirror(k); err != nil {
		return err
	} else if has {
		if err := r.tombstone(mirrorEntry(m), m.Removal, reason); err != nil {
			return err
		}
	}
	if err := os.Remove(r.mirrorPath(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(r.dir)
}

// loadDamaged reads the record of the quarantined folder of that name, and answers where it is kept.
func (r *records) loadDamaged(name string) (string, *Damaged, error) {
	if !quarantineName.MatchString(name) {
		return "", nil, fmt.Errorf("no quarantined folder %q", name)
	}
	path := filepath.Join(r.dir, "damaged-"+name+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var d Damaged
	if err := json.Unmarshal(b, &d); err != nil {
		return "", nil, fmt.Errorf("the quarantine record %s is damaged", filepath.Base(path))
	}
	return path, &d, nil
}

// listDamaged is every quarantined folder's record.
func (r *records) listDamaged() ([]*Damaged, error) {
	matches, err := filepath.Glob(filepath.Join(r.dir, "damaged-*.json"))
	if err != nil {
		return nil, err
	}
	all := make([]*Damaged, 0, len(matches))
	for _, path := range matches {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var d Damaged
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, fmt.Errorf("the quarantine record %s is damaged", filepath.Base(path))
		}
		all = append(all, &d)
	}
	return all, nil
}

func (r *records) save(rec *Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return r.write(r.path(rec.Key), b)
}

func (r *records) saveDamaged(d *Damaged) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return r.write(filepath.Join(r.dir, "damaged-"+filepath.Base(d.Path)+".json"), b)
}

// removeDamaged forgets the quarantined folders of a person's workspaces in a repo, which a deleted repo takes along.
func (r *records) removeDamaged(person int64, osUser string, uid int, repo int64, reason agent.RemovalReason) error {
	matches, err := filepath.Glob(filepath.Join(r.dir, "damaged-*.json"))
	if err != nil {
		return err
	}
	for _, path := range matches {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var d Damaged
		if json.Unmarshal(b, &d) == nil && d.Person == person && d.OSUser == osUser && d.UID == uid && d.Repo == repo {
			if err := r.removeDamagedAt(path, &d, reason); err != nil {
				return err
			}
		}
	}
	return syncDir(r.dir)
}

// removeDamagedAt forgets one quarantined folder's record, kept at path, after its tombstone.
func (r *records) removeDamagedAt(path string, d *Damaged, reason agent.RemovalReason) error {
	r.drop.RLock()
	defer r.drop.RUnlock()
	if err := r.tombstone(damagedEntry(d), d.Removal, reason); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (r *records) remove(k Key) error {
	r.drop.RLock()
	defer r.drop.RUnlock()
	if rec, has, err := r.load(k); err != nil {
		return err
	} else if has {
		if err := r.tombstone(recordEntry(rec), rec.Removal, rec.Reason); err != nil {
			return err
		}
	}
	if err := os.Remove(r.path(k)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(r.dir)
}

// nextGen allocates a workspace generation. Generations never repeat on this host.
func (r *records) nextGen() (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	path := filepath.Join(r.dir, "generation")
	var gen int64
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if gen, err = strconv.ParseInt(string(b), 10, 64); err != nil {
			return 0, fmt.Errorf("the workspace generation counter is damaged: %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return 0, err
	}
	gen++
	return gen, r.write(path, []byte(strconv.FormatInt(gen, 10)))
}

// write replaces path through a synced temporary file, then syncs the directory, so a crash leaves either the old
// content or the new.
func (r *records) write(path string, b []byte) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.dir, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(r.dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
