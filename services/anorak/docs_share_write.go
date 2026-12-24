// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/container"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"

	"golang.org/x/text/unicode/norm"
)

// Writing to a Drive on a share (issue 1180, docs/anorak/design.md "Docs
// and artifacts"): every write runs under the Drive's lock in one order. It asks the share for the file first and
// records a version found there before anything else, keeps the share's bytes as a stored revision before they are
// overwritten, deleted or moved (for types that keep history), changes the share only if the file is still that
// version, and records what it did last. No transaction is open while the share is called.

var (
	ErrDocShareConflict    = util.ErrorWrap(ErrDocConflict, "Changed on the share since you opened it.")
	ErrDocShareNameTaken   = util.ErrorWrap(ErrDocExists, "A file with this name is on the share now.")
	ErrDriveShareCopying   = util.NewPermissionDeniedErrorf("This Drive is being copied to its share.")
	ErrDriveStorageChanged = util.NewAlreadyExistErrorf("This Drive's storage changed; try again.")
)

// ShareFullError is a write the share has no room for: Free is what it has, -1 when it doesn't say.
type ShareFullError struct {
	Free int64
}

func (e *ShareFullError) Error() string {
	if e.Free < 0 {
		return "The share is full."
	}
	return "The share has " + util.FormatByteSize(e.Free) + " free."
}

func (e *ShareFullError) Unwrap() error { return driveplace.ErrNoSpace }

// driveWriteTarget is where a write to the Drive lands: nil for this server, else its share, open. Nobody writes while
// a copy owns it.
func driveWriteTarget(ctx context.Context, d Drive) (*share, error) {
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	switch {
	case err != nil || row == nil:
		return nil, err
	case !shareStateKept(row):
		return nil, util.Iif(row.CopyDirection == anorak_model.DriveCopyBack, ErrDriveShareCopyingBack, ErrDriveShareCopying)
	}
	s, err := openDriveShare(ctx, d.Scope())
	if err == nil && s == nil {
		return nil, ErrDriveStorageChanged // switched back meanwhile
	}
	return s, err
}

// checkDriveOnServer refuses a write to this server's Drive, in the transaction that commits it, when the Drive was
// connected to a share since the write began.
func checkDriveOnServer(ctx context.Context, scope anorak_model.DocScope) error {
	row, err := anorak_model.GetDriveStorage(ctx, scope)
	if err != nil {
		return err
	} else if row != nil {
		return ErrDriveStorageChanged
	}
	return nil
}

// shareAgain is a file that changed on the share while a write ran: the write starts over once, then answers final.
type shareAgain struct{ final error }

func (e *shareAgain) Error() string { return e.final.Error() }

// twice runs a write, once more when it meets a file changing on the share.
func twice(fn func() error) error {
	for try := 0; ; try++ {
		err := fn()
		again, ok := errors.AsType[*shareAgain](err)
		if !ok {
			return err
		} else if try == 1 {
			return again.final
		}
	}
}

// shareOp is one write to a Drive on a share, under the Drive's lock: what it leaves to do once the lock is released.
type shareOp struct {
	d        Drive
	w        DocWriter
	s        *share
	blobs    []string
	search   []*anorak_model.Doc
	signaled bool
	batch    int64   // the journal batch of this write's changes to the share
	inFolder string  // a folder delete's folder, as the Drive names it
	changes  []int64 // its journal rows, marked done when it is recorded
	held     []int64 // its pending write notes, which need the staged blob until settled
}

// shareRecordFails, in tests, fails the next records of writes after the share changed.
var shareRecordFails func() error

// journal notes a change before the share is called, so a record that fails after it is made later with the same doc.
func (op *shareOp) journal(ctx context.Context, c *anorak_model.DriveShareChange) error {
	c.StorageID, c.Batch, c.DoerID, c.TaskID = op.s.row.ID, op.batch, op.w.Doer.ID, op.w.taskID()
	if err := anorak_model.InsertDriveShareChange(ctx, c); err != nil {
		return err
	}
	op.batch = c.Batch
	op.changes = append(op.changes, c.ID)
	return nil
}

// shareRecordTimeout bounds a record once its caller can no longer stop it, as it holds the Drive's lock.
const shareRecordTimeout = 2 * time.Minute

// refused forgets a change the share refused before changing anything: nothing to record or to keep listings from.
// Kept when that fails, it is settled as any.
func (op *shareOp) refused(ctx context.Context, id int64) {
	if err := anorak_model.DeleteDriveShareChange(ctx, id); err != nil {
		log.Warn("%s drive storage %d: forget change %d: %v", logPrefix, op.s.row.ID, id, err)
		return
	}
	op.unsure(id)
	op.held = slices.DeleteFunc(op.held, func(c int64) bool { return c == id })
}

// unsure leaves a change out of the write's record, pending: its share call ended without saying whether it went
// through, which settle finds out.
func (op *shareOp) unsure(id int64) {
	op.changes = slices.DeleteFunc(op.changes, func(c int64) bool { return c == id })
}

// record runs the transaction recording what the write did on the share, and marks its journal rows done. The share
// has changed, so a caller giving up no longer stops it.
func (op *shareOp) record(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shareRecordTimeout)
	defer cancel()
	err := db.WithTx(ctx, func(ctx context.Context) error {
		if shareRecordFails != nil {
			if err := shareRecordFails(); err != nil {
				return err
			}
		}
		if err := fn(ctx); err != nil {
			return err
		}
		return anorak_model.DoneDriveShareChanges(ctx, op.changes, true)
	})
	if err == nil {
		op.held = slices.DeleteFunc(op.held, func(c int64) bool { return slices.Contains(op.changes, c) })
		op.changes = nil
	}
	return err
}

func (op *shareOp) finish(ctx context.Context) {
	removeDocBlobsWithNotice(ctx, op.blobs)
	pushDocSearch(op.search...)
	if op.signaled {
		noteDriveChange(op.d.Repo.ID)
	}
}

// reload reads the Drive and the writer again in a transaction, and checks the Drive is still on the same share.
func (op *shareOp) reload(ctx context.Context) (Drive, DocWriter, *anorak_model.DriveStorage, error) {
	d, w, err := reloadDocWriter(ctx, op.d, op.w)
	if err != nil {
		return d, w, nil, err
	}
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil {
		return d, w, nil, err
	} else if row == nil || row.ID != op.s.row.ID || row.Version != op.s.row.Version || !shareStateKept(row) {
		return d, w, nil, ErrDriveStorageChanged
	}
	return d, w, row, nil
}

// placeErr is what a write answers for an error of the share.
func (op *shareOp) placeErr(ctx context.Context, err error) error {
	if driveplace.Kind(err) == driveplace.ErrNoSpace {
		return op.full(ctx)
	}
	return noteShareError(ctx, op.s.row, err)
}

func (op *shareOp) full(ctx context.Context) error {
	free, err := op.s.place.Free(ctx)
	if err != nil {
		free = -1
	}
	return &ShareFullError{Free: free}
}

// stat is the share's entry at p, nil when there is none.
func (op *shareOp) stat(ctx context.Context, p string) (*driveplace.Entry, error) {
	e, err := op.s.place.Stat(ctx, p)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return nil, nil //nolint:nilnil // nil is "nothing there", which callers branch on
	} else if err != nil {
		return nil, op.placeErr(ctx, err)
	}
	noteShareOK(ctx, op.s.row)
	return &e, nil
}

