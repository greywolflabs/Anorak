// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func makeAgentsStore(t *testing.T, repo *repo_model.Repository) {
	require.NoError(t, journal.CreateStore(t.Context(), repo, repo.AgentsStorageRepo(), repo.ID, repo.ObjectFormatName))
}

func assertOwnsAgentsStore(t *testing.T, repo *repo_model.Repository) {
	has, err := journal.CheckStore(t.Context(), repo, repo.AgentsStorageRepo(), repo.ID)
	require.NoError(t, err)
	assert.True(t, has, "%s has its agents store", repo.FullName())
}

func TestRenameMovesTheAgentsStore(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	makeAgentsStore(t, repo)
	oldStore := repo.AgentsStorageRepo()

	taken := gitrepo.AgentsRepoByName(repo.OwnerName, "taken")
	require.NoError(t, os.MkdirAll(gitrepo.RepoLocalPath(taken), 0o755))
	require.ErrorAs(t, ChangeRepositoryName(ctx, doer, repo, "taken"), &repo_model.ErrRepoAlreadyExist{}, "a taken destination of the store refuses the rename")
	assertOwnsAgentsStore(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}))

	release, err := globallock.Lock(ctx, anorak_model.AgentRepoLockKey(repo.ID)) // as an agent write holds it
	require.NoError(t, err)
	waiting := make(chan struct{})
	defer test.MockVariableValue(&lockAgentRepo, func(ctx context.Context, repoID int64) (globallock.ReleaseFunc, error) {
		close(waiting)
		return globallock.Lock(ctx, anorak_model.AgentRepoLockKey(repoID))
	})()
	renamed := make(chan error, 1)
	go func() { renamed <- ChangeRepositoryName(ctx, doer, repo, "repo1-renamed") }()
	<-waiting
	assert.DirExists(t, gitrepo.RepoLocalPath(oldStore), "nothing moves while an agent write holds the lock")
	assert.Equal(t, "repo1", unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).Name)
	release()
	require.NoError(t, <-renamed)

	repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	assert.Equal(t, "repo1-renamed", repo.Name)
	assertOwnsAgentsStore(t, repo)
	assert.NoDirExists(t, gitrepo.RepoLocalPath(oldStore))
}

func TestRenameMovesEverythingBackWhenALaterStepFails(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	makeAgentsStore(t, repo)
	if !HasWiki(ctx, repo) {
		require.NoError(t, git.InitRepository(ctx, repo.WikiStorageRepo(), repo.ObjectFormatName))
	}
	// the wiki's move fails, after the store's and the code repo's
	require.NoError(t, os.WriteFile(gitrepo.RepoLocalPath(gitrepo.WikiRepoByName(repo.OwnerName, "moved")), []byte("x"), 0o644))

	require.Error(t, ChangeRepositoryName(ctx, doer, repo, "moved"))
	saved := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	assert.Equal(t, "repo1", saved.Name)
	exist, err := git.IsRepositoryExist(ctx, saved)
	require.NoError(t, err)
	assert.True(t, exist)
	assert.True(t, HasWiki(ctx, saved))
	assertOwnsAgentsStore(t, saved)
	assert.NoDirExists(t, gitrepo.RepoLocalPath(gitrepo.CodeRepoByName(repo.OwnerName, "moved")))
	assert.NoDirExists(t, gitrepo.RepoLocalPath(gitrepo.AgentsRepoByName(repo.OwnerName, "moved")))
}

func TestTransferMovesEverythingBackWhenTheStoreCantMove(t *testing.T) {
	registerNotifier()
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	require.NoError(t, repo.LoadOwner(ctx))
	makeAgentsStore(t, repo)
	owner := repo.OwnerID
	defer test.MockVariableValue(&renameAgentsStore, func(context.Context, git.RepositoryFacade, git.RepositoryFacade) error {
		return errors.New("no room") // after the code repo and wiki moved
	})()

	require.Error(t, AcceptTransferOwnership(ctx, repo, doer))
	saved := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	assert.Equal(t, owner, saved.OwnerID)
	exist, err := git.IsRepositoryExist(ctx, saved)
	require.NoError(t, err)
	assert.True(t, exist, "the code repo moved back")
	assertOwnsAgentsStore(t, saved)
	recipient := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	assert.NoDirExists(t, gitrepo.RepoLocalPath(gitrepo.CodeRepoByName(recipient.Name, repo.Name)))
}

func TestTransferMovesTheAgentsStore(t *testing.T) {
	registerNotifier()
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // repo_transfer.yml id=1 gives it to user 1
	require.NoError(t, repo.LoadOwner(ctx))
	makeAgentsStore(t, repo)
	oldStore := repo.AgentsStorageRepo()
	doc := &anorak_model.Doc{OwnerID: repo.OwnerID, RepoID: repo.ID, Kind: docs.KindDoc, Name: "a.md", LowerPath: "a.md", MediaType: "text/markdown", CreatorID: 2}
	require.NoError(t, db.Insert(ctx, doc))
	blob := anorak_model.NewDocBlobPath(anorak_model.RepoDocScope(repo.ID))
	_, err := storage.AnorakDocs.Save(blob, strings.NewReader("a"), 1)
	require.NoError(t, err)
	require.NoError(t, db.Insert(ctx, &anorak_model.DocRevision{OwnerID: repo.OwnerID, RepoID: repo.ID, DocID: doc.ID, Number: 1, DoerID: 2, Size: 1, SHA256: "x", MediaType: "text/markdown", StoragePath: blob}))

	require.NoError(t, AcceptTransferOwnership(ctx, repo, doer))
	transferred := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	assert.EqualValues(t, 1, transferred.OwnerID)
	assertOwnsAgentsStore(t, transferred)
	assert.NoDirExists(t, gitrepo.RepoLocalPath(oldStore))
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{ID: doc.ID, OwnerID: 1})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.DocRevision{StoragePath: blob, OwnerID: 1})
	_, err = storage.AnorakDocs.Stat(blob)
	assert.NoError(t, err, "a transfer leaves the blobs where they are")
}

