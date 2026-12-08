// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPersonalDrive: a person's own Drive is theirs alone (and their own tasks'), whatever IDs another person or a task names, and lives
// beside the repos' Drives without touching them.
func TestPersonalDrive(t *testing.T) {
	f := newDocsFixture(t)
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	mine, theirs := PersonalDrive(alice), PersonalDrive(bob)
	put := func(d Drive, w DocWriter, path, content string, opts ...PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
		o := PutDocOptions{Size: -1}
		if len(opts) > 0 {
			o = opts[0]
			o.Size = -1
		}
		o.Path, o.Content = path, strings.NewReader(content)
		return PutDoc(f.ctx, d, w, o)
	}

	doc, rev1, err := put(mine, f.owner, "notes/plan.md", "one")
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocScope{OwnerID: alice.ID}, doc.Scope())
	assert.True(t, strings.HasPrefix(f.blobs()[0], "user/2/"), f.blobs())
	_, rev2, err := put(mine, f.owner, "notes/plan.md", "two", PutDocOptions{BaseRevisionID: rev1.ID})
	require.NoError(t, err)
	repoDoc, _, err := f.put(f.owner, "notes/plan.md", "the repo's")
	require.NoError(t, err, "a repo's Drive and its owner's own share no paths")
	bobDoc, _, err := put(theirs, DocWriter{Doer: bob}, "notes/plan.md", "bob's")
	require.NoError(t, err)

	list, err := ListDocsUnder(f.ctx, mine, "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, doc.ID, list[0].ID)
	list, err = ListDocsUnder(f.ctx, RepoDrive(f.repo), "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, repoDoc.ID, list[0].ID)

	t.Run("another person's IDs are no docs", func(t *testing.T) {
		bobW := DocWriter{Doer: bob}
		_, err := GetDoc(f.ctx, theirs, doc.ID)
		assert.ErrorIs(t, err, ErrDocNotExist)
		_, err = GetDoc(f.ctx, mine, repoDoc.ID)
		assert.ErrorIs(t, err, ErrDocNotExist)
		_, err = MoveDoc(f.ctx, theirs, bobW, doc.ID, "stolen.md")
		assert.ErrorIs(t, err, ErrDocNotExist)
		_, err = RenameDoc(f.ctx, theirs, bobW, doc.ID, "stolen.md")
		assert.ErrorIs(t, err, ErrDocNotExist)
		assert.ErrorIs(t, DeleteDoc(f.ctx, theirs, bobW, doc.ID), ErrDocNotExist)
		_, _, err = RestoreDocRevision(f.ctx, theirs, bobW, doc.ID, rev1.ID, rev2.ID)
		assert.ErrorIs(t, err, ErrDocNotExist)
		_, _, err = RestoreDocRevision(f.ctx, theirs, bobW, bobDoc.ID, rev1.ID, 0)
		assert.ErrorIs(t, err, ErrDocNotExist, "a revision of another doc")
		_, _, err = put(theirs, bobW, "x.md", "x", PutDocOptions{DocID: doc.ID})
		assert.ErrorIs(t, err, ErrDocNotExist)
		_, _, err = put(theirs, bobW, "notes/plan.md", "x", PutDocOptions{BaseRevisionID: rev2.ID})
		assert.ErrorIs(t, err, ErrDocConflict, "a base revision of another person's doc")
	})

	t.Run("only its person writes it", func(t *testing.T) {
		_, _, err := put(mine, DocWriter{Doer: bob}, "x.md", "x")
		assert.ErrorIs(t, err, ErrDocPermission)
		assert.ErrorIs(t, DeleteDoc(f.ctx, mine, DocWriter{Doer: bob}, doc.ID), ErrDocPermission)
		_, err = MoveFolder(f.ctx, mine, DocWriter{Doer: bob}, "notes", "other")
		assert.ErrorIs(t, err, ErrDocPermission)
		own := f.task(f.repo.ID)
		_, rev, err := put(mine, own, "agent.md", "x")
		require.NoError(t, err, "the person's own task, on their account")
		assert.Equal(t, own.Task.ID, rev.TaskID)
		node := f.task(f.repo.ID)
		node.Task.NodeRunID = 1
		_, err = db.GetEngine(f.ctx).ID(node.Task.ID).Cols("node_run_id").Update(node.Task)
		require.NoError(t, err)
		_, _, err = put(mine, node, "x.md", "x")
		assert.ErrorIs(t, err, ErrDocPermission, "a pipeline node's task, which other people's pushes start")
		_, _, err = put(theirs, DocWriter{Doer: bob, Task: own.Task}, "x.md", "x")
		assert.ErrorIs(t, err, ErrDocPermission, "a task someone else drives")
		defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, 0)()
		_, _, err = put(mine, f.owner, "x.md", "x")
		assert.ErrorIs(t, err, ErrDocPermission, "MAX_PERSONAL_SIZE = 0 turns personal Drives off")
	})

	t.Run("folders and quota", func(t *testing.T) {
		n, err := MoveFolder(f.ctx, mine, f.owner, "notes", "archive/notes")
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		got, err := GetDocByPath(f.ctx, mine, docs.KindDoc, 0, "archive/notes/plan.md")
		require.NoError(t, err)
		assert.Equal(t, doc.ID, got.ID)
		got, err = GetDocByPath(f.ctx, theirs, docs.KindDoc, 0, "notes/plan.md")
		require.NoError(t, err)
		assert.Equal(t, bobDoc.ID, got.ID, "another person's folder of the same name stays")

		defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, 10)()
		_, _, err = put(mine, f.owner, "big.md", "more than ten bytes")
		assert.ErrorIs(t, err, ErrDocQuota)
		_, _, err = f.put(f.owner, "big.md", "more than ten bytes")
		require.NoError(t, err, "a repo's Drive keeps MAX_DOCS_SIZE")
		gone, err := DeleteFolder(f.ctx, mine, f.owner, "archive")
		require.NoError(t, err)
		assert.Len(t, gone, 1)
	})

	t.Run("deleting the account deletes it", func(t *testing.T) {
		_, _, err := put(mine, f.owner, "keep/me.md", "gone soon")
		require.NoError(t, err)
		require.NoError(t, anorak_model.DeleteDocRowsByOwner(f.ctx, alice.ID))
		anorak_model.RemoveDocBlobs(f.ctx, anorak_model.PersonDocScope(alice.ID))
		list, err := ListDocsUnder(f.ctx, mine, "")
		require.NoError(t, err)
		assert.Empty(t, list)
		for _, b := range f.blobs() {
			assert.False(t, strings.HasPrefix(b, "user/2/"), b)
		}
		_, err = GetDoc(f.ctx, theirs, bobDoc.ID)
		require.NoError(t, err, "another person's stays")
		_, err = GetDoc(f.ctx, RepoDrive(f.repo), repoDoc.ID)
		require.NoError(t, err, "the person's repos' Drives stay")
	})
}

