// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakAgentFleetTools lists the fleet's templates and proposes a runner change from a fleet writer's task
// through the lease routes: exactly what its card showed, or nothing once the head moved; and the task's token can't
// merge or apply it.
func TestAnorakAgentFleetTools(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		e.change("", fleetFile("create", "runners/fleet.yaml", "# kept\ngo: 2\n"), fleetFile("create", "runners/templates/go.yaml", "labels: [go]\nimage:\n  from: golang:1.25\n"))
		_, asRunner := registerAnorakHost(t, "user2/repo1", 2)
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}) // repo1's owner, not a site administrator
		perm, err := access_model.GetDoerRepoPermission(ctx, e.repo, user2)
		require.NoError(t, err)
		_, err = anorak_service.RunAgentCommand(ctx, user2, perm, e.repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Runners", BaseBranch: "master", Engine: "claude", Text: "add a template", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		// the proposals below stand for approved ones (services/anorak TestCheckLeaseTool checks the cards)
		_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": e.repo.ID}).Update(map[string]any{"permissions": `{"pipelines":"do"}`})
		require.NoError(t, err)
		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		assert.True(t, lease.RunnerTemplates)
		assert.True(t, lease.RunnerChanges)
		base := fmt.Sprintf("%s/leases/%s/", agent.RunnerAPIPrefix, lease.Attempt)
		gen := fmt.Sprintf("?gen=%d", lease.Gen)

		fleet := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", base+"runner-templates"+gen)), http.StatusOK), &agent.RunnerFleet{})
		require.Len(t, fleet.Templates, 1)
		assert.Equal(t, 2, fleet.Templates[0].Count)
		assert.Contains(t, fleet.Templates[0].Content, "golang:1.25")

		change := agent.RunnerChange{Counts: map[string]int{"go": 3}}
		card := func() agent.RunnerChange {
			check := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-changes"+gen+"&check=1", change)), http.StatusOK), &agent.RunnerChangeCheck{})
			assert.Equal(t, "fleet/go-3", check.Branch)
			assert.Equal(t, []string{"go 2 → 3"}, check.Counts)
			assert.Equal(t, []string{"a site administrator checks repositories and capacity at Apply"}, check.ApplyNotes)
			assert.Equal(t, e.head(), check.Expect.Commit)
			approved := change
			approved.Title, approved.NewBranch, approved.Expect = check.Title, check.Branch, &check.Expect
			return approved
		}
		propose := func(c agent.RunnerChange, status int) *agent.RunnerChangePull {
			return DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-changes"+gen, c)), status), &agent.RunnerChangePull{})
		}
		pulls := func() int { return unittest.GetCount(t, &issues_model.Issue{RepoID: e.repo.ID, IsPull: true}) }
		before := pulls()

		approved := card()
		e.change("", fleetFile("create", "notes.md", "the head moves")) // no file of the change
		propose(approved, http.StatusConflict)
		approved = card()
		stale := approved
		stale.Expect = &agent.RunnerChangeExpect{Commit: approved.Expect.Commit, Blobs: map[string]string{"runners/fleet.yaml": strings.Repeat("0", 40)}}
		propose(stale, http.StatusConflict)
		assert.Equal(t, before, pulls(), "nothing opened")

		pr := propose(approved, http.StatusCreated)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: e.repo.ID, Index: pr.Number})
		assert.Equal(t, user2.ID, issue.PosterID, "opened as the driver")
		assert.True(t, strings.HasPrefix(issue.Content, "Proposed by an agent: "), issue.Content)
		ownerToken := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		raw := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/raw/runners/fleet.yaml?ref=fleet/go-3").AddTokenAuth(ownerToken), http.StatusOK)
		assert.Equal(t, "# kept\ngo: 3\n", raw.Body.String())

		token := lease.GitToken
		for _, r := range []struct{ method, path string }{
			{"POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/merge", pr.Number)},
			{"PUT", "/api/v1/repos/user2/repo1/contents/runners/fleet.yaml"},
			{"POST", "/api/v1/repos/user2/repo1/merge-upstream"},
			{"POST", "/api/v1/admin/actions/fleet/apply"},
			{"POST", "/api/v1/admin/actions/fleet/deploy"},
		} {
			resp := MakeRequest(t, NewRequestWithJSON(t, r.method, r.path, map[string]string{"do": "merge"}).AddTokenAuth(token), http.StatusForbidden)
			assert.Contains(t, resp.Body.String(), "only with propose_runner_change", r.path)
		}
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d", pr.Number), &api.EditPullRequestOption{Title: "ci(runners): three go runners"}).AddTokenAuth(token), http.StatusCreated)
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/issues/%d/comments", pr.Number), &api.CreateIssueCommentOption{Body: "ready"}).AddTokenAuth(token), http.StatusCreated)

		_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhasePlan})
		require.NoError(t, err)
		MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-changes"+gen+"&check=1", change)), http.StatusForbidden)
	})
}
