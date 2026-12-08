// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	actions_web "gitea.dev/routers/web/repo/actions"
	anorak_service "gitea.dev/services/anorak"
	issue_service "gitea.dev/services/issue"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newAnorakRepos makes a code repo with no CI files and a CI repo holding files on main, and returns the CI branch head.
func newAnorakRepos(t *testing.T, owner *user_model.User, prefix string, files map[string]string) (codeRepo, ciRepo *repo_model.Repository, ciSHA string) {
	newRepo := func(name string) *repo_model.Repository {
		repo, err := repo_service.CreateRepositoryDirectly(t.Context(), owner, owner, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		return repo
	}
	codeRepo, ciRepo = newRepo(prefix+"-code"), newRepo(prefix+"-ci")
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ciRepo))
	if !codeRepo.UnitEnabled(t.Context(), unit_model.TypeActions) {
		require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: codeRepo.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
	}
	testCreateFileInBranch(t, owner, ciRepo, createFileInBranchOptions{OldBranch: "main"}, files)
	ciSHA, err := anorak_service.ResolveCIRef(t.Context(), ciRepo, anorak_model.CIRefBranch, "main")
	require.NoError(t, err)
	return codeRepo, ciRepo, ciSHA
}

// actionRunGraph is the Actions run page's /graph answer.
type actionRunGraph struct {
	Graph *struct {
		Graph struct {
			Nodes []struct {
				ID string `json:"id"`
			} `json:"nodes"`
		} `json:"graph"`
		StartsOn *struct {
			Summary string `json:"summary"`
		} `json:"startsOn"`
		StartedByName string `json:"startedByName"`
	} `json:"graph"`
	Statuses map[string]struct {
		St  string `json:"st"`
		Job int64  `json:"job"`
	} `json:"statuses"`
	Done      bool   `json:"done"`
	File      string `json:"file"`
	Sub       string `json:"sub"`
	FilesLink string `json:"filesLink"`
}

func TestAnorakPushStatus(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, "anorak-push", map[string]string{
			"build.yaml": "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo build\n",
		})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
			Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
		})
		require.NoError(t, err)

		testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"app.txt": "x"})
		branch, err := git_model.GetBranchExisting(t.Context(), codeRepo.ID, "main")
		require.NoError(t, err)

		var actionRun actions_model.ActionRun
		require.Eventually(t, func() bool {
			has, err := db.GetEngine(t.Context()).Where("repo_id = ? AND is_scoped_run = ?", codeRepo.ID, true).Get(&actionRun)
			return err == nil && has
		}, 10*time.Second, 50*time.Millisecond, "a push to a repo with no CI files starts the trigger's file")
		assert.Equal(t, "build.yaml", actionRun.WorkflowID)
		assert.Equal(t, ciRepo.ID, actionRun.WorkflowRepoID)
		assert.Equal(t, ciSHA, actionRun.WorkflowCommitSHA, "the file runs at the CI branch head")
		assert.Equal(t, branch.CommitID, actionRun.CommitSHA)

		statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, branch.CommitID, db.ListOptions{})
		require.NoError(t, err)
		require.Len(t, statuses, 1)
		assert.Equal(t, "anorak/build", statuses[0].Context)
		assert.Equal(t, commitstatus.CommitStatusPending, statuses[0].State)

		require.Eventually(t, func() bool {
			_, err := anorak_model.GetRunFileByActionRun(t.Context(), actionRun.ID)
			return err == nil
		}, 10*time.Second, 50*time.Millisecond)
		req := NewRequest(t, "GET", fmt.Sprintf("%s/actions/runs/%d/workflow", codeRepo.Link(), actionRun.ID))
		resp := loginUser(t, user2.Name).MakeRequest(t, req, http.StatusSeeOther)
		assert.Equal(t, fmt.Sprintf("%s/src/commit/%s/build.yaml", ciRepo.Link(), ciSHA), resp.Header().Get("Location"), "the workflow file link opens the file in the pipeline repo")
	})
}