// adopt brings one file's row in line with what the share has at the path at (its spelling there), as a listing would,
// in its own transaction: e nil when the share has no file there. It answers the row as it is now, nil when there is none.
func (op *shareOp) adopt(ctx context.Context, was *anorak_model.Doc, at string, e *driveplace.Entry) (*anorak_model.Doc, error) {
	var now *anorak_model.Doc
	var blobs []string // removed only once the transaction committed
	err := db.WithTx(ctx, func(ctx context.Context) error {
		d, _, row, err := op.reload(ctx)
		if err != nil {
			return err
		}
		if was != nil {
			if was, err = anorak_model.GetDoc(ctx, d.Scope(), was.ID); err != nil {
				return err
			} else if was != nil && was.Kind != docs.KindDoc {
				was = nil
			}
		}
		var change *anorak_model.DriveChange
		switch {
		case e == nil && was == nil:
			return nil
		case e == nil:
			var gone *anorak_model.Doc
			if gone, change, blobs, err = removeShareDoc(ctx, d.Scope(), was); err != nil {
				return err
			} else if gone == nil {
				now = was
			} else {
				op.search = append(op.search, gone)
			}
		default:
			if was != nil {
				at = was.SharePath()
			}
			f, err := newShareEntry(*e, at)
			if err != nil {
				return err
			}
			var changed *anorak_model.Doc
			if changed, change, blobs, err = applyShareFile(ctx, d, was, f); err != nil {
				return err
			}
			now = cmp.Or(changed, was)
			if changed != nil {
				op.search = append(op.search, changed)
			}
		}
		if change == nil {
			return nil
		}
		signaled, err := recordShareChanges(ctx, d, row, change)
		op.signaled = op.signaled || signaled
		return err
	})
	if err == nil {
		op.blobs = append(op.blobs, blobs...)
	}
	return now, err
}

// placeReadError is a read of the share that failed while its bytes were being kept.
type placeReadError struct{ err error }

func (e *placeReadError) Error() string { return e.err.Error() }

type placeReader struct{ r io.Reader }

func (r placeReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = &placeReadError{err}
	}
	return n, err
}

// keepsShareBytes reports whether the share's bytes of the doc's latest revision are to be kept before they change.
func keepsShareBytes(latest *anorak_model.DocRevision) bool {
	return latest != nil && !latest.Stored() && DocKeepsHistory(docs.KindDoc, latest.MediaType)
}

// keep reads the share's file, at the version token, into a stored blob, which becomes the content of its revision
// rev (the same revision number). A file changing meanwhile is shareAgain.
func (op *shareOp) keep(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision, token driveplace.Token) error {
	p := doc.SharePath()
	changing := &shareAgain{final: ErrDocShareChanged}
	f, e, err := op.s.place.Open(ctx, p)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return changing
	} else if err != nil {
		return op.placeErr(ctx, err)
	}
	if e.Token != token {
		_ = f.Close()
		return changing
	}
	blobPath := anorak_model.NewDocBlobPath(doc.Scope())
	hash := sha256.New()
	_, err = storage.AnorakDocs.Save(blobPath, io.TeeReader(placeReader{f}, hash), e.Size)
	_ = f.Close()
	if err == nil {
		err = storage.Sync(storage.AnorakDocs, blobPath)
	}
	if err != nil {
		removeDocBlob(blobPath)
		if re, ok := errors.AsType[*placeReadError](err); ok {
			return op.placeErr(ctx, re.err)
		}
		return err
	}
	if after, err := op.s.place.Stat(ctx, p); err != nil || after.Token != token {
		removeDocBlob(blobPath)
		if k := driveplace.Kind(err); k != nil && k != driveplace.ErrNotFound && k != driveplace.ErrChanged {
			return op.placeErr(ctx, err)
		}
		return changing
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	err = db.WithTx(ctx, func(ctx context.Context) error {
		n, err := db.GetEngine(ctx).ID(rev.ID).Where("content = ?", anorak_model.DocContentOnShare).Cols("content", "storage_path", "sha256").
			Update(&anorak_model.DocRevision{Content: anorak_model.DocContentStored, StoragePath: blobPath, SHA256: sum})
		if err == nil && n == 0 {
			err = changing
		}
		return err
	})
	if err != nil {
		removeDocBlob(blobPath)
		return err
	}
	rev.Content, rev.StoragePath, rev.SHA256 = anorak_model.DocContentStored, blobPath, sum
	return nil
}

// folder is a Drive folder as the share spells it (spellShareFolder), so a write never makes a second folder the
// Drive takes as the same, nor lands in a twin the listings skip. With create, missing folders are made, named in NFC.
func (op *shareOp) folder(ctx context.Context, folder string, create bool) (string, error) {
	if folder == "" {
		return "", nil
	}
	spelled, missing, err := spellShareFolder(ctx, op.s.place, folder)
	if errors.Is(err, ErrDocFolderClash) {
		return "", err
	} else if err != nil {
		return "", op.placeErr(ctx, err)
	}
	noteShareOK(ctx, op.s.row)
	if create {
		segs := strings.Split(spelled, "/")
		for i := len(segs) - missing; i < len(segs); i++ {
			if err := op.s.place.Mkdir(ctx, strings.Join(segs[:i+1], "/")); err != nil && driveplace.Kind(err) != driveplace.ErrExists {
				return "", op.placeErr(ctx, err)
			}
		}
	}
	return spelled, nil
}

// at is the Drive path p with its folder as the share spells it, where a new file of that name goes.
func (op *shareOp) at(ctx context.Context, p docs.Path, create bool) (docs.Path, error) {
	folder, err := op.folder(ctx, p.Folder, create)
	return docs.Path{Folder: folder, Name: p.Name}, err
}

// renamedToken is the token to record for a file Anorak just renamed on the share: the new one when the rename is
// all that changed (its size, modified time and file id are the same), else the old one, so the next listing records
// whatever else changed.
func renamedToken(was string, now driveplace.Token) string {
	var old driveplace.Token
	if json.Unmarshal([]byte(was), &old) != nil || old.Size != now.Size || old.ModTimeNs != now.ModTimeNs || old.FileID != now.FileID {
		return was
	}
	return shareTokenJSON(now)
}

// putShareDoc writes one file of a Drive on a share from a staged blob, which it records or removes.
func putShareDoc(ctx context.Context, d Drive, w DocWriter, s *share, p docs.Path, opts PutDocOptions, blob *docBlob, limits DriveLimits) (doc *anorak_model.Doc, rev *anorak_model.DocRevision, err error) {
	op := &shareOp{d: d, w: w, s: s}
	same, kept := false, false
	err = globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		if _, err := storage.AnorakDocs.Stat(blob.path); errors.Is(err, fs.ErrNotExist) {
			return ErrDocBlobGone
		} else if err != nil {
			return err
		}
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		if opts.Before != nil {
			if err := opts.Before(ctx); err != nil {
				return err
			}
		}
		err := twice(func() (err error) {
			doc, rev, same, kept, err = op.put(ctx, p, opts, blob, limits)
			return err
		})
		if err == nil && opts.Then != nil {
			opts.Then(ctx, doc, rev, same)
		}
		return err
	})
	if (!kept || err != nil) && len(op.held) == 0 {
		removeDocBlob(blob.path)
	}
	op.finish(ctx)
	if err != nil {
		return nil, nil, err
	}
	return doc, rev, nil
}

