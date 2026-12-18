// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDriveLimits: a Drive's override wins over the site's, the site's over [anorak.docs]; artifacts keep their own
// space; empty fields fall back, and an override goes with its repo or person.
func TestDriveLimits(t *testing.T) {
	f := newDocsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.DriveLimit)))
	defer test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, int64(10))()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, int64(100))()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxArtifactsSize, int64(50))()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, int64(200))()
	defer func() { require.NoError(t, SetSiteDriveLimits(f.ctx, "", "", "")) }()
	repoDrive, mine := RepoDrive(f.repo), PersonalDrive(f.owner.Doer)
	limits := func(d Drive, kind docs.Kind) DriveLimits {
		l, err := GetDriveLimits(f.ctx, d, kind)
		require.NoError(t, err)
		return l
	}

	assert.Equal(t, DriveLimits{File: 10, Space: 100}, limits(repoDrive, docs.KindDoc), "app.ini")
	assert.Equal(t, DriveLimits{File: 10, Space: 50}, limits(repoDrive, docs.KindArtifact))
	assert.Equal(t, DriveLimits{File: 10, Space: 200}, limits(mine, docs.KindDoc))

	require.NoError(t, SetSiteDriveLimits(f.ctx, "1 KiB", "-1", "2 KiB"))
	assert.Equal(t, DriveLimits{File: 1024, Space: -1}, limits(repoDrive, docs.KindDoc), "the site's")
	assert.Equal(t, DriveLimits{File: 1024, Space: 50}, limits(repoDrive, docs.KindArtifact), "artifacts keep MAX_ARTIFACTS_SIZE")
	assert.Equal(t, DriveLimits{File: 1024, Space: 2048}, limits(mine, docs.KindDoc))

	require.NoError(t, SetDriveOverride(f.ctx, repoDrive, "5", "30", f.owner.Doer))
	require.NoError(t, SetDriveOverride(f.ctx, mine, "", "-1", f.owner.Doer))
	assert.Equal(t, DriveLimits{File: 5, Space: 30}, limits(repoDrive, docs.KindDoc), "the repo's override")
	assert.Equal(t, DriveLimits{File: 5, Space: 50}, limits(repoDrive, docs.KindArtifact))
	assert.Equal(t, DriveLimits{File: 1024, Space: -1}, limits(mine, docs.KindDoc), "an empty field takes the site's")
	fields, err := RepoDriveOverrideFields(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Equal(t, DriveLimitFields{File: "5", Space: "30", FileFallback: "1 KiB", SpaceFallback: "-1"}, fields)
	require.NoError(t, SetDriveOverride(f.ctx, mine, "1500000", "3 GiB", f.owner.Doer))
	personal, err := PersonDriveOverrideFields(f.ctx, f.owner.Doer)
	require.NoError(t, err)
	require.NoError(t, SetDriveOverride(f.ctx, mine, personal.File, personal.Space, f.owner.Doer))
	assert.Equal(t, DriveLimits{File: 1500000, Space: 3 * 1024 * 1024 * 1024}, limits(mine, docs.KindDoc), "a saved form saves the same values back")
	require.NoError(t, SetDriveOverride(f.ctx, mine, "", "-1", f.owner.Doer))

	_, _, err = f.put(f.owner, "big.txt", "123456")
	assert.ErrorIs(t, err, ErrDocTooLarge)
	assert.EqualError(t, err, "the file is larger than 5 B, the Drive's limit per file")
	_, _, err = f.put(f.owner, "a.txt", "12345")
	require.NoError(t, err)

	for _, bad := range [][2]string{{"0", ""}, {"-1", ""}, {"lots", ""}, {"", "0"}, {"", "-2"}} {
		var sizeErr *DriveSizeError
		assert.ErrorAs(t, SetDriveOverride(f.ctx, repoDrive, bad[0], bad[1], f.owner.Doer), &sizeErr, bad)
	}
	assert.Error(t, anorak_model.SetDriveLimit(f.ctx, 1, 2, 5, 0, 2), "a repo and a person at once")

	require.NoError(t, SetSiteDriveLimits(f.ctx, "", "", ""))
	assert.Equal(t, DriveLimits{File: 5, Space: 30}, limits(repoDrive, docs.KindDoc), "the override outlives the site's")
	require.NoError(t, SetDriveOverride(f.ctx, repoDrive, "", "", f.owner.Doer))
	assert.Equal(t, DriveLimits{File: 10, Space: 100}, limits(repoDrive, docs.KindDoc), "all empty takes app.ini again")
	assert.EqualValues(t, 1, unittestCount(t, f, "user_id = ?", f.owner.Doer.ID), "a person's row stays")
	assert.Zero(t, unittestCount(t, f, "repo_id = ?", f.repo.ID), "an all-empty override has no row")

	require.NoError(t, SetDriveOverride(f.ctx, repoDrive, "5", "", f.owner.Doer))
	require.NoError(t, anorak_model.DeleteDocRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, anorak_model.DeleteDocRowsByOwner(f.ctx, f.owner.Doer.ID))
	assert.Zero(t, unittestCount(t, f, "1 = 1"), "it goes with its repo or person")
}

func unittestCount(t *testing.T, f *docsFixture, cond string, args ...any) int64 {
	n, err := db.GetEngine(f.ctx).Where(cond, args...).Count(new(anorak_model.DriveLimit))
	require.NoError(t, err)
	return n
}

func siteLimits(f *docsFixture, kind docs.Kind) DriveLimits {
	return siteDriveLimits(f.ctx, RepoDrive(f.repo), kind)
}
