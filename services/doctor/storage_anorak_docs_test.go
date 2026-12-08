// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package doctor

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckAnorakDocsStorage: the doctor removes a doc blob no revision records once it is a day old, and keeps a
// younger one, which may be an upload on its way.
func TestCheckAnorakDocsStorage(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	dayOld := time.Now().Add(-25 * time.Hour)
	save := func(aged bool) string {
		path := anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(1))
		_, err := storage.AnorakDocs.Save(path, strings.NewReader("a"), 1)
		require.NoError(t, err)
		if aged {
			require.NoError(t, os.Chtimes(filepath.Join(setting.AnorakDocs.Storage.Path, path), dayOld, dayOld))
		}
		return path
	}
	orphan, fresh, held := save(true), save(false), save(true)
	require.NoError(t, db.Insert(t.Context(), &anorak_model.DocRevision{OwnerID: 2, RepoID: 1, DocID: 1, Number: 1, DoerID: 2, Size: 1, SHA256: "x", MediaType: "text/plain", StoragePath: held}))

	require.NoError(t, checkStorage(&checkStorageOptions{AnorakDocs: true})(t.Context(), log.GetManager().GetLogger(log.DEFAULT), true))
	_, err := storage.AnorakDocs.Stat(orphan)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	for _, path := range []string{fresh, held} {
		_, err := storage.AnorakDocs.Stat(path)
		assert.NoError(t, err, path)
	}
}
