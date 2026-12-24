// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	shared_anorak "gitea.dev/routers/web/shared/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSameFilesSave: a same-files chat made over REST runs on the project's main branch with no branch of its
// own, and its Work turn's save reaches the main branch through git's real push and hooks as the driver's one commit,
// ending the turn; a protected main branch refuses it in its own words.
func TestAnorakSameFilesSave(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		token := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
		call := func(method, path string, body any, status int) *RequestWrapper {
			t.Helper()
			return NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString())
		}
		project := DecodeJSON(t, MakeRequest(t, call("POST", "/user/agents/projects", api.CreateAgentProjectOption{Name: "Home lab plans"}, 0), http.StatusCreated), &api.Repository{})
		const repoPath = "/repos/user2/home-lab-plans"
		main := project.DefaultBranch
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: project.ID})
		creds, asRunner := registerAnorakHost(t, "user2/home-lab-plans", 2)
		create := api.CreateAgentTaskOption{Title: "Write the plan", BaseBranch: main, Engine: "claude", Text: "write it", Mode: "build", WorkspaceMode: "same_files"}
		assert.Equal(t, "host_too_old", DecodeJSON(t, MakeRequest(t, call("POST", repoPath+"/agents/tasks", create, 0), http.StatusConflict), &api.AgentError{}).Error)
		host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: creds.ID})
		host.Capabilities.Extensions = []string{agent.ExtensionSameFiles}
		_, err := db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
		index := DecodeJSON(t, MakeRequest(t, call("POST", repoPath+"/agents/tasks", create, 0), http.StatusCreated), &api.AgentCommandResult{}).Index
		tasks := fmt.Sprintf("%s/agents/tasks/%d", repoPath, index)

		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		assert.Equal(t, []any{agent.WorkspaceSameFiles, "", main}, []any{lease.WorkspaceMode, lease.Branch, lease.BaseBranch})
		require.NotNil(t, lease.Author)

		// the host's save: one commit by the driver on the head it fetched, as a bundle
		dir := t.TempDir()
		git := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-c", "user.name=" + lease.Author.Name, "-c", "user.email=" + lease.Author.Email}, args...)...) //nolint:gosec // the test's own git calls
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%v: %s", args, out)
			return strings.TrimSpace(string(out))
		}
		git("clone", "-q", gitrepo.RepoLocalPath(repo), ".")
		parent := git("rev-parse", "HEAD")
		assert.Equal(t, lease.BaseSHA, parent)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.md"), []byte("a plan\n"), 0o600))
		git("add", "-A")
		git("commit", "-qm", fmt.Sprintf("Write the plan\n\n%s: %d\n%s: %s", agent.TaskCommitTrailer, index, agent.TurnSaveCommitTrailer, lease.Turn))
		commit := git("rev-parse", "HEAD")
		git("update-ref", "refs/anorak/save", commit)
		git("bundle", "create", "-q", "save.bundle", "refs/anorak/save", "^"+parent)
		bundle, err := os.ReadFile(filepath.Join(dir, "save.bundle"))
		require.NoError(t, err)
		meta, _ := json.Marshal(agent.TurnSaveMetadata{Commit: commit, Parent: parent, Files: agent.ProjectFiles{Added: 1}})
		completed, _ := json.Marshal(agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: lease.Turn, Data: []byte(`{}`)})
		save := func(status int) *agent.TurnSaveResult {
			t.Helper()
			var body bytes.Buffer
			w := multipart.NewWriter(&body)
			for _, p := range []struct {
				name string
				b    []byte
			}{{agent.SavePartMetadata, meta}, {agent.SavePartCompleted, completed}, {agent.SavePartBundle, bundle}} {
				part, err := w.CreateFormFile(p.name, p.name)
				require.NoError(t, err)
				_, _ = part.Write(p.b)
			}
			require.NoError(t, w.Close())
			sum := sha256.Sum256(bundle)
			req := NewRequestWithBody(t, "POST", fmt.Sprintf("%s/leases/%s%s?gen=%d", agent.RunnerAPIPrefix, lease.Attempt, agent.LeaseSavePath, lease.Gen), &body).
				SetHeader("Content-Type", w.FormDataContentType()).SetHeader(agent.SaveChecksumHeader, hex.EncodeToString(sum[:])).SetHeader(agent.SaveSizeHeader, strconv.Itoa(len(bundle)))
			resp := MakeRequest(t, asRunner(req), status)
			if status != http.StatusOK {
				return nil
			}
			return DecodeJSON(t, resp, &agent.TurnSaveResult{})
		}

		MakeRequest(t, call("POST", repoPath+"/branch_protections", api.CreateBranchProtectionOption{RuleName: main}, 0), http.StatusCreated)
		save(http.StatusForbidden)
		MakeRequest(t, call("DELETE", repoPath+"/branch_protections/"+main, nil, 0), http.StatusNoContent)
		assert.Equal(t, parent, DecodeJSON(t, MakeRequest(t, call("GET", repoPath+"/git/commits/"+main, nil, 0), http.StatusOK), &api.Commit{}).SHA)

		assert.Equal(t, commit, save(http.StatusOK).Commit)
		assert.Equal(t, commit, save(http.StatusOK).Commit, "the host asks again")
		got := DecodeJSON(t, MakeRequest(t, call("GET", repoPath+"/git/commits/"+main, nil, 0), http.StatusOK), &api.Commit{})
		assert.Equal(t, []any{commit, "user2", 1}, []any{got.SHA, got.Author.UserName, len(got.Parents)})
		task := DecodeJSON(t, MakeRequest(t, call("GET", tasks, nil, 0), http.StatusOK), &api.AgentTask{})
		assert.Equal(t, []any{"idle", "same_files", ""}, []any{task.Status, task.WorkspaceMode, task.Branch})
		require.NotNil(t, task.Saved)
		assert.Equal(t, []any{commit, api.AgentProjectFiles{Added: 1}}, []any{task.Saved.Commit, task.Saved.Files})
		g := DecodeJSON(t, MakeRequest(t, call("GET", tasks+"/git", nil, 0), http.StatusOK), &api.AgentTaskGit{})
		assert.Equal(t, "same_files", g.Blocker)
		require.NotNil(t, g.SameFiles)
		require.Len(t, g.SameFiles.Saves, 1)
		assert.Equal(t, []any{1, repo.Link() + "/history"}, []any{g.SameFiles.Saves[0].Build, g.SameFiles.HistoryURL})
		MakeRequest(t, call("GET", tasks+"/git/diff?sha="+commit, nil, 0), http.StatusOK)
		assert.Equal(t, "stale", DecodeJSON(t, MakeRequest(t, call("GET", tasks+"/git/diff?sha="+parent, nil, 0), http.StatusConflict), &api.AgentError{}).Error, "only the chat's saves")
	})
}

