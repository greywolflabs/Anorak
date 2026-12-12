// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// DefaultSpoolReserve is the free space the spool always leaves on its filesystem, unless the host's config says.
const DefaultSpoolReserve = 1024 * 1024 * 1024

// saveSpool keeps published bundles, one directory per operation, beside the runner's records. Admission reserves the
// largest bundle the server takes for every export running, under one lock, so two exports never count on the same
// free space, and counts the bundles kept against the optional budget.
type saveSpool struct {
	dir      string
	reserve  int64 // free bytes always left on the filesystem
	max      int64 // bytes of kept bundles and running exports; 0 for no budget
	mu       sync.Mutex
	reserved int64
	retained int64
	free     func(string) (int64, error)
}

var (
	errSpoolFull    = errors.New("no room in the spool for another export")
	errOversized    = errors.New("larger than the server takes")
	errSaveNotReady = runner.ErrSaveNotReady
	errExportBusy   = runner.ErrExportBusy
)

// KeepSavesIn keeps the bundles of saves in dir, a private directory of the runner's beside its records, leaving at
// least reserve bytes free on its filesystem and keeping at most budget bytes of bundles and running exports (0 for no
// budget).
func (u *UnixUser) KeepSavesIn(dir string, reserve, budget int64) {
	u.saves = &saveSpool{dir: dir, reserve: reserve, max: budget, free: freeBytes}
}

// admit reserves room for one export of at most size bytes, or refuses.
func (s *saveSpool) admit(size int64) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	free, err := s.free(s.dir)
	if err != nil {
		return nil, err
	}
	if free < s.reserve+s.reserved+size || s.max > 0 && s.retained+s.reserved+size > s.max {
		return nil, errSpoolFull
	}
	s.reserved += size
	return func() {
		s.mu.Lock()
		s.reserved -= size
		s.mu.Unlock()
	}, nil
}

func (s *saveSpool) keep(size int64) {
	s.mu.Lock()
	s.retained += size
	s.mu.Unlock()
}

// spoolWriter streams an export into a file, hashing and counting it, and stops before the bundle passes the server's
// limit or the filesystem's free space falls under the reserve.
type spoolWriter struct {
	f     *os.File
	s     *saveSpool
	limit int64
	n     int64
	hash  hashWriter
}

type hashWriter interface {
	io.Writer
	Sum([]byte) []byte
}

func (w *spoolWriter) Write(p []byte) (int, error) {
	if w.n+int64(len(p)) > w.limit {
		return 0, errOversized
	}
	// the check and the write together under the spool's lock, so two exports never both count on the same room
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if free, err := w.s.free(w.s.dir); err != nil || free < w.s.reserve+int64(len(p)) {
		return 0, cmp.Or(err, errSpoolFull)
	}
	k, err := spoolWrite(w.f, p)
	w.n += int64(k)
	_, _ = w.hash.Write(p[:k])
	return k, err
}

// binding runs fn on the save bound to the entry's record, at its generation and operation, under the scope's lock,
// and writes the record back when fn says so. A record the server's word to remove holds takes no save step.
func (u *UnixUser) binding(e runner.InventoryEntry, fn func(save *SaveBinding, blocker **agent.Blocker) (bool, error)) error {
	return u.bindingIn(e, func(save *SaveBinding, blocker **agent.Blocker, _ RecordState) (bool, error) {
		return fn(save, blocker)
	})
}

// bindingIn is binding, telling fn the state of the record the save is bound to.
func (u *UnixUser) bindingIn(e runner.InventoryEntry, fn func(save *SaveBinding, blocker **agent.Blocker, state RecordState) (bool, error)) error {
	if !agent.ValidOperation(e.Operation) { // a record from before operations were checked: no step reaches the spool
		return fmt.Errorf("a save operation %q that names no directory of the spool", e.Operation)
	}
	defer u.lockScope(entryKey(e))()
	r, has, err := u.loadEntry(e.Identity())
	if err != nil || !has || *r.save == nil || (*r.save).Operation != e.Operation || *r.removal != nil {
		return cmp.Or(err, errSaveNotReady)
	}
	if write, err := fn(*r.save, r.blocker, r.state); err != nil || !write {
		return err
	}
	return r.write()
}