// TestPersonalDriveSearch: a person's own Drive is its own index scope, searched only through it, and its entries go
// once the account's rows do.
func TestPersonalDriveSearch(t *testing.T) {
	f := newDocsFixture(t)
	f.openIndex()
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	mine, theirs := PersonalDrive(alice), PersonalDrive(bob)
	for d, w := range map[Drive]DocWriter{mine: f.owner, theirs: {Doer: bob}} {
		_, _, err := PutDoc(f.ctx, d, w, PutDocOptions{Path: "zebra.md", Content: strings.NewReader("a zebra of " + w.Doer.Name), Size: -1})
		require.NoError(t, err)
	}
	_, _, err := f.put(f.owner, "zebra-repo.md", "the repo's zebra")
	require.NoError(t, err)
	f.index()

	found := func(d Drive) []string {
		res, err := SearchDrive(f.ctx, d, DriveReader{Artifacts: true, NodeArtifacts: true}, "zebra", 1)
		require.NoError(t, err)
		var texts []string
		for _, file := range res.Files {
			texts = append(texts, f.read(file.Doc, file.Doc.LatestRevisionID))
		}
		return texts
	}
	assert.Equal(t, []string{"a zebra of user2"}, found(mine))
	assert.Equal(t, []string{"a zebra of user4"}, found(theirs))
	assert.Equal(t, []string{"the repo's zebra"}, found(RepoDrive(f.repo)))
	unsearchable, n, err := ListDriveUnsearchable(f.ctx, mine, 3)
	require.NoError(t, err)
	assert.Empty(t, unsearchable)
	assert.Zero(t, n)

	require.NoError(t, anorak_model.DeleteDocRowsByOwner(f.ctx, alice.ID))
	f.index()
	assert.Empty(t, found(mine))
	behind, err := anorak_model.ListDocSearchBehind(f.ctx, 0, 100)
	require.NoError(t, err)
	assert.Empty(t, behind, "the worker dropped the deleted rows' entries")
	assert.Equal(t, []string{"a zebra of user4"}, found(theirs))
}
