// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"
)

// The journal of a Drive's share (issue 1193, docs/anorak/design.md
// "Writing to a share"): a write notes each upload or edit, move, removal and restore before it calls the share and
// marks it done when it records it; an upload's or edit's note keeps its staged blob until then. A note still pending is a change whose record failed, or that the share may or may not have made;
// settle looks it up on the share and records it with the same doc, so the doc keeps its ID and history.

// shareChangeWent is a pending change with what the share has now.
type shareChangeWent struct {
	c     *anorak_model.DriveShareChange
	went  bool             // the share made it
	never bool             // the share shows it was never made: the file or folder is still at its version, the target free
	to    driveplace.Entry // a move's or restore's file there now
	token string           // the token a restore records
}

// A change settle can't record is left to the listings after this many tries over at least this long since the first,
// so a passing outage never drops one, and one that can never be recorded doesn't stop the Drive's writes for good.
const (
	shareSettleTries  = 3
	shareSettleGiveUp = 60 * 60
)

// settle records the pending changes of the Drive's share, under its lock with no transaction open: each that went
// through is recorded as its write would have, by its writer, and the others are dropped, which the listings then
// take as found. A share error, or a record that fails (kept for later, dropped after shareSettleTries), stops it. It
// answers the changes it found were never made.
func (op *shareOp) settle(ctx context.Context) (container.Set[int64], error) {
	pending, err := anorak_model.ListPendingDriveShareChanges(ctx, op.s.row.ID)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	never := container.Set[int64]{}
	for len(pending) > 0 {
		n := 1
		for n < len(pending) && pending[n].Batch == pending[0].Batch {
			n++
		}
		batch := pending[:n]
		pending = pending[n:]
		looked := make([]shareChangeWent, 0, len(batch))
		ids := make([]int64, 0, len(batch))
		for _, c := range batch {
			w, err := op.lookUp(ctx, c)
			if err != nil {
				return never, err
			}
			looked, ids = append(looked, w), append(ids, c.ID)
			if w.never {
				never.Add(c.ID)
			}
		}
		var search []*anorak_model.Doc
		var blobs []string
		err := db.WithTx(ctx, func(ctx context.Context) error {
			if shareRecordFails != nil {
				if err := shareRecordFails(); err != nil {
					return err
				}
			}
			var err error
			if search, blobs, err = op.settleBatch(ctx, looked); err != nil {
				return err
			}
			var recorded, dropped []int64
			for _, w := range looked {
				if w.went {
					recorded = append(recorded, w.c.ID)
				} else {
					dropped = append(dropped, w.c.ID)
				}
			}
			if err := anorak_model.DoneDriveShareChanges(ctx, recorded, true); err != nil {
				return err
			}
			if err := anorak_model.DoneDriveShareChanges(ctx, dropped, false); err != nil {
				return err
			}
			unheld, err := unheldBlobs(ctx, batch)
			blobs = append(blobs, unheld...)
			return err
		})
		if err == nil {
			op.search = append(op.search, search...)
			op.blobs = append(op.blobs, blobs...)
			continue
		}
		if batch[0].Tries+1 < shareSettleTries || batch[0].FailedUnix == 0 || timeutil.TimeStampNow()-batch[0].FailedUnix < shareSettleGiveUp {
			if ferr := anorak_model.FailedDriveShareChanges(ctx, ids); ferr != nil {
				log.Error("%s drive storage %d: count a failed record of changes %v: %v", logPrefix, op.s.row.ID, ids, ferr)
			}
			return never, err
		}
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			if err := anorak_model.DoneDriveShareChanges(ctx, ids, false); err != nil {
				return err
			}
			var uerr error
			blobs, uerr = unheldBlobs(ctx, batch)
			return uerr
		}); err != nil {
			return never, err
		}
		log.Warn("%s drive storage %d: changes %v made on the share couldn't be recorded, left to the listings (staged files removed: %v): %v", logPrefix, op.s.row.ID, ids, blobs, err)
		op.blobs = append(op.blobs, blobs...)
	}
	return never, nil
}

// settleDriveShare settles the Drive's pending changes, under its lock, before its share is left: a copy back or a
// switch back reads its rows as they are.
func settleDriveShare(ctx context.Context, d Drive, row *anorak_model.DriveStorage) error {
	if pending, err := anorak_model.ListPendingDriveShareChanges(ctx, row.ID); err != nil || len(pending) == 0 {
		return err
	}
	s, err := openDriveShare(ctx, d.Scope())
	if err != nil || s == nil {
		return err
	}
	defer s.Close()
	op := &shareOp{d: d, s: s}
	_, err = op.settle(ctx)
	op.finish(ctx)
	return err
}