func TestAnorakRunFile(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { // hooks call the internal API of a running server
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		workflow := "on:\n  workflow_dispatch:\n    inputs:\n      env:\n        type: choice\n        options: [dev, prod]\n        default: dev\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ${{ inputs.env }}\n"
		codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, "anorak", map[string]string{"build.yaml": workflow, "test.yaml": workflow})

		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
			Params: map[string]any{"env": "prod"}, Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
		})
		require.NoError(t, err)

		testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"app.txt": "x"})
		run := &anorak_model.Run{}
		require.Eventually(t, func() bool {
			has, err := db.GetEngine(t.Context()).Where("repo_id = ?", codeRepo.ID).Get(run)
			return err == nil && has
		}, 10*time.Second, 50*time.Millisecond, "the push starts a run")
		assert.Equal(t, ciSHA, run.CICommitSHA)

		required := []string{"anorak/*"} // what branch protection would require, whatever the files and jobs are called
		requiredState := func() commitstatus.CommitStatusState {
			statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, run.CommitSHA, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, statuses, 1, "Actions' per-job statuses are suppressed, leaving one anorak status")
			assert.Equal(t, "anorak/build", statuses[0].Context)
			assert.Equal(t, user_model.GunterUserID, statuses[0].CreatorID)
			return pull_service.MergeRequiredContextsCommitStatus(statuses, required)
		}
		assert.Equal(t, commitstatus.CommitStatusPending, requiredState(), "the required context blocks a merge while the run is going")

		build := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: codeRepo.ID, IsScopedRun: true})
		assert.Equal(t, "build.yaml", build.WorkflowID)
		assert.Equal(t, ciRepo.ID, build.WorkflowRepoID)
		assert.Equal(t, ciSHA, build.WorkflowCommitSHA)
		assert.Equal(t, run.CommitSHA, build.CommitSHA)
		assert.Equal(t, "refs/heads/main", build.Ref)
		assert.Equal(t, "workflow_dispatch", string(build.Event), "a file with params runs as a dispatch, the only event whose jobs get inputs.*")
		assert.Contains(t, build.EventPayload, `"inputs":{"env":"prod"}`, "the trigger's param reaches the file as an input")

		sess := loginUser(t, "user2")
		runURL := fmt.Sprintf("/%s/triggers/runs/%d", codeRepo.FullName(), run.ID)
		actionsURL := fmt.Sprintf("/%s/actions/runs/%d", codeRepo.FullName(), build.ID)
		opens := func(url string) string {
			return sess.MakeRequest(t, NewRequest(t, "GET", url), http.StatusSeeOther).Header().Get("Location")
		}
		assert.Equal(t, actionsURL, opens(runURL), "a run opens on its Actions run")
		usePage := sess.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/shared/%d", codeRepo.FullName(), run.TriggerID)), http.StatusOK).Body.String()
		assert.Contains(t, usePage, `href="`+runURL+`"`, "the use's page links its latest run")

		build.Status = actions_model.StatusSuccess
		_, err = db.GetEngine(t.Context()).ID(build.ID).Cols("status").Update(build)
		require.NoError(t, err)
		notify_service.WorkflowRunStatusUpdate(t.Context(), codeRepo, user2, build)
		assert.Equal(t, commitstatus.CommitStatusSuccess, requiredState())
		assert.Equal(t, anorak_model.RunSuccess, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: run.ID}).Status)
		sess.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/triggers/runs/%d", run.ID)), http.StatusNotFound)

		failed := &anorak_model.Run{RepoID: codeRepo.ID, TriggerID: run.TriggerID, TriggerName: "build", Status: anorak_model.RunFailure, Message: "branch gone does not exist", Stages: run.Stages}
		require.NoError(t, anorak_model.InsertRun(t.Context(), failed))
		assert.Equal(t, "/"+codeRepo.FullName()+"/pipelines/runs", opens(fmt.Sprintf("/%s/triggers/runs/%d", codeRepo.FullName(), failed.ID)), "a run that started no file has no Actions run")
		flash := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+codeRepo.FullName()+"/pipelines/runs"), http.StatusOK).Body).Find(".flash-warning").Text()
		assert.Contains(t, flash, "branch gone does not exist")

		// a trigger saved with several files: the form refuses a new one, the stored one says why it can't run
		form := map[string]string{
			"name": "two", "ci_repo": strconv.FormatInt(ciRepo.ID, 10), "ci_ref_type": "branch", "ci_ref": "main", "pipelines": "build.yaml test.yaml", "events": "workflow_dispatch",
		}
		resp := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/"+codeRepo.FullName()+"/pipelines/shared/new", form), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "a trigger runs one pipeline file; call the others from it")
		unittest.AssertNotExistsBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, Name: "two"})

		staged := &anorak_model.Trigger{
			OwnerID: user2.ID, RepoID: codeRepo.ID, Name: "staged", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main",
			Stages: [][]string{{"build.yaml"}, {"test.yaml"}}, Params: map[string]any{"env": "prod"}, Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, Enabled: true, CreatedBy: user2.ID,
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), staged))
		runLink := fmt.Sprintf("/%s/triggers/%d/run", codeRepo.FullName(), staged.ID)
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", runLink), http.StatusOK).Body.String(), anorak_service.ErrMultiFileTrigger.Error())
		resp = sess.MakeRequest(t, NewRequestWithValues(t, "POST", runLink, map[string]string{"code_ref": "refs/heads/main", "ci_ref": "main"}), http.StatusOK)
		assert.Contains(t, resp.Body.String(), anorak_service.ErrMultiFileTrigger.Error())
		unittest.AssertNotExistsBean(t, &anorak_model.Run{TriggerID: staged.ID})

		editURL := fmt.Sprintf("/%s/pipelines/shared/%d/edit", codeRepo.FullName(), staged.ID)
		edit := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", editURL), http.StatusOK).Body)
		assert.Equal(t, "build.yaml test.yaml", edit.Find("select#pipelines option[selected]").AttrOr("value", ""), "nothing picked")
		assert.Contains(t, edit.Find(".field.error").Text(), "This has more than one file: pick one pipeline file")
		posted := map[string]string{
			"name": "staged2", "ci_repo": strconv.FormatInt(ciRepo.ID, 10), "ci_ref_type": "branch", "ci_ref": "main", "pipelines": "build.yaml test.yaml",
			"events": "workflow_dispatch", "enabled": "on", "version": "0", "source_for": edit.GetInputValueByName("source_for"),
		}
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", editURL, posted), http.StatusSeeOther)
		staged = unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: staged.ID})
		assert.Equal(t, "staged2", staged.Name, "its other fields still save")
		assert.Equal(t, [][]string{{"build.yaml"}, {"test.yaml"}}, staged.Stages, "a save without a pick keeps the line")
		assert.Equal(t, map[string]any{"env": "prod"}, staged.Params, "and the params the form had no fields for")
		posted["pipelines"], posted["version"] = "build.yaml", strconv.FormatInt(staged.Version, 10)
		resp = sess.MakeRequest(t, NewRequestWithValues(t, "POST", editURL, posted), http.StatusOK)
		assert.Contains(t, resp.Body.String(), `<option value="build.yaml" selected>build.yaml</option>`, "picking a file shows its params first")
	})
}

