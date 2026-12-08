// Copyright 2022 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"os"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/packages"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	packages_module "gitea.dev/modules/packages"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	packages_service "gitea.dev/services/packages"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigratePackages(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	creator := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	content := "package main\n\nfunc main() {\nfmt.Println(\"hi\")\n}\n"
	buf, err := packages_module.CreateHashedBufferFromReaderWithSize(strings.NewReader(content), 1024)
	assert.NoError(t, err)
	defer buf.Close()

	v, f, err := packages_service.CreatePackageAndAddFile(t.Context(), &packages_service.PackageCreationInfo{
		PackageInfo: packages_service.PackageInfo{
			Owner:       creator,
			PackageType: packages.TypeGeneric,
			Name:        "test",
			Version:     "1.0.0",
		},
		Creator:           creator,
		SemverCompatible:  true,
		VersionProperties: map[string]string{},
	}, &packages_service.PackageFileCreationInfo{
		PackageFileInfo: packages_service.PackageFileInfo{
			Filename: "a.go",
		},
		Creator: creator,
		Data:    buf,
		IsLead:  true,
	})
	assert.NoError(t, err)
	assert.NotNil(t, v)
	assert.NotNil(t, f)

	ctx := t.Context()

	p := t.TempDir()

	dstStorage, err := storage.NewLocalStorage(
		ctx,
		&setting.Storage{
			Path: p,
		})
	assert.NoError(t, err)

	err = migratePackages(ctx, dstStorage)
	assert.NoError(t, err)

	entries, err := os.ReadDir(p)
	assert.NoError(t, err)
	assert.Len(t, entries, 2)
	assert.Equal(t, "01", entries[0].Name())
	assert.Equal(t, "tmp", entries[1].Name())
}

func TestMigrateAnorakDocs(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	kept := &anorak_model.DocRevision{OwnerID: 2, RepoID: 1, DocID: 1, Number: 1, StoragePath: anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(1))}
	missing := &anorak_model.DocRevision{OwnerID: 2, RepoID: 1, DocID: 2, Number: 1, StoragePath: anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(1))}
	require.NoError(t, db.Insert(ctx, kept))
	require.NoError(t, db.Insert(ctx, missing))
	_, err := storage.AnorakDocs.Save(kept.StoragePath, strings.NewReader("notes"), 5)
	require.NoError(t, err)
	dst, err := storage.NewLocalStorage(ctx, &setting.Storage{Path: t.TempDir()})
	require.NoError(t, err)

	assert.ErrorIs(t, migrateAnorakDocs(ctx, dst), os.ErrNotExist, "a recorded revision whose blob is gone")

	_, err = db.DeleteByID[anorak_model.DocRevision](ctx, missing.ID)
	require.NoError(t, err)
	require.NoError(t, migrateAnorakDocs(ctx, dst))
	_, err = dst.Stat(kept.StoragePath)
	assert.NoError(t, err)
}
