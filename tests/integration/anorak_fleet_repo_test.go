// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ensureFleetRepo(t *testing.T, doer *user_model.User) *repo_model.Repository {
	var repo *repo_model.Repository
	require.NoError(t, anorak_model.WithFleet(t.Context(), func(ctx context.Context) (err error) {
		repo, err = anorak_service.EnsureFleetRepo(ctx, doer)
		return err
	}))
	return repo
}

// TestAnorakFleetRepo makes the hidden fleet repository and follows it through the lists, its own page and the
// changes it refuses while it is the fleet's.
func TestAnorakFleetRepo(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.Fleet))) })
		suffixes := []string{"aaaaaa", "aaaaaa", "bbbbbb"}
		defer test.MockVariableValue(&anorak_service.FleetRepoSuffix, func() string {
			s := suffixes[0]
			suffixes = suffixes[1:]
			return s
		})()
		_, err := repo_service.CreateRepository(ctx, admin, admin, repo_service.CreateRepoOptions{Name: "fleet-aaaaaa"})
		require.NoError(t, err)

		// two at once make one, under a name the admin doesn't have yet
		repos, errs := make([]*repo_model.Repository, 2), make([]error, 2)
		var wg sync.WaitGroup
		for i := range repos {
			wg.Go(func() {
				errs[i] = anorak_model.WithFleet(ctx, func(ctx context.Context) (err error) {
					repos[i], err = anorak_service.EnsureFleetRepo(ctx, admin)
					return err
				})
			})
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.Equal(t, repos[0].ID, repos[1].ID)
		repo := repos[0]
		assert.Equal(t, "fleet-bbbbbb", repo.Name)
		assert.Equal(t, admin.ID, repo.OwnerID)
		assert.True(t, repo.IsPrivate)
		assert.False(t, repo.IsEmpty)
		is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
		require.NoError(t, err)
		assert.False(t, is, "not a pipeline repository")
		id, err := anorak_model.GetFleetRepoID(ctx, 0)
		require.NoError(t, err)
		assert.Equal(t, repo.ID, id)

		// hidden from every list, signed in and out, still at its own address for its owner and site admins
		sess := loginUser(t, "user1")
		token := getTokenForLoggedInUser(t, sess, auth_model.AccessTokenScopeReadRepository, auth_model.AccessTokenScopeReadUser)
		for _, page := range []string{"/explore/repos?q=fleet", "/user1?tab=repositories&q=fleet", "/repo/search?q=fleet"} {
			assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "fleet-bbbbbb", page)
		}
		for _, page := range []string{"/explore/repos?q=fleet", "/user1?tab=repositories&q=fleet", "/api/v1/repos/search?q=fleet"} {
			assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "fleet-bbbbbb", "signed out: "+page)
		}
		for _, list := range []string{"/api/v1/repos/search?q=fleet", "/api/v1/user/repos", "/api/v1/users/user1/repos"} {
			assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", list).AddTokenAuth(token), http.StatusOK).Body.String(), "fleet-bbbbbb", list)
		}
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/explore/repos?q=fleet"), http.StatusOK).Body.String(), "fleet-aaaaaa", "the admin's own fleet-aaaaaa is listed")
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/-/admin/repos?q=fleet-bbbbbb"), http.StatusOK).Body.String(), "fleet repository")
		home := sess.MakeRequest(t, NewRequest(t, "GET", "/user1/fleet-bbbbbb"), http.StatusOK).Body.String()
		assert.Contains(t, home, `<a href="/-/admin/actions/fleet">`, "the header says it's the fleet's")
		assert.Contains(t, home, "becomes the next version")
		loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", "/user1/fleet-bbbbbb"), http.StatusNotFound)
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user1/fleet-bbbbbb/settings/pipelines"), http.StatusOK).Body.String(), `name="pipeline_repo"`)

		// it never counts against a limit
		admin = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		limited := *admin
		limited.MaxRepoCreation, limited.IsAdmin = admin.NumRepos, false
		assert.False(t, limited.CanCreateRepoIn(&limited))
		assert.True(t, repo_model.CanCreateRepoIn(ctx, &limited, &limited))

		// while it is the fleet's: not public, transferred, archived or a pipeline repository; renamed is fine
		writeToken := getTokenForLoggedInUser(t, sess, auth_model.AccessTokenScopeWriteRepository)
		public, archived := false, true
		path := "/api/v1/repos/user1/fleet-bbbbbb"
		resp := MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, &api.EditRepoOption{Private: &public}).AddTokenAuth(writeToken), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), "can't be made public while it is")
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, &api.EditRepoOption{Archived: &archived}).AddTokenAuth(writeToken), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithJSON(t, "POST", path+"/transfer", &api.TransferRepoOption{NewOwner: "user2"}).AddTokenAuth(writeToken), http.StatusUnprocessableEntity)
		require.ErrorIs(t, anorak_service.SetPipelineRepo(ctx, repo, true), util.ErrInvalidArgument)
		repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID})
		assert.True(t, repo.IsPrivate)
		assert.False(t, repo.IsArchived)
		assert.Equal(t, admin.ID, repo.OwnerID)
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, admin, repo, "my-fleet"))
		assert.Equal(t, repo.ID, ensureFleetRepo(t, admin).ID, "found by its ID")

		// deleted: the fleet has none, and a making a start cut short is adopted next time
		require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, repo.ID))
		id, err = anorak_model.GetFleetRepoID(ctx, 0)
		require.NoError(t, err)
		assert.Zero(t, id)
		half, err := repo_service.CreateRepository(ctx, admin, admin, repo_service.CreateRepoOptions{Name: "fleet-cccccc", IsPrivate: true})
		require.NoError(t, err)
		require.True(t, half.IsEmpty)
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MakingOwnerID: admin.ID, MakingName: "fleet-cccccc"}, "making_owner_id", "making_name"))
		repo = ensureFleetRepo(t, admin)
		assert.Equal(t, half.ID, repo.ID)
		assert.False(t, repo.IsEmpty, "it got its README")
		row, err := anorak_model.GetFleet(ctx, 0)
		require.NoError(t, err)
		assert.Empty(t, row.MakingName)
		assert.Equal(t, repo.ID, row.RepoID)
	})
}

