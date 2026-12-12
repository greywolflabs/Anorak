// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakRetiringHost lets a retiring host clean up and nothing more: its heartbeat names its retirement and its
// save calls stay open, also once its repo is gone and while agents are off, but it gets no work and no lease.
func TestAPIAnorakRetiringHost(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	const runnerAPI = agent.RunnerAPIPrefix
	repoToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	caps := agent.Capabilities{Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1}
	register := func() *agent.RegisterResponse {
		reg := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/repos/user2/repo1/agents/hosts/registration-tokens").AddTokenAuth(repoToken), http.StatusCreated), &api.AgentRunnerRegistrationToken{}).Token
		return DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{Token: reg, Name: "laptop", Capabilities: caps}), http.StatusCreated), &agent.RegisterResponse{})
	}
	retiring, active := register(), register()
	as := func(r *RequestWrapper, creds *agent.RegisterResponse) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token)
	}
	heartbeat := func(creds *agent.RegisterResponse, status int) *agent.RunnerConfig {
		resp := MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), creds), status)
		if status != http.StatusOK {
			return nil
		}
		return DecodeJSON(t, resp, &agent.RunnerConfig{})
	}
	assert.Empty(t, heartbeat(retiring, http.StatusOK).Retirement)

	host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: retiring.ID})
	id, err := anorak_service.RetireAgentHost(ctx, host)
	require.NoError(t, err)
	assert.Equal(t, id, heartbeat(retiring, http.StatusOK).Retirement, "its heartbeat names its retirement")
	refused := MakeRequest(t, as(NewRequest(t, "POST", runnerAPI+"/poll"), retiring), http.StatusForbidden)
	assert.Equal(t, "retiring", DecodeJSON(t, refused, &agent.ProtocolError{}).Code)
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/leases/01a1eb52-d2a5-71c2-82d5-86848515dcf5/renew", agent.RenewRequest{Gen: 1}), retiring), http.StatusForbidden)
	MakeRequest(t, as(NewRequest(t, "POST", runnerAPI+"/poll"), active), http.StatusNoContent)

	// its repo gone: it still cleans up, and only it
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentRunner)).In("id", retiring.ID, active.ID).Update(map[string]any{"repo_id": 99999})
	require.NoError(t, err)
	heartbeat(retiring, http.StatusOK)
	refused = MakeRequest(t, as(NewRequestWithJSON(t, "PUT", runnerAPI+"/saves/01a1eb52-d2a5-71c2-82d5-86848515dcf6/tasks", agent.SaveTasks{}), retiring), http.StatusForbidden)
	assert.Equal(t, "invalid_token", DecodeJSON(t, refused, &agent.ProtocolError{}).Code, "it reaches the save call, which wants its token")
	heartbeat(active, http.StatusUnauthorized)

	// agents off: cleanup goes on, nothing else does
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	heartbeat(retiring, http.StatusOK)
	MakeRequest(t, as(NewRequest(t, "POST", runnerAPI+"/poll"), retiring), http.StatusNotFound)
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentRunner)).ID(active.ID).Update(map[string]any{"repo_id": 1})
	require.NoError(t, err)
	heartbeat(active, http.StatusNotFound)
}

// TestAPIAnorakRetirementInventory takes a retiring host's inventory through the runner API: a body over its limit is
// refused as such, and an empty complete inventory resolves at once, so the host goes and its credentials end.
func TestAPIAnorakRetirementInventory(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	const runnerAPI = agent.RunnerAPIPrefix
	repoToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	reg := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/repos/user2/repo1/agents/hosts/registration-tokens").AddTokenAuth(repoToken), http.StatusCreated), &api.AgentRunnerRegistrationToken{}).Token
	caps := agent.Capabilities{Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1}
	creds := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{Token: reg, Name: "laptop", Capabilities: caps}), http.StatusCreated), &agent.RegisterResponse{})
	as := func(r *RequestWrapper) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token)
	}
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement", agent.RetirementPage{Retirement: "01a1eb52-d2a5-71c2-82d5-86848515dcf2", Complete: true})), http.StatusConflict)
	id, err := anorak_service.RetireAgentHost(ctx, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: creds.ID}))
	require.NoError(t, err)

	huge := agent.RetirementPage{Retirement: id, Records: []agent.InventoryEntry{{Blocker: &agent.Blocker{Detail: strings.Repeat("x", 2*1024*1024)}}}}
	refused := MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement", huge)), http.StatusRequestEntityTooLarge)
	assert.Equal(t, "oversized", DecodeJSON(t, refused, &agent.ProtocolError{}).Code)
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement", agent.RetirementPage{Retirement: id})), http.StatusUnprocessableEntity)
	done := DecodeJSON(t, MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement", agent.RetirementPage{Retirement: id, Complete: true})), http.StatusOK), &agent.RetirementProgress{})
	assert.True(t, done.Finalized)
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{})), http.StatusUnauthorized)
}