// put is one try of putShareDoc. kept says the blob is now a stored revision.
func (op *shareOp) put(ctx context.Context, p docs.Path, opts PutDocOptions, blob *docBlob, limits DriveLimits) (doc *anorak_model.Doc, rev *anorak_model.DocRevision, same, kept bool, err error) {
	scope := op.d.Scope()
	if err = db.WithTx(ctx, func(ctx context.Context) error {
		d, w, _, err := op.reload(ctx)
		if err != nil {
			return err
		}
		if opts.Recheck != nil {
			if err := opts.Recheck(ctx); err != nil {
				return err
			}
		}
		if opts.DocID != 0 {
			if doc, err = anorak_model.GetDoc(ctx, scope, opts.DocID); err != nil {
				return err
			} else if doc == nil || doc.Kind != docs.KindDoc {
				return ErrDocNotExist
			}
		} else if doc, err = anorak_model.GetDocByPath(ctx, scope, docs.KindDoc, 0, p.Lower()); err != nil {
			return err
		}
		return checkDocWriter(ctx, d, w, docs.KindDoc, doc, false)
	}); err != nil {
		return nil, nil, false, false, err
	}

	// 1. the share's file first: a version Anorak hasn't seen is recorded before anything else
	var target docs.Path // where it goes on the share
	if doc != nil {
		target = docs.Path{Folder: docsParent(doc.SharePath()), Name: path.Base(doc.SharePath())}
	} else if target, err = op.at(ctx, p, false); err != nil {
		return nil, nil, false, false, err
	} else if err = op.twinShown(ctx, target); err != nil {
		return nil, nil, false, false, err
	}
	e, err := op.stat(ctx, target.String())
	if err != nil {
		return nil, nil, false, false, err
	}
	outside := false
	switch {
	case e != nil && e.Dir:
		return nil, nil, false, false, ErrDocFolderClash
	case e != nil && (doc == nil || doc.ShareToken != shareTokenJSON(e.Token)):
		if doc, err = op.adopt(ctx, doc, target.String(), e); err != nil {
			return nil, nil, false, false, err
		}
		outside = true
	case e == nil && doc != nil:
		if _, err = op.adopt(ctx, doc, target.String(), nil); err != nil {
			return nil, nil, false, false, err
		} else if opts.DocID != 0 {
			return nil, nil, false, false, ErrDocNotExist
		}
		doc, outside = nil, true
	}
	var latest *anorak_model.DocRevision
	if doc != nil {
		if latest, err = anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID); err != nil {
			return nil, nil, false, false, err
		}
	}
	unseen := opts.ExpectSeen && doc != nil && doc.Outside != anorak_model.DocOutsideNone
	switch {
	case unseen || opts.BaseRevisionID != 0 && (doc == nil || doc.LatestRevisionID != opts.BaseRevisionID):
		if unseen || outside || latest != nil && latest.DoerID == 0 {
			if doc != nil && keepsShareBytes(latest) { // kept now, so another outside edit before the retry can't lose it
				if err = op.keep(ctx, doc, latest, e.Token); err != nil {
					return nil, nil, false, false, err
				}
			}
			return nil, nil, false, false, ErrDocShareConflict
		}
		return nil, nil, false, false, ErrDocConflict
	case opts.CreateOnly && doc != nil:
		return nil, nil, false, false, ErrDocExists
	case opts.restoring != 0 && doc != nil && doc.LatestRevisionID == opts.restoring: // the share's file as it is
		return doc, latest, true, false, nil
	case latest != nil && latest.Stored() && latest.SHA256 == blob.sha256:
		pruned, err := pruneDocRevisionsTx(ctx, doc)
		op.blobs = append(op.blobs, pruned...)
		return doc, latest, true, false, err
	}

	// 2. keep the share's bytes before they are overwritten, unless they are the mount's empty placeholder
	placeholder := opts.DropPlaceholder != 0 && latest != nil && latest.ID == opts.DropPlaceholder && latest.Size == 0
	if doc != nil && !placeholder && keepsShareBytes(latest) {
		if err = op.keep(ctx, doc, latest, e.Token); err != nil {
			return nil, nil, false, false, err
		}
	}

	// 3. write, if the share's file is still the version found
	mode, expect := driveplace.CreateOnly, (*driveplace.Token)(nil)
	if doc != nil {
		mode, expect = driveplace.Replace, &e.Token
	} else {
		if err = checkDocPaths(ctx, scope, docs.KindDoc, 0, p.Lower(), []string{p.Lower()}, nil); err != nil {
			return nil, nil, false, false, err
		}
		if target, err = op.at(ctx, p, true); err != nil {
			return nil, nil, false, false, err
		}
		if err = op.caseTwin(ctx, target, ""); err != nil {
			return nil, nil, false, false, err
		}
	}
	f, err := storage.AnorakDocs.Open(blob.path)
	if err != nil {
		return nil, nil, false, false, err
	}
	note := &anorak_model.DriveShareChange{
		Op: anorak_model.ShareChangeWrite, ToPath: target.String(),
		BlobPath: blob.path, SHA256: blob.sha256, Size: blob.size, MediaType: blob.mediaType, DropRevID: util.Iif(placeholder, opts.DropPlaceholder, 0),
	}
	if doc != nil {
		note.DocID = doc.ID
	}
	if err = op.journal(ctx, note); err != nil {
		_ = f.Close()
		return nil, nil, false, false, err
	}
	op.held = append(op.held, note.ID)
	written, err := op.s.place.Write(ctx, target.String(), f, limits.File, mode, expect)
	_ = f.Close()
	switch driveplace.Kind(err) {
	case nil:
	case driveplace.ErrChanged, driveplace.ErrExists, driveplace.ErrTooLarge:
		op.refused(ctx, note.ID)
	default:
		op.unsure(note.ID)
	}
	switch driveplace.Kind(err) {
	case nil:
	case driveplace.ErrChanged:
		return nil, nil, false, false, &shareAgain{final: ErrDocShareConflict}
	case driveplace.ErrExists:
		if e, serr := op.stat(ctx, target.String()); serr == nil && e != nil && !e.Dir {
			if _, serr = op.adopt(ctx, nil, target.String(), e); serr != nil {
				return nil, nil, false, false, serr
			}
		}
		return nil, nil, false, false, ErrDocExists
	case driveplace.ErrTooLarge:
		return nil, nil, false, false, &DriveLimitError{ErrDocTooLarge, limits.File}
	default:
		return nil, nil, false, false, op.placeErr(ctx, err)
	}
	noteShareOK(ctx, op.s.row)

	// 4. record what was written: a stored revision for a type that keeps history, else the share's
	var pruned []string
	err = op.record(ctx, func(ctx context.Context) error {
		d, _, err := reloadDocWriter(ctx, op.d, op.w)
		if err != nil {
			return err
		}
		var change *anorak_model.DriveChange
		if doc, rev, kept, pruned, change, err = recordShareWrite(ctx, d, op.w, note, shareTokenJSON(written.Token)); err != nil {
			return err
		} else if err = bumpDocSearch(ctx, doc); err != nil {
			return err
		}
		signaled, err := recordDriveChanges(ctx, d, op.w, change)
		op.signaled = op.signaled || signaled
		return err
	})
	if err != nil {
		op.noteWritten(ctx, note.ID, written.Token)
		return nil, nil, false, false, err // settle records it from its note, with the blob kept meanwhile
	}
	op.blobs = append(op.blobs, pruned...)
	op.search = append(op.search, doc)
	return doc, rev, false, kept, nil
}

