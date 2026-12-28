// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// ClearDirName is the spool's directory of the host's admin's clear requests (agent-runner clear): the request files
// are the command's, written once and never changed, the status files and the blockers list the runner's.
const ClearDirName = "clear-requests"

// clearKept is how long an ended request's files stay.
const clearKept = 7 * 24 * time.Hour

// ErrClearPending is a clear of the entry already under way.
var ErrClearPending = errors.New("a clear of this entry is already under way")

var (
	clearKeyRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	clearRequestRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// ClearRequest asks the runner to save an entry to the server and then remove it.
type ClearRequest struct {
	Request  string                  `json:"request"` // random, naming this request's status and cancel files
	Identity agent.InventoryIdentity `json:"identity"`
	Time     time.Time               `json:"time"`
}

// ClearCancel withdraws the request it names, while the runner hasn't taken it yet.
type ClearCancel struct {
	Request string    `json:"request"`
	Time    time.Time `json:"time"`
}

// ClearPhase is where a clear request stands.
type ClearPhase string

const (
	ClearWaiting   ClearPhase = "waiting"  // not taken yet; Detail says why
	ClearAccepted  ClearPhase = "accepted" // on the entry's record: waits for nothing of its folder to run
	ClearSaving    ClearPhase = "saving"   // the server was asked; the save runs
	ClearRemoved   ClearPhase = "removed"
	ClearFailed    ClearPhase = "failed"
	ClearGone      ClearPhase = "gone" // the entry went otherwise, or never was
	ClearCancelled ClearPhase = "cancelled"
)

// Ended reports whether nothing more happens to the request.
func (p ClearPhase) Ended() bool {
	return p == ClearRemoved || p == ClearFailed || p == ClearGone || p == ClearCancelled
}

// ClearStatus is the runner's word on a request.
type ClearStatus struct {
	Request string         `json:"request"`
	Phase   ClearPhase     `json:"phase"`
	Detail  string         `json:"detail,omitempty"`
	Attempt int64          `json:"attempt,omitempty"`
	SavedID int64          `json:"saved_id,omitempty"`
	Empty   bool           `json:"empty,omitempty"` // the server's save found nothing to keep
	Found   []FoundProcess `json:"found,omitempty"` // what still holds the folder open
	Updated time.Time      `json:"updated"`
}

func (s *ClearStatus) same(o *ClearStatus) bool {
	return s.Request == o.Request && s.Phase == o.Phase && s.Detail == o.Detail && s.Attempt == o.Attempt &&
		s.SavedID == o.SavedID && s.Empty == o.Empty && slices.Equal(s.Found, o.Found)
}

// Blockers is the runner's list of the entries needing the host's admin, as its last heartbeat found them.
type Blockers struct {
	Updated time.Time              `json:"updated"`
	Entries []agent.InventoryEntry `json:"entries"`
}

// clearable are the codes of a save that stopped, which a clear saves again and removes: a new save replaces it.
var clearable = []agent.BlockerCode{agent.BlockerOversized, agent.BlockerExportFailed, agent.BlockerArtifactMissing, agent.BlockerUploadFailed, agent.BlockerTooMany}

// ClearStep is what the host's admin can do about an entry's blocker: for a code a clear takes, what it does, and for
// the others, the admin's own step.
func ClearStep(e agent.InventoryEntry) (step string, clears bool) {
	if e.Blocker == nil {
		return "nothing blocks it", false
	}
	switch e.Blocker.Code {
	case agent.BlockerRecoveryRequired:
		if e.Kind != agent.WorkspaceMirror && e.Quarantine == "" {
			return "clear saves the folder as it stands to the server as Saved work, then removes it", true
		}
	case agent.BlockerOversized:
		return "raise SAVED_WORK_MAX_SIZE or SAVED_WORK_MAX_OBJECT_SIZE in the server's [anorak.agents] first; clear then saves it again and removes it", true
	case agent.BlockerExportFailed, agent.BlockerArtifactMissing, agent.BlockerUploadFailed:
		return "clear saves it again to the server as Saved work, then removes it", true
	case agent.BlockerTooMany:
		return fmt.Sprintf("clear saves it in one save of up to %d tasks and %d refs, then removes it; past those, report it", agent.MaxClearedSaveTasks, agent.MaxClearedSaveRefs), true
	case agent.BlockerUnattributed:
		if e.Kind == agent.WorkspaceMirror && e.Person == UnattributedPerson {
			return "clear saves it to the server as no one's Saved work, which only the repository's admins see, then removes it; the server takes it only when it gave this host work in that repository", true
		}
	case agent.BlockerSpoolFull:
		return "free disk space on the host, or raise save_spool_max in the runner file; the host tries again by itself", false
	case agent.BlockerAccountUnavailable:
		return "bring back the OS user the folder belongs to; the host tries again by itself", false
	case agent.BlockerAccountCollision:
		return "give the person an OS user of their own in the sandbox config; this entry goes once the old folders it names are cleared", false
	case agent.BlockerQuarantined:
		if e.Quarantine == "" {
			return "its save waits until the quarantined folders of the same OS user and repository are cleared", false
		}
		return "clear saves every file of the folder, ignored ones too, and its git metadata to the server as Saved work, then removes it", true
	}
	return "no safe step: don't delete it by hand, it may hold unsaved work", false
}

func requestPath(dir, key string) string { return filepath.Join(dir, key+".request") }

func sidePath(dir, key, request, ext string) string {
	return filepath.Join(dir, key+"."+request+"."+ext)
}

// readJSON reads a small file of the clear directory, nil when there is none.
func readJSON[T any](path string) (*T, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no file is no error, its readers check for nil
	}
	if err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return v, nil
}

