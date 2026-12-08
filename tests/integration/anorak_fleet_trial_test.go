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
	"sync/atomic"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/imageref"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	files_service "gitea.dev/services/repository/files"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetTrial starts a trial of a branch's template on a waiting job through the API: its image is built from
// the branch into a file that only its one-job runner loads, that runner takes the job alone, and the job's credentials
// read its repository and nothing else
func TestAnorakFleetTrial(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		ctx := t.Context()
		home := t.TempDir()
		conf := filepath.Join(home, "containers.json")
		require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
		restoreConf := test.MockVariableValue(&runners.ConfigPath, conf)
		builder := &fakeBuilder{loaded: map[string]string{}}
		defer test.MockVariableValue[runners.Commands](&runners.Exec, &fleetExec{})()
		defer test.MockVariableValue[runners.Streamer](&runners.Stream, builder)()
		defer test.MockVariableValue(&runners.CurrentAccount, func() (runners.Account, error) {
			return runners.Account{UID: "1000", Name: "me", Home: home}, nil
		})()
		defer test.MockVariableValue(&runners.Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
		var resolved atomic.Pointer[string]
		resolved.Store(new(fakeBase))
		defer test.MockVariableValue(&anorak_service.ResolveBase, func(context.Context, imageref.Ref) (string, error) { return *resolved.Load(), nil })()
		defer func() { // first: no pass may run once the swaps go
			restoreConf()
			require.NoError(t, runners.FleetPass(ctx))
		}()

		fleetRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, fleetRepo))
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, fleetRepo.ID))
		actionsUnit := &repo_model.RepoUnit{RepoID: 2, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}
		require.NoError(t, db.Insert(ctx, actionsUnit))
		t.Cleanup(func() {
			ctx := context.Background()
			require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, fleetRepo.ID))
			require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Fleet), new(anorak_model.FleetTrial)))
			_, err := db.DeleteByID[repo_model.RepoUnit](ctx, actionsUnit.ID)
			require.NoError(t, err)
			_, err = db.GetEngine(ctx).Where("name LIKE ?", "anorak-trial-%").Delete(new(actions_model.ActionRunner))
			require.NoError(t, err)
		})
		_, err := files_service.ChangeRepoFiles(ctx, fleetRepo, admin, &files_service.ChangeRepoFilesOptions{
			OldBranch: fleetRepo.DefaultBranch, NewBranch: "try-go", Files: []*files_service.ChangeRepoFile{
				{Operation: "create", TreePath: "runners/fleet.yaml", ContentReader: strings.NewReader("go: 1\n")},
				{Operation: "create", TreePath: "runners/templates/go.yaml", ContentReader: strings.NewReader("labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n")},
			},
		})
		require.NoError(t, err)
		head, err := git.GetBranchCommitID(ctx, fleetRepo, "try-go")
		require.NoError(t, err)

		run := &actions_model.ActionRun{RepoID: 2, OwnerID: 2, TriggerUserID: 2, Index: 9500, Ref: "refs/heads/master", Event: "push", TriggerEvent: "push", Status: actions_model.StatusWaiting, CommitSHA: "1032bbf17fbc0d9c95bb5418dabe8f8c99278700"}
		require.NoError(t, db.Insert(ctx, run))
		job := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: 2, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "test", JobID: "test", Attempt: 1, Status: actions_model.StatusWaiting, RunsOn: []string{"go"},
			WorkflowPayload: []byte("on: push\njobs:\n  test:\n    runs-on: go\n    steps:\n      - run: echo ${{ secrets.NPM_TOKEN }}\n"),
		}
		require.NoError(t, db.Insert(ctx, job))

		adminToken := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		var jobs api.FleetTrialJobs
		resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/actions/fleet/trials/jobs?branch=try-go&template=go").AddTokenAuth(adminToken), http.StatusOK)
		DecodeJSON(t, resp, &jobs)
		assert.Equal(t, head, jobs.Commit)
		require.NotEmpty(t, jobs.Jobs)
		assert.Equal(t, job.ID, jobs.Jobs[0].ID)
		assert.Equal(t, []string{"may need secrets.NPM_TOKEN: a trial gets no secrets, so it reads as empty"}, jobs.Jobs[0].Hints)

		// the Fleet page's Try dialog reads the same through its own routes
		sess := loginUser(t, "user1")
		webGet := func(link string, out any) {
			t.Helper()
			DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet/trials"+link), http.StatusOK), out)
		}
		type named struct {
			Name   string `json:"name"`
			Commit string `json:"commit"`
		}
		var branches struct {
			Branches []named `json:"branches"`
		}
		webGet("/branches", &branches)
		require.NotEmpty(t, branches.Branches)
		assert.Equal(t, named{"try-go", head[:7]}, branches.Branches[0], "newest first")
		for _, b := range branches.Branches {
			assert.NotEqual(t, fleetRepo.DefaultBranch, b.Name, "the default branch left out")
		}
		var templates struct {
			Commit    string `json:"commit"`
			Templates []struct {
				Name    string `json:"name"`
				Changed bool   `json:"changed"`
			} `json:"templates"`
		}
		webGet("/templates?branch=try-go", &templates)
		assert.Equal(t, head, templates.Commit)
		require.Len(t, templates.Templates, 1)
		assert.True(t, templates.Templates[0].Changed, "the default branch has no go template")
		var webJobs struct {
			Commit string `json:"commit"`
			Jobs   []struct {
				ID    int64 `json:"id"`
				Where string
				Hints []struct{ Before, Code, After string }
			} `json:"jobs"`
		}
		webGet("/jobs?branch=try-go&template=go&commit="+templates.Commit, &webJobs) // at the commit the templates were read at
		assert.Equal(t, head, webJobs.Commit)
		require.NotEmpty(t, webJobs.Jobs)
		assert.Equal(t, "user2/repo2 #9500", webJobs.Jobs[0].Where)
		assert.Equal(t, "secrets.NPM_TOKEN", webJobs.Jobs[0].Hints[0].Code)
		gpu := &actions_model.ActionRunJob{RunID: run.ID, RepoID: 2, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "gpu", JobID: "gpu", Attempt: 1, Status: actions_model.StatusWaiting, RunsOn: []string{"go", "gpu"}}
		require.NoError(t, db.Insert(ctx, gpu))
		start := func(token, commit string, status int, jobID ...int64) *api.FleetTrial {
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/admin/actions/fleet/trials", &api.StartFleetTrialOption{
				Branch: "try-go", Commit: commit, Template: "go", JobID: append(jobID, job.ID)[0],
			}).AddTokenAuth(token), status)
			if status != http.StatusCreated {
				return nil
			}
			var out api.FleetTrial
			DecodeJSON(t, resp, &out)
			return &out
		}
		start(getUserToken(t, "user2", auth_model.AccessTokenScopeWriteAdmin), head, http.StatusForbidden)
		start(adminToken, "0123456789abcdef0123456789abcdef01234567", http.StatusUnprocessableEntity)
		start(adminToken, head, http.StatusUnprocessableEntity, gpu.ID) // its labels aren't all the template's
		started := start(adminToken, head, http.StatusCreated)
		assert.Equal(t, anorak_model.FleetTrialBuilding, started.Phase)
		assert.Equal(t, "user2/repo2", started.Repository)
		assert.Equal(t, 1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetTrialStart}))
		start(adminToken, head, http.StatusUnprocessableEntity) // a trial is running this job already

		// built from the branch into its own file, never the registry, from the bases resolved at Start; loaded into its
		// runner only
		resolved.Store(new("sha256:0000000000000000000000000000000000000000000000000000000000000000"))
		require.NoError(t, anorak_service.FleetTrialBuildPass(ctx))
		trial := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: started.ID})
		assert.Equal(t, map[string]string{"docker.io/library/golang:1.27": fakeBase}, trial.Bases)
		recipe, err := os.ReadFile(filepath.Join(trial.Dir(), "Containerfile"))
		require.NoError(t, err)
		assert.Contains(t, string(recipe), "@"+fakeBase, "not what the resolver answers now")
		assert.NotEqual(t, anorak_model.FleetTrialBuilding, trial.Phase, trial.Message)
		assert.True(t, strings.HasPrefix(trial.Image, fmt.Sprintf("fleet.anorak.invalid/trial-%d@sha256:", trial.ID)), trial.Image)
		assert.Zero(t, unittest.GetCount(t, &anorak_model.FleetImage{}))
		require.NoError(t, runners.FleetPass(ctx))
		require.NoError(t, runners.FleetPass(ctx))
		trial = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: started.ID})
		require.Equal(t, anorak_model.FleetTrialReady, trial.Phase, trial.Message)
		assert.Contains(t, builder.loaded[trial.Key], fmt.Sprintf(`"io.containerd.image.name":"fleet.anorak.invalid/trial-%d:trial"`, trial.ID))

		runner := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunner{ID: trial.RunnerID})
		task, _, err := actions_model.CreateTaskForRunner(ctx, runner)
		require.NoError(t, err)
		require.NotNil(t, task)
		assert.Equal(t, job.ID, task.JobID)
		jwt, err := actions_service.CreateAuthorizationToken(task.ID, run.ID, job.ID)
		require.NoError(t, err)

		for _, c := range []struct {
			name string
			auth func(*RequestWrapper) *RequestWrapper
			git  bool
		}{
			{"task token", func(r *RequestWrapper) *RequestWrapper { return r.AddTokenAuth(task.Token) }, false},
			{"basic", func(r *RequestWrapper) *RequestWrapper { return r.AddBasicAuth("x-access-token", task.Token) }, true},
			{"runtime token", func(r *RequestWrapper) *RequestWrapper { return r.AddTokenAuth(jwt) }, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				refused := func(r *RequestWrapper) {
					t.Helper()
					assert.GreaterOrEqual(t, MakeRequest(t, c.auth(r), NoExpectedStatus).Code, 400, r.URL.Path)
				}
				MakeRequest(t, c.auth(NewRequest(t, "GET", "/api/v1/repos/user2/repo2/branches")), http.StatusOK)
				refused(NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo2/contents/new.txt", &api.CreateFileOptions{ContentBase64: "aGk="}))
				refused(NewRequest(t, "GET", "/api/v1/repos/user2/repo16")) // private: 404 without a user, 401 when basic auth falls back to a password
				refused(NewRequestWithJSON(t, "PUT", "/api/v1/user/actions/secrets/X", &api.CreateOrUpdateSecretOption{Data: "x"}))
				if c.git {
					MakeRequest(t, c.auth(NewRequest(t, "GET", "/user2/repo2.git/info/refs?service=git-upload-pack")), http.StatusOK)
					refused(NewRequest(t, "GET", "/user2/repo2.git/info/refs?service=git-receive-pack"))
				}
			})
		}
		trial = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: started.ID})
		assert.Contains(t, trial.Refused, "PUT /api/v1/repos/user2/repo2/contents/new.txt")

		// Stop cancels its job and removes its runner
		var stopped api.FleetTrial
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/admin/actions/fleet/trials/%d/stop", trial.ID)).AddTokenAuth(adminToken), http.StatusOK), &stopped)
		assert.Equal(t, anorak_model.FleetTrialStopped, stopped.Outcome)
		require.NoError(t, runners.FleetPass(ctx))
		trial = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: started.ID})
		assert.Equal(t, anorak_model.FleetTrialEnded, trial.Phase)
		assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: job.ID}).Status)
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{ID: trial.RunnerID})
		assert.NoDirExists(t, trial.Dir())

		// the Fleet page starts and stops one through its own routes; its row shows it without the API
		type webAnswer struct {
			ID           int64  `json:"id"`
			ErrorMessage string `json:"errorMessage"`
		}
		webStart := func(commit string, jobID int64, status int) (out webAnswer) {
			t.Helper()
			DecodeJSON(t, sess.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/trials", map[string]any{
				"branch": "try-go", "commit": commit, "template": "go", "job_id": jobID,
			}), status), &out)
			return out
		}
		assert.Equal(t, "the branch moved: check it again", webStart("0123456789abcdef0123456789abcdef01234567", job.ID, http.StatusUnprocessableEntity).ErrorMessage)
		held := make(chan struct{}) // its build waits for the Stop, so nothing but the Stop moves it on
		builder.mu.Lock()
		builder.inBuild = func() { <-held }
		builder.mu.Unlock()
		release := sync.OnceFunc(func() { close(held) })
		defer release() // a failed check must not leave the worker waiting
		webJob := &actions_model.ActionRunJob{RunID: run.ID, RepoID: 2, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "web", JobID: "web", Attempt: 1, Status: actions_model.StatusWaiting, RunsOn: []string{"go"}}
		require.NoError(t, db.Insert(ctx, webJob))
		webTrial := webStart(head, webJob.ID, http.StatusCreated).ID
		trialRow := func() *goquery.Selection {
			t.Helper()
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet?refresh=1"), http.StatusOK).Body)
			return doc.Find(fmt.Sprintf(`#fleet-trials [data-trial="%d"]`, webTrial))
		}
		assert.Contains(t, trialRow().Find(".fl-tj").Text(), "job web user2/repo2 #9500")
		stop := trialRow().Find("button[data-fleet-stop]")
		require.Equal(t, 1, stop.Length())
		assert.Equal(t, "building image", strings.TrimSpace(trialRow().Find(".fl-st").Text()))
		sess.MakeRequest(t, NewRequest(t, "POST", stop.AttrOr("data-fleet-stop", "")), http.StatusOK)
		release()
		require.NoError(t, anorak_service.FleetTrialBuildPass(ctx)) // after the held build, if the worker had taken it
		require.NoError(t, runners.FleetPass(ctx))
		assert.Equal(t, "stopped", strings.TrimSpace(trialRow().Find(".fl-st").Text()))
		assert.Zero(t, trialRow().Find("button[data-fleet-stop]").Length())
		sess.MakeRequest(t, NewRequest(t, "POST", stop.AttrOr("data-fleet-stop", "")), http.StatusUnprocessableEntity)

		// stopped while its image builds: the finished build leaves no runner and no folder
		late := &actions_model.ActionRunJob{RunID: run.ID, RepoID: 2, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "late", JobID: "late", Attempt: 1, Status: actions_model.StatusWaiting, RunsOn: []string{"go"}}
		require.NoError(t, db.Insert(ctx, late))
		builder.mu.Lock()
		builder.inBuild = func() { // may run in the trial worker's goroutine: no FailNow there
			active, err := anorak_model.ActiveFleetTrials(ctx)
			assert.NoError(t, err)
			for _, a := range active {
				if a.Phase == anorak_model.FleetTrialBuilding {
					_, err := anorak_service.StopFleetTrial(ctx, admin, a.ID)
					assert.NoError(t, err)
				}
			}
		}
		builder.mu.Unlock()
		stoppedEarly := start(adminToken, head, http.StatusCreated, late.ID)
		require.NoError(t, anorak_service.FleetTrialBuildPass(ctx))
		require.NoError(t, runners.FleetPass(ctx))
		trial = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: stoppedEarly.ID})
		assert.Equal(t, []string{anorak_model.FleetTrialEnded, anorak_model.FleetTrialStopped}, []string{trial.Phase, trial.Outcome})
		assert.Zero(t, trial.RunnerID)
		unittest.AssertNotExistsBean(t, &actions_model.ActionRunner{Name: trial.Key})
		assert.NoDirExists(t, trial.Dir())
		assert.Equal(t, actions_model.StatusWaiting, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: late.ID}).Status, "a waiting job taken as it was goes back")
	})
}