// block records a blocker on a bound save's record, leaving where the save stands, unless the step ended first.
func (u *UnixUser) block(ctx context.Context, e runner.InventoryEntry, code agent.BlockerCode, detail string) error {
	return u.binding(e, func(_ *SaveBinding, blocker **agent.Blocker) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return setBlocker(blocker, code, detail), nil
	})
}

// ExportSave runs a drained save's export into the spool: admitted first, streamed into a temporary file within the
// server's limits, checked as the server checks it, synced with its directory, and only then published on the record
// as artifact_ready. A crash before that leaves only an uncommitted file, which a start deletes; nothing was promised.
// Nothing to save turns the save empty_pending. What can't be saved now is a blocker on the record.
func (u *UnixUser) ExportSave(ctx context.Context, e runner.InventoryEntry, limits agent.SaveLimits) error {
	if u.saves == nil {
		return errors.New("the sandbox keeps no spool for saves")
	}
	if limits.MaxSize <= 0 || limits.MaxObjectSize <= 0 {
		return errors.New("the server's limits on saves aren't known")
	}
	// the mirror's export lock first: whether the save is ready is read under it, so two calls never both export
	unlock, ok := u.tryLockOf(exportLock{OSUser: e.OSUser, Repo: e.Repo})
	if !ok {
		return errExportBusy
	}
	defer unlock()
	var tasks []int64
	var reason agent.SaveReason
	var resolved bool
	if err := u.bindingIn(e, func(save *SaveBinding, blocker **agent.Blocker, state RecordState) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if save.Phase != SavePhaseDraining || !save.TasksSent {
			return false, errSaveNotReady
		}
		if state == StateCreating { // turns run only in a ready folder, so nothing of the person's reached it
			save.Phase, *blocker, resolved = SavePhaseEmptyPending, nil, true
			return true, nil
		}
		tasks, reason = save.Tasks, save.Reason
		return false, nil
	}); err != nil || resolved {
		return err
	}
	if beforeExportAdmit != nil {
		beforeExportAdmit()
	}
	err := u.exportIntoSpool(ctx, e, limits, tasks, reason)
	var failed exportFailed
	switch {
	case errors.As(err, &failed):
		return u.block(ctx, e, agent.BlockerExportFailed, string(failed))
	case err == nil:
		return u.recheckClear(ctx, e) // a clear's folder is checked again once its export is published
	case errors.Is(err, errOversized):
		return u.block(ctx, e, agent.BlockerOversized, fmt.Sprintf("the bundle is larger than the %d bytes the server takes", limits.MaxSize))
	case diskFull(err):
		return u.block(ctx, e, agent.BlockerSpoolFull, "no room in the spool for the export; retried")
	}
	return err
}

// spoolWrite writes to a spool file; a test makes it fail as a full disk does.
var spoolWrite = func(f *os.File, p []byte) (int, error) { return f.Write(p) }

// beforeExportAdmit lets a test act once an export holds its lock and found its save ready, and afterExportCheck once
// its bundle is written and checked.
var beforeExportAdmit, afterExportCheck func()

// diskFull reports a write the spool's filesystem has no room for, real or foreseen.
func diskFull(err error) bool {
	return errors.Is(err, errSpoolFull) || errors.Is(err, syscall.ENOSPC)
}

