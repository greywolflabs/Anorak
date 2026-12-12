// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetDeploy deploys runners with the Add runners form: the first deploy makes the fleet repository, writes
// the template and its count and applies them, removing the runner container in its way; later deploys change the
// count; changes waiting for an apply, a moved head and a protected default branch each stop it as they should.
func TestAnorakFleetDeploy(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		home := t.TempDir()
		conf := filepath.Join(home, "containers.json")
		require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
		restoreConf := test.MockVariableValue(&runners.ConfigPath, conf)
		defer test.MockVariableValue[runners.Commands](&runners.Exec, &fleetExec{})()
		defer test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
			return runners.Account{UID: "1000", Name: "me", Home: home}, nil
		})()
		defer test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
		defer test.MockVariableValue(&runners.Machine, func(string) (float64, int64, error) { return 8, 16 * 1024 * 1024 * 1024, nil })()
		defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")()
		defer func() {
			restoreConf()
			require.NoError(t, runners.FleetPass(ctx))
		}()
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		t.Cleanup(func() {
			ctx := context.Background()
			if id, err := anorak_model.GetFleetRepoID(ctx, 0); err == nil && id != 0 {
				require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, id))
			}
			require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, 0))
			require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.FleetLabel), new(anorak_model.FleetApply), new(anorak_model.FleetSlot)))
			_, err := db.GetEngine(ctx).Where("name LIKE ?", "anorak-%").Delete(new(actions_model.ActionRunner))
			require.NoError(t, err)
		})
		container := &actions_model.ActionRunner{UUID: "deploy-container", Name: anorak_model.RunnerContainerPrefix + "0123456789ab", AgentLabels: []string{"ubuntu-latest", "ubuntu-24.04", "ubuntu-22.04"}}
		require.NoError(t, actions_model.CreateRunner(ctx, container))

		page := loginUser(t, "user1")
		deploy := func(o *api.FleetDeployOption, status int) *anorak_service.FleetDeployResult {
			resp := page.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/deploy", o), status)
			res := &anorak_service.FleetDeployResult{}
			if status != http.StatusConflict {
				DecodeJSON(t, resp, res)
			}
			return res
		}
		form := func() *anorak_service.FleetDeployForm {
			f := &anorak_service.FleetDeployForm{}
			DecodeJSON(t, page.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet/deploy"), http.StatusOK), f)
			return f
		}
		loginUser(t, "user2").MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/deploy", &api.FleetDeployOption{}), http.StatusForbidden)

		f := form()
		assert.Equal(t, "user1/fleet-…", f.Repo, "named when made")
		assert.True(t, f.NewRepo)
		ubuntu := f.Presets[0].Fields
		first := &api.FleetDeployOption{Name: "ubuntu", Labels: ubuntu.Labels, From: ubuntu.From, CPU: ubuntu.CPU, Memory: ubuntu.Memory, Lifetime: ubuntu.Lifetime, Count: 2, Check: true}
		res := deploy(first, http.StatusOK)
		require.Len(t, res.Clashes, 1)
		assert.True(t, res.Clashes[0].Removable)
		assert.False(t, res.Ready(), "the container holds ubuntu-latest")
		first.Remove = []int64{container.ID}
		res = deploy(first, http.StatusOK)
		assert.True(t, res.Ready(), "%+v", res)
		assert.InDelta(t, 4.0, res.Capacity.PeakCPUs, 0.001, "the container leaving isn't counted")
		assert.Zero(t, unittest.GetCount(t, &repo_model.Repository{OwnerID: admin.ID}, "lower_name LIKE 'fleet-%'"), "a check makes nothing")

		first.Check = false
		res = deploy(first, http.StatusOK)
		assert.Equal(t, "applied", res.Applied, res.ApplyError)
		assert.Equal(t, []string{container.Name}, res.Removed)
		repo, _, err := anorak_service.FleetRepo(ctx)
		require.NoError(t, err)
		require.NotNil(t, repo)
		assert.Regexp(t, `^fleet-[0-9a-f]{6}$`, repo.Name)
		assert.Equal(t, admin.ID, repo.OwnerID)
		assert.True(t, repo.IsPrivate)
		assert.Equal(t, repo.FullName(), res.Repo)
		is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
		require.NoError(t, err)
		assert.False(t, is, "not a pipeline repository")
		readToken := getUserToken(t, "user1", auth_model.AccessTokenScopeReadRepository)
		read := func(path string) string {
			return MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+repo.FullName()+"/raw/"+path).AddTokenAuth(readToken), http.StatusOK).Body.String()
		}
		assert.Equal(t, "ubuntu: 2\n", read("runners/fleet.yaml"))
		assert.Contains(t, read("runners/templates/ubuntu.yaml"), "lifetime: long-lived")
		applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
		require.NoError(t, err)
		assert.Equal(t, res.Commit, applied.CommitSHA)
		v, err := anorak_service.VersionAt(ctx, repo, res.Commit)
		require.NoError(t, err)
		assert.False(t, v.Pushed, "History doesn't call Add runners' commit pushed with git")
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: container.ID})

		f = form()
		require.Len(t, f.Kinds, 1)
		assert.Equal(t, anorak_service.FleetDeployKind{Name: "ubuntu", Count: 2, Form: f.Kinds[0].Form, Editable: true}, f.Kinds[0])
		more := &api.FleetDeployOption{RepoID: f.RepoID, Head: f.Head, Template: "ubuntu", Count: 3}
		deploy(&api.FleetDeployOption{RepoID: f.RepoID, Head: "0000000", Template: "ubuntu", Count: 3}, http.StatusConflict)
		res = deploy(more, http.StatusOK)
		assert.Equal(t, "applied", res.Applied, res.ApplyError)
		assert.Equal(t, "ubuntu: 3\n", read("runners/fleet.yaml"))

		// a change no site admin applied stops a deploy, which would apply it unseen
		_, err = files_service.ChangeRepoFiles(ctx, repo, admin, &files_service.ChangeRepoFilesOptions{
			OldBranch: repo.DefaultBranch, Message: "four",
			Files: []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "runners/fleet.yaml", ContentReader: strings.NewReader("ubuntu: 4\n")}},
		})
		require.NoError(t, err)
		f = form()
		res = deploy(&api.FleetDeployOption{RepoID: f.RepoID, Head: f.Head, Template: "ubuntu", Count: 5}, http.StatusUnprocessableEntity)
		require.Len(t, res.Refusals, 1)
		assert.Contains(t, res.Refusals[0], "aren't applied yet")
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, f.Head, 0)
		require.NoError(t, err)

		// a protected default branch gets a pull request
		token := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteRepository)
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+repo.FullName()+"/branch_protections", &api.CreateBranchProtectionOption{RuleName: repo.DefaultBranch}).AddTokenAuth(token), http.StatusCreated)
		res = deploy(&api.FleetDeployOption{RepoID: f.RepoID, Head: f.Head, Template: "ubuntu", Count: 3, Check: true}, http.StatusOK)
		assert.True(t, res.Protected)
		res = deploy(&api.FleetDeployOption{RepoID: f.RepoID, Head: f.Head, Template: "ubuntu", Count: 3}, http.StatusOK)
		require.NotNil(t, res.Pull)
		assert.Empty(t, res.Applied)
		head, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
		require.NoError(t, err)
		assert.Equal(t, f.Head, head, "nothing on the default branch")

		// the API takes the same deploy, with an admin token
		adminToken := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/admin/actions/fleet/deploy", &api.FleetDeployOption{RepoID: f.RepoID, Head: f.Head, Template: "ubuntu", Count: 2, Check: true}).AddTokenAuth(adminToken), http.StatusOK)
		var out api.FleetDeployResult
		DecodeJSON(t, resp, &out)
		assert.Equal(t, repo.FullName(), out.Repository)
		assert.True(t, out.Protected)
	})
}