func TestAnorakForkPullRequest(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // cannot write the code repo and has nothing merged there
		workflow := "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-fork", map[string]string{"build.yaml": workflow})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
			Events: []*anorak_model.EventConfig{{Type: "pull_request"}}, Enabled: true,
		})
		require.NoError(t, err)

		fork, err := repo_service.ForkRepository(t.Context(), user4, user4, repo_service.ForkRepoOptions{BaseRepo: codeRepo, Name: "anorak-fork-code"})
		require.NoError(t, err)
		head := testCreateFileInBranch(t, user4, fork, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{"app.txt": "x"})
		require.NoError(t, pull_service.NewPullRequest(t.Context(), &pull_service.NewPullRequestOptions{
			Repo:  codeRepo,
			Issue: &issues_model.Issue{RepoID: codeRepo.ID, Title: "from a fork", PosterID: user4.ID, Poster: user4, IsPull: true},
			PullRequest: &issues_model.PullRequest{
				HeadRepoID: fork.ID, BaseRepoID: codeRepo.ID, HeadBranch: "feature", BaseBranch: "main", HeadRepo: fork, BaseRepo: codeRepo, Type: issues_model.PullRequestGitea,
			},
		}))

		actionRun := func(file string) *actions_model.ActionRun {
			return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: codeRepo.ID, WorkflowID: file})
		}
		build := actionRun("build.yaml")
		assert.True(t, build.IsForkPullRequest, "the run gets no secrets and a read-only token")
		assert.True(t, build.IsAwaitingApproval(), "nobody vouched for the author yet")
		status := func() *git_model.CommitStatus {
			statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, head.Commit.SHA, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			return statuses[0]
		}
		assert.Equal(t, "Waiting for approval", status().Description)

		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID})
		sess := loginUser(t, user2.Name)
		actionsURL := fmt.Sprintf("/%s/actions/runs/%d", codeRepo.FullName(), build.ID)
		loginUser(t, user4.Name).MakeRequest(t, NewRequest(t, "POST", actionsURL+"/approve"), http.StatusNotFound)
		canApprove := func() bool {
			return DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "POST", actionsURL), http.StatusOK), &actions_web.ViewResponse{}).State.Run.CanApprove
		}
		setRunStatus := func(status anorak_model.RunStatus) {
			_, err := db.GetEngine(t.Context()).ID(run.ID).Cols("status").Update(&anorak_model.Run{Status: status})
			require.NoError(t, err)
		}
		assert.True(t, canApprove())
		setRunStatus(anorak_model.RunFailure)
		assert.False(t, canApprove(), "an ended trigger run approves nothing")
		setRunStatus(anorak_model.RunRunning)
		apiApprove := fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/approve", codeRepo.FullName(), build.ID)
		MakeRequest(t, NewRequest(t, "POST", apiApprove).AddTokenAuth(getUserToken(t, user4.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusForbidden)
		token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		approveAll := fmt.Sprintf("/api/v1/repos/%s/actions/approve-all-checks", codeRepo.FullName()) // approves a trigger's run as its own approve does
		MakeRequest(t, NewRequestWithJSON(t, "POST", approveAll, api.ApproveChecksOption{CommitSHA: head.Commit.SHA, RunIDs: []int64{build.ID + 1}}).AddTokenAuth(token), http.StatusConflict)
		approved := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", approveAll, api.ApproveChecksOption{CommitSHA: head.Commit.SHA, RunIDs: []int64{build.ID}}).AddTokenAuth(token), http.StatusOK), &api.ActionWorkflowRunsResponse{})
		require.Len(t, approved.Entries, 1)
		build = actionRun("build.yaml")
		assert.False(t, build.IsAwaitingApproval())
		assert.Equal(t, user2.ID, build.ApprovedBy)
		assert.Equal(t, "Running", status().Description)
		MakeRequest(t, NewRequest(t, "POST", apiApprove).AddTokenAuth(token), http.StatusOK) // a repeat is fine
	})
}