// noteWritten saves the version a write left on the share once its record failed, so settle knows it went through;
// without it, settle knows it by its bytes.
func (op *shareOp) noteWritten(ctx context.Context, id int64, token driveplace.Token) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shareRecordTimeout)
	defer cancel()
	if err := anorak_model.SetDriveShareChangeToken(ctx, id, shareTokenJSON(token)); err != nil {
		log.Warn("%s drive storage %d: note the version written by change %d: %v", logPrefix, op.s.row.ID, id, err)
	}
}

// recordShareWrite records a file written on the share from a staged blob, in the caller's transaction, as its writer:
// a stored revision of the blob for a type that keeps history, else the share's, the row at the written version. It
// answers the blobs pruned and the Drive change to record.
func recordShareWrite(ctx context.Context, d Drive, w DocWriter, c *anorak_model.DriveShareChange, token string) (doc *anorak_model.Doc, rev *anorak_model.DocRevision, kept bool, pruned []string, change *anorak_model.DriveChange, err error) {
	activity := "changed"
	if c.DocID != 0 {
		if doc, err = anorak_model.GetDoc(ctx, d.Scope(), c.DocID); err != nil {
			return nil, nil, false, nil, nil, err
		} else if doc == nil {
			return nil, nil, false, nil, nil, ErrDocNotExist
		}
	} else {
		activity = "uploaded"
		doc = &anorak_model.Doc{OwnerID: d.ownerID(), RepoID: d.repoID(), Kind: docs.KindDoc, MediaType: c.MediaType, CreatorID: w.Doer.ID}
		if err := setDocSharePath(doc, c.ToPath); err != nil {
			return nil, nil, false, nil, nil, err
		}
		if err := db.Insert(ctx, doc); err != nil {
			return nil, nil, false, nil, nil, err
		}
	}
	kept = DocKeepsHistory(docs.KindDoc, c.MediaType)
	rev = &anorak_model.DocRevision{
		OwnerID: d.ownerID(), RepoID: d.repoID(), DocID: doc.ID, Number: doc.Revisions + 1, DoerID: w.Doer.ID, TaskID: w.taskID(),
		Size: c.Size, MediaType: c.MediaType, StoragePath: c.BlobPath, SHA256: c.SHA256,
	}
	if !kept {
		rev.StoragePath, rev.SHA256, rev.Content = anorak_model.ShareRevisionPath(doc.ID, rev.Number), "", anorak_model.DocContentOnShare
	}
	if err := db.Insert(ctx, rev); err != nil {
		return nil, nil, false, nil, nil, err
	}
	doc.MediaType, doc.Size, doc.LatestRevisionID, doc.Revisions = rev.MediaType, rev.Size, rev.ID, rev.Number
	doc.ShareToken, doc.Outside = token, anorak_model.DocOutsideNone
	if _, err := db.GetEngine(ctx).ID(doc.ID).Cols("media_type", "size", "latest_revision_id", "revisions", "share_token", "outside").Update(doc); err != nil {
		return nil, nil, false, nil, nil, err
	}
	if pruned, err = pruneDocRevisions(ctx, doc); err != nil {
		return nil, nil, false, nil, nil, err
	}
	if c.DropRevID != 0 {
		if ph, err := anorak_model.GetDocRevision(ctx, doc.ID, c.DropRevID); err != nil {
			return nil, nil, false, nil, nil, err
		} else if ph != nil && ph.Size == 0 {
			gone, err := anorak_model.DeleteDocRevisions(ctx, []*anorak_model.DocRevision{ph})
			if err != nil {
				return nil, nil, false, nil, nil, err
			}
			pruned = append(pruned, gone...)
		}
	}
	return doc, rev, kept, pruned, driveChange(doc, activity), nil
}

// twinShown refuses a new name whose folder's listing shows a file or folder of it by another case or Unicode form,
// as caseTwin does, recording that file first; the name's own file, when the listing shows that, is left to the write.
func (op *shareOp) twinShown(ctx context.Context, target docs.Path) error {
	list, err := op.s.place.List(ctx, target.Folder)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return nil
	} else if err != nil {
		return op.placeErr(ctx, err)
	}
	files, dirs, _ := classifyShareFolder(target.Folder, list)
	same := func(e shareEntry) bool { return shareKey(e.Name) == shareKey(target.Name) }
	if slices.ContainsFunc(dirs, same) {
		return ErrDocFolderClash
	} else if i := slices.IndexFunc(files, same); i >= 0 && files[i].Name != target.Name {
		if _, err := op.adopt(ctx, nil, files[i].spelled, &files[i].Entry); err != nil {
			return err
		}
		return ErrDocExists
	}
	return nil
}

// caseTwin refuses a new name whose file the share has under another case or Unicode form (other than skip), as the
// Drive would (a share that tells them apart has a second file then), and records that file first. One listing of
// the folder.
func (op *shareOp) caseTwin(ctx context.Context, target docs.Path, skip string) error {
	list, err := op.s.place.List(ctx, target.Folder)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return nil
	} else if err != nil {
		return op.placeErr(ctx, err)
	}
	for _, e := range list {
		if e.Name == target.Name || e.Name == skip || shareKey(e.Name) != shareKey(target.Name) {
			continue
		}
		if e.Dir {
			return ErrDocFolderClash
		} else if e.Kind != driveplace.KindFile {
			return ErrDocExists
		}
		if _, err := op.adopt(ctx, nil, path.Join(target.Folder, e.Name), &e); err != nil {
			return err
		}
		return ErrDocExists
	}
	return nil
}

func pruneDocRevisionsTx(ctx context.Context, doc *anorak_model.Doc) (pruned []string, err error) {
	err = db.WithTx(ctx, func(ctx context.Context) error {
		pruned, err = pruneDocRevisions(ctx, doc)
		return err
	})
	if err != nil {
		return nil, err
	}
	return pruned, nil
}

// fileOnShare is a file's row and its entry on the share, after recording a version found there: nil when the
// share no longer has it (its row then went as a listing would take it).
func (op *shareOp) fileOnShare(ctx context.Context, doc *anorak_model.Doc) (*anorak_model.Doc, *driveplace.Entry, error) {
	e, err := op.stat(ctx, doc.SharePath())
	if err != nil {
		return nil, nil, err
	}
	switch {
	case e == nil || e.Dir || e.Kind != driveplace.KindFile:
		_, err := op.adopt(ctx, doc, doc.SharePath(), nil)
		return nil, nil, err
	case doc.ShareToken != shareTokenJSON(e.Token):
		now, err := op.adopt(ctx, doc, doc.SharePath(), e)
		return now, e, err
	}
	return doc, e, nil
}