// exportIntoSpool is ExportSave's work, with the lock held and the save found ready.
func (u *UnixUser) exportIntoSpool(ctx context.Context, e runner.InventoryEntry, limits agent.SaveLimits, tasks []int64, reason agent.SaveReason) error {
	dir := filepath.Join(u.saves.dir, e.Operation)
	if err := u.saves.makeDir(dir); err != nil {
		return err
	}
	release, err := u.saves.admit(limits.MaxSize)
	if err != nil {
		return err
	}
	defer release()
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone once published under its own name
	defer tmp.Close()
	w := &spoolWriter{f: tmp, s: u.saves, limit: limits.MaxSize, hash: sha256.New()}
	message := fmt.Sprintf("Saved by the agent host for the server\n\nReason: %s\nOperation: %s\n", reason, e.Operation)
	res, err := u.exportLocked(ctx, e, message, tasks, reason, w)
	if err != nil {
		return err
	}
	if res.Failed != "" {
		return exportFailed(res.Failed)
	}
	var detail string
	if !res.Quarantined && res.TooMany == "" && !res.Empty {
		detail = checkArtifact(ctx, tmp, res.Manifest, e.Kind, reason, limits)
	}
	if afterExportCheck != nil {
		afterExportCheck()
	}
	if err := ctx.Err(); err != nil {
		return err // cut short, which says nothing of the bundle: nothing is recorded and it runs again
	}
	switch {
	case res.Quarantined:
		return nil // the binding went with the quarantined folder, which blocks
	case res.TooMany != "":
		return u.block(ctx, e, agent.BlockerTooMany, res.TooMany)
	case res.Empty:
		return u.binding(e, func(save *SaveBinding, blocker **agent.Blocker) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			save.Phase, *blocker = SavePhaseEmptyPending, nil
			return true, nil
		})
	}
	m := res.Manifest
	if detail != "" {
		code := agent.BlockerExportFailed
		if strings.HasPrefix(detail, "oversized: ") {
			code = agent.BlockerOversized
		}
		return u.block(ctx, e, code, detail)
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	file := filepath.Join(e.Operation, "bundle")
	if err := os.Rename(tmp.Name(), filepath.Join(u.saves.dir, file)); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	artifact := &SaveArtifact{File: file, Size: w.n, Checksum: hex.EncodeToString(w.hash.Sum(nil)), Manifest: m}
	if err := u.binding(e, func(save *SaveBinding, blocker **agent.Blocker) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err // the published file, recorded nowhere, goes at the next start
		}
		save.Phase, save.Artifact, *blocker = SavePhaseArtifactReady, artifact, nil
		return true, nil
	}); err != nil {
		return err
	}
	u.saves.keep(w.n)
	return nil
}

// makeDir makes an operation's directory, the spool's own too, and syncs each into its parent every time, also when
// it was there already, so a record published after it never names a bundle a power cut unlinked: not after a sync
// that failed before, nor when another export made the directory and hasn't synced it yet.
func (s *saveSpool) makeDir(dir string) error {
	for _, d := range []string{s.dir, dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := syncParent(filepath.Dir(d)); err != nil {
			return err
		}
	}
	return nil
}

// syncParent syncs a directory that links a new one; a test makes it fail.
var syncParent = syncDir

// exportFailed is what keeps an export from being saved at all, which blocks its save export_failed.
type exportFailed string

func (e exportFailed) Error() string { return string(e) }

// checkArtifact checks a bundle and its manifest as the server will, so an upload never carries what it refuses. It
// answers what is wrong, "oversized: ..." for an object larger than the server takes, or "" when nothing is.
func checkArtifact(ctx context.Context, f *os.File, m *agent.SaveManifest, kind agent.WorkspaceKind, reason agent.SaveReason, limits agent.SaveLimits) string {
	if err := m.ValidateFor(kind, reason); err != nil {
		return "the export's manifest: " + err.Error()
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err.Error()
	}
	refs, format, n, err := agent.ReadBundleHeader(f)
	if err != nil {
		return "the export's bundle: " + err.Error()
	}
	if !agent.SameRefs(refs, m.Refs) {
		return "the export's bundle doesn't hold the manifest's refs"
	}
	if _, err := f.Seek(n, io.SeekStart); err != nil {
		return err.Error()
	}
	if err := agent.CheckPackSizes(ctx, f, map[string]int{"sha1": 20, "sha256": 32}[format], limits.MaxObjectSize); err != nil {
		if errors.Is(err, agent.ErrPackObjectTooLarge) {
			return "oversized: " + err.Error()
		}
		return "the export's bundle: " + err.Error()
	}
	return ""
}