// TestAnorakPullRequestActivities: Gitea's own label and close paths start the triggers taking those activity types, on
// the pull request's head. The sibling an exclusive label replaces counts as removed; a label it already has changes nothing.
func TestAnorakPullRequestActivities(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		workflow := "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-practs", map[string]string{"build.yaml": workflow})
		for _, ev := range []*anorak_model.EventConfig{
			{Type: "pull_request", ActivityTypes: []string{"labeled"}, Labels: []string{"deploy/preview"}},
			{Type: "pull_request", ActivityTypes: []string{"closed", "unlabeled"}, Labels: []string{"Deploy/Preview"}},
		} {
			_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: ev.ActivityTypes[0], CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
				Events: []*anorak_model.EventConfig{ev}, Enabled: true,
			})
			require.NoError(t, err)
		}
		labels := map[string]*issues_model.Label{}
		for _, name := range []string{"deploy/preview", "deploy/off"} {
			labels[name] = &issues_model.Label{RepoID: codeRepo.ID, Name: name, Color: "#000000", Exclusive: true}
			require.NoError(t, issues_model.NewLabel(t.Context(), labels[name]))
		}
		head := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{"app.txt": "x"})
		issue := &issues_model.Issue{RepoID: codeRepo.ID, Title: "preview me", PosterID: user2.ID, Poster: user2, IsPull: true}
		pr := &issues_model.PullRequest{HeadRepoID: codeRepo.ID, BaseRepoID: codeRepo.ID, HeadBranch: "feature", BaseBranch: "main", HeadRepo: codeRepo, BaseRepo: codeRepo, Type: issues_model.PullRequestGitea}
		require.NoError(t, pull_service.NewPullRequest(t.Context(), &pull_service.NewPullRequestOptions{Repo: codeRepo, Issue: issue, PullRequest: pr}))

		var last int64
		newRuns := func() (names []string) {
			var runs []*anorak_model.Run
			require.NoError(t, db.GetEngine(t.Context()).Where("repo_id = ? AND id > ?", codeRepo.ID, last).OrderBy("id").Find(&runs))
			for _, r := range runs {
				last = r.ID
				names = append(names, r.TriggerName)
				assert.Equal(t, pr.GetGitHeadRefName(), r.Ref)
				assert.Equal(t, head.Commit.SHA, r.CommitSHA)
			}
			return names
		}
		addLabel := func(name string) { require.NoError(t, issue_service.AddLabel(t.Context(), issue, user2, labels[name])) }

		assert.Empty(t, newRuns(), "no trigger takes opened")
		addLabel("deploy/off")
		assert.Empty(t, newRuns(), "a label outside both filters")
		addLabel("deploy/preview")
		assert.Equal(t, []string{"labeled"}, newRuns(), "deploy/off it replaced is outside the unlabeled filter")
		addLabel("deploy/preview")
		assert.Empty(t, newRuns(), "a label it already has")
		addLabel("deploy/off")
		assert.Equal(t, []string{"closed"}, newRuns(), "deploy/off took deploy/preview's place")
		require.NoError(t, issue_service.CloseIssue(t.Context(), issue, user2, ""))
		assert.Equal(t, []string{"closed"}, newRuns())
		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: last})
		assert.Contains(t, run.EventPayload, `"action":"closed"`)
	})
}

