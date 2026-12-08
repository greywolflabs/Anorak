// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	mirror_service "gitea.dev/services/mirror"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakJournalRefs checks that a task's conversation cannot be pushed to or deleted, and stays out of forks and
// push mirrors.
func TestAnorakJournalRefs(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		sig := &git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: time.Now()}
		conversation, err := journal.Append(ctx, repo1, git.Sha1ObjectFormat, "", []agent.Envelope{{
			V: 1, ID: "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b", Task: 1, Seq: 1, Time: time.Now(), Kind: agent.KindComment,
			Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
		}}, journal.Meta{Index: 1, Phase: agent.PhasePlan, Status: agent.StatusQueued}, sig)
		require.NoError(t, err)
		head := func(repo *repo_model.Repository) string {
			h, err := journal.Head(ctx, repo, 1)
			require.NoError(t, err)
			return h
		}

		t.Run("PushRefused", func(t *testing.T) {
			dstPath := t.TempDir()
			cloneURL := *u
			cloneURL.Path = repo1.FullName() + ".git"
			cloneURL.User = url.UserPassword("user1", userPassword) // a site admin, refused all the same
			doGitClone(dstPath, &cloneURL)(t)
			doGitPushTestRepositoryFail(dstPath, "origin", "HEAD:refs/anorak/tasks/9")(t)
			doGitPushTestRepositoryFail(dstPath, "origin", ":refs/anorak/tasks/1")(t)
			doGitPushTestRepositoryFail(dstPath, "origin", "+HEAD:refs/anorak/tasks/1")(t)
			doGitPushTestRepositoryFail(dstPath, "origin", "HEAD:refs/upstream/heads/master")(t) // an imported repo's upstream's
			assert.Equal(t, conversation, head(repo1))
			h9, err := journal.Head(ctx, repo1, 9)
			require.NoError(t, err)
			assert.Empty(t, h9)
		})

		t.Run("ForkHoldsNoConversation", func(t *testing.T) {
			user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
			fork, err := repo_service.ForkRepository(ctx, user4, user4, repo_service.ForkRepoOptions{BaseRepo: repo1, Name: "repo1-fork"})
			require.NoError(t, err)
			assert.Empty(t, head(fork))
			_, _, err = gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(conversation).WithRepo(fork).RunStdString(ctx)
			assert.Error(t, err, "the fork must not hold the conversation's objects")
			_, _, err = gitcmd.NewCommand("rev-parse", "--verify").AddDynamicArguments("refs/heads/master").WithRepo(fork).RunStdString(ctx)
			assert.NoError(t, err, "branches still come along")
		})

		t.Run("PushMirrorLeavesConversationsOut", func(t *testing.T) {
			_ = db.TruncateBeans(ctx, &repo_model.PushMirror{})
			user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			target, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "repo1-mirror"}, true)
			require.NoError(t, err)
			session := loginUser(t, user2.Name)
			testCreatePushMirror(t, session, user2.Name, repo1.Name, fmt.Sprintf("%s%s/%s", u.String(), user2.Name, target.Name), user2.LowerName, userPassword, "0")
			mirrors, _, err := repo_model.GetPushMirrorsByRepoID(ctx, repo1.ID, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, mirrors, 1)
			require.True(t, mirror_service.SyncPushMirror(ctx, mirrors[0].ID))
			_, _, err = gitcmd.NewCommand("rev-parse", "--verify").AddDynamicArguments("refs/heads/master").WithRepo(target).RunStdString(ctx)
			assert.NoError(t, err, "branches are mirrored")
			assert.Empty(t, head(target), "conversations are not")
		})
	})
}