// lookUp asks the share whether a pending change went through.
func (op *shareOp) lookUp(ctx context.Context, c *anorak_model.DriveShareChange) (shareChangeWent, error) {
	w := shareChangeWent{c: c, token: c.Token}
	var from, to *driveplace.Entry
	var err error
	if c.FromPath != "" {
		if from, err = op.stat(ctx, c.FromPath); err != nil {
			return w, err
		}
	}
	if c.ToPath != "" {
		if to, err = op.stat(ctx, c.ToPath); err != nil {
			return w, err
		}
	}
	isFile := func(e *driveplace.Entry) bool { return e != nil && !e.Dir && e.Kind == driveplace.KindFile }
	unchanged := from != nil && c.Token == shareTokenJSON(from.Token) && to == nil
	switch c.Op {
	case anorak_model.ShareChangeMove:
		w.went, w.never = from == nil && isFile(to) && sameShareFile(c.Token, to.Token), unchanged
	case anorak_model.ShareChangeMoveFolder:
		w.went, w.never = from == nil && to != nil && to.Dir && sameShareFile(c.Token, to.Token), unchanged
	case anorak_model.ShareChangeRemove, anorak_model.ShareChangeRemoveGone:
		w.went, w.never = from == nil, from != nil && c.Token == shareTokenJSON(from.Token)
	case anorak_model.ShareChangeWrite:
		switch {
		case c.Token != "": // the share answered the write: recorded whatever is there now, which the next listing takes on top
			w.went = true
		case !isFile(to):
			w.never = to == nil
		default: // written, its version not noted, or the call ended unsure: the file is the write's when it has its bytes
			if w.went, err = op.holdsBytes(ctx, c.ToPath, *to, c.SHA256, c.Size); err != nil {
				return w, err
			}
			w.token = shareTokenJSON(to.Token)
		}
	case anorak_model.ShareChangeRestore: // never "never": an undone restore's file was there for a while
		switch {
		case !isFile(to):
		case c.Token != "":
			w.went = sameShareFile(c.Token, to.Token)
		default: // written, its token not saved: the file is the restore's when it has the kept version's bytes
			if w.went, err = op.holdsKept(ctx, c.DocID, c.ToPath, *to); err != nil {
				return w, err
			}
			w.token = shareTokenJSON(to.Token)
		}
	}
	if to != nil {
		w.to = *to
	}
	return w, nil
}

// holdsKept reports whether the share's file at p, found as e, has the bytes of the doc's latest kept version.
func (op *shareOp) holdsKept(ctx context.Context, docID int64, p string, e driveplace.Entry) (bool, error) {
	doc, err := anorak_model.GetDoc(ctx, op.d.Scope(), docID)
	if err != nil || doc == nil {
		return false, err
	}
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil || rev == nil || !rev.Stored() {
		return false, err
	}
	return op.holdsBytes(ctx, p, e, rev.SHA256, rev.Size)
}

// holdsBytes reports whether the share's file at p, found as e, has the bytes of the given SHA-256 and size, and held
// still while read.
func (op *shareOp) holdsBytes(ctx context.Context, p string, e driveplace.Entry, sum string, size int64) (bool, error) {
	if e.Size != size {
		return false, nil
	}
	f, opened, err := op.s.place.Open(ctx, p)
	if driveplace.Kind(err) == driveplace.ErrNotFound {
		return false, nil
	} else if err != nil {
		return false, op.placeErr(ctx, err)
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return false, op.placeErr(ctx, err)
	}
	after, err := op.stat(ctx, p)
	if err != nil {
		return false, err
	}
	return opened.Token == e.Token && after != nil && after.Token == e.Token && hex.EncodeToString(hash.Sum(nil)) == sum, nil
}

// sameShareFile reports whether the share's file or folder now is the one a token was taken of: the same file id
// where the share has them, else the same version.
func sameShareFile(was string, now driveplace.Token) bool {
	var old driveplace.Token
	if json.Unmarshal([]byte(was), &old) != nil {
		return false
	} else if old.FileID != "" && now.FileID != "" {
		return old.FileID == now.FileID
	}
	return old == now
}