func TestAnorakForkPipelineFile(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // cannot write the code repo
		file := "on: workflow_call\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n  review:\n    needs: build\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-forkfile", map[string]string{"pipelines/pr.yaml": file})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "pr", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "pipelines/pr.yaml",
			Events: []*anorak_model.EventConfig{{Type: "pull_request"}}, Enabled: true,
		})
		require.NoError(t, err)
		fork, err := repo_service.ForkRepository(t.Context(), user4, user4, repo_service.ForkRepoOptions{BaseRepo: codeRepo, Name: "anorak-forkfile-code"})
		require.NoError(t, err)
		testCreateFileInBranch(t, user4, fork, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{"app.txt": "x"})
		require.NoError(t, pull_service.NewPullRequest(t.Context(), &pull_service.NewPullRequestOptions{
			Repo:  codeRepo,
			Issue: &issues_model.Issue{RepoID: codeRepo.ID, Title: "from a fork", PosterID: user4.ID, Poster: user4, IsPull: true},
			PullRequest: &issues_model.PullRequest{
				HeadRepoID: fork.ID, BaseRepoID: codeRepo.ID, HeadBranch: "feature", BaseBranch: "main", HeadRepo: fork, BaseRepo: codeRepo, Type: issues_model.PullRequestGitea,
			},
		}))

		actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: codeRepo.ID, WorkflowID: "pipelines/pr.yaml"})
		assert.True(t, actionRun.IsAwaitingApproval(), "the whole pipeline file waits for a writer")
		jobs, err := actions_model.GetLatestAttemptJobsByRun(t.Context(), actionRun)
		require.NoError(t, err)
		for _, j := range jobs {
			assert.Zero(t, j.TaskID, "no job, ordinary or anorak, is picked before the approval: %s", j.Name)
		}
		nodeActor := func() int64 {
			u, err := anorak_service.NodeActor(t.Context(), actionRun, "pipelines/pr.yaml", "review")
			require.NoError(t, err)
			return u.ID
		}
		assert.Equal(t, user4.ID, nodeActor(), "until approved, the nodes would run as the author")

		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID})
		sess := loginUser(t, user2.Name)
		var nodes map[string]struct {
			St  string `json:"st"`
			Job int64  `json:"job"`
		}
		readNodes := func() bool { // the node statuses the Pipelines tab's trace shows for this run
			ar, err := actions_model.GetRunByRepoAndID(t.Context(), codeRepo.ID, actionRun.ID)
			if err != nil {
				return false
			}
			statuses, err := anorak_service.RunNodeStatuses(t.Context(), ar)
			if err != nil {
				return false
			}
			raw, err := json.Marshal(statuses)
			nodes = nil
			return err == nil && json.Unmarshal(raw, &nodes) == nil
		}
		require.True(t, readNodes())
		assert.Equal(t, "wait", nodes[""].St, "amber for every node while the run waits for approval, before Actions expands the file")
		assert.NotZero(t, nodes[""].Job, "linking to the caller's job until then")
		runGraph := func(s *TestSession, query string) *actionRunGraph {
			return DecodeJSON(t, s.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/actions/runs/%d/graph%s", codeRepo.FullName(), actionRun.ID, query)), http.StatusOK), &actionRunGraph{})
		}
		g := runGraph(sess, "")
		require.NotNil(t, g.Graph, "the run page draws the pipeline file")
		assert.Equal(t, "pr", g.Graph.StartedByName)
		assert.Equal(t, "wait", g.Statuses[""].St)
		assert.NotZero(t, g.Statuses[""].Job)
		assert.Equal(t, "pr.yaml", g.File)
		assert.Contains(t, g.Sub, ciRepo.FullName())
		assert.Contains(t, g.FilesLink, fmt.Sprintf("/%s/pipelines/shared/", codeRepo.FullName()), "a shared pipeline's run opens on its use's page")
		assert.Contains(t, g.FilesLink, fmt.Sprintf("run=%d", run.ID), "Open in Pipelines draws this run")
		_, err = db.GetEngine(t.Context()).ID(ciRepo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		g = runGraph(loginUser(t, user4.Name), "")
		require.NotNil(t, g.Graph, "drawn for anyone who sees the run, without the pipeline repo")
		assert.Len(t, g.Graph.Graph.Nodes, 2)
		assert.Empty(t, g.FilesLink, "no Open in Pipelines without Files")
		_, err = db.GetEngine(t.Context()).ID(ciRepo.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
		require.NoError(t, err)
		approveURL := fmt.Sprintf("/api/v1/repos/%s/pipelines/runs/%d/approve", codeRepo.FullName(), run.ID)
		approved := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", approveURL).AddTokenAuth(getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusOK), &api.PipelineRunDetail{})
		assert.Equal(t, "user2", approved.ApprovedBy)
		sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/actions/runs/%d/approve", codeRepo.FullName(), actionRun.ID)), http.StatusOK) // approved before: a no-op
		actionRun = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: actionRun.ID})
		assert.Equal(t, user2.ID, nodeActor(), "agent, prompt and tool nodes run as the approving writer")
		require.Eventually(t, func() bool { // once approved, Actions expands the file into its own jobs
			return readNodes() && nodes["build"].Job != 0 && nodes["review"].Job != 0
		}, 10*time.Second, 100*time.Millisecond)
		assert.Equal(t, "pend", nodes["review"].St, "review waits on build, which no runner took")
		g = runGraph(sess, "?trace=1")
		assert.Equal(t, nodes["build"].Job, g.Statuses["build"].Job, "the run page's live trace links each card to its job")
		assert.False(t, g.Done)

		// the CI repo's Pipelines tab draws this run as the file's last run, on its own commit
		builder := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file=pipelines/pr.yaml"), http.StatusOK).Body)
		assert.Equal(t, 1, builder.Find("#pb-trace-toggle").Length())
		canvas := builder.Find("#pipeline-graph")
		nodes = nil
		require.NoError(t, json.Unmarshal([]byte(canvas.AttrOr("data-trace-statuses", "")), &nodes))
		assert.NotZero(t, nodes["build"].Job)
		nodeLink := canvas.AttrOr("data-trace-node-link", "")
		assert.Contains(t, nodeLink, fmt.Sprintf("run=%d", run.ID), "trace links carry the run")
		side := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", strings.Replace(nodeLink, "{node}", "build", 1)), http.StatusOK).Body).Find("#pb-side")
		assert.Equal(t, fmt.Sprintf("#%d", run.ID), side.Find(".pb-rhead a").Text(), "the node page shows that run")
		assert.Contains(t, side.Find("[data-pb-side-pane=in]").Text(), "github.sha")
		sess.MakeRequest(t, NewRequest(t, "GET", strings.NewReplacer(fmt.Sprintf("run=%d", run.ID), "run=999999", "{node}", "build").Replace(nodeLink)), http.StatusNotFound)

		// without Actions read on the code repo: statuses only, no job IDs, no inputs, outputs or log
		require.NoError(t, repo_service.UpdateRepositoryUnits(t.Context(), codeRepo, nil, []unit_model.Type{unit_model.TypeActions}))
		builder = NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file=pipelines/pr.yaml"), http.StatusOK).Body)
		statuses := builder.Find("#pipeline-graph").AttrOr("data-trace-statuses", "")
		assert.Contains(t, statuses, `"build"`)
		assert.NotContains(t, statuses, `"job"`, "no job IDs without Actions read")
		side = NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", strings.Replace(nodeLink, "{node}", "build", 1)), http.StatusOK).Body).Find("#pb-side")
		assert.Equal(t, fmt.Sprintf("#%d", run.ID), side.Find(".pb-rhead a").Text())
		assert.Zero(t, side.Find("[data-pb-side-pane]").Length(), "no Input, Output or Log without Actions read")
		require.NoError(t, repo_service.UpdateRepositoryUnits(t.Context(), codeRepo, []repo_model.RepoUnit{{RepoID: codeRepo.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}}, nil))

		require.NoError(t, anorak_service.CancelRun(t.Context(), user2, run))
		rerun, err := anorak_service.RerunRun(t.Context(), user2, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: run.ID}))
		require.NoError(t, err)
		files, err := anorak_model.ListRunFiles(t.Context(), rerun.ID)
		require.NoError(t, err)
		require.Len(t, files, 1)
		again := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: files[0].ActionRunID})
		assert.False(t, again.NeedApproval)
		assert.Equal(t, user2.ID, again.ApprovedBy, "a writer's rerun of an outsider's run is its approval")

		user1 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // an admin, a second rerunner
		require.NoError(t, anorak_service.CancelRun(t.Context(), user2, rerun))
		rererun, err := anorak_service.RerunRun(t.Context(), user1, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: rerun.ID}))
		require.NoError(t, err)
		files, err = anorak_model.ListRunFiles(t.Context(), rererun.ID)
		require.NoError(t, err)
		require.Len(t, files, 1)
		assert.Equal(t, user1.ID, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: files[0].ActionRunID}).ApprovedBy, "a rerun of that rerun is still an outsider's run, approved by its own rerunner")
	})
}

