// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type agentProfilesCard struct {
	Agents []api.AgentProfile `json:"agents"`
	Lists  api.AgentLists     `json:"lists"`
}

func (c agentProfilesCard) names() []string {
	names := []string{}
	for _, a := range c.Agents {
		names = append(names, a.Name)
	}
	return names
}

// TestAnorakAgentProfilesCard: Settings → Agents' Your agents card starts with the starter agent, saves edits, new
// agents and both lists at once, answering its new state, refuses naming the agent, says where an agent is used and
// deletes it, the last delete bringing the starter back while the task list shows the copy as deleted; another
// person's agent is not found.
func TestAnorakAgentProfilesCard(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2) // a host offering claude, user2 signed in to it
	user2 := loginUser(t, "user2")
	page := func() agentProfilesCard {
		t.Helper()
		doc := NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusOK).Body)
		var card agentProfilesCard
		require.NoError(t, json.Unmarshal([]byte(doc.Find("#user-settings-agent-profiles").AttrOr("data-card", "")), &card))
		AssertHTMLElement(t, doc, ".agent-model-rows", false)
		return card
	}

	card := page()
	assert.Equal(t, []string{"Claude"}, card.names())
	starter := card.Agents[0].ID
	assert.Equal(t, api.AgentLists{Coding: []int64{starter}, Reviewers: []int64{}}, card.Lists)

	save := func(body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		return user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/settings/agents/profiles", body), status)
	}
	resp := save(map[string]any{
		"agents": []map[string]any{
			{"id": starter, "name": "Go backend", "engine": "claude", "model": "opus", "instructions": "Idiomatic Go."},
			{"id": -1, "name": "Security reviewer", "engine": "claude", "model": "sonnet", "effort": "low", "instructions": "Security only."},
		},
		"lists": map[string]any{"coding": []int64{starter}, "reviewers": []int64{-1}},
	}, http.StatusOK)
	card = DecodeJSON(t, resp, agentProfilesCard{})
	assert.Equal(t, []string{"Go backend", "Security reviewer"}, card.names())
	security := card.Agents[1].ID
	assert.Equal(t, api.AgentLists{Coding: []int64{starter}, Reviewers: []int64{security}}, card.Lists)
	assert.Equal(t, card, page(), "the page shows what the save answered")

	resp = save(map[string]any{
		"agents": []map[string]any{{"id": -1, "name": "go BACKEND", "engine": "claude"}},
		"lists":  map[string]any{"coding": []int64{starter}, "reviewers": []int64{}},
	}, http.StatusUnprocessableEntity)
	refusal := DecodeJSON(t, resp, api.AgentError{})
	assert.Equal(t, "name_taken", refusal.Error)
	assert.Equal(t, map[string]any{"agent": float64(-1)}, refusal.Current, "the refusal names the card's agent")
	assert.Equal(t, card, page(), "nothing saved")

	user4 := loginUser(t, "user4")
	uses := fmt.Sprintf("/user/settings/agents/profiles/%d/uses", security)
	del := fmt.Sprintf("/user/settings/agents/profiles/%d/delete", security)
	user4.MakeRequest(t, NewRequest(t, "GET", uses), http.StatusNotFound)
	user4.MakeRequest(t, NewRequest(t, "POST", del), http.StatusNotFound)
	type usesAndState struct {
		Uses  api.AgentProfileUses `json:"uses"`
		State agentProfilesCard    `json:"state"`
	}
	req := NewRequestWithJSON(t, "POST", "/user2/repo1/agents", map[string]any{"text": "Check it", "base_branch": "master", "mode": "plan"})
	req.SetHeader("Idempotency-Key", "profiles-task")
	user2.MakeRequest(t, req, http.StatusCreated) // runs as Go backend, the first Coding agent, reviewed by the Security reviewer
	resp = user2.MakeRequest(t, NewRequest(t, "GET", uses), http.StatusOK)
	d := DecodeJSON(t, resp, usesAndState{})
	assert.Equal(t, api.AgentProfileUses{ReviewerPlace: 1, OpenTasks: 1}, d.Uses)
	assert.Equal(t, card, d.State, "with the state the dialog reads")

	resp = user2.MakeRequest(t, NewRequest(t, "POST", del), http.StatusOK)
	d = DecodeJSON(t, resp, usesAndState{})
	assert.Equal(t, api.AgentProfileUses{ReviewerPlace: 1, OpenTasks: 1}, d.Uses)
	assert.Equal(t, []string{"Go backend"}, d.State.names())
	assert.Equal(t, api.AgentLists{Coding: []int64{starter}, Reviewers: []int64{}}, d.State.Lists)

	resp = user2.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user/settings/agents/profiles/%d/delete", starter)), http.StatusOK)
	d = DecodeJSON(t, resp, usesAndState{})
	assert.Equal(t, api.AgentProfileUses{CodingPlace: 1, OpenTasks: 1}, d.Uses)
	assert.Equal(t, []string{"Claude"}, d.State.names(), "deleting the last agent brings the starter back")
	list := NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all"), http.StatusOK).Body)
	assert.Contains(t, list.Find(".item-body").Text(), "Go backend (deleted)", "the task keeps its copy")

	big := []map[string]any{}
	for i := range 40 { // 32 kB each, over the 1 MiB other agent routes take
		big = append(big, map[string]any{"id": -1 - i, "name": fmt.Sprintf("Agent %d", i), "engine": "claude", "instructions": strings.Repeat("😀", anorak_service.MaxAgentInstructions)})
	}
	resp = save(map[string]any{"agents": big, "lists": map[string]any{}}, http.StatusOK)
	assert.Len(t, DecodeJSON(t, resp, agentProfilesCard{}).Agents, 41)
	resp = save(map[string]any{"agents": []map[string]any{{"id": -1, "name": "Huge", "engine": "claude", "instructions": strings.Repeat("a", anorak_service.MaxAgentCardBytes)}}}, http.StatusRequestEntityTooLarge)
	assert.Equal(t, "too_large", DecodeJSON(t, resp, api.AgentError{}).Error)

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	save(map[string]any{"agents": []any{}, "lists": map[string]any{"coding": []int64{}, "reviewers": []int64{}}}, http.StatusNotFound)
}