// moveShareDoc moves or renames a file of a Drive on a share: its bytes kept first, then renamed on the share if it
// is still the version found, where no file has the new name.
func moveShareDoc(ctx context.Context, d Drive, w DocWriter, s *share, docID int64, newPath func(*anorak_model.Doc) string, check func(*anorak_model.Doc) error) (doc *anorak_model.Doc, err error) {
	op := &shareOp{d: d, w: w, s: s}
	scope := d.Scope()
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		return twice(func() error {
			var p docs.Path
			if err := db.WithTx(ctx, func(ctx context.Context) error {
				d, w, _, err := op.reload(ctx)
				if err != nil {
					return err
				}
				if doc, err = anorak_model.GetDoc(ctx, scope, docID); err != nil {
					return err
				} else if doc == nil || doc.Kind != docs.KindDoc {
					return ErrDocNotExist
				}
				return checkDocWriter(ctx, d, w, docs.KindDoc, doc, false)
			}); err != nil {
				return err
			}
			now, e, err := op.fileOnShare(ctx, doc)
			if err != nil {
				return err
			} else if now == nil {
				return ErrDocNotExist
			}
			doc = now
			if check != nil {
				if err := check(doc); err != nil {
					return err
				}
			}
			if p, err = docs.NormalizePath(newPath(doc)); err != nil {
				return err
			} else if p.String() == doc.Path().String() {
				return nil
			}
			if err := checkDocPaths(ctx, scope, docs.KindDoc, 0, p.Lower(), []string{p.Lower()}, container.SetOf(doc.ID)); err != nil {
				return err
			}
			latest, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
			if err != nil {
				return err
			}
			if keepsShareBytes(latest) {
				if err := op.keep(ctx, doc, latest, e.Token); err != nil {
					return err
				}
			}
			to, err := op.at(ctx, p, true)
			if err != nil {
				return err
			}
			from := doc.SharePath()
			self := shareKey(from) == shareKey(to.String()) // by case only: a listing keeps the doc anyway
			if err := op.caseTwin(ctx, to, util.Iif(self, path.Base(from), "")); err != nil {
				return err
			}
			mode, err := op.renameMode(ctx, from, to.String(), e.Token)
			if err != nil {
				return err
			}
			change := &anorak_model.DriveShareChange{Op: anorak_model.ShareChangeMove, DocID: doc.ID, FromPath: from, ToPath: to.String(), Token: shareTokenJSON(e.Token)}
			if !self {
				if err := op.journal(ctx, change); err != nil {
					return err
				}
			}
			switch err := op.s.place.Rename(ctx, from, to.String(), mode, &e.Token); driveplace.Kind(err) {
			case nil:
			case driveplace.ErrChanged:
				op.refused(ctx, change.ID)
				return &shareAgain{final: ErrDocShareConflict}
			case driveplace.ErrExists:
				op.refused(ctx, change.ID)
				return ErrDocExists
			default:
				return op.placeErr(ctx, err)
			}
			token := doc.ShareToken
			if after, err := op.s.place.Stat(ctx, to.String()); err == nil {
				token = renamedToken(token, after.Token)
			}
			return op.record(ctx, func(ctx context.Context) error {
				d, _, err := reloadDocWriter(ctx, op.d, op.w)
				if err != nil {
					return err
				}
				oldPath := doc.Path().String()
				if err := setDocSharePath(doc, to.String()); err != nil {
					return err
				}
				doc.ShareToken = token
				if _, err := db.GetEngine(ctx).ID(doc.ID).Cols(append(docSharePathCols, "share_token")...).Update(doc); err != nil {
					return err
				}
				change := driveChange(doc, "moved")
				change.OldPath = oldPath
				signaled, err := recordDriveChanges(ctx, d, op.w, change)
				op.signaled = op.signaled || signaled
				if err != nil {
					return err
				}
				op.search = append(op.search, doc)
				return bumpDocSearch(ctx, doc)
			})
		})
	})
	op.finish(ctx)
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// shareFolderOf is a Drive folder as the share spells it (spellShareFolder): a row under it spelled in another folder
// (a twin the listings now skip, or one gone) is ErrDocShareChanged, which settleShareFolderRows clears; one spelled
// otherwise in the same folder (a share ignoring case) is fine. ErrDocNotExist when the share has no such folder.
func (op *shareOp) shareFolderOf(ctx context.Context, f docs.Path, under []*anorak_model.Doc) (string, error) {
	spelled, missing, err := spellShareFolder(ctx, op.s.place, f.String())
	switch {
	case (errors.Is(err, ErrDocFolderClash) || err == nil && missing > 0) && len(under) > 0:
		return spelledFolder(under[0].SharePath(), f.String()), nil // gone from the share, no twin either: its rows go as their files
	case errors.Is(err, ErrDocFolderClash) || err == nil && missing > 0:
		return "", ErrDocNotExist
	case err != nil:
		return "", op.placeErr(ctx, err)
	}
	for _, doc := range under {
		if strings.HasPrefix(doc.SharePath(), spelled+"/") {
			continue
		}
		same, err := sameShareFolder(ctx, op.s, spelled, spelledFolder(doc.SharePath(), spelled))
		switch {
		case err == nil && !same, errors.Is(err, errShareFolderUnsure), driveplace.Kind(err) == driveplace.ErrNotFound:
			return "", ErrDocShareChanged
		case err != nil:
			return "", op.placeErr(ctx, err)
		}
	}
	return spelled, nil
}

// settleShareFolderRows reads a folder of the share again, before its move or delete takes the Drive's lock, when a
// row under it is spelled in another folder than it (a twin sorting first appeared since), or may be, so the listing
// takes those rows out first.
func settleShareFolderRows(ctx context.Context, d Drive, s *share, f docs.Path) error {
	around, err := anorak_model.ListDocsAround(ctx, d.Scope(), docs.KindDoc, 0, f.Lower())
	if err != nil {
		return err
	}
	spelled, missing, err := spellShareFolder(ctx, s.place, f.String())
	if err != nil || missing > 0 {
		return nil // the locked part answers it
	}
	for _, doc := range docsUnder(around, f.Lower()) {
		if strings.HasPrefix(doc.SharePath(), spelled+"/") {
			continue
		}
		if same, err := sameShareFolder(ctx, s, spelled, spelledFolder(doc.SharePath(), spelled)); err != nil || !same {
			if _, err := reconcileShareFolder(ctx, d, f.String(), -1); err != nil && !errors.Is(err, ErrDocNotExist) {
				return err
			}
			return nil
		}
	}
	return nil
}