// settleBatch records one write's changes that went through, in the caller's transaction, answering the docs whose
// search needs a push and the blobs to remove once it commits. A change whose path is taken now is dropped alone.
func (op *shareOp) settleBatch(ctx context.Context, batch []shareChangeWent) (search []*anorak_model.Doc, blobs []string, err error) {
	row, err := anorak_model.GetDriveStorage(ctx, op.d.Scope())
	if err != nil || row == nil || row.ID != op.s.row.ID {
		return nil, nil, err // switched back meanwhile: its changes go with the row
	}
	d, err := reloadShareDrive(ctx, op.d)
	if err != nil {
		return nil, nil, err
	}
	first := batch[0].c
	w := DocWriter{Doer: &user_model.User{ID: first.DoerID}}
	if first.TaskID != 0 {
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, first.TaskID)
		if err != nil {
			return nil, nil, err
		} else if has {
			w.Task = task
		}
	}
	scope := d.Scope()
	taken := func(err error) bool {
		return errors.Is(err, ErrDocExists) || errors.Is(err, ErrDocFolderClash) || errors.Is(err, docs.ErrPath)
	}
	var removed []*anorak_model.Doc
	var changes []*anorak_model.DriveChange
	for i := range batch {
		x := &batch[i]
		if !x.went {
			continue
		}
		c := x.c
		if c.Op == anorak_model.ShareChangeWrite {
			doc, pruned, change, err := settleWrite(ctx, d, w, x)
			if err != nil {
				return nil, nil, err
			} else if doc != nil {
				search, blobs, changes = append(search, doc), append(blobs, pruned...), append(changes, change)
			}
			continue
		}
		if c.Op == anorak_model.ShareChangeMoveFolder {
			src, err := docs.NormalizePath(c.FromPath)
			if err != nil {
				return nil, nil, err
			}
			around, err := anorak_model.ListDocsAround(ctx, scope, docs.KindDoc, 0, src.Lower())
			if err != nil {
				return nil, nil, err
			}
			moved, targets, moving, moves, err := folderMoveRows(docsUnder(around, src.Lower()), src, c.ToPath)
			if err == nil && len(moved) > 0 {
				err = checkDocPaths(ctx, scope, docs.KindDoc, 0, lowerSharePath(c.ToPath), targets, moving)
			}
			if taken(err) {
				x.went = false
				continue
			} else if err != nil {
				return nil, nil, err
			}
			if err := saveFolderMove(ctx, moved); err != nil {
				return nil, nil, err
			}
			changes, search = append(changes, moves...), append(search, moved...)
			continue
		}
		doc, err := anorak_model.GetDoc(ctx, scope, c.DocID)
		if err != nil {
			return nil, nil, err
		}
		wantKind := util.Iif(c.Op == anorak_model.ShareChangeRestore, docs.KindBin, docs.KindDoc)
		if doc == nil || doc.Kind != wantKind || wantKind == docs.KindDoc && doc.LowerPath != lowerSharePath(c.FromPath) {
			x.went = false // changed meanwhile: the listings take it
			continue
		}
		var p docs.Path // the Drive's path; c.ToPath is the share's spelling
		if c.Op == anorak_model.ShareChangeMove || c.Op == anorak_model.ShareChangeRestore {
			p, err = docs.NormalizePath(c.ToPath)
			if err == nil {
				err = checkDocPaths(ctx, scope, docs.KindDoc, 0, p.Lower(), []string{p.Lower()}, container.SetOf(doc.ID))
			}
			if taken(err) {
				x.went = false
				continue
			} else if err != nil {
				return nil, nil, err
			}
		}
		switch c.Op {
		case anorak_model.ShareChangeMove:
			change := driveChange(doc, "moved")
			change.OldPath = doc.Path().String()
			if err := setDocSharePath(doc, c.ToPath); err != nil { // its token stays: an edit made there since shows on the next listing
				return nil, nil, err
			}
			if _, err := db.GetEngine(ctx).ID(doc.ID).Cols(docSharePathCols...).Update(doc); err != nil {
				return nil, nil, err
			}
			change.Path = doc.Path().String()
			changes, search = append(changes, change), append(search, doc)
		case anorak_model.ShareChangeRemove:
			removed = append(removed, doc)
		case anorak_model.ShareChangeRemoveGone:
			gone, err := op.dropGone(ctx, d, w, doc)
			if err != nil {
				return nil, nil, err
			}
			blobs = append(blobs, gone...)
		case anorak_model.ShareChangeRestore:
			restores, err := restoreBinRows(ctx, []*anorak_model.Doc{doc}, []docs.Path{{Folder: docsParent(c.ToPath), Name: path.Base(c.ToPath)}}, []string{x.token})
			if err != nil {
				return nil, nil, err
			}
			changes, search = append(changes, restores...), append(search, doc)
		}
	}
	if len(removed) > 0 {
		group, err := recordedDeleteGroup(ctx, scope, row.ID, first.Batch)
		if err != nil {
			return nil, nil, err
		}
		gone, err := op.binRemoved(ctx, d, w, first.Folder, group, removed)
		if err != nil {
			return nil, nil, err
		}
		blobs = append(blobs, gone...)
	}
	signaled, err := recordDriveChanges(ctx, d, w, changes...)
	op.signaled = op.signaled || signaled
	if err != nil {
		return nil, nil, err
	}
	return search, blobs, bumpDocSearch(ctx, search...)
}

