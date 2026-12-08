// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	anorak_service "gitea.dev/services/anorak"
)

// transfer runs a whole MOVE (move) or COPY. A move inside one Drive onto nothing moves the docs and keeps their history;
// anything else writes each file first and, for a move, deletes its source only if it is still the revision copied,
// stopping at the first failure. An overwritten file is written as a new revision of the destination, bound to the
// revision it had when the transfer started.
func (fs *FileSystem) transfer(ctx context.Context, src, dst *node, move bool, depth int) error {
	if !src.inDrive() || !dst.inDrive() {
		return errForbidden
	}
	if !dst.write || move && !src.write {
		return anorak_service.ErrDocPermission
	}
	sameDrive := src.drive.Scope() == dst.drive.Scope()
	if sameDrive && under(dst.key, src.key) {
		return errForbidden
	}
	se, err := fs.stat(ctx, src)
	if err != nil {
		return err
	}
	de, err := fs.stat(ctx, dst)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if de != nil {
		switch {
		case de.dir != se.dir, de.dir && len(de.under) > 0:
			return errFolderOverwrite
		case de.doc == nil: // the person's empty folder or junk file gives way
			if err := fs.s.with(fs.access.Doer.ID, func(p *person) error { fs.s.removeUnder(p, dst.key); return nil }); err != nil {
				return err
			}
			fs.forget(dst)
			de = nil
		}
	}
	if err := fs.parentExists(ctx, dst); err != nil {
		return err
	}
	defer fs.forget(src)
	defer fs.forget(dst)

	if move && sameDrive && de == nil && se.junk == nil {
		switch {
		case se.doc != nil:
			_, err = anorak_service.MoveDoc(ctx, *src.drive, fs.writer(), se.doc.ID, dst.path.String())
		case len(se.under) > 0:
			_, err = anorak_service.MoveFolder(ctx, *src.drive, fs.writer(), src.path.String(), dst.path.String())
		}
		if err != nil {
			return err
		}
		if err := fs.remember(src, dst, true); err != nil {
			return err
		}
		fs.keepParent(ctx, src)
		return nil
	}

	if se.junk != nil {
		if isJunk(dst.path) {
			return fs.remember(src, dst, move)
		}
		if _, _, err := anorak_service.PutDoc(ctx, *dst.drive, fs.writer(), anorak_service.PutDocOptions{
			Path: dst.path.String(), Content: bytes.NewReader(se.junk.data), Size: int64(len(se.junk.data)), CreateOnly: true,
		}); err != nil {
			return err
		}
		return fs.s.with(fs.access.Doer.ID, func(p *person) error {
			if err := fs.s.copyUnder(p, src.key, dst.key, dst.label, false, false); err != nil {
				return err
			}
			if move {
				fs.s.removeUnder(p, src.key)
			}
			return nil
		})
	}

	release, err := fs.s.acquireUpload(fs.access.Doer.ID)
	if err != nil {
		return err
	}
	defer release()
	var sources []*anorak_model.Doc
	switch {
	case se.doc != nil:
		sources = []*anorak_model.Doc{se.doc}
	case depth != 0:
		sources = slices.Clone(se.under)
		slices.SortFunc(sources, func(a, b *anorak_model.Doc) int { return strings.Compare(a.LowerPath, b.LowerPath) })
	}
	var target *anorak_model.Doc
	if de != nil {
		target = de.doc
	}
	if fs.s.testHook != nil {
		fs.s.testHook()
	}
	srcDepth := 0
	if se.dir && src.path.Name != "" {
		srcDepth = strings.Count(src.path.String(), "/") + 1
	}
	for _, doc := range sources {
		to := dst.path.String()
		if se.dir {
			to += "/" + strings.Join(strings.Split(doc.Path().String(), "/")[srcDepth:], "/")
		}
		if err := fs.transferFile(ctx, src, dst, doc, target, to, move); err != nil {
			return err
		}
	}
	if move && se.dir {
		fs.keepParent(ctx, src)
	}
	if se.dir && (len(sources) == 0 || depth == 0) {
		if err := fs.s.with(fs.access.Doer.ID, func(p *person) error { return fs.s.addFolder(p, dst.key, dst.label) }); err != nil {
			return err
		}
	}
	if depth == 0 && se.dir {
		return fs.s.with(fs.access.Doer.ID, func(p *person) error {
			if ps := p.props[src.key]; ps != nil {
				return fs.s.setProps(p, dst.key, maps.Clone(ps.props))
			}
			return nil
		})
	}
	if err := fs.remember(src, dst, move); err != nil {
		return err
	}
	if move && se.doc != nil {
		fs.keepParent(ctx, src)
	}
	return nil
}

// transferFile writes one source file's latest revision at the destination, then for a move deletes the source if it
// is still at its path with that revision.
func (fs *FileSystem) transferFile(ctx context.Context, src, dst *node, doc, target *anorak_model.Doc, to string, move bool) error {
	rev, obj, err := anorak_service.OpenDocRevision(ctx, doc, doc.LatestRevisionID)
	if err != nil {
		return err
	}
	opts := anorak_service.PutDocOptions{Path: to, Content: obj, Size: rev.Size, CreateOnly: true}
	if target != nil {
		scope, id, lower := dst.drive.Scope(), target.ID, target.LowerPath
		opts.CreateOnly, opts.DocID, opts.BaseRevisionID = false, id, target.LatestRevisionID
		opts.Recheck = func(ctx context.Context) error {
			d, err := anorak_model.GetDoc(ctx, scope, id)
			if err != nil {
				return err
			} else if d == nil || d.LowerPath != lower {
				return anorak_service.ErrDocConflict
			}
			return nil
		}
	}
	written, _, err := anorak_service.PutDoc(ctx, *dst.drive, fs.writer(), opts)
	obj.Close()
	if err != nil {
		return err
	}
	key := strings.TrimSuffix(dst.key, dst.path.Lower()) + written.LowerPath
	_ = fs.s.with(fs.access.Doer.ID, func(p *person) error {
		delete(p.placeholders, written.ID)
		fs.s.dropFoldersAbove(p, key)
		return nil
	})
	if move {
		return anorak_service.DeleteDocAt(ctx, *src.drive, fs.writer(), doc.ID, rev.ID, doc.LowerPath)
	}
	return nil
}

// remember carries the person's junk, empty folders and props from src to dst.
func (fs *FileSystem) remember(src, dst *node, move bool) error {
	return fs.s.with(fs.access.Doer.ID, func(p *person) error {
		return fs.s.copyUnder(p, src.key, dst.key, dst.label, true, move)
	})
}