// TestAnorakFleetMoveTuck tucks a fleet-only pipeline repository at start: unmarked, renamed, still the fleet's, and a
// start cut short before the rename finishes it.
func TestAnorakFleetMoveTuck(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		t.Cleanup(func() {
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.Fleet), new(anorak_model.FleetApply)))
		})
		old, err := repo_service.CreateRepository(ctx, admin, admin, repo_service.CreateRepoOptions{Name: "fleet", IsPrivate: true, AutoInit: true, Readme: "Default"})
		require.NoError(t, err)
		require.NoError(t, createOrReplaceFileInBranch(admin, old, "runners/fleet.yaml", old.DefaultBranch, "{}\n"))
		require.NoError(t, createOrReplaceFileInBranch(admin, old, ".gitignore", old.DefaultBranch, "*.tmp\n"))
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, old))
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, old.ID))
		head, err := git.GetBranchCommitID(ctx, old, old.DefaultBranch)
		require.NoError(t, err)
		applied := &anorak_model.FleetApply{RepoID: old.ID, CommitSHA: head, DoerID: admin.ID, How: anorak_model.FleetHowApply, State: anorak_model.FleetApplyApplied}
		require.NoError(t, db.Insert(ctx, applied))

		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: old.ID})
		assert.Regexp(t, `^fleet-[0-9a-f]{6}$`, repo.Name)
		unittest.AssertNotExistsBean(t, &anorak_model.PipelineRepo{RepoID: old.ID})
		row, err := anorak_model.GetFleet(ctx, 0)
		require.NoError(t, err)
		assert.Equal(t, []any{old.ID, anorak_model.FleetMovedTucked, "user1/fleet", ""}, []any{row.RepoID, row.MovedHow, row.MovedFrom, row.MoveError})
		assert.Equal(t, head, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{ID: applied.ID}).CommitSHA, "its applied state stays")
		assert.NotContains(t, loginUser(t, "user1").MakeRequest(t, NewRequest(t, "GET", "/repo/search?q=fleet"), http.StatusOK).Body.String(), repo.Name)

		// a rename a start didn't get to is done at the next, and then nothing more
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, admin, repo, "fleet-old"))
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedHow: anorak_model.FleetMovedTucking}, "moved_how"))
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: old.ID})
		assert.Regexp(t, `^fleet-[0-9a-f]{6}$`, repo.Name)
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, admin, repo, "renamed-by-hand"))
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		assert.Equal(t, "renamed-by-hand", unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: old.ID}).Name)
	})
}

