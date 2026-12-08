// Copyright 2017 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository_test

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/storage"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTeam_HasRepository(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	test := func(teamID, repoID int64, expected bool) {
		team := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: teamID})
		assert.Equal(t, expected, repo_service.HasRepository(t.Context(), team, repoID))
	}
	test(1, 1, false)
	test(1, 3, true)
	test(1, 5, true)
	test(1, unittest.NonexistentID, false)

	test(2, 3, true)
	test(2, 5, false)
}

func TestTeam_RemoveRepository(t *testing.T) {
	assert.NoError(t, unittest.PrepareTestDatabase())

	testSuccess := func(teamID, repoID int64) {
		team := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: teamID})
		assert.NoError(t, repo_service.RemoveRepositoryFromTeam(t.Context(), team, repoID))
		unittest.AssertNotExistsBean(t, &organization.TeamRepo{TeamID: teamID, RepoID: repoID})
		unittest.CheckConsistencyFor(t, &organization.Team{ID: teamID}, &repo_model.Repository{ID: repoID})
	}
	testSuccess(2, 3)
	testSuccess(2, 5)
	testSuccess(1, unittest.NonexistentID)
}

func TestDeleteOwnerRepositoriesDirectly(t *testing.T) {
	unittest.PrepareTestEnv(t)

	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	assert.NoError(t, repo_service.DeleteOwnerRepositoriesDirectly(t.Context(), user))

	t.Run("RejectedInTransaction", func(t *testing.T) {
		unittest.PrepareTestEnv(t)

		err := db.WithTx(t.Context(), func(ctx context.Context) error {
			return repo_service.DeleteRepositoryDirectly(ctx, 1)
		})
		assert.ErrorContains(t, err, "must not be called within a transaction")
		unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	})
}

