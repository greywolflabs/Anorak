// Copyright 2026 The Anorak Authors. All rights reserved.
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

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/services/anorak/runners"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fleetEnv is user2/repo1 as the fleet repository, with runner containers swapped for fakes on a machine of cpus CPUs
type fleetEnv struct {
	t       *testing.T
	ctx     context.Context
	repo    *repo_model.Repository
	admin   *user_model.User
	home    string
	cpus    float64
	realURL string // the test server's address
}

func newFleetEnv(t *testing.T) *fleetEnv {
	e := &fleetEnv{t: t, ctx: t.Context(), cpus: 8, home: t.TempDir(), realURL: setting.AppURL}
	conf := filepath.Join(e.home, "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	restoreConf := test.MockVariableValue(&runners.ConfigPath, conf)
	restores := []func(){
		test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase),
		test.MockVariableValue[runners.Commands](&runners.Exec, &fleetExec{}),
		test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
			return runners.Account{UID: "1000", Name: "me", Home: e.home}, nil
		}),
		test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil }),
		test.MockVariableValue(&runners.Machine, func(string) (float64, int64, error) { return e.cpus, 16 * 1024 * 1024 * 1024, nil }),
		test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/"), // one a container can reach, for Apply's check
	}
	e.repo = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	e.admin = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	require.NoError(t, anorak_model.MarkPipelineRepo(e.ctx, e.repo))
	require.NoError(t, anorak_model.SetFleetRepoID(e.ctx, 0, e.repo.ID))
	t.Cleanup(func() {
		restoreConf() // no pass may start once the swaps go, and one in flight finishes before them
		require.NoError(t, runners.FleetPass(e.ctx))
		for _, restore := range restores {
			restore()
		}
		ctx := context.Background()
		require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, e.repo.ID))
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Fleet), new(anorak_model.FleetLabel), new(anorak_model.FleetApply), new(anorak_model.FleetSlot)))
		_, err := db.GetEngine(ctx).Where("name LIKE ?", "anorak-fleet-%").Delete(new(actions_model.ActionRunner))
		require.NoError(t, err)
	})
	return e
}

func (e *fleetEnv) head() string {
	sha, err := git.GetBranchCommitID(e.ctx, e.repo, e.repo.DefaultBranch)
	require.NoError(e.t, err)
	return sha
}

// change writes files as one commit on the default branch, or on a new branch from it
func (e *fleetEnv) change(branch string, files ...*files_service.ChangeRepoFile) {
	opts := &files_service.ChangeRepoFilesOptions{OldBranch: e.repo.DefaultBranch, NewBranch: branch, Files: files}
	_, err := files_service.ChangeRepoFiles(e.ctx, e.repo, e.admin, opts)
	require.NoError(e.t, err)
}

func fleetFile(op, path, content string) *files_service.ChangeRepoFile {
	return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
}

// merge opens a pull request from branch and merges it as the admin, which applies the fleet by itself
func (e *fleetEnv) merge(branch string) {
	pr := &issues_model.PullRequest{HeadRepoID: e.repo.ID, BaseRepoID: e.repo.ID, HeadBranch: branch, BaseBranch: e.repo.DefaultBranch, HeadRepo: e.repo, BaseRepo: e.repo, Type: issues_model.PullRequestGitea}
	issue := &issues_model.Issue{RepoID: e.repo.ID, Title: "fleet " + branch, PosterID: e.admin.ID, Poster: e.admin, IsPull: true}
	require.NoError(e.t, pull_service.NewPullRequest(e.ctx, &pull_service.NewPullRequestOptions{Repo: e.repo, Issue: issue, PullRequest: pr}))
	require.NoError(e.t, pull_service.Merge(e.ctx, pr.ID, e.admin, repo_model.MergeStyleMerge, "", "fleet "+branch, false))
}