func TestAnorakRerunCancel(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		workflow := "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-rerun", map[string]string{"build.yaml": workflow})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
			Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
		})
		require.NoError(t, err)
		testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"app.txt": "x"})
		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID})

		latest := func() *actions_model.ActionRun {
			ar := &actions_model.ActionRun{}
			has, err := db.GetEngine(t.Context()).Where("repo_id = ? AND workflow_id = ?", codeRepo.ID, "build.yaml").Desc("id").Get(ar)
			require.NoError(t, err)
			require.True(t, has)
			return ar
		}
		finish := func(status actions_model.Status) {
			ar := latest()
			ar.Status = status
			_, err := db.GetEngine(t.Context()).ID(ar.ID).Cols("status").Update(ar)
			require.NoError(t, err)
			_, err = db.GetEngine(t.Context()).ID(ar.LatestAttemptID).Cols("status").Update(&actions_model.ActionRunAttempt{Status: status}) // the Actions page reads the attempt
			require.NoError(t, err)
			notify_service.WorkflowRunStatusUpdate(t.Context(), codeRepo, user2, ar)
		}
		status := func() *git_model.CommitStatus {
			statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, run.CommitSHA, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			return statuses[0]
		}
		finish(actions_model.StatusFailure)
		assert.Equal(t, commitstatus.CommitStatusFailure, status().State)

		sess := loginUser(t, user2.Name)

		// the Actions page of a trigger run's file acts on the whole trigger run
		actionsURL := func(ar *actions_model.ActionRun) string {
			return fmt.Sprintf("/%s/actions/runs/%d", codeRepo.FullName(), ar.ID)
		}
		view := func(ar *actions_model.ActionRun) *actions_web.ViewResponse {
			return DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "POST", actionsURL(ar)), http.StatusOK), &actions_web.ViewResponse{})
		}
		failed := latest()
		state := view(failed).State.Run
		assert.True(t, state.CanRerun)
		assert.False(t, state.CanRerunFailed, "a trigger run re-runs whole")
		require.NotEmpty(t, state.Jobs)
		assert.False(t, state.Jobs[0].CanRerun, "a trigger run re-runs whole")
		sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/jobs/%d/rerun", actionsURL(failed), state.Jobs[0].ID)), http.StatusBadRequest)
		sess.MakeRequest(t, NewRequest(t, "POST", actionsURL(failed)+"/rerun-failed"), http.StatusBadRequest)
		loginUser(t, "user4").MakeRequest(t, NewRequest(t, "POST", actionsURL(failed)+"/rerun"), http.StatusNotFound)

		resp := sess.MakeRequest(t, NewRequest(t, "POST", actionsURL(failed)+"/rerun"), http.StatusOK)
		rerun := &anorak_model.Run{}
		_, err = db.GetEngine(t.Context()).Where("repo_id = ?", codeRepo.ID).Desc("id").Get(rerun)
		require.NoError(t, err)
		assert.Equal(t, run.ID, rerun.RerunOfID)
		assert.Equal(t, commitstatus.CommitStatusPending, status().State, "the re-run takes over the status")
		assert.Equal(t, actions_model.StatusWaiting, latest().Status)
		assert.JSONEq(t, fmt.Sprintf(`{"redirect":%q}`, actionsURL(latest())), resp.Body.String(), "to the re-run's Actions run")

		sess.MakeRequest(t, NewRequest(t, "POST", actionsURL(latest())+"/cancel"), http.StatusOK)
		rerun = unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: rerun.ID})
		assert.Equal(t, anorak_model.RunCancelled, rerun.Status)
		assert.Equal(t, "cancelled by user2", rerun.Message)
		assert.True(t, latest().Status.IsCancelled())
		assert.Equal(t, commitstatus.CommitStatusFailure, status().State)

		// REST cancel stops a going run; then nothing is left to cancel
		token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		api := func(op string, code int) {
			MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/%s", codeRepo.FullName(), latest().ID, op)).AddTokenAuth(token), code)
		}
		second, err := anorak_service.RerunRun(t.Context(), user2, rerun)
		require.NoError(t, err)
		api("cancel", http.StatusOK)
		second = unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: second.ID})
		assert.Equal(t, anorak_model.RunCancelled, second.Status)
		assert.Equal(t, "cancelled by user2", second.Message)
		api("cancel", http.StatusConflict)

		third, err := anorak_service.RerunRun(t.Context(), user2, second)
		require.NoError(t, err)
		api("force-cancel", http.StatusOK)
		jobs, err := actions_model.GetLatestAttemptJobsByRun(t.Context(), latest())
		require.NoError(t, err)
		for _, j := range jobs {
			assert.True(t, j.Status.IsCancelled(), "force-cancel settles every job at once: %s", j.Name)
		}
		assert.Equal(t, anorak_model.RunCancelled, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: third.ID}).Status)

		// the Actions API re-runs a trigger run whole too, and answers success once the re-run exists
		api("rerun-failed-jobs", http.StatusConflict)
		jobs, err = actions_model.GetLatestAttemptJobsByRun(t.Context(), latest())
		require.NoError(t, err)
		api(fmt.Sprintf("jobs/%d/rerun", jobs[0].ID), http.StatusConflict)
		MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pipelines/runs/%d/cancel", third.ID)).AddTokenAuth(token), http.StatusNotFound) // another repo's run
		rerunAPI := func(ar *actions_model.ActionRun) (*anorak_model.Run, int64) {
			resp := MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/rerun", codeRepo.FullName(), ar.ID)).AddTokenAuth(token), http.StatusCreated)
			newest := &anorak_model.Run{}
			_, err := db.GetEngine(t.Context()).Where("repo_id = ?", codeRepo.ID).Desc("id").Get(newest)
			require.NoError(t, err)
			assert.True(t, strings.HasSuffix(resp.Header().Get("Location"), fmt.Sprintf("/api/v1/repos/%s/pipelines/runs/%d", codeRepo.FullName(), newest.ID)))
			return newest, DecodeJSON(t, resp, &struct{ ID int64 }{}).ID
		}
		fourth, answered := rerunAPI(latest())
		assert.Equal(t, third.ID, fourth.RerunOfID)
		assert.Equal(t, latest().ID, answered, "the re-run's Actions run")

		require.NoError(t, anorak_service.CancelRun(t.Context(), user2, fourth))
		_, err = db.GetEngine(t.Context()).ID(fourth.ID).Cols("ci_commit_sha").Update(&anorak_model.Run{CICommitSHA: strings.Repeat("0", 40)})
		require.NoError(t, err)
		asked := latest()
		fifth, answered := rerunAPI(asked)
		assert.Equal(t, anorak_model.RunFailure, fifth.Status, "a CI commit that is gone ends the re-run at once")
		assert.Equal(t, asked.ID, answered, "with no Actions run of its own, the one it was asked on")
	})
}