// moveShareFolder moves a folder of a Drive on a share with one rename there, where nothing has the new name, then
// its rows. Files added on the share meanwhile move with it; the next listing adds them.
func moveShareFolder(ctx context.Context, d Drive, w DocWriter, s *share, src, dst docs.Path, folderPrintWas string) (moved []*anorak_model.Doc, err error) {
	op := &shareOp{d: d, w: w, s: s}
	scope := d.Scope()
	if err := settleShareFolderRows(ctx, d, s, src); err != nil {
		return nil, err
	}
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		return twice(func() error {
			var around []*anorak_model.Doc
			if err := db.WithTx(ctx, func(ctx context.Context) error {
				d, w, _, err := op.reload(ctx)
				if err != nil {
					return err
				}
				if err := checkDocWriter(ctx, d, w, docs.KindDoc, nil, false); err != nil {
					return err
				}
				around, err = anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, src.Lower())
				return err
			}); err != nil {
				return err
			}
			under := docsUnder(around, src.Lower())
			if folderPrintWas != "" && folderPrintWas != DocFolderPrint(under) {
				return ErrDocConflict
			}
			from, err := op.shareFolderOf(ctx, src, under)
			if err != nil {
				return err
			}
			e, err := op.stat(ctx, from)
			if err != nil {
				return err
			} else if e == nil || !e.Dir {
				return ErrDocNotExist
			}
			if err := checkFolderPath(ctx, scope, dst.Lower()); err != nil {
				return err
			}
			to, err := op.at(ctx, dst, true)
			if err != nil {
				return err
			}
			if spelled, err := op.folder(ctx, to.String(), false); err != nil {
				return err
			} else if shareKey(spelled) != shareKey(from) {
				to.Name = path.Base(spelled) // a folder there by another case or form is that folder: the rename below refuses it
			}
			var targets []string
			var moving container.Set[int64]
			var changes []*anorak_model.DriveChange
			if moved, targets, moving, changes, err = folderMoveRows(under, src, to.String()); err != nil {
				return err
			}
			if len(targets) > 0 {
				if err := checkDocPaths(ctx, scope, docs.KindDoc, 0, dst.Lower(), targets, moving); err != nil {
					return err
				}
			}
			mode, err := op.renameMode(ctx, from, to.String(), e.Token)
			if err != nil {
				return err
			}
			change := &anorak_model.DriveShareChange{Op: anorak_model.ShareChangeMoveFolder, FromPath: from, ToPath: to.String(), Token: shareTokenJSON(e.Token)}
			if shareKey(from) != shareKey(to.String()) {
				if err := op.journal(ctx, change); err != nil {
					return err
				}
			}
			switch err := op.s.place.Rename(ctx, from, to.String(), mode, &e.Token); driveplace.Kind(err) {
			case nil:
			case driveplace.ErrChanged:
				op.refused(ctx, change.ID)
				return &shareAgain{final: ErrDocShareChanged}
			case driveplace.ErrExists:
				op.refused(ctx, change.ID)
				return ErrDocExists
			default:
				return op.placeErr(ctx, err)
			}
			return op.record(ctx, func(ctx context.Context) error {
				d, _, err := reloadDocWriter(ctx, op.d, op.w)
				if err != nil {
					return err
				}
				if err := saveFolderMove(ctx, moved); err != nil { // its files keep their tokens: a folder's rename doesn't change them
					return err
				}
				signaled, err := recordDriveChanges(ctx, d, op.w, changes...)
				op.signaled = op.signaled || signaled
				if err != nil {
					return err
				}
				op.search = append(op.search, moved...)
				return bumpDocSearch(ctx, moved...)
			})
		})
	})
	op.finish(ctx)
	return moved, err
}

// renameMode is how a rename from one path of the share to another runs: CreateOnly, or Replace when the target is
// the same file or folder by another case (a rename over itself), which is refused when the share has another one there.
func (op *shareOp) renameMode(ctx context.Context, from, to string, token driveplace.Token) (driveplace.WriteMode, error) {
	if shareKey(from) != shareKey(to) {
		return driveplace.CreateOnly, nil
	}
	e, err := op.stat(ctx, to)
	switch {
	case err != nil:
		return driveplace.CreateOnly, err
	case e == nil:
		return driveplace.CreateOnly, nil
	case e.Token != token:
		return driveplace.CreateOnly, ErrDocExists
	}
	return driveplace.Replace, nil
}

// checkFolderPath refuses a folder at a lowercase path where a file is, or in a folder that is a file.
func checkFolderPath(ctx context.Context, scope anorak_model.DocScope, lower string) error {
	around, err := anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, lower)
	if err != nil {
		return err
	}
	for _, doc := range around {
		if doc.LowerPath == lower || strings.HasPrefix(lower, doc.LowerPath+"/") {
			return ErrDocFolderClash
		}
	}
	return nil
}

// docsUnder is the docs of around under the lowercase folder.
func docsUnder(around []*anorak_model.Doc, lower string) []*anorak_model.Doc {
	under := make([]*anorak_model.Doc, 0, len(around))
	for _, d := range around {
		if strings.HasPrefix(d.LowerPath, lower+"/") {
			under = append(under, d)
		}
	}
	return under
}

// binShareDocs takes docs removed from the share out of the Drive as one delete (group, 0 for a new one), in the
// caller's transaction: to
// Deleted files with their latest kept version when Anorak keeps one (later versions of the share's go), else for
// good. It answers the docs that went to Deleted files and the blobs to remove.
func binShareDocs(ctx context.Context, w DocWriter, folder string, group int64, list []*anorak_model.Doc) ([]*anorak_model.Doc, []string, error) {
	var binned []*anorak_model.Doc
	var blobs []string
	now := timeutil.TimeStampNow()
	for _, doc := range list {
		revisions, err := anorak_model.ListDocRevisions(ctx, doc.ID)
		if err != nil {
			return nil, nil, err
		}
		kept := slices.IndexFunc(revisions, func(r *anorak_model.DocRevision) bool { return r.Stored() })
		if kept < 0 {
			paths, err := anorak_model.DeleteDocRows(ctx, doc)
			if err != nil {
				return nil, nil, err
			}
			blobs = append(blobs, paths...)
			continue
		}
		paths, err := anorak_model.DeleteDocRevisions(ctx, revisions[:kept])
		if err != nil {
			return nil, nil, err
		}
		blobs = append(blobs, paths...)
		latest := revisions[kept]
		if group == 0 {
			group = doc.ID
		}
		doc.LatestRevisionID, doc.Revisions, doc.Size, doc.MediaType = latest.ID, latest.Number, latest.Size, latest.MediaType
		doc.Kind, doc.LowerPath, doc.DeletedUnix, doc.DeleterID, doc.DeleterTaskID = docs.KindBin, doc.BinPath(), now, w.Doer.ID, w.taskID()
		doc.DeleteGroup, doc.DeletedFolder, doc.DeletedOnShare, doc.ShareToken, doc.Outside = group, folder, false, "", anorak_model.DocOutsideNone
		doc.ShareSpelled = ""
		if _, err := db.GetEngine(ctx).ID(doc.ID).NoAutoTime().Cols("latest_revision_id", "revisions", "size", "media_type", "kind", "lower_path",
			"deleted_unix", "deleter_id", "deleter_task_id", "delete_group", "deleted_folder", "deleted_on_share", "share_token", "outside", "share_spelled").Update(doc); err != nil {
			return nil, nil, err
		}
		if err := anorak_model.MarkDocSearchDeleted(ctx, doc.ID); err != nil {
			return nil, nil, err
		}
		binned = append(binned, doc)
	}
	return binned, blobs, nil
}

// removeShareFile removes one file from the share, its bytes kept first unless forGood: it answers the doc as removed,
// nil when the share no longer had it (its row then went as a listing would take it), or with kept the file stayed
// because it kept changing.
func (op *shareOp) removeShareFile(ctx context.Context, doc *anorak_model.Doc, forGood bool, check func(*anorak_model.Doc) error) (removed *anorak_model.Doc, kept bool, err error) {
	err = twice(func() error {
		now, e, err := op.fileOnShare(ctx, doc)
		if err != nil || now == nil {
			removed = nil
			return err
		}
		removed = now
		if check != nil {
			if err := check(now); err != nil {
				return err
			}
		}
		latest, err := anorak_model.GetDocRevision(ctx, now.ID, now.LatestRevisionID)
		if err != nil {
			return err
		}
		if !forGood && keepsShareBytes(latest) {
			if err := op.keep(ctx, now, latest, e.Token); err != nil {
				return err
			}
		}
		change := &anorak_model.DriveShareChange{
			Op: util.Iif(forGood, anorak_model.ShareChangeRemoveGone, anorak_model.ShareChangeRemove), DocID: now.ID, FromPath: now.SharePath(),
			Folder: op.inFolder, Token: shareTokenJSON(e.Token),
		}
		if err := op.journal(ctx, change); err != nil {
			return err
		}
		switch err := op.s.place.Remove(ctx, now.SharePath(), &e.Token); driveplace.Kind(err) {
		case nil, driveplace.ErrNotFound:
			return nil
		case driveplace.ErrChanged:
			op.refused(ctx, change.ID)
			return &shareAgain{final: ErrDocShareChanged}
		default:
			op.unsure(change.ID) // a folder delete records the files before it: this one is settled later
			return op.placeErr(ctx, err)
		}
	})
	if errors.Is(err, ErrDocShareChanged) {
		return nil, true, nil
	}
	return removed, false, err
}

