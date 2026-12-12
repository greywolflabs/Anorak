// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartCIBranchAfterTaskDelete(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	task := &anorak_model.AgentTask{RepoID: repo.ID, Index: 9001, DriverID: driver.ID}
	require.NoError(t, db.Insert(ctx, task))
	require.NoError(t, anorak_model.InsertAgentCIBranch(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: repo.ID, CIRepoID: repo.ID, Branch: "repo1/earlier", BaseSHA: "abc"}))

	locker := &askedLocker{Locker: globallock.NewMemoryLocker(), asked: make(chan string, 4)}
	defer globallock.MockLocker(locker)()
	key := taskCIBranchesLockKey(task.ID)
	release, err := globallock.Lock(ctx, key) // a call past its task check, before its reservation
	require.NoError(t, err)
	<-locker.asked
	_, err = db.DeleteByID[anorak_model.AgentTask](ctx, task.ID)
	require.NoError(t, err)
	deleted := make(chan struct{})
	go func() {
		deleteTaskCIBranches(ctx, driver, task, true)
		close(deleted)
	}()
	select {
	case asked := <-locker.asked:
		require.Equal(t, key, asked)
	case <-deleted:
		require.FailNow(t, "the delete took the rows without waiting for the call")
	}
	require.NoError(t, anorak_model.InsertAgentCIBranch(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: repo.ID, CIRepoID: 2, Branch: "repo1/late", BaseSHA: "abc"}))
	release()
	<-deleted
	unittest.AssertNotExistsBean(t, &anorak_model.AgentCIBranch{TaskID: task.ID}) // the rows made before and during the delete go with it

	// a call past its lease check waits for a delete taking the rows, then finds the task gone
	task = &anorak_model.AgentTask{RepoID: repo.ID, Index: 9002, DriverID: driver.ID}
	require.NoError(t, db.Insert(ctx, task))
	key = taskCIBranchesLockKey(task.ID)
	release, err = globallock.Lock(ctx, key)
	require.NoError(t, err)
	<-locker.asked
	started := make(chan error)
	go func() {
		_, err := startCIBranch(ctx, task.ID, repo, driver, repo, "repo1/gone")
		started <- err
	}()
	select {
	case asked := <-locker.asked:
		require.Equal(t, key, asked)
	case <-started:
		require.FailNow(t, "the call reserved its branch without waiting for the delete")
	}
	_, err = db.DeleteByID[anorak_model.AgentTask](ctx, task.ID)
	require.NoError(t, err)
	release()
	assertAgentErr(t, <-started, "not_found")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentCIBranch{TaskID: task.ID})
	head, err := taskBranchHead(ctx, repo, "repo1/gone")
	require.NoError(t, err)
	assert.Empty(t, head)
}

type askedLocker struct {
	globallock.Locker
	asked chan string
}

func (l *askedLocker) Lock(ctx context.Context, key string) (globallock.ReleaseFunc, error) {
	l.asked <- key
	return l.Locker.Lock(ctx, key)
}
