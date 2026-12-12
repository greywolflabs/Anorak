// Copyright 2026 GreyWolf Labs. All rights reserved.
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
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakAgentFleetTools: a fleet writer's task drafts the fleet in its own draft through the lease routes, never
// in production, brings production's changes in, puts the draft up on a card, and a site administrator promotes it
// from there; the task's token can't change the fleet itself.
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
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, e.repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Runners", BaseBranch: "master", Engine: "claude", Text: "add a template", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		// the proposals below stand for approved ones (services/anorak TestCheckLeaseTool checks the cards)
		_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": e.repo.ID}).Update(map[string]any{"permissions": `{"pipelines":"do"}`})
		require.NoError(t, err)
		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		assert.True(t, lease.RunnerTemplates)
		assert.True(t, lease.FleetDrafts)
		base := fmt.Sprintf("%s/leases/%s/", agent.RunnerAPIPrefix, lease.Attempt)
		gen := fmt.Sprintf("?gen=%d", lease.Gen)
		task := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: e.repo.ID, Index: created.Index})
		branch := fmt.Sprintf("tasks/%d", task.ID)
		write := func(in map[string]any, status int) *agent.RunnerDraft {
			return DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-templates/draft"+gen, in)), status), &agent.RunnerDraft{})
		}
		propose := func(head string, status int) *agent.RunnerChangeReady {
			return DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-changes"+gen, agent.RunnerChange{Head: head, Title: "more go runners"})), status), &agent.RunnerChangeReady{})
		}
		ownerToken := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		raw := func(ref string) string {
			return MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/raw/runners/fleet.yaml?ref="+url.QueryEscape(ref)).AddTokenAuth(ownerToken), http.StatusOK).Body.String()
		}

		fleet := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", base+"runner-templates"+gen)), http.StatusOK), &agent.RunnerFleet{})
		require.Len(t, fleet.Templates, 1)
		assert.Equal(t, 2, fleet.Templates[0].Count)
		drafted := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", base+"runner-templates"+gen+"&draft=1")), http.StatusOK), &agent.RunnerFleet{})
		assert.Nil(t, drafted.Draft)
		propose(strings.Repeat("0", 40), http.StatusConflict) // no draft yet

		// the first write starts the task's draft from production; production stays as it was
		prod := e.head()
		d := write(map[string]any{"counts": map[string]int{"go": 3}}, http.StatusOK)
		assert.Equal(t, []any{"user2/repo1", branch, []agent.RunnerChangeFile{{Path: "runners/fleet.yaml", Op: "update"}}, []string{"go 2 → 3"}}, []any{d.Repository, d.Branch, d.Changes, d.Counts})
		assert.Equal(t, prod, e.head())
		assert.Equal(t, "# kept\ngo: 3\n", raw(branch))
		maven := map[string]string{"maven": "labels: [maven]\nimage:\n  from: maven:3.9-eclipse-temurin-21\n"}
		write(map[string]any{"templates": maven}, http.StatusUnprocessableEntity)    // whole files need the head they're based on
		write(map[string]any{"templates": maven, "head": prod}, http.StatusConflict) // read before the draft moved on
		drafted = DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", base+"runner-templates"+gen+"&draft=1")), http.StatusOK), &agent.RunnerFleet{})
		require.NotNil(t, drafted.Draft)
		assert.Equal(t, []any{branch, d.Head, 3}, []any{drafted.Draft.Branch, drafted.Draft.Head, drafted.Templates[0].Count})

		// production moved under a file both changed: refused until update says whose it keeps
		e.change("", fleetFile("update", "runners/fleet.yaml", "# kept\ngo: 4\n"))
		resp := MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"runner-templates/draft"+gen, map[string]any{"counts": map[string]int{"go": 5}})), http.StatusConflict)
		assert.Contains(t, resp.Body.String(), "runners/fleet.yaml")
		d = write(map[string]any{"counts": map[string]int{"go": 5}, "update": map[string]string{"runners/fleet.yaml": "mine"}}, http.StatusOK)
		assert.True(t, d.Updated)
		assert.Equal(t, []string{"go 4 → 5"}, d.Counts)

		// the card: a moved head puts nothing up; the draft's head does, as a fleet_draft.ready event
		propose(strings.Repeat("0", 40), http.StatusConflict)
		ready := propose(d.Head, http.StatusOK)
		assert.Equal(t, []any{"user2/repo1", branch, d.Head, "ready"}, []any{ready.Repo, ready.Branch, ready.Head, ready.State})
		assert.Contains(t, ready.Next, "isn't a site administrator")
		unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentEvent{TaskID: task.ID, Kind: string(agent.KindFleetDraft)})

		// the git panel per viewer: the driver sees who promotes, a site administrator gets Promote
		gitOf := func(s *TestSession) *api.AgentGitFleetDraft {
			return DecodeJSON(t, s.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/git", task.Index)), http.StatusOK), &api.AgentTaskGit{}).FleetDraft
		}
		mine := gitOf(loginUser(t, "user2"))
		require.NotNil(t, mine)
		assert.Equal(t, []any{"draft", d.Head, ""}, []any{mine.State, mine.Head, mine.PromoteURL})
		require.NotNil(t, mine.Promoters)
		assert.Contains(t, mine.Promoters.Names, "user1")
		admin := loginUser(t, "user1")
		theirs := gitOf(admin)
		assert.Equal(t, "/-/admin/actions/fleet/promote", theirs.PromoteURL)
		assert.Equal(t, "/-/admin/actions/fleet/edit?draft="+url.QueryEscape(branch), theirs.EditURL)

		// the task's token changes nothing of the fleet itself
		for _, r := range []struct{ method, path string }{
			{"PUT", "/api/v1/repos/user2/repo1/contents/runners/fleet.yaml"},
			{"POST", "/api/v1/admin/actions/fleet/apply"},
		} {
			resp := MakeRequest(t, NewRequestWithJSON(t, r.method, r.path, map[string]string{"do": "merge"}).AddTokenAuth(lease.GitToken), http.StatusForbidden)
			assert.Contains(t, resp.Body.String(), "only in its task's draft", r.path)
		}

		// Promote from the card: the check, then one POST that answers in place
		var check anorak_service.FleetPromoteCheck
		require.NoError(t, json.Unmarshal(admin.MakeRequest(t, NewRequest(t, "GET", theirs.PromoteURL+"?branch="+url.QueryEscape(branch)), http.StatusOK).Body.Bytes(), &check))
		assert.Equal(t, d.Head, check.Head)
		confirm := []string{}
		for _, c := range check.Confirms {
			confirm = append(confirm, c.Need)
		}
		resp = admin.MakeRequest(t, NewRequestWithJSON(t, "POST", theirs.PromoteURL, map[string]any{"branch": branch, "head": check.Head, "base": check.Base, "note": "more go runners", "confirm": confirm, "card": true}), http.StatusOK)
		var promoted struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &promoted))
		assert.Contains(t, promoted.Message, "is in production")
		assert.Equal(t, "# kept\ngo: 5\n", raw(e.repo.DefaultBranch))
		done := gitOf(admin)
		assert.Equal(t, []any{"promoted", ""}, []any{done.State, done.PromoteURL})
		assert.Positive(t, done.Version)

		// the next write starts again from production
		d = write(map[string]any{"counts": map[string]int{"go": 6}}, http.StatusOK)
		assert.Equal(t, []string{"go 5 → 6"}, d.Counts)

		// outside a build turn nothing is written
		_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhasePlan})
		require.NoError(t, err)
		write(map[string]any{"counts": map[string]int{"go": 7}}, http.StatusForbidden)
	})
}