// reconcileSpool brings the spool in line with the records at startup, before any export: temporary files and the
// directories of operations no record names go, a bundle exported but never published goes (nothing was promised),
// and a published bundle that is gone or another size blocks its save, which is never exported again. A save whose
// receipt the record keeps keeps its bundle, unchecked: the server has it. What is kept counts against the budget.
func (u *UnixUser) reconcileSpool() error {
	if u.saves == nil {
		return nil
	}
	published := map[string]*SaveBinding{}
	bound := map[string]bool{}
	note := func(save *SaveBinding) {
		if save != nil {
			bound[save.Operation] = true
			if save.Artifact != nil && (save.Phase == SavePhaseArtifactReady || save.Phase == SavePhaseReceiptDurable) {
				published[save.Operation] = save // a durable save's too, until the server says what it saved goes
			}
		}
	}
	recs, err := u.records.list()
	if err != nil {
		return err
	}
	for _, r := range recs {
		note(r.Save)
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return err
	}
	for _, m := range mirrors {
		note(m.Save)
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	for _, d := range damaged {
		note(d.Save)
	}
	entries, err := os.ReadDir(u.saves.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var retained int64
	for _, e := range entries {
		dir := filepath.Join(u.saves.dir, e.Name())
		if !e.IsDir() || !bound[e.Name()] {
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			keep := false
			if save := published[e.Name()]; save != nil && filepath.Join(e.Name(), f.Name()) == save.Artifact.File {
				if fi, err := f.Info(); err == nil && fi.Mode().IsRegular() {
					retained += fi.Size()
					keep = true
				}
			}
			if !keep {
				if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
					return err
				}
			}
		}
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	u.saves.mu.Lock()
	u.saves.retained = retained
	u.saves.mu.Unlock()
	return u.checkPublished(recs, mirrors, damaged)
}

// checkPublished blocks every artifact_ready save whose bundle is gone or changed: another size or checksum than
// published, or a manifest that no longer reads.
func (u *UnixUser) checkPublished(recs []*Record, mirrors []*MirrorRecord, damaged []*Damaged) error {
	intact := func(save *SaveBinding, kind agent.WorkspaceKind) bool {
		a := save.Artifact
		if a.Manifest == nil || a.Manifest.ValidateFor(kind, save.Reason) != nil {
			return false
		}
		f, err := os.Open(filepath.Join(u.saves.dir, a.File))
		if err != nil {
			return false
		}
		defer f.Close()
		hash := sha256.New()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != a.Size {
			return false
		}
		if _, err := io.Copy(hash, f); err != nil {
			return false
		}
		return hex.EncodeToString(hash.Sum(nil)) == a.Checksum
	}
	for _, r := range recs {
		if s := r.Save; s != nil && s.Phase == SavePhaseArtifactReady && s.Artifact != nil && !intact(s, r.Kind) {
			r.Blocker = newBlocker(agent.BlockerArtifactMissing, "the published bundle "+s.Artifact.File+" is gone or changed")
			if err := u.records.save(r); err != nil {
				return err
			}
		}
	}
	for _, m := range mirrors {
		if s := m.Save; s != nil && s.Phase == SavePhaseArtifactReady && s.Artifact != nil && !intact(s, agent.WorkspaceMirror) {
			m.Blocker = newBlocker(agent.BlockerArtifactMissing, "the published bundle "+s.Artifact.File+" is gone or changed")
			if err := u.records.saveMirror(m); err != nil {
				return err
			}
		}
	}
	for _, d := range damaged {
		if s := d.ownSave(); s != nil && s.Phase == SavePhaseArtifactReady && s.Artifact != nil && !intact(s, d.Kind) {
			d.Blocker = newBlocker(agent.BlockerArtifactMissing, "the published bundle "+s.Artifact.File+" is gone or changed")
			if err := u.records.saveDamaged(d); err != nil {
				return err
			}
		}
	}
	if _, err := os.Lstat(u.saves.dir); errors.Is(err, os.ErrNotExist) {
		return nil // no export yet
	}
	return syncDir(u.saves.dir)
}