// TestAnorakFleetMoveCopy copies the fleet of an organization's pipeline repository holding pipelines into a new hidden
// repository at start: the applied version and the unapplied head as versions 1 and 2 with the same trees, the applied
// row pointing at version 1, the old repository untouched. A start cut short after the push switches on the next.
func TestAnorakFleetMoveCopy(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		org3 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
		t.Cleanup(func() {
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.Fleet), new(anorak_model.FleetApply), new(anorak_model.FleetSlot)))
		})
		old, err := repo_service.CreateRepository(ctx, admin, org3, repo_service.CreateRepoOptions{Name: "ci", AutoInit: true, Readme: "Default"})
		require.NoError(t, err)
		write := func(path, content string) string {
			require.NoError(t, createOrReplaceFileInBranch(admin, old, path, old.DefaultBranch, content))
			head, err := git.GetBranchCommitID(ctx, old, old.DefaultBranch)
			require.NoError(t, err)
			return head
		}
		write("pipelines/build.yaml", "on: push\n")
		write("runners/templates/go/Containerfile", "FROM golang:1.27\n")
		appliedAt := write("runners/fleet.yaml", "go: 1\n")
		headAt := write("runners/fleet.yaml", "go: 2\n")
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, old))
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, old.ID))
		earlier := &anorak_model.FleetApply{RepoID: old.ID, CommitSHA: appliedAt, DoerID: admin.ID, How: anorak_model.FleetHowApply, State: anorak_model.FleetApplyApplied}
		applied := &anorak_model.FleetApply{
			RepoID: old.ID, CommitSHA: appliedAt, DoerID: admin.ID, How: anorak_model.FleetHowApply, State: anorak_model.FleetApplyApplied,
			SpecHash: "spec", Spec: `{"templates":[]}`, Images: map[string]string{"go": "recipe"},
		}
		pending := &anorak_model.FleetApply{RepoID: old.ID, CommitSHA: headAt, DoerID: admin.ID, How: anorak_model.FleetHowMerge, State: anorak_model.FleetApplyPending}
		require.NoError(t, db.Insert(ctx, earlier, applied, pending))
		slots := []*anorak_model.FleetSlot{
			{Template: "go", ApplyID: applied.ID, Key: "anorak-fleet-go-0-11111111", Phase: anorak_model.FleetSlotReady},
			{Template: "go", Idx: 1, ApplyID: earlier.ID, Key: "anorak-fleet-go-1-22222222", Phase: anorak_model.FleetSlotReady},
		}
		require.NoError(t, db.Insert(ctx, slots))
		runnersTree := func(repo *repo_model.Repository, sha string) string {
			gitRepo, err := git.OpenRepository(ctx, repo)
			require.NoError(t, err)
			defer gitRepo.Close()
			commit, err := gitRepo.GetCommit(ctx, sha)
			require.NoError(t, err)
			te, err := commit.GetTreeEntryByPath(ctx, gitRepo, "runners")
			require.NoError(t, err)
			return te.ID.String()
		}
		versions := func(repo *repo_model.Repository) []string {
			gitRepo, err := git.OpenRepository(ctx, repo)
			require.NoError(t, err)
			defer gitRepo.Close()
			commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
			require.NoError(t, err)
			shas := []string{commit.ID.String()}
			for commit.ParentCount() > 0 {
				commit, err = commit.Parent(ctx, gitRepo, 0)
				require.NoError(t, err)
				shas = append([]string{commit.ID.String()}, shas...)
			}
			return shas
		}

		check := func() *repo_model.Repository {
			repo, _, err := anorak_service.FleetRepo(ctx)
			require.NoError(t, err)
			require.NotNil(t, repo)
			assert.NotEqual(t, old.ID, repo.ID)
			assert.Regexp(t, `^fleet-[0-9a-f]{6}$`, repo.Name)
			assert.Equal(t, admin.ID, repo.OwnerID, "the site admin who applied it, as the old owner is an organization")
			assert.True(t, repo.IsPrivate)
			v := versions(repo)
			require.Len(t, v, 2)
			assert.Equal(t, runnersTree(old, appliedAt), runnersTree(repo, v[0]), "version 1 is the applied fleet, tree for tree")
			assert.Equal(t, runnersTree(old, headAt), runnersTree(repo, v[1]), "version 2 the head not applied yet")
			got := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{ID: applied.ID})
			assert.Equal(t, []any{repo.ID, v[0], "spec", map[string]string{"go": "recipe"}, admin.ID}, []any{got.RepoID, got.CommitSHA, got.SpecHash, got.Images, got.DoerID})
			assert.Equal(t, anorak_model.FleetApplySkipped, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{ID: pending.ID}).State)
			row, err := anorak_model.GetFleet(ctx, 0)
			require.NoError(t, err)
			assert.Equal(t, []any{repo.ID, int64(0), anorak_model.FleetMovedCopied, "org3/ci", ""}, []any{row.RepoID, row.MovingRepoID, row.MovedHow, row.MovedFrom, row.MoveError})
			unittest.AssertExistsAndLoadBean(t, &anorak_model.PipelineRepo{RepoID: old.ID})
			oldHead, err := git.GetBranchCommitID(ctx, old, old.DefaultBranch)
			require.NoError(t, err)
			assert.Equal(t, headAt, oldHead, "the old repository is left alone")
			return repo
		}

		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		repo := check()
		v := versions(repo)

		// what Status and the fleet's readers see: version 2 waits for an apply, runners keep their commits
		s, err := anorak_service.FleetStatusOf(ctx)
		require.NoError(t, err)
		require.NotNil(t, s.Head)
		assert.Equal(t, v[1], s.Head.Commit)
		assert.False(t, s.Head.SameCommit)
		require.NotNil(t, s.Applied)
		oldRepo := map[string]bool{}
		for _, tpl := range s.Applied.Templates {
			for _, r := range tpl.Runners {
				oldRepo[r.Commit] = r.OldRepo
			}
		}
		assert.Equal(t, map[string]bool{v[0]: false, appliedAt: true}, oldRepo, "a runner of an earlier apply keeps its commit, unlinked")
		ed, err := anorak_service.ReadFleetEditor(ctx)
		require.NoError(t, err)
		assert.Equal(t, repo.ID, ed.RepoID)
		assert.Equal(t, v[1], ed.Commit)
		assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", "/explore/repos?q=ci"), http.StatusOK).Body.String(), repo.Name)

		// back to a start that stopped before the switch, its tips saved as given
		unswitch := func(head, next string) {
			require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{RepoID: old.ID, MovingRepoID: repo.ID, MoveHead: head, MoveNext: next},
				"repo_id", "moving_repo_id", "move_head", "move_next", "moved_how", "moved_from"))
			_, err := db.GetEngine(ctx).ID(applied.ID).Cols("repo_id", "commit_sha").Update(&anorak_model.FleetApply{RepoID: old.ID, CommitSHA: appliedAt})
			require.NoError(t, err)
		}

		// cut short after the push, before its bookkeeping: the next start takes that push
		unswitch("", v[1])
		_, err = db.GetEngine(ctx).ID(repo.ID).Cols("is_empty").Update(&repo_model.Repository{IsEmpty: true})
		require.NoError(t, err)
		assert.NotContains(t, loginUser(t, "user1").MakeRequest(t, NewRequest(t, "GET", "/repo/search?q=fleet"), http.StatusOK).Body.String(), repo.Name, "hidden while it is being copied into")
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		assert.Equal(t, repo.ID, check().ID)
		assert.Equal(t, v, versions(repo), "nothing pushed twice")

		// the old fleet moving on after a start that failed once it had pushed: the next one replaces the stale push
		unswitch(v[1], "")
		headAt = write("runners/fleet.yaml", "go: 3\n")
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		assert.Equal(t, repo.ID, check().ID)
		replaced := versions(repo)
		assert.NotEqual(t, v[1], replaced[1], "version 2 is the new head")

		// a replacement cut short before its tip was saved, and a plan of one commit now that the head is the applied
		// fleet again: the next start replaces it too
		unswitch(v[1], replaced[1])
		headAt = write("runners/fleet.yaml", "go: 1\n")
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		row, err := anorak_model.GetFleet(ctx, 0)
		require.NoError(t, err)
		assert.Equal(t, []any{repo.ID, ""}, []any{row.RepoID, row.MoveError})
		one := versions(repo)
		require.Len(t, one, 1)
		assert.Equal(t, runnersTree(old, appliedAt), runnersTree(repo, one[0]))

		// one that holds commits the move didn't write is never switched to
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{RepoID: old.ID, MovingRepoID: repo.ID, MoveHead: strings.Repeat("0", 40)}, "repo_id", "moving_repo_id", "move_head"))
		anorak_service.MoveFleetIntoHiddenRepo(ctx)
		row, err = anorak_model.GetFleet(ctx, 0)
		require.NoError(t, err)
		assert.Equal(t, old.ID, row.RepoID)
		assert.Contains(t, row.MoveError, "holds commits the move didn't write")
	})
}