// TestAPIAnorakFleet reads the fleet's status and applies it through the admin API: pending changes against the applied
// fleet, its runners with their version and current job, the confirmations an apply needs, and an Apply after a merge
// applied the head already.
func TestAPIAnorakFleet(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		adminToken := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		getStatus := func() *api.FleetStatus {
			resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/actions/fleet").AddTokenAuth(adminToken), http.StatusOK)
			s := &api.FleetStatus{}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), s))
			return s
		}
		apply := func(status int, body map[string]any) map[string]any {
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/admin/actions/fleet/apply", body).AddTokenAuth(adminToken), status)
			var out map[string]any
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
			return out
		}
		applies := func() int {
			return unittest.GetCount(t, &anorak_model.FleetApply{State: anorak_model.FleetApplyApplied})
		}
		audits := func() int {
			return unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetApply})
		}

		MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/actions/fleet").AddTokenAuth(getUserToken(t, "user2", auth_model.AccessTokenScopeWriteAdmin)), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/actions/fleet").AddTokenAuth(getUserToken(t, "user1", auth_model.AccessTokenScopeReadRepository)), http.StatusForbidden)

		// a push waits for Apply, which needs the capacity confirmed on a one-CPU machine
		e.cpus = 1
		e.change("", fleetFile("create", "runners/fleet.yaml", "go: 1\n"),
			fleetFile("create", "runners/templates/go.yaml", "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n"))
		s := getStatus()
		require.NotNil(t, s.Repository)
		assert.Equal(t, "user2/repo1", s.Repository.FullName)
		assert.True(t, s.ContainersOn)
		assert.Nil(t, s.Applied)
		require.NotNil(t, s.Head)
		assert.Equal(t, []any{e.head(), true, false, 1, 1}, []any{s.Head.Commit, s.Head.SpecDiffers, s.Head.Applied, s.Head.Templates, s.Head.Runners})
		assert.Equal(t, []api.FleetChange{{Template: "go", Kind: "added", To: 1, Fields: []string{}}}, s.Head.Changes)
		assert.Equal(t, []string{"capacity"}, s.Head.Needs)
		require.NotNil(t, s.Capacity)
		assert.Equal(t, api.FleetCapacity{CPUs: 1, Memory: 16 * 1024 * 1024 * 1024, PeakCPUs: 2, PeakMemory: 3 * 1024 * 1024 * 1024, LimitsEnforced: true}, *s.Capacity)

		assert.Contains(t, apply(http.StatusUnprocessableEntity, map[string]any{"commit": strings.Repeat("0", 40)})["message"], "moved on")
		refused := apply(http.StatusUnprocessableEntity, map[string]any{"commit": e.head()})
		assert.Equal(t, []any{"capacity"}, refused["needs"])
		assert.Zero(t, applies())
		appliedCommit := e.head()
		applied := apply(http.StatusOK, map[string]any{"commit": appliedCommit, "confirm_capacity": true})
		assert.Equal(t, []any{appliedCommit, "apply", "applied"}, []any{applied["commit"], applied["how"], applied["state"]})
		assert.Equal(t, []int{1, 1}, []int{applies(), audits()})

		// its runner comes up, declares its version and runs a job
		e.cpus = 8
		require.NoError(t, runners.FleetPass(ctx))
		slot := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetSlot{Template: "go", Phase: anorak_model.FleetSlotReady})
		var reg struct {
			UUID  string `json:"uuid"`
			Token string `json:"token"`
		}
		data, err := os.ReadFile(filepath.Join(e.home, ".local/share/anorak/runners", slot.Key, ".runner"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &reg))
		restoreURL := test.MockVariableValue(&setting.AppURL, e.realURL)
		runner := newMockRunnerClient(reg.UUID, reg.Token)
		restoreURL()
		_, err = runner.runnerServiceClient.Declare(ctx, connect.NewRequest(&runnerv1.DeclareRequest{Version: "v9.9.9", Labels: []string{"go"}}))
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).ID(47).Cols("runner_id").Update(&actions_model.ActionTask{RunnerID: slot.RunnerID}) // a running task of user5/repo4
		require.NoError(t, err)

		// a push after the applied commit is pending, with what it changes
		e.change("", fleetFile("update", "runners/fleet.yaml", "go: 2\n"))
		s = getStatus()
		require.NotNil(t, s.Head.Ahead)
		assert.Equal(t, []any{1, false, true}, []any{*s.Head.Ahead, s.Head.SameCommit, s.Head.SpecDiffers})
		assert.Equal(t, []api.FleetChange{{Template: "go", Kind: "changed", From: 1, To: 2, Fields: []string{}}}, s.Head.Changes)
		require.NotNil(t, s.Applied)
		assert.Equal(t, []any{applied["id"], "user1", true}, []any{float64(s.Applied.ID), s.Applied.By.UserName, s.Applied.SameRepo})
		require.Len(t, s.Applied.Templates, 1)
		tpl := s.Applied.Templates[0]
		assert.Equal(t, []any{"go", "golang:1.27", "per-job", 1, 1}, []any{tpl.Name, tpl.Image, tpl.Lifetime, tpl.Count, tpl.Ready})
		require.Len(t, tpl.Runners, 1)
		r := tpl.Runners[0]
		assert.Equal(t, api.FleetSlot{Idx: 0, Phase: "ready", Since: r.Slot.Since, Commit: appliedCommit, Current: true}, r.Slot)
		require.NotNil(t, r.Runner)
		assert.Equal(t, []any{slot.RunnerID, slot.Key, "v9.9.9", true}, []any{r.Runner.ID, r.Runner.Name, r.Runner.Version, r.Runner.Busy})
		require.NotNil(t, r.Job)
		assert.Equal(t, []any{"job_2", int64(791), "user5/repo4"}, []any{r.Job.Name, r.Job.RunID, r.Job.Repository})
		assert.True(t, s.Busy, "a job runs")

		// a site admin's merge applies the head by itself; Apply on that head then finds it applied
		e.change("fleet-3", fleetFile("update", "runners/fleet.yaml", "go: 3\n"))
		e.merge("fleet-3")
		assert.Equal(t, []int{2, 2}, []int{applies(), audits()})
		again := apply(http.StatusUnprocessableEntity, map[string]any{"commit": e.head()})
		assert.Equal(t, true, again["already_applied"])
		assert.Equal(t, []int{2, 2}, []int{applies(), audits()}, "no second apply and no audit entry for it")
		s = getStatus()
		assert.Equal(t, []any{true, true, false}, []any{s.Head.SameCommit, s.Head.Applied, s.Head.SpecDiffers})
		assert.Empty(t, s.Head.Changes)
	})
}