// ReadClear is the request for the entry whose identity has key, nil when there is none.
func ReadClear(dir, key string) (*ClearRequest, error) {
	req, err := readJSON[ClearRequest](requestPath(dir, key))
	if err != nil || req == nil {
		return nil, err
	}
	if !clearRequestRe.MatchString(req.Request) || req.Identity.Key() != key {
		return nil, fmt.Errorf("%s isn't a request of agent-runner clear", filepath.Base(requestPath(dir, key)))
	}
	return req, nil
}

// ReadClearStatus is the runner's word on a request, nil before it said anything.
func ReadClearStatus(dir, key, request string) (*ClearStatus, error) {
	return readJSON[ClearStatus](sidePath(dir, key, request, "status"))
}

// ReadBlockers is the runner's list of entries needing the host's admin, nil before it wrote one.
func ReadBlockers(dir string) (*Blockers, error) {
	return readJSON[Blockers](filepath.Join(dir, "blockers.json"))
}

// ListClears are the requests in the directory, live and ended alike, with the runner's word on each.
func ListClears(dir string) ([]ClearRequest, []*ClearStatus, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var reqs []ClearRequest
	var statuses []*ClearStatus
	for _, ent := range ents {
		key, ok := strings.CutSuffix(ent.Name(), ".request")
		if !ok || !clearKeyRe.MatchString(key) {
			continue
		}
		req, err := ReadClear(dir, key)
		if err != nil || req == nil {
			continue
		}
		st, _ := ReadClearStatus(dir, key, req.Request)
		reqs, statuses = append(reqs, *req), append(statuses, st)
	}
	return reqs, statuses, nil
}