// deleteShareDoc deletes a file of a Drive on a share: from the share, then to Deleted files as deleteDoc does, or with
// forGood (a move to another Drive that copied it there) its rows too.
func deleteShareDoc(ctx context.Context, d Drive, w DocWriter, s *share, docID int64, forGood bool, check func(*anorak_model.Doc) error) error {
	op := &shareOp{d: d, w: w, s: s}
	scope := d.Scope()
	err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		var doc *anorak_model.Doc
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			d, w, _, err := op.reload(ctx)
			if err != nil {
				return err
			}
			if doc, err = anorak_model.GetDoc(ctx, scope, docID); err != nil {
				return err
			} else if doc == nil || doc.Kind != docs.KindDoc {
				return ErrDocNotExist
			}
			return checkDocWriter(ctx, d, w, docs.KindDoc, doc, true)
		}); err != nil {
			return err
		}
		removed, kept, err := op.removeShareFile(ctx, doc, forGood, check)
		if kept {
			return ErrDocShareChanged
		} else if err != nil || removed == nil {
			return err
		} else if forGood {
			return op.recordGone(ctx, removed)
		}
		return op.recordRemoved(ctx, "", []*anorak_model.Doc{removed})
	})
	op.finish(ctx)
	return err
}

// recordRemoved records files Anorak removed from the share as one delete.
func (op *shareOp) recordRemoved(ctx context.Context, folder string, removed []*anorak_model.Doc) error {
	if len(removed) == 0 {
		return nil
	}
	var blobs []string
	err := op.record(ctx, func(ctx context.Context) error {
		d, _, err := reloadDocWriter(ctx, op.d, op.w)
		if err != nil {
			return err
		}
		blobs, err = op.binRemoved(ctx, d, op.w, folder, 0, removed)
		return err
	})
	if err == nil {
		op.blobs = append(op.blobs, blobs...)
	}
	return err
}

// binRemoved takes files w removed from the share to Deleted files as one delete, in the caller's transaction,
// answering the blobs to remove once it commits.
func (op *shareOp) binRemoved(ctx context.Context, d Drive, w DocWriter, folder string, group int64, removed []*anorak_model.Doc) ([]string, error) {
	changes := make([]*anorak_model.DriveChange, 0, len(removed))
	for _, doc := range removed {
		changes = append(changes, driveChange(doc, "deleted"))
	}
	signaled, err := recordDriveChanges(ctx, d, w, changes...)
	op.signaled = op.signaled || signaled
	if err != nil {
		return nil, err
	}
	op.search = append(op.search, removed...)
	_, blobs, err := binShareDocs(ctx, w, folder, group, removed)
	return blobs, err
}

// recordGone records a file Anorak removed from the share for good: its rows and kept blobs go.
func (op *shareOp) recordGone(ctx context.Context, doc *anorak_model.Doc) error {
	var blobs []string
	err := op.record(ctx, func(ctx context.Context) error {
		d, _, err := reloadDocWriter(ctx, op.d, op.w)
		if err != nil {
			return err
		}
		blobs, err = op.dropGone(ctx, d, op.w, doc)
		return err
	})
	if err == nil {
		op.blobs = append(op.blobs, blobs...)
	}
	return err
}

// dropGone drops the rows of a file w removed from the share for good, in the caller's transaction.
func (op *shareOp) dropGone(ctx context.Context, d Drive, w DocWriter, doc *anorak_model.Doc) ([]string, error) {
	signaled, err := recordDriveChanges(ctx, d, w, driveChange(doc, "deleted"))
	op.signaled = op.signaled || signaled
	if err != nil {
		return nil, err
	}
	op.search = append(op.search, doc)
	return anorak_model.DeleteDocRows(ctx, doc)
}

// deleteShareFolder deletes a folder of a Drive on a share: each of its files as deleteShareDoc does, then the
// folders left empty, only those in seen (relative to it, as the share spells them) unless seen is nil. Files and folders added on the share
// meanwhile stay, with their folders: kept says so.
func deleteShareFolder(ctx context.Context, d Drive, w DocWriter, s *share, f docs.Path, folderPrintWas string, seen []string) (removed []*anorak_model.Doc, kept bool, err error) {
	op := &shareOp{d: d, w: w, s: s}
	scope := d.Scope()
	if err := settleShareFolderRows(ctx, d, s, f); err != nil {
		return nil, false, err
	}
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		var under []*anorak_model.Doc
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			d, w, _, err := op.reload(ctx)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, d, w, docs.KindDoc, nil, true); err != nil {
				return err
			}
			around, err := anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, f.Lower())
			under = docsUnder(around, f.Lower())
			return err
		}); err != nil {
			return err
		}
		if folderPrintWas != "" && folderPrintWas != DocFolderPrint(under) {
			return ErrDocConflict
		}
		spelled, err := op.shareFolderOf(ctx, f, under)
		if err != nil {
			return err
		}
		slices.SortFunc(under, func(a, b *anorak_model.Doc) int { return strings.Compare(a.LowerPath, b.LowerPath) })
		op.inFolder = norm.NFC.String(spelled)
		var failed error
		for _, doc := range under {
			gone, stayed, err := op.removeShareFile(ctx, doc, false, nil)
			if err != nil {
				failed = err
				break
			}
			kept = kept || stayed
			if gone != nil {
				removed = append(removed, gone)
			}
		}
		if err := op.recordRemoved(ctx, op.inFolder, removed); err != nil {
			return err
		} else if failed != nil {
			return failed
		}
		var known map[string]bool
		if seen != nil {
			known = make(map[string]bool, len(seen))
			for _, rel := range seen {
				known[rel] = true
			}
		}
		left, err := op.removeEmptyFolders(ctx, spelled, "", known)
		kept = kept || left
		return err
	})
	op.finish(ctx)
	return removed, kept, err
}

// removeEmptyFolders removes a folder of the share and the folders under it, deepest first, where they are empty and,
// when known isn't nil, known by their path below the first folder. It answers whether any stayed, holding
// something Anorak doesn't remove.
func (op *shareOp) removeEmptyFolders(ctx context.Context, folder, rel string, known map[string]bool) (bool, error) {
	list, err := op.s.place.List(ctx, folder)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return false, nil
	} else if err != nil {
		return false, op.placeErr(ctx, err)
	}
	left := false
	for _, e := range list {
		subRel := path.Join(rel, e.Name)
		if e.Kind != driveplace.KindDir || known != nil && !known[subRel] { // unseen: made meanwhile, or a case twin the listing skipped
			left = true
			continue
		}
		sub, err := op.removeEmptyFolders(ctx, path.Join(folder, e.Name), subRel, known)
		if err != nil {
			return false, err
		}
		left = left || sub
	}
	if left {
		return true, nil
	}
	switch err := op.s.place.RemoveDir(ctx, folder); driveplace.Kind(err) {
	case nil, driveplace.ErrNotFound:
		return false, nil
	case driveplace.ErrOther: // not empty: added meanwhile
		return true, nil
	default:
		return false, op.placeErr(ctx, err)
	}
}