// TestAPIAnorakRetirementStatus shows a retiring host's level admins where its retirement stands, also while agents
// are off: what it registered and resolved, what is left as its heartbeats last reported it, and what it waits for.
// Site admins see any host, and the retiring ones whose repo is gone, which no other level lists, and forget them.
func TestAPIAnorakRetirementStatus(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	const runnerAPI = agent.RunnerAPIPrefix
	repoToken := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	adminToken := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
	reg := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/repos/user2/repo1/agents/hosts/registration-tokens").AddTokenAuth(repoToken), http.StatusCreated), &api.AgentRunnerRegistrationToken{}).Token
	caps := agent.Capabilities{Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1, Extensions: []string{agent.ExtensionRetirementInventory}}
	creds := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{Token: reg, Name: "laptop", Capabilities: caps}), http.StatusCreated), &agent.RegisterResponse{})
	as := func(r *RequestWrapper) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token)
	}
	hostURL := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/hosts/%d", creds.ID)
	host := func() *api.AgentRunner {
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", hostURL).AddTokenAuth(repoToken), http.StatusOK), &api.AgentRunner{})
	}
	h := host()
	assert.Equal(t, "active", h.State)
	assert.Nil(t, h.Retirement)
	refused := MakeRequest(t, NewRequestWithJSON(t, "POST", hostURL+"/forget", api.ForgetAgentRunnerOption{RetirementID: "01a1eb52-d2a5-71c2-82d5-86848515dcf0"}).AddTokenAuth(repoToken), http.StatusConflict)
	assert.Equal(t, "not_retiring", DecodeJSON(t, refused, &api.AgentError{}).Error, "only a retiring host is forgotten")

	id, err := anorak_service.RetireAgentHost(ctx, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: creds.ID}))
	require.NoError(t, err)
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	h = host()
	assert.Equal(t, "retiring", h.State)
	require.NotNil(t, h.Retirement)
	assert.Equal(t, id, h.Retirement.ID)
	assert.WithinDuration(t, time.Now(), h.Retirement.Since, time.Minute)
	assert.Equal(t, []string{"inventory"}, h.Retirement.WaitingFor)

	ws := func(task int64) agent.InventoryEntry {
		return agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-user2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: 1}, State: "ready"}
	}
	done, left := ws(1), ws(2)
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement", agent.RetirementPage{Retirement: id, Records: []agent.InventoryEntry{done, left}})), http.StatusOK)
	blocked := left
	blocked.Blocker = &agent.Blocker{Code: agent.BlockerSpoolFull, Detail: "no room", Since: 1700000000}
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{
		ReportFormat: agent.ReportFormat3, Users: []agent.HostUser{{ID: 2, OSUser: "anorak-user2", UID: 1002}}, Inventory: []agent.InventoryEntry{done, blocked},
	})), http.StatusOK)
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/retirement/removed", agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{
		{Subject: done.Identity(), Basis: agent.BasisConfirmedAbsent, ProgramsGone: true, RelaysGone: true},
	}})), http.StatusOK)

	h = host()
	assert.Equal(t, 2, h.Retirement.Records)
	assert.Equal(t, 1, h.Retirement.Resolved)
	assert.Equal(t, []string{"inventory", "records"}, h.Retirement.WaitingFor)
	resp := MakeRequest(t, NewRequest(t, "GET", hostURL+"/retirement/records").AddTokenAuth(repoToken), http.StatusOK)
	assert.Equal(t, "1", resp.Header().Get("X-Total-Count"))
	recs := *DecodeJSON(t, resp, &[]api.AgentRunnerRetirementRecord{})
	require.Len(t, recs, 1, "only what is left")
	assert.EqualValues(t, 2, recs[0].Task)
	require.NotNil(t, recs[0].Blocker, "as its heartbeat last reported it, not as registered")
	assert.Equal(t, "spool_full", recs[0].Blocker.Code)
	assert.Empty(t, recs[0].Blocker.Detail, "the host's own words are for site admins")
	assert.NotNil(t, recs[0].ObservedAt)
	recs = *DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/admin/agents/hosts/%d/retirement/records", creds.ID)).AddTokenAuth(adminToken), http.StatusOK), &[]api.AgentRunnerRetirementRecord{})
	require.Len(t, recs, 1)
	assert.Equal(t, "no room", recs[0].Blocker.Detail)

	MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/admin/agents/hosts/%d", creds.ID)).AddTokenAuth(adminToken), http.StatusOK)
	orphaned := func() []api.AgentRunner {
		return *DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/admin/agents/hosts/orphaned").AddTokenAuth(adminToken), http.StatusOK), &[]api.AgentRunner{})
	}
	assert.Empty(t, orphaned())
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentRunner)).ID(creds.ID).Update(map[string]any{"repo_id": 99999})
	require.NoError(t, err)
	orphans := orphaned()
	require.Len(t, orphans, 1, "its repo gone")
	assert.Equal(t, creds.ID, orphans[0].ID)
	assert.NotNil(t, orphans[0].Retirement)
	MakeRequest(t, NewRequest(t, "GET", hostURL).AddTokenAuth(repoToken), http.StatusNotFound)

	// site admins forget it, also while agents are off, under the retirement it shows
	adminHost := fmt.Sprintf("/api/v1/admin/agents/hosts/%d", creds.ID)
	MakeRequest(t, NewRequest(t, "POST", adminHost+"/forget").AddTokenAuth(adminToken), http.StatusUnprocessableEntity)
	refused = MakeRequest(t, NewRequestWithJSON(t, "POST", adminHost+"/forget", api.ForgetAgentRunnerOption{RetirementID: "01a1eb52-d2a5-71c2-82d5-86848515dcf0"}).AddTokenAuth(adminToken), http.StatusConflict)
	assert.Equal(t, "retirement_conflict", DecodeJSON(t, refused, &api.AgentError{}).Error)
	MakeRequest(t, NewRequestWithJSON(t, "POST", adminHost+"/forget", api.ForgetAgentRunnerOption{RetirementID: id}).AddTokenAuth(adminToken), http.StatusNoContent)
	MakeRequest(t, NewRequest(t, "GET", adminHost).AddTokenAuth(adminToken), http.StatusNotFound)
	assert.Empty(t, orphaned())
	MakeRequest(t, as(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{})), http.StatusNotFound) // as any host but a retiring one, while agents are off
}