// publishOnce writes b to a synced temporary file and links it into place, which fails when a file is there: a
// reader never sees one half written, and none is ever replaced.
func publishOnce(dir, path string, b []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

// writeJSON replaces a runner-owned file of the clear directory whole, synced.
func writeJSON(dir, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeSynced(dir, filepath.Base(path), b)
}

// PublishClear asks for the entry to be cleared. An ended request of it is moved aside first, so the admin can ask
// again; a live one is answered, with ErrClearPending.
func PublishClear(dir string, id agent.InventoryIdentity) (*ClearRequest, error) {
	key := id.Key()
	old, err := ReadClear(dir, key)
	if err != nil {
		return nil, err
	}
	if old != nil {
		st, err := ReadClearStatus(dir, key, old.Request)
		if err != nil {
			return nil, err
		}
		if st == nil || !st.Phase.Ended() {
			return old, ErrClearPending
		}
		if err := moveAside(dir, key, old.Request); err != nil {
			return nil, err
		}
	}
	req := &ClearRequest{Request: randomHex(), Identity: id, Time: time.Now().UTC()}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if err := publishOnce(dir, requestPath(dir, key), b); errors.Is(err, fs.ErrExist) {
		again, rerr := ReadClear(dir, key)
		return again, cmp.Or(rerr, ErrClearPending) // another clear asked first
	} else if err != nil {
		return nil, err
	}
	return req, nil
}

// moveAside moves an ended request out of the entry's way, only while it is still that request: its done link, made
// with link(), is the claim on it, so of the command and the runner only the one making that link removes it, and a
// newer request published meanwhile is never touched.
func moveAside(dir, key, request string) error {
	path, done := requestPath(dir, key), sidePath(dir, key, request, "done")
	if err := os.Link(path, done); errors.Is(err, fs.ErrNotExist) {
		return nil // already moved
	} else if errors.Is(err, fs.ErrExist) {
		// a claim left by a move that stopped halfway: the request still there is that same file
		if a, err := os.Stat(path); err == nil {
			if b, err := os.Stat(done); err == nil && os.SameFile(a, b) {
				return removeSynced(dir, path)
			}
		}
		return nil
	} else if err != nil {
		return err
	}
	if got, err := readJSON[ClearRequest](done); err != nil || got == nil || got.Request != request {
		_ = os.Remove(done) // a newer request was linked: it stays the entry's
		return err
	}
	return removeSynced(dir, path)
}

func removeSynced(dir, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(dir)
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CancelClear withdraws a request, by its ID, while the runner hasn't taken it onto the entry's record.
func CancelClear(dir, key, request string) error {
	b, err := json.Marshal(ClearCancel{Request: request, Time: time.Now().UTC()})
	if err != nil {
		return err
	}
	if err := publishOnce(dir, sidePath(dir, key, request, "cancel"), b); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// CheckClearAccount refuses to use a runner's clear requests from any account but the one owning its spool, which
// agent-runner run runs as: only the host's admin asks, and the runner can read every request.
func CheckClearAccount(spool string) error {
	if err := ownedBy(os.Getuid(), spool); err != nil {
		return fmt.Errorf("run this as the account agent-runner run runs as: %w", err)
	}
	return nil
}

// TakeClearsFrom has the runner carry out the host's admin's clear requests in dir, deleting what a crash of the
// command left half written.
func (u *UnixUser) TakeClearsFrom(dir string) {
	u.clearDir = dir
	tmps, _ := filepath.Glob(filepath.Join(dir, ".tmp-*"))
	for _, tmp := range tmps {
		_ = os.Remove(tmp)
	}
}

// Clears carries out the host's admin's clear requests at each heartbeat, before its report is sent. It lists the
// entries needing the admin for agent-runner blockers, takes each new request onto its entry's record, only once the
// server said it takes clears, and answers the entries the server is to be asked about now: their folder's programs
// all gone, or their save already under way. What happens to each request is written beside it.
func (u *UnixUser) Clears(ctx context.Context, entries []runner.InventoryEntry, serverTakes bool) ([]runner.InventoryEntry, error) {
	if u.clearDir == "" || u.records == nil {
		return nil, nil
	}
	if err := os.MkdirAll(u.clearDir, 0o700); err != nil {
		return nil, err
	}
	if err := u.listBlockers(entries); err != nil {
		return nil, err
	}
	byKey := map[string]runner.InventoryEntry{}
	for _, e := range entries {
		byKey[e.Identity().Key()] = e
	}
	ents, err := os.ReadDir(u.clearDir)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var asks []runner.InventoryEntry
	for _, ent := range ents {
		name := ent.Name()
		if key, ok := strings.CutSuffix(name, ".request"); ok && clearKeyRe.MatchString(key) {
			req, err := ReadClear(u.clearDir, key)
			if err != nil || req == nil {
				continue // not the command's; left alone
			}
			old, _ := ReadClearStatus(u.clearDir, key, req.Request)
			if old != nil && old.Phase.Ended() {
				if now.Sub(old.Updated) > clearKept {
					u.expireClear(key, req.Request, true)
				}
				continue
			}
			st := ClearStatus{Request: req.Request}
			if ask, ok := u.carryClear(ctx, req, byKey, serverTakes, old, &st); ok {
				asks = append(asks, ask)
			}
			if old == nil || !old.same(&st) {
				st.Updated = now
				if err := writeJSON(u.clearDir, sidePath(u.clearDir, key, req.Request, "status"), st); err != nil {
					return asks, err
				}
			}
		} else if rest, ok := strings.CutSuffix(name, ".status"); ok {
			key, request, _ := strings.Cut(rest, ".")
			if req, _ := ReadClear(u.clearDir, key); req != nil && req.Request == request {
				continue // the request's own, above
			}
			if st, _ := ReadClearStatus(u.clearDir, key, request); st != nil && st.Phase.Ended() && now.Sub(st.Updated) > clearKept {
				u.expireClear(key, request, false)
			}
		}
	}
	return asks, nil
}

// expireClear deletes an ended request's files, the request itself only when it is still the entry's.
func (u *UnixUser) expireClear(key, request string, current bool) {
	if !clearKeyRe.MatchString(key) || !clearRequestRe.MatchString(request) {
		return
	}
	if current && moveAside(u.clearDir, key, request) != nil {
		return
	}
	for _, ext := range []string{"status", "cancel", "done"} {
		_ = os.Remove(sidePath(u.clearDir, key, request, ext))
	}
}

// listBlockers writes the entries needing the host's admin for agent-runner blockers, when they changed.
func (u *UnixUser) listBlockers(entries []runner.InventoryEntry) error {
	list := Blockers{Entries: []agent.InventoryEntry{}}
	for _, e := range entries {
		if e.NeedsAdmin() {
			list.Entries = append(list.Entries, e)
		}
	}
	if old, err := ReadBlockers(u.clearDir); err == nil && old != nil && sameEntries(old.Entries, list.Entries) && time.Since(old.Updated) < time.Hour {
		return nil
	}
	list.Updated = time.Now().UTC()
	return writeJSON(u.clearDir, filepath.Join(u.clearDir, "blockers.json"), list)
}

func sameEntries(a, b []agent.InventoryEntry) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// clearView is what a clear needs of an entry's record.
type clearView struct {
	clear   *ClearState
	save    *SaveBinding
	removal *Removal
	blocker *agent.Blocker
	state   RecordState
}

// entryRecord is one entry's record as the clear and save steps change it, loaded with its scope's lock held: its
// fields, a check that nothing of its folder runs, and how to write it back. A quarantined folder's save is only its
// own, never the one it carried from the workspace it was.
type entryRecord struct {
	clear   **ClearState
	save    **SaveBinding
	removal **Removal
	blocker **agent.Blocker
	state   RecordState
	quiet   func(context.Context) ([]FoundProcess, string, error)
	write   func() error
}

func idKey(id agent.InventoryIdentity) Key {
	return Key{Person: id.Person, OSUser: id.OSUser, UID: id.OSUID, Repo: id.Repo, Kind: id.Kind, Task: id.Task}
}

// loadEntry reads the record an identity names, false when it has none at that generation and quarantine. Call it
// with the scope locked.
func (u *UnixUser) loadEntry(id agent.InventoryIdentity) (*entryRecord, bool, error) {
	key := idKey(id)
	switch {
	case id.Quarantine != "":
		_, d, err := u.records.loadDamaged(id.Quarantine)
		if errors.Is(err, fs.ErrNotExist) || err == nil && (d.Key != key || d.Gen != id.Gen) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		own, wasOwn := d.ownSave(), d.ownSave() != nil
		return &entryRecord{
			clear: &d.Clear, save: &own, removal: &d.Removal, blocker: &d.Blocker,
			quiet: func(ctx context.Context) ([]FoundProcess, string, error) { return u.damagedQuiet(ctx, d) },
			write: func() error {
				if wasOwn || own != nil {
					d.Save = own
				}
				return u.records.saveDamaged(d)
			},
		}, true, nil
	case id.Kind == agent.WorkspaceMirror:
		m, has, err := u.records.loadMirror(key.Mirror())
		if err != nil || !has || m.Gen != id.Gen {
			return nil, false, err
		}
		return &entryRecord{
			clear: &m.Clear, save: &m.Save, removal: &m.Removal, blocker: &m.Blocker, state: m.State,
			quiet: func(ctx context.Context) ([]FoundProcess, string, error) { return u.mirrorQuiet(ctx, m) },
			write: func() error { return u.records.saveMirror(m) },
		}, true, nil
	}
	rec, has, err := u.records.load(key)
	if err != nil || !has || rec.Gen != id.Gen {
		return nil, false, err
	}
	return &entryRecord{
		clear: &rec.Clear, save: &rec.Save, removal: &rec.Removal, blocker: &rec.Blocker, state: rec.State,
		quiet: func(ctx context.Context) ([]FoundProcess, string, error) { return u.quietLocked(ctx, rec) },
		write: func() error { return u.records.save(rec) },
	}, true, nil
}

// viewClear reads the clear-related fields of the record an identity names, false when it has none at that generation.
func (u *UnixUser) viewClear(id agent.InventoryIdentity) (clearView, bool, error) {
	defer u.lockScope(idKey(id))()
	r, has, err := u.loadEntry(id)
	if err != nil || !has {
		return clearView{}, false, err
	}
	return clearView{*r.clear, *r.save, *r.removal, *r.blocker, r.state}, true, nil
}

// carryClear moves one live request on and says where it stands, answering the entry to ask the server about.
func (u *UnixUser) carryClear(ctx context.Context, req *ClearRequest, byKey map[string]runner.InventoryEntry, serverTakes bool, old, st *ClearStatus) (runner.InventoryEntry, bool) {
	id := req.Identity
	e, has := byKey[id.Key()]
	if !has {
		// a clearing folder its export quarantined: the clear goes on with the quarantined folder, which took it along
		if twin, ok := quarantinedTwin(id, byKey); ok {
			if v, exists, err := u.viewClear(twin.Identity()); err == nil && exists && v.clear != nil && v.clear.Request == req.Request {
				e, has, id = twin, true, twin.Identity()
			}
		}
	}
	v, exists, err := u.viewClear(id)
	if err != nil {
		st.Phase, st.Detail = ClearWaiting, "the host couldn't read the entry's record: "+err.Error()
		return e, false
	}
	if !exists || v.clear == nil || v.clear.Request != req.Request {
		u.takeRequest(req, e, has && exists, serverTakes, old, st)
		return e, false
	}
	st.Phase, st.Attempt = ClearAccepted, v.clear.Attempt
	if old != nil {
		st.SavedID, st.Empty = old.SavedID, old.Empty
	}
	if s := v.save; s != nil && s.Receipt != nil {
		st.SavedID, st.Empty = s.Receipt.SavedID, s.Receipt.Empty
	}
	switch {
	case v.removal != nil && v.removal.Reason == agent.RemovalRepoDeleted:
		st.Phase, st.Detail = ClearSaving, "its repository was deleted: the host removes it without a save, as for any of its folders"
		if v.state == StateRecoveryRequired { // removed only once nothing holds it open
			if found, busy, err := u.quiet(ctx, e); err == nil && busy != "" {
				st.Detail, st.Found = st.Detail+"; "+busy, found
			}
		}
		return e, false
	case v.save != nil && v.blocker != nil && slices.Contains(clearable, v.blocker.Code):
		if err := u.endClear(id, req.Request); err != nil {
			st.Detail = "the host couldn't end the clear on the record: " + err.Error()
			return e, false
		}
		step, _ := ClearStep(agent.InventoryEntry{WorkspaceReport: e.WorkspaceReport, Quarantine: e.Quarantine, Blocker: v.blocker})
		st.Phase, st.Detail = ClearFailed, fmt.Sprintf("the save was blocked again, %s: %s (%s)", v.blocker.Code, v.blocker.Detail, step)
		return e, false
	case v.save == nil:
		found, busy, err := u.quiet(ctx, e)
		switch {
		case err != nil:
			st.Detail = "the host couldn't check that nothing of the folder runs: " + err.Error()
			return e, false
		case busy != "":
			st.Detail, st.Found = busy, found
			return e, false
		}
		st.Phase, st.Detail = ClearSaving, "nothing of the folder runs: asking the server to save it"
		if e.Person == UnattributedPerson {
			st.Detail = fmt.Sprintf("nothing of the mirror runs: asking the server to save it as no one's; it does only when it gave this host work in repository %d, so while it has no record of that, this stays here", e.Repo)
		}
	default:
		st.Phase, st.Detail = ClearSaving, saveDetail(v.save)
	}
	ask := e
	ask.Clear = &agent.ClearRequest{Attempt: v.clear.Attempt}
	return ask, true
}

func saveDetail(s *SaveBinding) string {
	switch {
	case s.Receipt != nil && s.Receipt.Empty:
		return "the server found nothing to keep: removing it"
	case s.Receipt != nil:
		return fmt.Sprintf("saved to the server as Saved work %d: removing it", s.Receipt.SavedID)
	case s.Phase == SavePhaseArtifactReady:
		return "exported: uploading it to the server"
	case s.TasksFrozen:
		return "exporting it"
	}
	return "waiting for the folder's programs to end before it is exported"
}

// takeRequest handles a request its entry's record doesn't carry yet: one ended or withdrawn meanwhile, or one to
// take now. The server is asked only from the next heartbeat on, once the folder is checked.
func (u *UnixUser) takeRequest(req *ClearRequest, e runner.InventoryEntry, present, serverTakes bool, old, st *ClearStatus) {
	key := req.Identity.Key()
	if old != nil && (old.Phase == ClearAccepted || old.Phase == ClearSaving) { // taken before: the record went
		st.SavedID, st.Empty, st.Attempt = old.SavedID, old.Empty, old.Attempt
		switch {
		case old.SavedID > 0 || old.Empty:
			st.Phase, st.Detail = ClearRemoved, "saved to the server, then removed"
		default:
			st.Phase, st.Detail = ClearGone, "the entry went without this clear's save, as the server said (such as for its deleted repository)"
		}
		return
	}
	if cancel, _ := readJSON[ClearCancel](sidePath(u.clearDir, key, req.Request, "cancel")); cancel != nil && cancel.Request == req.Request {
		st.Phase, st.Detail = ClearCancelled, "withdrawn before the host took it"
		return
	}
	if !present {
		st.Phase, st.Detail = ClearGone, "no such entry: it went, or its folder was made again since"
		return
	}
	if step, ok := ClearStep(e); !ok {
		st.Phase, st.Detail = ClearFailed, "a clear doesn't take this entry: "+step
		return
	}
	if !serverTakes {
		st.Phase, st.Detail = ClearWaiting, "the server doesn't take clears: update it to a version that does"
		return
	}
	if err := u.acceptClear(e, req.Request); err != nil {
		st.Phase, st.Detail = ClearWaiting, "the host couldn't take the clear yet: "+err.Error()
		return
	}
	st.Phase, st.Detail = ClearAccepted, "taken: checking that nothing of the folder runs"
}

// quarantinedTwin is the quarantined folder an identity's folder became, if any.
func quarantinedTwin(id agent.InventoryIdentity, byKey map[string]runner.InventoryEntry) (runner.InventoryEntry, bool) {
	for _, e := range byKey {
		if id.Quarantine == "" && e.Quarantine != "" && e.WorkspaceReport == (agent.WorkspaceReport{Person: id.Person, OSUser: id.OSUser, OSUID: id.OSUID, Repo: id.Repo, Kind: id.Kind, Task: id.Task, Gen: id.Gen}) {
			return e, true
		}
	}
	return runner.InventoryEntry{}, false
}

var errClearMoved = errors.New("the entry's record changed since it was listed")

// acceptClear takes a request onto its entry's record, under the scope's lock. A save its blocker stopped is replaced:
// its operation is dropped for good, its bundle goes, and the clear's attempt rises, so the server makes a new one.
func (u *UnixUser) acceptClear(e runner.InventoryEntry, request string) error {
	var dropped *SaveBinding
	if err := func() error {
		defer u.lockScope(entryKey(e))()
		r, has, err := u.loadEntry(e.Identity())
		if err != nil || !has {
			return cmp.Or(err, errClearMoved)
		}
		dropped = takeClear(r.clear, r.save, r.removal, r.blocker, request)
		return r.write()
	}(); err != nil {
		return err
	}
	return u.dropSave(dropped)
}

// takeClear puts a request on a record's fields, replacing a save its blocker stopped, and dropping a too_many blocker,
// which a cleared save's higher bounds may fit. It answers the save it dropped.
func takeClear(c **ClearState, save **SaveBinding, removal **Removal, blocker **agent.Blocker, request string) *SaveBinding {
	if *c == nil {
		*c = &ClearState{}
	}
	(*c).Request = request
	if *blocker == nil || !slices.Contains(clearable, (*blocker).Code) {
		return nil
	}
	if *save == nil {
		*blocker = nil
		return nil
	}
	return restart(*c, save, removal, blocker)
}

// restart drops a clearing record's save, which never binds again, and raises the clear's attempt for a new one.
func restart(c *ClearState, save **SaveBinding, removal **Removal, blocker **agent.Blocker) *SaveBinding {
	dropped := *save
	if dropped != nil {
		c.Dropped = append(c.Dropped, dropped.Operation)
	}
	c.Attempt++
	*save, *blocker = nil, nil
	if *removal != nil && (*removal).Reason == agent.RemovalSaved {
		*removal = nil
	}
	return dropped
}

// endClear ends a record's clear, which keeps its attempt and dropped operations for the next one.
func (u *UnixUser) endClear(id agent.InventoryIdentity, request string) error {
	defer u.lockScope(idKey(id))()
	r, has, err := u.loadEntry(id)
	if err != nil || !has || *r.clear == nil || (*r.clear).Request != request {
		return err
	}
	(*r.clear).Request = ""
	return r.write()
}

// quiet checks, under the scope's lock, that nothing of a clearing entry's folder runs: before the server is asked.
func (u *UnixUser) quiet(ctx context.Context, e runner.InventoryEntry) ([]FoundProcess, string, error) {
	defer u.lockScope(entryKey(e))()
	r, has, err := u.loadEntry(e.Identity())
	if err != nil || !has {
		return nil, "", cmp.Or(err, errClearMoved)
	}
	return r.quiet(ctx)
}

// quietLocked says what of a clearing record's folder may still run: executions not confirmed gone, its terminal
// window, or the account's programs holding it open. A launcher killed before it confirmed its programs gone holds
// nothing here: the check of the account's programs stands in for it.
func (u *UnixUser) quietLocked(ctx context.Context, rec *Record) ([]FoundProcess, string, error) {
	running, _, err := u.probe(ctx, rec)
	if err != nil || running {
		return nil, "waiting for the folder's executions to end", err
	}
	if open, _, err := u.drainTerminal(ctx, rec); err != nil || open {
		return nil, "waiting for the folder's terminal window to close", err
	}
	if open, _, err := u.endApp(ctx, rec, agent.AppStopFolderRemoved, false); err != nil || open {
		return nil, "waiting for the folder's app to end", err
	}
	found, err := u.Processes(ctx, rec.OSUser, rec.UID, RemoveRequest{Repo: rec.Repo, Kind: rec.Kind, Task: rec.Task})
	return found, busyDetail(found), err
}

// mirrorQuiet is quietLocked for a mirror: the account's programs holding it, or a folder made from it, open.
func (u *UnixUser) mirrorQuiet(ctx context.Context, m *MirrorRecord) ([]FoundProcess, string, error) {
	found, err := u.Processes(ctx, m.OSUser, actingUID(m.OSUser, m.UID), RemoveRequest{Repo: m.Repo, Kind: agent.WorkspaceMirror})
	return found, busyDetail(found), err
}

// damagedQuiet is quietLocked for a quarantined folder: the account's programs holding it open.
func (u *UnixUser) damagedQuiet(ctx context.Context, d *Damaged) ([]FoundProcess, string, error) {
	found, err := u.Processes(ctx, d.OSUser, d.UID, RemoveRequest{Repo: d.Repo, Kind: d.Kind, Task: d.Task, Quarantine: filepath.Base(d.Path)})
	return found, busyDetail(found), err
}

// actingUID is the UID the host acts as for a record: its own, or for a mirror no one could be told of, which has
// none, the current UID of the OS user whose sandbox holds it; -1 when that account is gone.
func actingUID(osUser string, uid int) int {
	if uid != UnattributedUID {
		return uid
	}
	if account, err := lookupUser(osUser); err == nil {
		if n, err := strconv.Atoi(account.Uid); err == nil {
			return n
		}
	}
	return UnattributedUID
}

func busyDetail(found []FoundProcess) string {
	if len(found) == 0 {
		return ""
	}
	names := make([]string, 0, len(found))
	for _, p := range found {
		names = append(names, p.String())
	}
	return "waiting for programs holding the folder open to end: " + strings.Join(names, ", ")
}

// recheckClear checks a clear's folder again once its export is published, marking its save rechecked, or starting
// it over when something held the folder open meanwhile: what the export read may not be what that program left. The
// upload runs it again until it succeeds, after an error or a restart in between.
func (u *UnixUser) recheckClear(ctx context.Context, e runner.InventoryEntry) error {
	var dropped *SaveBinding
	if err := func() error {
		defer u.lockScope(entryKey(e))()
		r, has, err := u.loadEntry(e.Identity())
		if err != nil || !has || *r.clear == nil || !unchecked(*r.save, e.Operation) {
			return err
		}
		_, busy, err := r.quiet(ctx)
		if err != nil {
			return err
		}
		if busy == "" {
			(*r.save).Rechecked = true
		} else {
			dropped = restart(*r.clear, r.save, r.removal, r.blocker)
		}
		return r.write()
	}(); err != nil {
		return err
	}
	return u.dropSave(dropped)
}

// unchecked is a clear's published save, for the operation, not yet found quiet after its export.
func unchecked(s *SaveBinding, operation string) bool {
	return s != nil && s.Operation == operation && s.Reason == agent.SaveCleared && s.Phase == SavePhaseArtifactReady && !s.Rechecked
}