func TestDeleteRepositoryDirectlyPurgesRepoScopedRows(t *testing.T) {
	unittest.PrepareTestEnv(t)

	// One row per table that repository deletion used to leave behind (#38494).
	assert.NoError(t, db.Insert(t.Context(),
		&actions_model.ActionVariable{RepoID: 1, Name: "to_purge", Data: "value"},
		&actions_model.ActionRunAttempt{RepoID: 1, RunID: unittest.NonexistentID, Attempt: 1},
		&actions_model.ActionTasksVersion{RepoID: 1, Version: 1},
		&git_model.RenamedBranch{RepoID: 1, From: "old-name", To: "new-name"},
		&git_model.CommitStatusSummary{RepoID: 1, SHA: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", State: "success"},
		&repo_model.RepoTransfer{RepoID: 1, DoerID: 2, RecipientID: 3},
	))
	unittest.AssertExistsAndLoadBean(t, &git_model.CommitStatusIndex{RepoID: 1})

	pipelineFiles := make([]*anorak_model.RunFile, 0, 2)
	for _, repoID := range []int64{1, 2} {
		trigger := &anorak_model.Trigger{OwnerID: 2, RepoID: repoID, CIRepoID: 1, Name: "build", CreatedBy: 2}
		require.NoError(t, db.Insert(t.Context(), trigger))
		run := &anorak_model.Run{OwnerID: 2, RepoID: repoID, CIRepoID: 1, TriggerID: trigger.ID, Status: anorak_model.RunSuccess}
		require.NoError(t, db.Insert(t.Context(), run))
		file := &anorak_model.RunFile{RunID: run.ID, File: "build.yaml"}
		require.NoError(t, db.Insert(t.Context(), file,
			&anorak_model.PipelineRepo{OwnerID: 2, RepoID: repoID},
			&anorak_model.TriggerHistory{OwnerID: 2, RepoID: repoID, TriggerID: trigger.ID, RunID: run.ID, Action: anorak_model.TriggerHistoryRun},
		))
		pipelineFiles = append(pipelineFiles, file)
	}
	docBlobs := make([]string, 0, 2)
	for _, repoID := range []int64{1, 2} {
		doc := &anorak_model.Doc{OwnerID: 2, RepoID: repoID, Kind: docs.KindDoc, Name: "a.md", LowerPath: "a.md", MediaType: "text/markdown", CreatorID: 2}
		require.NoError(t, db.Insert(t.Context(), doc))
		blob := anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(repoID))
		_, err := storage.AnorakDocs.Save(blob, strings.NewReader("a"), 1)
		require.NoError(t, err)
		require.NoError(t, db.Insert(t.Context(), &anorak_model.DocRevision{OwnerID: 2, RepoID: repoID, DocID: doc.ID, Number: 1, DoerID: 2, Size: 1, SHA256: "x", MediaType: "text/markdown", StoragePath: blob}))
		docBlobs = append(docBlobs, blob)
	}
	for _, person := range []int64{2, 4} { // each person's note of the repo
		store := memory.StoreOf(person)
		require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(store)))
		require.NoError(t, memory.CreateStore(t.Context(), store, person))
		_, err := memory.Write(t.Context(), store, "", map[string]memory.Change{memory.File(memory.NoteRepo, 1): {Content: "a"}, memory.File(memory.NoteRepo, 2): {Content: "b"}}, "notes\n", user_model.NewGunterUser().NewGitSig())
		require.NoError(t, err)
	}
	stray := anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(1)) // as an upload that never committed leaves
	_, err := storage.AnorakDocs.Save(stray, strings.NewReader("b"), 1)
	require.NoError(t, err)

	assert.NoError(t, repo_service.DeleteRepositoryDirectly(t.Context(), 1))

	unittest.AssertNotExistsBean(t, &actions_model.ActionVariable{RepoID: 1})
	unittest.AssertNotExistsBean(t, &actions_model.ActionRunAttempt{RepoID: 1})
	unittest.AssertNotExistsBean(t, &actions_model.ActionTasksVersion{RepoID: 1})
	unittest.AssertNotExistsBean(t, &git_model.RenamedBranch{RepoID: 1})
	unittest.AssertNotExistsBean(t, &git_model.CommitStatusSummary{RepoID: 1})
	unittest.AssertNotExistsBean(t, &git_model.CommitStatusIndex{RepoID: 1})
	unittest.AssertNotExistsBean(t, &repo_model.RepoTransfer{RepoID: 1})
	unittest.AssertNotExistsBean(t, &anorak_model.Trigger{RepoID: 1})
	unittest.AssertNotExistsBean(t, &anorak_model.Run{RepoID: 1})
	unittest.AssertNotExistsBean(t, &anorak_model.RunFile{RunID: pipelineFiles[0].RunID})
	unittest.AssertNotExistsBean(t, &anorak_model.PipelineRepo{RepoID: 1})
	unittest.AssertNotExistsBean(t, &anorak_model.TriggerHistory{RepoID: 1})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: 2})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: 2})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.RunFile{RunID: pipelineFiles[1].RunID})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.PipelineRepo{RepoID: 2})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerHistory{RepoID: 2})
	unittest.AssertNotExistsBean(t, &anorak_model.Doc{RepoID: 1})
	unittest.AssertNotExistsBean(t, &anorak_model.DocRevision{RepoID: 1})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.DocRevision{RepoID: 2})
	for _, blob := range []string{docBlobs[0], stray} {
		_, err := storage.AnorakDocs.Stat(blob)
		assert.ErrorIs(t, err, fs.ErrNotExist, blob)
	}
	_, err = storage.AnorakDocs.Stat(docBlobs[1])
	assert.NoError(t, err)
	for _, person := range []int64{2, 4} {
		store := memory.StoreOf(person)
		head, err := memory.Head(t.Context(), store)
		require.NoError(t, err)
		notes, err := memory.Read(t.Context(), store, head, memory.File(memory.NoteRepo, 1), memory.File(memory.NoteRepo, 2))
		require.NoError(t, err)
		assert.Empty(t, notes[memory.File(memory.NoteRepo, 1)], "the deleted repo's note leaves every person's memory")
		assert.Equal(t, "b", notes[memory.File(memory.NoteRepo, 2)])
	}
}