// settleWrite records an upload or edit that went through, when its file is still where it wrote it (an edit) or its
// path is free (an upload) and its version isn't recorded already; otherwise it is dropped for the listings. It
// answers the doc, nil when dropped, with the blobs it pruned and its Drive change.
func settleWrite(ctx context.Context, d Drive, w DocWriter, x *shareChangeWent) (*anorak_model.Doc, []string, *anorak_model.DriveChange, error) {
	c, scope := x.c, d.Scope()
	p, err := docs.NormalizePath(c.ToPath)
	if err != nil {
		x.went = false
		return nil, nil, nil, nil
	}
	if c.DocID != 0 {
		doc, err := anorak_model.GetDoc(ctx, scope, c.DocID)
		if err != nil {
			return nil, nil, nil, err
		} else if doc == nil || doc.Kind != docs.KindDoc || doc.LowerPath != p.Lower() || doc.ShareToken == x.token {
			x.went = false
			return nil, nil, nil, nil
		}
	} else if err := checkDocPaths(ctx, scope, docs.KindDoc, 0, p.Lower(), []string{p.Lower()}, nil); err != nil {
		if errors.Is(err, ErrDocExists) || errors.Is(err, ErrDocFolderClash) || errors.Is(err, docs.ErrPath) {
			x.went = false
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	doc, _, _, pruned, change, err := recordShareWrite(ctx, d, w, c, x.token)
	return doc, pruned, change, err
}

// unheldBlobs is the staged blobs of a settled batch's writes that nothing needs now (no revision, pending write or
// copy), to remove once it commits.
func unheldBlobs(ctx context.Context, batch []*anorak_model.DriveShareChange) ([]string, error) {
	var blobs []string
	for _, c := range batch {
		if c.BlobPath == "" || slices.Contains(blobs, c.BlobPath) {
			continue
		}
		if has, err := anorak_model.DocBlobRecorded(ctx, c.BlobPath); err != nil {
			return nil, err
		} else if !has {
			blobs = append(blobs, c.BlobPath)
		}
	}
	return blobs, nil
}

// recordedDeleteGroup is the delete group of the removals a write recorded itself, which the ones it left unsure join;
// 0 when there are none.
func recordedDeleteGroup(ctx context.Context, scope anorak_model.DocScope, storageID, batch int64) (int64, error) {
	ids, err := anorak_model.RecordedDriveShareDocs(ctx, storageID, batch)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		doc, err := anorak_model.GetDoc(ctx, scope, id)
		if err != nil {
			return 0, err
		} else if doc != nil && doc.Kind == docs.KindBin && doc.DeleteGroup != 0 {
			return doc.DeleteGroup, nil
		}
	}
	return 0, nil
}

// lowerSharePath is a path of the share as the Drive's rows key it: NFC and lowercase.
func lowerSharePath(p string) string {
	if n, err := docs.NormalizePath(p); err == nil {
		return n.Lower()
	}
	return strings.ToLower(p)
}

// shareTouched is the lowercase paths the journal's changes name, and the folders a folder's move names, which a
// listing that read the share while they ran leaves to the next one.
type shareTouched struct {
	paths, folders container.Set[string]
}

func newShareTouched(list []*anorak_model.DriveShareChange) shareTouched {
	t := shareTouched{paths: container.Set[string]{}, folders: container.Set[string]{}}
	for _, c := range list {
		for _, p := range []string{c.FromPath, c.ToPath} {
			if p == "" {
				continue
			}
			lower := lowerSharePath(p)
			if c.Op == anorak_model.ShareChangeMoveFolder {
				t.folders.Add(lower)
			} else {
				t.paths.Add(lower)
			}
		}
	}
	return t
}

// has reports whether a file's lowercase path is touched.
func (t shareTouched) has(lower string) bool {
	if t.paths.Contains(lower) {
		return true
	}
	for f := range t.folders {
		if strings.HasPrefix(lower, f+"/") {
			return true
		}
	}
	return false
}
