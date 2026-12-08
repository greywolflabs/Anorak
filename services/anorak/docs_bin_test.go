// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDriveBin: a delete moves Drive files to Deleted files, out of every list and path but still counting toward the
// room; they go back where they were or to a new path, never over a file, and go for good when deleted from there,
// emptied or expired. Artifacts skip it.
func TestDriveBin(t *testing.T) {
	f := newDocsFixture(t)
	d := RepoDrive(f.repo)
	at := func(path string) *anorak_model.Doc {
		doc, err := GetDocByPath(f.ctx, d, docs.KindDoc, 0, path)
		if err != nil {
			return nil
		}
		return doc
	}
	plan, rev, err := f.put(f.owner, "notes/plan.md", "one")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "notes/plan.md", "two")
	require.NoError(t, err)
	agentTask := f.task(1)

	require.NoError(t, DeleteDoc(f.ctx, d, agentTask, plan.ID), "a task deletes as its driver")
	assert.Nil(t, at("notes/plan.md"))
	bin, err := ListBin(f.ctx, d)
	require.NoError(t, err)
	require.Len(t, bin, 1)
	assert.Equal(t, "notes/plan.md", bin[0].Path().String())
	assert.Equal(t, agentTask.Task.ID, bin[0].DeleterTaskID)
	assert.Equal(t, plan.ID, bin[0].DeleteGroup)
	assert.Equal(t, "one", f.read(bin[0], rev.ID), "its history stays")
	used, err := anorak_model.SumDocRevisionSizes(f.ctx, d.Scope(), docs.KindDoc)
	require.NoError(t, err)
	assert.EqualValues(t, len("one")+len("two"), used, "it still takes room")
	_, err = MoveDoc(f.ctx, d, f.owner, plan.ID, "x.md")
	assert.ErrorIs(t, err, ErrDocNotExist)
	assert.ErrorIs(t, DeleteDoc(f.ctx, d, f.owner, plan.ID), ErrDocNotExist)

	_, _, err = f.put(f.owner, "notes/plan.md", "new")
	require.NoError(t, err, "its path is free")
	_, err = RestoreFromBin(f.ctx, d, f.owner, plan.ID, "", false)
	assert.ErrorIs(t, err, ErrDocExists, "nothing is replaced")
	_, err = RestoreFromBin(f.ctx, d, DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})}, plan.ID, "old.md", false)
	assert.ErrorIs(t, err, ErrDocPermission)
	back, err := RestoreFromBin(f.ctx, d, f.owner, plan.ID, "notes/plan (restored).md", false)
	require.NoError(t, err)
	require.Len(t, back, 1)
	assert.Equal(t, plan.ID, at("notes/plan (restored).md").ID)
	assert.Equal(t, 2, back[0].Revisions)

	for _, p := range []string{"specs/2025/a.md", "specs/2025/sub/b.md", "specs/keep.md"} {
		_, _, err = f.put(f.owner, p, p)
		require.NoError(t, err)
	}
	gone, err := DeleteFolder(f.ctx, d, f.owner, "Specs/2025")
	require.NoError(t, err)
	require.Len(t, gone, 2)
	assert.NotNil(t, at("specs/keep.md"))
	bin, err = ListBin(f.ctx, d)
	require.NoError(t, err)
	require.Len(t, bin, 2)
	assert.Equal(t, bin[0].DeleteGroup, bin[1].DeleteGroup)
	assert.Equal(t, "specs/2025", bin[0].DeletedFolder)
	_, _, err = f.put(f.owner, "archive", "a file where the folder would go")
	require.NoError(t, err)
	_, err = RestoreFromBin(f.ctx, d, f.owner, bin[0].ID, "archive/2025", true)
	assert.ErrorIs(t, err, ErrDocFolderClash)
	back, err = RestoreFromBin(f.ctx, d, f.owner, bin[1].ID, "old/2025", true)
	require.NoError(t, err)
	assert.Len(t, back, 2, "the whole delete comes back")
	assert.NotNil(t, at("old/2025/a.md"))
	assert.NotNil(t, at("old/2025/sub/b.md"))

	gone, err = DeleteFolder(f.ctx, d, f.owner, "old")
	require.NoError(t, err)
	back, err = RestoreFromBin(f.ctx, d, f.owner, gone[1].ID, "", false)
	require.NoError(t, err)
	assert.Equal(t, gone[1].Path().String(), back[0].Path().String(), "one file of a folder's delete, where it was")
	blobs := len(f.blobs())
	require.NoError(t, PurgeFromBin(f.ctx, d, f.owner, gone[0].ID))
	assert.Len(t, f.blobs(), blobs-1)
	assert.ErrorIs(t, PurgeFromBin(f.ctx, d, f.owner, gone[0].ID), ErrDocNotExist)

	artifact, _, err := f.put(agentTask, "report.md", "r")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(f.ctx, d, f.owner, artifact.ID))
	unittest.AssertNotExistsBean(t, &anorak_model.Doc{ID: artifact.ID})

	for _, p := range []string{"e1.md", "e2.md"} {
		doc, _, err := f.put(f.owner, p, p)
		require.NoError(t, err)
		require.NoError(t, DeleteDoc(f.ctx, d, f.owner, doc.ID))
	}
	n, err := EmptyBin(f.ctx, d, f.owner)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	bin, err = ListBin(f.ctx, d)
	require.NoError(t, err)
	assert.Empty(t, bin)

	defer test.MockVariableValue(&setting.AnorakDocs.BinDays, 30)()
	old, _, err := f.put(f.owner, "old.md", "old")
	require.NoError(t, err)
	fresh, _, err := f.put(f.owner, "fresh.md", "fresh")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(f.ctx, d, f.owner, old.ID))
	require.NoError(t, DeleteDoc(f.ctx, d, f.owner, fresh.ID))
	_, err = db.GetEngine(f.ctx).ID(old.ID).Cols("deleted_unix").Update(&anorak_model.Doc{DeletedUnix: timeutil.TimeStamp(time.Now().AddDate(0, 0, -31).Unix())})
	require.NoError(t, err)
	require.NoError(t, PurgeExpiredBins(f.ctx))
	unittest.AssertNotExistsBean(t, &anorak_model.Doc{ID: old.ID})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{ID: fresh.ID, Kind: docs.KindBin})
}