// restoreShareBin puts docs in Deleted files back onto the share, each as a new file at its path: nothing is
// replaced, and a name the share has now refuses them all.
func restoreShareBin(ctx context.Context, d Drive, w DocWriter, s *share, id int64, to string, group bool) (restored []*anorak_model.Doc, err error) {
	op := &shareOp{d: d, w: w, s: s}
	scope := d.Scope()
	var already []*anorak_model.Doc
	err = globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		if _, err := op.settle(ctx); err != nil {
			return err
		}
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			d, w, _, err := op.reload(ctx)
			if err != nil {
				return err
			}
			return checkDocWriter(ctx, d, w, docs.KindDoc, nil, false) // before a retry is answered from the journal
		}); err != nil {
			return err
		}
		done, left, err := op.restoredAlready(ctx, id)
		if err != nil {
			return err
		} else if done != nil && len(left) == 0 {
			restored = done // a retry of a restore whose record failed, finished since
			return nil
		} else if done != nil {
			id, already = left[0], done // its files that weren't written yet go back now with the rest of their group
		}
		var paths []docs.Path
		var revs []*anorak_model.DocRevision
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			d, w, _, err := op.reload(ctx)
			if err != nil {
				return err
			}
			doc, err := GetBinDoc(ctx, d, id)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, d, w, docs.KindDoc, nil, false); err != nil {
				return err
			}
			if restored, paths, err = binRestoreTargets(ctx, scope, doc, to, group); err != nil {
				return err
			}
			for _, r := range restored {
				rev, err := anorak_model.GetDocRevision(ctx, r.ID, r.LatestRevisionID)
				if err != nil {
					return err
				} else if rev == nil || !rev.Stored() {
					return ErrDocNoContent
				}
				revs = append(revs, rev)
			}
			return nil
		}); err != nil {
			return err
		}
		for i, p := range paths {
			at, err := op.at(ctx, p, false)
			if err != nil {
				return err
			}
			if e, err := op.stat(ctx, at.String()); err != nil {
				return err
			} else if e != nil {
				return ErrDocShareNameTaken
			}
			if err := op.caseTwin(ctx, at, ""); errors.Is(err, ErrDocExists) || errors.Is(err, ErrDocFolderClash) {
				return ErrDocShareNameTaken
			} else if err != nil {
				return err
			}
			paths[i] = at
		}
		changes := make([]*anorak_model.DriveShareChange, len(paths))
		for i, p := range paths { // every file's row first, so a stop partway leaves the rest of the restore known
			changes[i] = &anorak_model.DriveShareChange{Op: anorak_model.ShareChangeRestore, DocID: restored[i].ID, ToPath: p.String()}
			if err := op.journal(ctx, changes[i]); err != nil {
				return err
			}
		}
		tokens := make([]string, 0, len(paths))
		var written []docs.Path
		var writtenTokens []driveplace.Token
		undo := func() {
			for i, p := range written {
				_ = op.s.place.Remove(ctx, p.String(), &writtenTokens[i])
			}
		}
		for i, p := range paths {
			at, err := op.at(ctx, p, true)
			if err != nil {
				undo()
				return err
			}
			change := changes[i]
			e, err := op.writeBlob(ctx, at.String(), revs[i].StoragePath)
			if err != nil {
				if errors.Is(err, ErrDocShareNameTaken) { // still one of this restore, which a retry tries again
					if err := anorak_model.SkipDriveShareChange(ctx, change.ID); err != nil {
						log.Warn("%s drive storage %d: drop change %d: %v", logPrefix, op.s.row.ID, change.ID, err)
					}
					op.unsure(change.ID)
				}
				undo()
				return err
			}
			paths[i] = at
			written, writtenTokens = append(written, at), append(writtenTokens, e.Token)
			tokens = append(tokens, shareTokenJSON(e.Token))
			if err := anorak_model.SetDriveShareChangeToken(ctx, change.ID, tokens[i]); err != nil { // so a failed record is finished later
				undo()
				return err
			}
		}
		return op.record(ctx, func(ctx context.Context) error {
			d, _, err := reloadDocWriter(ctx, op.d, op.w)
			if err != nil {
				return err
			}
			changes, err := restoreBinRows(ctx, restored, paths, tokens)
			if err != nil {
				return err
			}
			signaled, err := recordDriveChanges(ctx, d, op.w, changes...)
			op.signaled = op.signaled || signaled
			if err != nil {
				return err
			}
			op.search = append(op.search, restored...)
			return bumpDocSearch(ctx, restored...)
		})
	})
	op.finish(ctx)
	if err != nil {
		return nil, err
	}
	return append(already, restored...), nil
}

// restoredAlready is, when id was put back by a restore recorded in the last minutes, the docs it put back that are
// still in the Drive, and those of the same restore still in Deleted files; nil when id is in Deleted files.
func (op *shareOp) restoredAlready(ctx context.Context, id int64) (back []*anorak_model.Doc, left []int64, err error) {
	scope := op.d.Scope()
	if doc, err := anorak_model.GetDoc(ctx, scope, id); err != nil || doc == nil || doc.Kind != docs.KindDoc {
		return nil, nil, err
	}
	ids, rest, err := anorak_model.RestoredDriveShareBatch(ctx, op.s.row.ID, id)
	if err != nil || len(ids) == 0 {
		return nil, nil, err
	}
	for _, docID := range append(ids, rest...) {
		doc, err := anorak_model.GetDoc(ctx, scope, docID)
		switch {
		case err != nil:
			return nil, nil, err
		case doc == nil:
		case doc.Kind == docs.KindDoc && slices.Contains(ids, docID):
			back = append(back, doc)
		case doc.Kind == docs.KindBin && slices.Contains(rest, docID):
			left = append(left, docID)
		}
	}
	return back, left, nil
}

// writeBlob writes a stored blob to the share as a new file at p.
func (op *shareOp) writeBlob(ctx context.Context, p, blobPath string) (driveplace.Entry, error) {
	f, err := storage.AnorakDocs.Open(blobPath)
	if err != nil {
		return driveplace.Entry{}, err
	}
	defer f.Close()
	e, err := op.s.place.Write(ctx, p, f, -1, driveplace.CreateOnly, nil)
	switch driveplace.Kind(err) {
	case nil:
		return e, nil
	case driveplace.ErrExists:
		return e, ErrDocShareNameTaken
	}
	return e, op.placeErr(ctx, err)
}

// MakeDriveFolder makes a folder in the Drive, answering its path as the Drive spells it. On a share it is made
// there and shows while empty; on this server a folder is made by the files put in it, so there is nothing to keep.
func MakeDriveFolder(ctx context.Context, d Drive, w DocWriter, folder string) (string, error) {
	p, err := docs.NormalizePath(folder)
	if err != nil {
		return "", err
	}
	if err := checkDocWriter(ctx, d, w, docs.KindDoc, nil, false); err != nil {
		return "", err
	}
	if err := checkFolderPath(ctx, d.Scope(), p.Lower()); err != nil {
		return "", err
	}
	s, err := driveWriteTarget(ctx, d)
	if err != nil || s == nil {
		return p.String(), err
	}
	defer s.Close()
	op := &shareOp{d: d, w: w, s: s}
	var spelled string
	err = globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			_, _, _, err := op.reload(ctx)
			return err
		}); err != nil {
			return err
		}
		spelled, err = op.folder(ctx, p.String(), true)
		return err
	})
	return norm.NFC.String(spelled), err
}
