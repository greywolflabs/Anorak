// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/storage"
	"gitea.dev/services/anorak/driveplace"
)

// What the WebDAV mount and the agents' Drive tools read of a Drive on a share
//.

// ShareVersion is a short form of the version the share last had of a doc's file, "" for a doc not on a share.
func ShareVersion(doc *anorak_model.Doc) string {
	if doc.ShareToken == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(doc.ShareToken))
	return hex.EncodeToString(sum[:6])
}

// DriveOnShare reports whether the Drive keeps its files on a share.
func DriveOnShare(ctx context.Context, d Drive) (bool, error) {
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	return row.FilesOnShare(), err
}

// DriveShareFree is the free space of a Drive's share, -1 when the share doesn't say or can't be read now; onShare is
// false for a Drive on this server.
func DriveShareFree(ctx context.Context, d Drive) (onShare bool, free int64, err error) {
	s, err := openDriveShare(ctx, d.Scope())
	if _, down := errors.AsType[*ShareError](err); down {
		return true, -1, nil
	} else if err != nil || s == nil {
		return false, 0, err
	}
	defer s.Close()
	if free, err = s.place.Free(ctx); err != nil {
		return true, -1, nil
	}
	return true, free, nil
}

// IsRevisionContent reports whether an object OpenDocRevision opened holds the bytes of rev, not of a newer version
// it found on the share.
func IsRevisionContent(obj storage.Object, rev *anorak_model.DocRevision) bool {
	return contentOf(obj, rev)
}

// ReadDocLatest reads a doc's latest version whole as one version, once more when it changed on the share while it was
// read, and answers the doc whose latest revision the bytes are. ok is false, with nothing read, when it holds more
// than limit bytes.
func ReadDocLatest(ctx context.Context, doc *anorak_model.Doc, limit int64) (now *anorak_model.Doc, b []byte, ok bool, err error) {
	for try := 0; ; try++ {
		rev, obj, err := OpenDocRevision(ctx, doc, doc.LatestRevisionID)
		if err != nil {
			return nil, nil, false, err
		}
		b, err = io.ReadAll(io.LimitReader(obj, limit+1))
		revID := rev.ID
		if o, isShare := obj.(*shareObject); isShare {
			revID = o.revID
			if err == nil {
				err = o.verify()
			}
		}
		_ = obj.Close()
		if err == nil && int64(len(b)) > limit {
			return nil, nil, false, nil
		}
		now = doc
		if err == nil && revID != doc.LatestRevisionID {
			if now, err = anorak_model.GetDoc(ctx, doc.Scope(), doc.ID); err == nil && (now == nil || now.LatestRevisionID != revID) {
				err = ErrDocShareChanged
			}
		}
		if err == nil {
			clearDocOutside(ctx, now, &anorak_model.DocRevision{ID: revID})
			return now, b, true, nil
		} else if !errors.Is(err, ErrDocShareChanged) || try == 1 {
			return nil, nil, false, err
		}
		if doc, err = anorak_model.GetDoc(ctx, doc.Scope(), doc.ID); err != nil {
			return nil, nil, false, err
		} else if doc == nil {
			return nil, nil, false, ErrDocNotExist
		}
	}
}

// MockSharePlace makes every Drive on a share open p, for other packages' tests; it answers the undo.
func MockSharePlace(p driveplace.Place) func() {
	was := openSharePlace
	openSharePlace = func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) { return p, nil }
	shareDown.Clear()
	return func() {
		openSharePlace = was
		shareDown.Clear()
	}
}

// MockDriveStorageTest makes the Storage form's tests reach p whatever the settings say, for other packages' tests.
func MockDriveStorageTest(p driveplace.Place) func() {
	was := openTestPlace
	openTestPlace = func(context.Context, driveplace.Key, driveplace.Config) (driveplace.Place, error) { return p, nil }
	return func() { openTestPlace = was }
}
