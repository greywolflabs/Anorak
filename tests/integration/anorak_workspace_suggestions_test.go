// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	"gitea.dev/models/unit"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakWorkspaceSuggestions checks the starters under Home's box, which the start check hands it per repo: the
// newest open issue and pull request and the default branch's failing run, each for whom may read it, then always a
// question about the repo.
func TestAnorakWorkspaceSuggestions(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 3)
	connectAnorakEngine(t, 3, 2)
	connectAnorakEngine(t, 3, 4)
	owner, member := loginUser(t, "user2"), loginUser(t, "user4") // org3's owner, and a member of its team1
	chips := func(session *TestSession) (texts, prompts []string) {
		t.Helper()
		answer := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/org3/repo3/agents/start"), http.StatusOK), &shared_anorak.StartAnswer{})
		for _, s := range answer.Suggestions {
			texts, prompts = append(texts, s.Kind+" "+s.Title), append(prompts, s.Prompt)
		}
		return texts, prompts
	}
	ask := "Ask How is repo3 put together?"

	texts, prompts := chips(owner)
	assert.Equal(t, []string{"Issue #1 issue6", "PR #2 pull6", ask}, texts)
	assert.Contains(t, prompts[0], "/org3/repo3/issues/1), and plan how to resolve it.")
	var shown []string // Home renders the picked repo's, as the start check gives them
	NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/?repo=org3/repo3"), http.StatusOK).Body).Find(".agent-start-suggestion").Each(func(_ int, s *goquery.Selection) {
		shown = append(shown, strings.Join(strings.Fields(s.Text()), " "))
	})
	assert.Equal(t, texts, shown)
	_, err := db.GetEngine(ctx).ID(2).Cols("authorize").Update(&organization.Team{AccessMode: perm_model.AccessModeNone}) // per-unit access, as the UI makes teams
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).Where(builder.Eq{"team_id": 2}.And(builder.In("type", unit.TypeIssues, unit.TypePullRequests))).
		Delete(new(organization.TeamUnit))
	require.NoError(t, err)
	texts, _ = chips(member)
	assert.Equal(t, []string{ask}, texts, "team1 reads neither issues nor pull requests")

	failed := anorak_model.Run{RepoID: 3, TriggerID: 1, TriggerName: "build", Ref: "refs/heads/master", Status: anorak_model.RunFailure}
	require.NoError(t, anorak_model.InsertRun(ctx, &failed))
	require.NoError(t, anorak_model.InsertRun(ctx, &anorak_model.Run{RepoID: 3, TriggerID: 1, Ref: "refs/heads/master", Status: anorak_model.RunFailure, Debug: true}))
	texts, prompts = chips(member)
	assert.Equal(t, []string{"CI Fix failing anorak/build", ask}, texts, "a pipeline's, for code readers, not its debug run")
	assert.Contains(t, prompts[0], fmt.Sprintf("/org3/repo3/triggers/runs/%d).", failed.ID))
	require.NoError(t, anorak_model.InsertRun(ctx, &anorak_model.Run{RepoID: 3, TriggerID: 1, Ref: "refs/heads/master", Status: anorak_model.RunSuccess}))
	texts, _ = chips(member)
	assert.Equal(t, []string{ask}, texts, "fixed since")

	require.NoError(t, db.Insert(ctx, &actions_model.ActionRun{RepoID: 3, OwnerID: 3, WorkflowID: "test.yml", Index: 1, Ref: "refs/heads/master", Status: actions_model.StatusFailure}))
	texts, _ = chips(owner)
	assert.Contains(t, texts, "CI Fix failing test.yml")
	texts, _ = chips(member)
	assert.Equal(t, []string{ask}, texts, "team1 doesn't read Actions")
}