// TestAnorakProjectPick: a project starts on Same files, and a person's pick follows the chats they start there, from
// the page's form or REST, and is read and set over REST; a code repository's form ignores the field.
func TestAnorakProjectPick(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		session := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
		call := func(method, path string, body any) *RequestWrapper {
			return NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString())
		}
		project := DecodeJSON(t, MakeRequest(t, call("POST", "/user/agents/projects", api.CreateAgentProjectOption{Name: "Home lab plans"}), http.StatusCreated), &api.Repository{})
		creds, _ := registerAnorakHost(t, "user2/home-lab-plans", 2)
		host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: creds.ID})
		host.Capabilities.Extensions = []string{agent.ExtensionSameFiles}
		_, err := db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
		pick := func() string {
			t.Helper()
			return DecodeJSON(t, MakeRequest(t, call("GET", "/repos/user2/home-lab-plans/agents/project/pick", nil), http.StatusOK), &api.AgentProjectPick{}).WorkspaceMode
		}
		started := func() string {
			t.Helper()
			return DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/home-lab-plans/agents/start"), http.StatusOK), &shared_anorak.StartAnswer{}).WorkspaceMode
		}
		assert.Equal(t, []string{"same_files", "same_files"}, []string{pick(), started()})

		form := map[string]any{"text": "Plan it", "base_branch": project.DefaultBranch, "mode": "plan", "title": "", "attachments": []string{}, "workspace_mode": "own_branch"}
		index := DecodeJSON(t, session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/home-lab-plans/agents", form).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{}).Index
		task := DecodeJSON(t, MakeRequest(t, call("GET", fmt.Sprintf("/repos/user2/home-lab-plans/agents/tasks/%d", index), nil), http.StatusOK), &api.AgentTask{})
		assert.NotEqual(t, "same_files", task.WorkspaceMode)
		assert.Equal(t, []string{"own_branch", "own_branch"}, []string{pick(), started()}, "the form's chat sets the pick")

		create := api.CreateAgentTaskOption{Title: "No mode", BaseBranch: project.DefaultBranch, Engine: "claude", Text: "plan it"}
		MakeRequest(t, call("POST", "/repos/user2/home-lab-plans/agents/tasks", create), http.StatusCreated)
		assert.Equal(t, "own_branch", pick(), "a create naming no mode leaves it")

		form["workspace_mode"], form["base_branch"] = "same_files", "other"
		session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/home-lab-plans/agents", form).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusUnprocessableEntity)
		assert.Equal(t, "own_branch", pick(), "a refused create leaves it")
		form["base_branch"] = project.DefaultBranch
		index = DecodeJSON(t, session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/home-lab-plans/agents", form).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{}).Index
		task = DecodeJSON(t, MakeRequest(t, call("GET", fmt.Sprintf("/repos/user2/home-lab-plans/agents/tasks/%d", index), nil), http.StatusOK), &api.AgentTask{})
		assert.Equal(t, []string{"same_files", "same_files"}, []string{task.WorkspaceMode, pick()}, "the form's same-files chat goes through the same refusals")
		MakeRequest(t, call("PUT", "/repos/user2/home-lab-plans/agents/project/pick", api.AgentProjectPick{WorkspaceMode: "own_branch"}), http.StatusOK)
		assert.Equal(t, "own_branch", pick())
		MakeRequest(t, call("PUT", "/repos/user2/home-lab-plans/agents/project/pick", api.AgentProjectPick{WorkspaceMode: "same_files"}), http.StatusOK)
		assert.Equal(t, "same_files", pick())
		assert.Equal(t, "invalid", DecodeJSON(t, MakeRequest(t, call("PUT", "/repos/user2/home-lab-plans/agents/project/pick", api.AgentProjectPick{WorkspaceMode: "worktree"}), http.StatusUnprocessableEntity), &api.AgentError{}).Error)
		create.WorkspaceMode = "own_branch"
		MakeRequest(t, call("POST", "/repos/user2/home-lab-plans/agents/tasks", create), http.StatusCreated)
		assert.Equal(t, "own_branch", pick(), "a REST create naming a mode sets it")
		assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.ProjectPick{RepoID: project.ID}), "one row per person and project")

		// a code repository: no pick, and its form's field is ignored
		assert.Equal(t, "not_a_project", DecodeJSON(t, MakeRequest(t, call("GET", "/repos/user2/repo1/agents/project/pick", nil), http.StatusNotFound), &api.AgentError{}).Error)
		assert.Empty(t, DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start"), http.StatusOK), &shared_anorak.StartAnswer{}).WorkspaceMode)
		registerAnorakHost(t, "user2/repo1", 2)
		form["base_branch"], form["workspace_mode"] = "master", "same_files"
		index = DecodeJSON(t, session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1/agents", form).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{}).Index
		task = DecodeJSON(t, MakeRequest(t, call("GET", fmt.Sprintf("/repos/user2/repo1/agents/tasks/%d", index), nil), http.StatusOK), &api.AgentTask{})
		assert.NotEqual(t, "same_files", task.WorkspaceMode)

		// someone who may not start chats there gets nothing, also when they can read the project
		other := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/home-lab-plans/agents/project/pick").AddTokenAuth(other), http.StatusNotFound)
		MakeRequest(t, call("PUT", "/repos/user2/home-lab-plans/collaborators/user4", map[string]any{"permission": "read"}), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/home-lab-plans/agents/project/pick").AddTokenAuth(other), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/home-lab-plans/agents/project/pick", api.AgentProjectPick{WorkspaceMode: "own_branch"}).AddTokenAuth(other), http.StatusNotFound)
	})
}
