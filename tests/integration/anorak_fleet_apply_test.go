// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fleetExec answers the runner containers' systemctl and podman as if every unit runs; podman ps lists ps, and
// volume inspect gives the labels a volume was made with
type fleetExec struct {
	mu      sync.Mutex
	ps      string
	calls   []string
	volumes map[string]string
}

func (f *fleetExec) Run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name == "podman" && len(args) > 0 && args[0] == "ps" {
		return f.ps, nil
	}
	if name == "podman" && len(args) > 7 && args[1] == "create" {
		if f.volumes == nil {
			f.volumes = map[string]string{}
		}
		f.volumes[args[7]] = strings.SplitN(args[4], "=", 2)[1] + " " + strings.SplitN(args[6], "=", 2)[1]
	}
	if name == "podman" && len(args) > 3 && args[1] == "inspect" {
		var out []string
		for _, v := range args[3:] {
			out = append(out, v+" "+f.volumes[v])
		}
		return strings.Join(out, "\n"), nil
	}
	if name != "systemctl" || len(args) < 2 || args[1] != "show" {
		return "", nil
	}
	var out []string
	for _, a := range args[3:] {
		out = append(out, "Id="+a+"\nActiveState=active")
	}
	return strings.Join(out, "\n\n"), nil
}

// TestAnorakFleetApply applies the fleet in the fleet repository: a site admin's merge applies by itself, anything
// else waits for Apply, and the fleet's runners come up and may declare their own labels only.
func TestAnorakFleetApply(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		ctx := t.Context()
		home := t.TempDir()
		conf := filepath.Join(home, "containers.json")
		require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
		restoreConf := test.MockVariableValue(&runners.ConfigPath, conf)
		fleet := &fleetExec{}
		defer test.MockVariableValue[runners.Commands](&runners.Exec, fleet)()
		defer test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
			return runners.Account{UID: "1000", Name: "me", Home: home}, nil
		})()
		defer test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
		defer test.MockVariableValue(&runners.Machine, func(string) (float64, int64, error) { return 8, 16 * 1024 * 1024 * 1024, nil })()
		realURL := setting.AppURL
		defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")() // one a container can reach, for Apply's check
		defer func() {                                                                 // runs first: no pass may start once the swaps go, and one in flight finishes before them
			restoreConf()
			require.NoError(t, runners.FleetPass(ctx))
		}()

		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo))
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, repo.ID))
		t.Cleanup(func() {
			ctx := context.Background()
			require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, repo.ID))
			require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Fleet), new(anorak_model.FleetLabel), new(anorak_model.FleetApply), new(anorak_model.FleetSlot)))
			_, err := db.GetEngine(ctx).Where("name LIKE ?", "anorak-fleet-%").Delete(new(actions_model.ActionRunner))
			require.NoError(t, err)
		})
		head := func() string {
			sha, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
			require.NoError(t, err)
			return sha
		}
		change := func(doer *user_model.User, branch string, files ...*files_service.ChangeRepoFile) {
			opts := &files_service.ChangeRepoFilesOptions{OldBranch: repo.DefaultBranch, NewBranch: branch, Files: files}
			_, err := files_service.ChangeRepoFiles(ctx, repo, doer, opts)
			require.NoError(t, err)
		}
		file := func(op, path, content string) *files_service.ChangeRepoFile {
			return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
		}
		merge := func(doer *user_model.User, branch string) {
			pr := &issues_model.PullRequest{HeadRepoID: repo.ID, BaseRepoID: repo.ID, HeadBranch: branch, BaseBranch: repo.DefaultBranch, HeadRepo: repo, BaseRepo: repo, Type: issues_model.PullRequestGitea}
			issue := &issues_model.Issue{RepoID: repo.ID, Title: "fleet " + branch, PosterID: doer.ID, Poster: doer, IsPull: true}
			require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{Repo: repo, Issue: issue, PullRequest: pr}))
			require.NoError(t, pull_service.Merge(ctx, pr.ID, doer, repo_model.MergeStyleMerge, "", "fleet "+branch, false))
		}
		applied := func() *anorak_model.FleetApply {
			a, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
			require.NoError(t, err)
			return a
		}

		// a non-admin's merge waits for Apply
		change(user2, "fleet-1", file("create", "runners/fleet.yaml", "go: 1\n"),
			file("create", "runners/templates/go.yaml", "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n"))
		merge(user2, "fleet-1")
		assert.Nil(t, applied())
		page := loginUser(t, "user1")
		body := page.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body.String()
		assert.Contains(t, body, "No fleet is applied yet.")
		assert.Contains(t, body, "peak <b>2</b> of 8 CPUs")
		assert.Contains(t, body, "peak <b>3</b> of 16 GiB")
		assert.Contains(t, body, `name="commit" value="`+head()+`"`)

		loginUser(t, "user2").MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/actions/fleet/apply",
			map[string]string{"repo_id": "1", "commit": head()}), http.StatusForbidden)
		assert.Nil(t, applied(), "a non-admin applies nothing")
		page.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/actions/fleet/apply",
			map[string]string{"repo_id": "1", "commit": "0123456789abcdef0123456789abcdef01234567"}), http.StatusSeeOther)
		assert.Contains(t, page.GetCookieFlashMessage().ErrorMsg, "moved on")
		page.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/actions/fleet/apply",
			map[string]string{"repo_id": "1", "commit": head()}), http.StatusSeeOther)
		assert.Equal(t, "The fleet is applied. Its runners start in the background.", page.GetCookieFlashMessage().SuccessMsg)
		a := applied()
		require.NotNil(t, a)
		assert.Equal(t, []any{head(), admin.ID, "apply"}, []any{a.CommitSHA, a.DoerID, a.How})
		unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetLabel{Label: "go", Template: "go"})
		assert.Equal(t, 1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetApply}))

		// the fleet's runner comes up, and may declare its own labels, no more
		require.NoError(t, runners.FleetPass(ctx))
		slot := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetSlot{Template: "go", Phase: anorak_model.FleetSlotReady})
		var reg struct {
			UUID  string `json:"uuid"`
			Token string `json:"token"`
		}
		data, err := os.ReadFile(filepath.Join(home, ".local/share/anorak/runners", slot.Key, ".runner"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &reg))
		row := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: slot.RunnerID})
		require.Equal(t, row.UUID, reg.UUID)
		require.Equal(t, row.TokenHash, auth_model.HashToken(reg.Token, row.TokenSalt), "the token in .runner is the row's")
		restoreURL := test.MockVariableValue(&setting.AppURL, realURL)
		runner := newMockRunnerClient(reg.UUID, reg.Token) // the test server's address
		restoreURL()
		declare := func(labels ...string) error {
			_, err := runner.runnerServiceClient.Declare(ctx, connect.NewRequest(&runnerv1.DeclareRequest{Version: "mock-runner-version", Labels: labels}))
			return err
		}
		require.NoError(t, declare("go:docker://golang:1.27"))
		assert.ErrorContains(t, declare("go", "ubuntu-latest"), "must declare its template's labels")

		// a site admin's merge applies by itself; a direct push by one doesn't
		change(admin, "fleet-2", file("update", "runners/fleet.yaml", "go: 2\n"))
		merge(admin, "fleet-2")
		a = applied()
		assert.Equal(t, []any{head(), "merge"}, []any{a.CommitSHA, a.How})
		change(admin, "", file("update", "runners/fleet.yaml", "go: 3\n"))
		assert.Equal(t, a.ID, applied().ID, "a push isn't a merge")

		// what can't be applied is refused, and the merge says why
		change(admin, "fleet-3", file("update", "runners/templates/go.yaml", "labels: [go]\nimage: {from: golang:1.27}\nrepos: [user2/gone]\n"))
		merge(admin, "fleet-3")
		assert.Equal(t, a.ID, applied().ID)
		refused := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{CommitSHA: head()})
		assert.Equal(t, anorak_model.FleetApplyRefused, refused.State)
		assert.Contains(t, refused.Message, "repository user2/gone doesn't exist")
		body = page.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body.String()
		assert.Contains(t, body, "> user1 wasn't applied")
		assert.Contains(t, body, "repository user2/gone")

		// a runner outside the fleet with a fleet label stops an apply, named with its place
		other := &actions_model.ActionRunner{UUID: "00000000-0000-0000-0000-00000000f1ee", Name: "laptop", OwnerID: 0, RepoID: 1, AgentLabels: []string{"deploy"}}
		other.GenerateAndFillToken()
		require.NoError(t, actions_model.CreateRunner(ctx, other))
		change(admin, "", file("update", "runners/templates/go.yaml", "labels: [go, deploy]\nimage: {from: golang:1.27}\n"))
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), 0)
		assert.ErrorContains(t, err, "the fleet needs 10 CPUs", "three new runners beside the two this apply replaces")
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), anorak_model.FleetNeedsCapacity)
		assert.ErrorContains(t, err, `runner "laptop" of repository user2/repo1 carries the "deploy" label, which the go template takes`)

		// a restricted template applies with its repos resolved to IDs; one that doesn't exist refuses the apply
		require.NoError(t, actions_model.DeleteRunner(ctx, other.ID))
		all := anorak_model.FleetNeedsCapacity | anorak_model.FleetNeedsLimits
		restricted := "labels: [go]\nimage: {from: golang:1.27}\nlifetime: long-lived\nrepos: [user2/repo1, %s]\ntakes-jobs-from: {refs: [refs/heads/main], events: [push]}\nsecrets: [deploy_key]\ncache: [/root/.cache/go-build]\n"
		change(admin, "", file("update", "runners/templates/go.yaml", fmt.Sprintf(restricted, "user2/nope")))
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), all)
		assert.ErrorContains(t, err, "runners/templates/go.yaml: repository user2/nope doesn't exist")
		change(admin, "", file("update", "runners/templates/go.yaml", fmt.Sprintf(restricted, "user2/repo2")))
		_, err = anorak_service.ApplyFleet(ctx, admin, repo.ID, head(), all)
		require.NoError(t, err)
		require.NoError(t, runners.FleetPass(ctx))
		slot = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetSlot{Template: "go", Idx: 0, Phase: anorak_model.FleetSlotReady}, unittest.Cond("policy_hash <> ?", slot.PolicyHash))
		assert.Equal(t, anorak_model.FleetPolicy{
			Repos: []int64{1, 2}, RepoNames: []string{"user2/repo1", "user2/repo2"}, Refs: []string{"refs/heads/main"}, Events: []string{"push"}, Secrets: []string{"DEPLOY_KEY"},
		}, slot.Policy)
		require.Len(t, slot.Caches, 1, "a restricted template's cache applies")
		assert.Contains(t, fleet.called(), "podman volume create --ignore --label anorak.fleet-cache=go --label anorak.fleet-cache-key="+slot.Caches[0].Key+" "+slot.Caches[0].Volume)
	})
}

func (f *fleetExec) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}
