// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package doctor

import (
	"context"
	"io/fs"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/storage"
)

// anorakDocsCheckOptions finds the doc blobs no revision records (nor a copy back from a share staged): those of uploads that never committed, and of
// deletes that failed. A blob younger than a day may be an upload still on its way, and one is deleted only under its
// Drive's lock (a repo's agent lock, or a person's own), where a commit rechecks its blob, once no revision records it there either.
func anorakDocsCheckOptions(ctx context.Context) *commonStorageCheckOptions {
	return &commonStorageCheckOptions{
		storer: storage.AnorakDocs,
		isOrphaned: func(path string, obj storage.Object, stat fs.FileInfo) (bool, error) {
			if strings.HasPrefix(path, "tmp/") || time.Since(stat.ModTime()) < 24*time.Hour {
				return false, nil
			}
			exists, err := anorak_model.DocBlobRecorded(ctx, path)
			return !exists, err
		},
		deleteFile: func(path string) error {
			scope, ok := anorak_model.DocBlobScope(path)
			if !ok {
				return storage.AnorakDocs.Delete(path)
			}
			return globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
				if exists, err := anorak_model.DocBlobRecorded(ctx, path); err != nil || exists {
					return err
				}
				return storage.AnorakDocs.Delete(path)
			})
		},
		name: "Anorak doc blob",
	}
}
