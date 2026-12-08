// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

// TestAPIAnorakAgentProfiles: a person manages their agents and lists through REST with a user token: read scope reads,
// write scope writes, another person's agent is not found, and the routes are gone while agents are off.
func TestAPIAnorakAgentProfiles(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	user2 := loginUser(t, "user2")
	write := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteUser)
	read := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeReadUser)
	other := getTokenForLoggedInUser(t, loginUser(t, "user4"), auth_model.AccessTokenScopeWriteUser)

	off := test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/profiles").AddTokenAuth(read), http.StatusNotFound)
	off()
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))

	resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/profiles").AddTokenAuth(read), http.StatusOK)
	assert.Empty(t, DecodeJSON(t, resp, []api.AgentProfile{}), "signed in to no engine, so no starters")

	create := api.CreateAgentProfileOption{Name: "Security reviewer", Engine: "claude", Model: "sonnet", Effort: "low", Instructions: "Review for security only."}
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", create).AddTokenAuth(read), http.StatusForbidden)
	resp = MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", create).AddTokenAuth(write), http.StatusCreated)
	p := DecodeJSON(t, resp, api.AgentProfile{})
	assert.Equal(t, "Security reviewer", p.Name)
	resp = MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", create).AddTokenAuth(write), http.StatusUnprocessableEntity)
	assert.Equal(t, "name_taken", DecodeJSON(t, resp, api.AgentError{}).Error)

	url := fmt.Sprintf("/api/v1/user/agents/profiles/%d", p.ID)
	name := "Security"
	resp = MakeRequest(t, NewRequestWithJSON(t, "PATCH", url, api.EditAgentProfileOption{Name: &name}).AddTokenAuth(write), http.StatusOK)
	edited := DecodeJSON(t, resp, api.AgentProfile{})
	assert.False(t, edited.Created.IsZero())
	edited.Created, edited.Updated = time.Time{}, time.Time{}
	assert.Equal(t, api.AgentProfile{ID: p.ID, Name: "Security", Engine: "claude", Model: "sonnet", Effort: "low", Instructions: create.Instructions}, edited)
	MakeRequest(t, NewRequest(t, "GET", url).AddTokenAuth(read), http.StatusOK)

	lists := api.AgentLists{Coding: []int64{}, Reviewers: []int64{p.ID}}
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", lists).AddTokenAuth(other), http.StatusUnprocessableEntity)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", lists).AddTokenAuth(write), http.StatusOK)
	resp = MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/lists").AddTokenAuth(read), http.StatusOK)
	assert.Equal(t, lists, DecodeJSON(t, resp, api.AgentLists{}))

	MakeRequest(t, NewRequest(t, "GET", url).AddTokenAuth(other), http.StatusNotFound)
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", url, api.EditAgentProfileOption{Name: &name}).AddTokenAuth(other), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", url+"/uses").AddTokenAuth(other), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "DELETE", url).AddTokenAuth(other), http.StatusNotFound)

	resp = MakeRequest(t, NewRequest(t, "GET", url+"/uses").AddTokenAuth(read), http.StatusOK)
	assert.Equal(t, api.AgentProfileUses{ReviewerPlace: 1}, DecodeJSON(t, resp, api.AgentProfileUses{}))
	resp = MakeRequest(t, NewRequest(t, "DELETE", url).AddTokenAuth(write), http.StatusOK)
	assert.Equal(t, api.AgentProfileUses{ReviewerPlace: 1}, DecodeJSON(t, resp, api.AgentProfileUses{}))
	resp = MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/lists").AddTokenAuth(read), http.StatusOK)
	assert.Equal(t, api.AgentLists{Coding: []int64{}, Reviewers: []int64{}}, DecodeJSON(t, resp, api.AgentLists{}))
}