func TestTransferRefusesATakenStoreDestination(t *testing.T) {
	registerNotifier()
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	require.NoError(t, repo.LoadOwner(ctx))
	makeAgentsStore(t, repo)
	owner := repo.OwnerID
	recipient := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	require.NoError(t, os.MkdirAll(gitrepo.RepoLocalPath(gitrepo.AgentsRepoByName(recipient.Name, repo.Name)), 0o755))

	require.ErrorAs(t, AcceptTransferOwnership(ctx, repo, doer), &repo_model.ErrRepoAlreadyExist{})
	unchanged := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	assert.Equal(t, owner, unchanged.OwnerID)
	exist, err := git.IsRepositoryExist(ctx, unchanged)
	require.NoError(t, err)
	assert.True(t, exist, "the code repo stays where it was")
	assertOwnsAgentsStore(t, unchanged)
}

func TestDeleteRemovesOnlyItsOwnAgentsStore(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	own := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	makeAgentsStore(t, own)
	require.NoError(t, DeleteRepositoryDirectly(ctx, own.ID))
	assert.NoDirExists(t, gitrepo.RepoLocalPath(own.AgentsStorageRepo()))

	other := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	stranger := gitrepo.RepositoryUnmanaged(t.TempDir())
	require.NoError(t, git.InitRepository(ctx, stranger, "sha1"))
	require.NoError(t, journal.CreateStore(ctx, gitrepo.RepositoryManaged("stranger", gitrepo.RepoLocalPath(stranger)), other.AgentsStorageRepo(), 999, "sha1"))
	require.NoError(t, DeleteRepositoryDirectly(ctx, other.ID))
	assert.DirExists(t, gitrepo.RepoLocalPath(other.AgentsStorageRepo()), "a store that isn't the repo's own stays")
}

func TestRepoSizeCountsTheAgentsStore(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	makeAgentsStore(t, repo)
	codeSize, err := git.CalcRepositorySize(repo)
	require.NoError(t, err)
	storeSize, err := git.CalcRepositorySize(repo.AgentsStorageRepo())
	require.NoError(t, err)
	require.Positive(t, storeSize)
	require.NoError(t, repo_module.UpdateRepoSize(ctx, repo))
	assert.Equal(t, codeSize+storeSize, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).GitSize)
}

func TestStartInAgentsStore(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	makeAgentsStore(t, repo)
	var startedIn string
	start := func(store git.RepositoryFacade) error {
		for _, key := range []string{anorak_model.AgentOwnerLockKey(repo.OwnerID), anorak_model.AgentRepoLockKey(repo.ID)} {
			free, release, err := globallock.TryLock(ctx, key)
			require.NoError(t, err)
			release()
			assert.False(t, free, "git starts under %s", key)
		}
		startedIn = gitrepo.RepoLocalPath(store)
		return nil
	}

	started, err := StartInAgentsStore(ctx, repo, start)
	require.NoError(t, err)
	assert.True(t, started)
	assert.Equal(t, gitrepo.RepoLocalPath(repo.AgentsStorageRepo()), startedIn)

	found, startedIn := *repo, ""
	require.NoError(t, ChangeRepositoryName(ctx, doer, repo, "repo1-renamed")) // while a request that found it waited
	started, err = StartInAgentsStore(ctx, &found, start)
	require.NoError(t, err)
	assert.False(t, started)
	assert.Empty(t, startedIn)
}

func TestRenameTransferAndDeleteWaitForAJournalMigration(t *testing.T) {
	for name, tc := range map[string]struct {
		repo int64
		op   func(ctx context.Context, repo *repo_model.Repository) error
	}{
		"rename": {1, func(ctx context.Context, repo *repo_model.Repository) error {
			return ChangeRepositoryName(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), repo, "repo1-renamed")
		}},
		"transfer": {3, func(ctx context.Context, repo *repo_model.Repository) error {
			return AcceptTransferOwnership(ctx, repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}))
		}},
		"delete": {1, func(ctx context.Context, repo *repo_model.Repository) error {
			return DeleteRepositoryDirectly(ctx, repo.ID)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			registerNotifier()
			unittest.PrepareTestEnv(t)
			ctx := t.Context()
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: tc.repo})
			require.NoError(t, repo.LoadOwner(ctx))
			makeAgentsStore(t, repo)
			store := gitrepo.RepoLocalPath(repo.AgentsStorageRepo())
			release, err := globallock.Lock(ctx, anorak_model.AgentJournalMigrationLockKey(repo.ID)) // as a migration holds it
			require.NoError(t, err)
			waiting := make(chan struct{})
			defer test.MockVariableValue(&lockAgentMigration, func(ctx context.Context, repoID int64) (globallock.ReleaseFunc, error) {
				close(waiting)
				return globallock.Lock(ctx, anorak_model.AgentJournalMigrationLockKey(repoID))
			})()
			done := make(chan error, 1)
			go func() { done <- tc.op(ctx, repo) }()
			<-waiting
			assert.DirExists(t, store, "the store stays while a migration fills it")
			release()
			require.NoError(t, <-done)
			assert.NoDirExists(t, store, "and goes once it is done")
		})
	}
}