func TestAnorakSkippedStatus(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		workflow := "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-skipped", map[string]string{"build.yaml": workflow})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "build.yaml",
			Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}, Paths: []string{"src/**"}}}, Enabled: true,
		})
		require.NoError(t, err)
		require.NoError(t, git_model.UpdateProtectBranch(t.Context(), codeRepo, &git_model.ProtectedBranch{
			RepoID: codeRepo.ID, RuleName: "main", CanPush: true, EnableStatusCheck: true, StatusCheckContexts: []string{"anorak/build"},
		}, git_model.WhitelistOptions{}))
		status := func(sha string) *git_model.CommitStatus {
			statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, sha, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			return statuses[0]
		}

		docs := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"docs.md": "x"})
		assert.Equal(t, commitstatus.CommitStatusSkipped, status(docs.Commit.SHA).State, "a change its paths leave out does not block the required check")
		unittest.AssertCount(t, &anorak_model.Run{RepoID: codeRepo.ID}, 0)

		src := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"src/app.go": "x"})
		assert.Equal(t, commitstatus.CommitStatusPending, status(src.Commit.SHA).State)
		gitRepo, err := git.OpenRepository(t.Context(), codeRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		require.NoError(t, repo_service.CreateNewBranchFromCommit(t.Context(), user2, codeRepo, gitRepo, src.Commit.SHA, "copy"))
		assert.Equal(t, commitstatus.CommitStatusPending, status(src.Commit.SHA).State, "a push its branches leave out never replaces the status a run posted")
	})
}
