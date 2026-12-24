// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/storage"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	user_service "gitea.dev/services/user"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func TestAPIAnorakAgentHosts(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	const runnerAPI = agent.RunnerAPIPrefix
	admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
	orgOwner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteOrganization)
	repoAdmin := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	outsider := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteAdmin, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
	caps := agent.Capabilities{
		Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1,
		Engines:    []agent.EngineInfo{{Name: "claude", Version: "2.1.0", Logins: []agent.Login{agent.LoginSubscription}}},
		Extensions: []string{agent.ExtensionKeepSessions},
	}
	const instanceHosts, orgHosts, repoHosts = "/api/v1/admin/agents/hosts", "/api/v1/orgs/org3/agents/hosts", "/api/v1/repos/user2/repo1/agents/hosts"

	t.Run("Off", func(t *testing.T) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{}), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "POST", runnerAPI+"/heartbeat"), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", instanceHosts).AddTokenAuth(admin), http.StatusOK) // retiring hosts still finish
		MakeRequest(t, NewRequest(t, "POST", repoHosts+"/registration-tokens").AddTokenAuth(repoAdmin), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", repoHosts+"/registration-tokens").AddTokenAuth(repoAdmin), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", instanceHosts+"/1/keep-sessions", api.SetAgentRunnerKeepSessionsOption{On: new(false)}).AddTokenAuth(admin), http.StatusNotFound)
	})

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	newToken := func(hosts, token string) string {
		MakeRequest(t, NewRequest(t, "POST", hosts+"/registration-tokens").AddTokenAuth(outsider), http.StatusForbidden)
		resp := MakeRequest(t, NewRequest(t, "POST", hosts+"/registration-tokens").AddTokenAuth(token), http.StatusCreated)
		reg := DecodeJSON(t, resp, &api.AgentRunnerRegistrationToken{}).Token
		require.NotEmpty(t, reg)
		return reg
	}
	register := func(token string) *agent.RegisterResponse {
		req := NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{Token: token, Name: "host", Version: "0.1.0", Capabilities: caps})
		return DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &agent.RegisterResponse{})
	}
	asHost := func(r *RequestWrapper, creds *agent.RegisterResponse) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token)
	}

	// each level registers its own host; a token is shown once and registers once
	regToken := newToken(instanceHosts, admin)
	pending := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", instanceHosts+"/registration-tokens").AddTokenAuth(admin), http.StatusOK), &[]api.AgentRunnerRegistrationToken{})
	require.Len(t, *pending, 1)
	assert.Empty(t, (*pending)[0].Token, "a token is shown only when it is created")
	checkLogs := checkLogsHoldNone(t, []string{regToken})
	instance := register(regToken)
	refused := MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/register", agent.RegisterRequest{Token: regToken, Name: "again", Capabilities: caps}), http.StatusUnauthorized)
	assert.Equal(t, "invalid_token", DecodeJSON(t, refused, &agent.ProtocolError{}).Code)
	org := register(newToken(orgHosts, orgOwner))
	own := register(newToken(repoHosts, repoAdmin))

	cfg := DecodeJSON(t, MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{Version: "0.2.0", Users: []agent.HostUser{{ID: 2, OSUser: "anorak-user2"}}}), instance), http.StatusOK), &agent.RunnerConfig{})
	assert.Equal(t, agent.ProtocolMax, cfg.Protocol)
	wrong := *instance
	wrong.Token = "0000"
	MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), &wrong), http.StatusUnauthorized)
	MakeRequest(t, NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), http.StatusUnauthorized)
	checkLogs()
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostUser{HostID: instance.ID, UserID: 2, OSUser: "anorak-user2"})
	shared := MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{Users: []agent.HostUser{{ID: 2, OSUser: "tj"}, {ID: 4, OSUser: "tj"}}}), instance), http.StatusUnprocessableEntity)
	assert.Equal(t, "invalid", DecodeJSON(t, shared, &agent.ProtocolError{}).Code, "two people on one OS user")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostUser{HostID: instance.ID, UserID: 2}) // a refused report changes nothing

	// a format-3 inventory at its bounds is past format 2's body limit, within the heartbeat's
	inventory := make([]agent.InventoryEntry, 0, agent.MaxWorkspaces)
	for i := range agent.MaxWorkspaces {
		inventory = append(inventory, agent.InventoryEntry{
			WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-user2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: int64(i + 1), Gen: 1},
			State:           "ready", Blocker: &agent.Blocker{Code: agent.BlockerSpoolFull, Detail: strings.Repeat("x", agent.MaxBlockerDetail)},
		})
	}
	large := agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: []agent.HostUser{{ID: 2, OSUser: "anorak-user2", UID: 1002}}, Inventory: inventory}
	body, err := json.Marshal(large)
	require.NoError(t, err)
	require.Greater(t, len(body), 64*1024)
	MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", large), instance), http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostUser{HostID: instance.ID, UserID: 2, OSUID: 1002})

	for hosts, c := range map[string]struct {
		token string
		host  *agent.RegisterResponse
		level string
	}{instanceHosts: {admin, instance, "instance"}, orgHosts: {orgOwner, org, "org"}, repoHosts: {repoAdmin, own, "repo"}} {
		list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", hosts).AddTokenAuth(c.token), http.StatusOK), &[]api.AgentRunner{})
		require.Len(t, *list, 1, hosts)
		assert.Equal(t, c.host.ID, (*list)[0].ID)
		assert.Equal(t, c.level, (*list)[0].Level)
		MakeRequest(t, NewRequest(t, "GET", hosts).AddTokenAuth(outsider), http.StatusForbidden)
		assert.Equal(t, &api.AgentRunnerKeepSessions{On: new(true), Source: "switch", Switch: true}, (*list)[0].KeepSessions, "on while nobody set it")

		keep := fmt.Sprintf("%s/%d/keep-sessions", hosts, c.host.ID)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", keep, api.SetAgentRunnerKeepSessionsOption{On: new(false)}).AddTokenAuth(outsider), http.StatusForbidden)
		invalid := MakeRequest(t, NewRequestWithJSON(t, "PUT", keep, map[string]any{}).AddTokenAuth(c.token), http.StatusUnprocessableEntity)
		assert.Equal(t, "invalid", DecodeJSON(t, invalid, &api.AgentError{}).Error)
		set := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", keep, api.SetAgentRunnerKeepSessionsOption{On: new(false)}).AddTokenAuth(c.token), http.StatusOK), &api.AgentRunner{})
		assert.Equal(t, &api.AgentRunnerKeepSessions{On: new(false), Source: "switch", SwitchSet: true}, set.KeepSessions)
		one := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", hosts, c.host.ID)).AddTokenAuth(c.token), http.StatusOK), &api.AgentRunner{})
		assert.Equal(t, set.KeepSessions, one.KeepSessions)
	}
	MakeRequest(t, NewRequestWithJSON(t, "PUT", fmt.Sprintf("%s/%d/keep-sessions", orgHosts, instance.ID), api.SetAgentRunnerKeepSessionsOption{On: new(true)}).AddTokenAuth(orgOwner), http.StatusNotFound)

	// the host's own file wins over the switch; a host older than the switch reads only its file, which it doesn't report
	ownRow := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: own.ID})
	ownRow.Capabilities.KeepSessions = new(true)
	_, err = db.GetEngine(t.Context()).ID(own.ID).Cols("capabilities").Update(ownRow)
	require.NoError(t, err)
	ownHost := fmt.Sprintf("%s/%d", repoHosts, own.ID)
	file := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", ownHost).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRunner{})
	assert.Equal(t, &api.AgentRunnerKeepSessions{On: new(true), Source: "file", SwitchSet: true, File: new(true)}, file.KeepSessions)
	ownRow.Capabilities.Extensions = nil
	_, err = db.GetEngine(t.Context()).ID(own.ID).Cols("capabilities").Update(ownRow)
	require.NoError(t, err)
	older := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", ownHost).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRunner{})
	assert.Equal(t, &api.AgentRunnerKeepSessions{Source: "older_host", SwitchSet: true}, older.KeepSessions)

	// a repo picks one of the hosts it may use: the instance's or its own, not org3's
	const repoHost = "/api/v1/repos/user2/repo1/agents/host"
	got := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", repoHost).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRepoHost{})
	assert.Nil(t, got.Host)
	var usable []int64
	for _, h := range got.Usable {
		usable = append(usable, h.ID)
	}
	assert.ElementsMatch(t, []int64{instance.ID, own.ID}, usable)
	bad := MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, api.SetAgentRepoHostOption{HostID: org.ID}).AddTokenAuth(repoAdmin), http.StatusUnprocessableEntity)
	assert.Equal(t, "invalid", DecodeJSON(t, bad, &api.AgentError{}).Error)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, api.SetAgentRepoHostOption{HostID: instance.ID}).AddTokenAuth(outsider), http.StatusForbidden)
	got = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, api.SetAgentRepoHostOption{HostID: instance.ID}).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRepoHost{})
	require.NotNil(t, got.Host)
	assert.Equal(t, instance.ID, got.Host.ID)
	assert.Equal(t, api.AgentRunsInHost, got.RunsIn)

	// each person's own container, on a multi-user install only; picking a host ends it
	personalOpt := api.SetAgentRepoHostOption{RunsIn: api.AgentRunsInPersonal}
	notMulti := MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, personalOpt).AddTokenAuth(repoAdmin), http.StatusConflict)
	assert.Equal(t, "not_multi", DecodeJSON(t, notMulti, &api.AgentError{}).Error)
	require.NoError(t, anorak_model.SetAgentMode(t.Context(), anorak_model.AgentModeMulti))
	got = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, personalOpt).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRepoHost{})
	assert.Equal(t, api.AgentRunsInPersonal, got.RunsIn)
	assert.Nil(t, got.Host)

	// a person's own container takes the switch too, from site admins
	person, _, err := anorak_service.EnsurePersonHost(t.Context(), 2)
	require.NoError(t, err)
	personKeep := fmt.Sprintf("%s/%d/keep-sessions", instanceHosts, person.ID)
	set := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", personKeep, api.SetAgentRunnerKeepSessionsOption{On: new(false)}).AddTokenAuth(admin), http.StatusOK), &api.AgentRunner{})
	assert.Equal(t, &api.AgentRunnerKeepSessions{On: new(false), Source: "switch", SwitchSet: true}, set.KeepSessions)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", fmt.Sprintf("%s/%d/keep-sessions", orgHosts, person.ID), api.SetAgentRunnerKeepSessionsOption{On: new(true)}).AddTokenAuth(orgOwner), http.StatusNotFound)
	require.NoError(t, anorak_model.DeleteAgentHosts(t.Context(), builder.Eq{"id": person.ID}))
	got = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", repoHost, api.SetAgentRepoHostOption{HostID: instance.ID}).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRepoHost{})
	assert.Equal(t, api.AgentRunsInHost, got.RunsIn)
	require.NotNil(t, got.Host)
	require.NoError(t, anorak_model.SetAgentMode(t.Context(), anorak_model.AgentModeSingle))

	// a personal host from before is told it is retired
	personal := &anorak_model.AgentRunner{Level: anorak_model.HostLevelPersonal, OwnerID: 2, UUID: uuid.Must(uuid.NewV7()).String(), TokenSalt: "salt"}
	personal.TokenHash = auth_model.HashToken("personal-token", personal.TokenSalt)
	require.NoError(t, db.Insert(t.Context(), personal))
	retired := MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), &agent.RegisterResponse{UUID: personal.UUID, Token: "personal-token"}), http.StatusForbidden)
	assert.Equal(t, "retired", DecodeJSON(t, retired, &agent.ProtocolError{}).Code)

	// an admin removes a host, which retires it: the repo uses it no more, and it keeps cleaning up; another removes itself
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/%d", orgHosts, instance.ID)).AddTokenAuth(orgOwner), http.StatusNotFound)
	removed := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/%d", instanceHosts, instance.ID)).AddTokenAuth(admin), http.StatusAccepted), &api.AgentRunner{})
	assert.Equal(t, "retiring", removed.State)
	require.NotNil(t, removed.Retirement)
	again := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/%d", instanceHosts, instance.ID)).AddTokenAuth(admin), http.StatusAccepted), &api.AgentRunner{})
	assert.Equal(t, removed.Retirement.ID, again.Retirement.ID, "removing it again keeps its retirement")
	gone := MakeRequest(t, NewRequestWithJSON(t, "PUT", fmt.Sprintf("%s/%d/keep-sessions", instanceHosts, instance.ID), api.SetAgentRunnerKeepSessionsOption{On: new(true)}).AddTokenAuth(admin), http.StatusNotFound)
	assert.Equal(t, "not_found", DecodeJSON(t, gone, &api.AgentError{}).Error)
	beat := DecodeJSON(t, MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), instance), http.StatusOK), &agent.RunnerConfig{})
	assert.Equal(t, removed.Retirement.ID, beat.Retirement)
	got = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", repoHost).AddTokenAuth(repoAdmin), http.StatusOK), &api.AgentRepoHost{})
	assert.Nil(t, got.Host)
	progress := DecodeJSON(t, MakeRequest(t, asHost(NewRequest(t, "DELETE", runnerAPI+"/runner"), own), http.StatusAccepted), &agent.RetirementProgress{})
	assert.NotEmpty(t, progress.Retirement)
	assert.Equal(t, progress.Retirement, DecodeJSON(t, MakeRequest(t, asHost(NewRequestWithJSON(t, "POST", runnerAPI+"/heartbeat", agent.HeartbeatRequest{}), own), http.StatusOK), &agent.RunnerConfig{}).Retirement)
}

// TestAnorakAgentsDeletedDriver deletes a user while their task runs: the task stops, and their agent on the shared
// host goes, while the host stays.
func TestAnorakAgentsDeletedDriver(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, driver, perm_model.AccessModeWrite))
	conn := connectAnorakEngine(t, repo.ID, driver.ID)
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	require.NoError(t, err)
	created, err := anorak_service.RunAgentCommand(ctx, driver, perm, repo, 0, anorak_service.AgentCommand{
		Op: anorak_service.OpCreate, IdempotencyKey: "create", Title: "Fix it", BaseBranch: "master", Engine: "claude", Text: "plan it",
	})
	require.NoError(t, err)
	attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, created.Index, conn.RunnerID, conn.ID)
	require.NoError(t, err)

	require.NoError(t, user_service.DeleteUser(ctx, driver, false))
	_, err = anorak_service.RenewLease(ctx, repo, created.Index, conn.RunnerID, attempt, gen)
	require.Error(t, err)
	require.NoError(t, anorak_service.ReconcileAgents(ctx))
	task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
	require.NoError(t, err)
	assert.Equal(t, agent.StatusStopped, task.Status)
	unittest.AssertNotExistsBean(t, &anorak_model.AgentHostUser{HostID: conn.RunnerID, UserID: driver.ID})
	unittest.AssertNotExistsBean(t, &anorak_model.AgentConnection{OwnerID: driver.ID})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: conn.RunnerID})
}

// registerAnorakHost registers a host over the runner API, assigns it to the repository as its owner and maps the
// users, each with Claude connected on it, and answers its credentials and a wrapper that authenticates a request as it.
func registerAnorakHost(t *testing.T, repo string, users ...int64) (*agent.RegisterResponse, func(*RequestWrapper) *RequestWrapper) {
	owner, _, _ := strings.Cut(repo, "/")
	repoToken := getUserToken(t, owner, auth_model.AccessTokenScopeWriteRepository)
	regToken := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/repos/"+repo+"/agents/hosts/registration-tokens").AddTokenAuth(repoToken), http.StatusCreated), &api.AgentRunnerRegistrationToken{}).Token
	caps := agent.Capabilities{
		Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1,
		Engines: []agent.EngineInfo{{Name: "claude", Version: "2.1.0", Logins: []agent.Login{agent.LoginSubscription}}},
	}
	creds := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", agent.RunnerAPIPrefix+"/register", agent.RegisterRequest{Token: regToken, Name: "laptop", Capabilities: caps}), http.StatusCreated), &agent.RegisterResponse{})
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/"+repo+"/agents/host", api.SetAgentRepoHostOption{HostID: creds.ID}).AddTokenAuth(repoToken), http.StatusOK)
	hostUsers := make([]agent.HostUser, 0, len(users))
	for _, id := range users {
		require.NoError(t, db.Insert(t.Context(), &anorak_model.AgentConnection{OwnerID: id, RunnerID: creds.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		hostUsers = append(hostUsers, agent.HostUser{ID: id, OSUser: fmt.Sprintf("anorak-user%d", id)})
	}
	asRunner := func(r *RequestWrapper) *RequestWrapper {
		return r.SetHeader(agent.RunnerUUIDHeader, creds.UUID).SetHeader("Authorization", "Bearer "+creds.Token)
	}
	MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", agent.RunnerAPIPrefix+"/heartbeat", agent.HeartbeatRequest{Users: hostUsers})), http.StatusOK)
	return creds, asRunner
}

// TestAnorakAgentRunnerDispatch runs one planning turn through the runner API: poll, conversation, events, deltas and
// renewal, until the turn's end fences the lease.
func TestAnorakAgentRunnerDispatch(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	const runnerAPI = agent.RunnerAPIPrefix
	creds, asRunner := registerAnorakHost(t, "user2/repo1", 2)

	MakeRequest(t, asRunner(NewRequest(t, "POST", runnerAPI+"/poll")), http.StatusNoContent)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
	require.NoError(t, err)
	_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Fix it", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	require.NoError(t, err)

	lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", runnerAPI+"/poll")), http.StatusOK), &agent.Lease{})
	assert.Equal(t, int64(1), lease.Task)
	assert.NotEmpty(t, lease.GitToken)
	base := runnerAPI + "/leases/" + lease.Attempt
	page := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/conversation?gen=%d&after=0", base, lease.Gen))), http.StatusOK), &agent.ConversationPage{})
	require.NotEmpty(t, page.Events)
	assert.Equal(t, lease.Head, page.Events[len(page.Events)-1].Seq)
	// the lease reads back the saved work its credential owner may see, through the host's client
	content := []byte("a saved bundle")
	sum := sha256.Sum256(content)
	_, err = storage.AnorakSavedWork.Save("dispatch-test/1.bundle", bytes.NewReader(content), int64(len(content)))
	require.NoError(t, err)
	saved := &anorak_model.AgentSave{
		Operation: uuid.Must(uuid.NewV7()).String(), SubjectKey: "dispatch-test", OwnerID: 2, RepoID: 1, HostID: creds.ID, UserID: 2, OSUser: "anorak-user2", OSUID: 1002,
		Kind: agent.WorkspaceMirror, Gen: 1, Reason: agent.SaveRetired, State: anorak_model.SaveComplete, Size: int64(len(content)), Checksum: hex.EncodeToString(sum[:]),
		StoragePath: "dispatch-test/1.bundle", CompletedUnix: timeutil.TimeStampNow(),
		Manifest: &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror, Refs: []agent.SavedRef{{Name: "refs/heads/master", SHA: strings.Repeat("a", 40)}}},
	}
	require.NoError(t, db.Insert(ctx, saved))
	listed := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/saved?gen=%d", base, lease.Gen))), http.StatusOK), &agent.SavedWorkPage{})
	require.Len(t, listed.Saves, 1)
	assert.Equal(t, saved.ID, listed.Saves[0].ID)
	MakeRequest(t, asRunner(NewRequest(t, "GET", base+"/saved?gen=x")), http.StatusUnprocessableEntity)
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/saved/%d?gen=%d", base, saved.ID+1, lease.Gen))), http.StatusNotFound)
	srv := httptest.NewServer(testWebRoutes)
	defer srv.Close()
	var fetched bytes.Buffer
	meta, err := runner.NewClient(srv.URL, creds.UUID, creds.Token).FetchSavedWork(ctx, lease.Attempt, lease.Gen, saved.ID, &fetched)
	require.NoError(t, err)
	assert.Equal(t, content, fetched.Bytes())
	assert.Equal(t, saved.Manifest, meta.Manifest)

	// a change the driver approved at another version of the pipeline than it has now changes nothing
	trigger := &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: "ci", Events: []*anorak_model.EventConfig{{Type: "push"}, {Type: "release"}}, Version: 3, CreatedBy: 2}
	require.NoError(t, anorak_model.InsertTrigger(ctx, trigger))
	setMode := func(mode agent.Phase) { // as a build turn's, without pushing its branch
		_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where("turn_id = ?", lease.Turn).Update(map[string]any{"mode": mode})
		require.NoError(t, err)
	}
	setMode(agent.PhaseBuild)
	pipeline := fmt.Sprintf("%s/pipelines/%d", base, trigger.ID)
	read := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s?gen=%d", pipeline, lease.Gen))), http.StatusOK), &agent.Pipeline{})
	assert.EqualValues(t, 3, read.Version)
	MakeRequest(t, asRunner(NewRequest(t, "DELETE", fmt.Sprintf("%s/triggers/release?gen=%d", pipeline, lease.Gen))), http.StatusUnprocessableEntity)
	// Pipelines and Actions starts at Ask me: a change no card allowed is refused, and under Do it it needs none
	unasked := MakeRequest(t, asRunner(NewRequest(t, "DELETE", fmt.Sprintf("%s/triggers/release?gen=%d&expect=3", pipeline, lease.Gen))), http.StatusForbidden)
	assert.Equal(t, "refused", DecodeJSON(t, unasked, &agent.ProtocolError{}).Code)
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ?", repo.ID).Update(map[string]any{"permissions": `{"pipelines":"do"}`})
	require.NoError(t, err)
	conflict := MakeRequest(t, asRunner(NewRequest(t, "DELETE", fmt.Sprintf("%s/triggers/release?gen=%d&expect=2", pipeline, lease.Gen))), http.StatusConflict)
	assert.Equal(t, agent.ProtocolError{Code: "conflict", Message: "the pipeline changed since you approved: ask again"}, *DecodeJSON(t, conflict, &agent.ProtocolError{}))
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/triggers", map[string]any{"type": "schedule", "settings": map[string]any{"cron": []string{"@daily"}}}},
		{"PATCH", "/triggers/push", map[string]any{"branches": []string{"main"}}},
		{"PATCH", "", map[string]any{"cancel_older": true}},
	} {
		MakeRequest(t, asRunner(NewRequestWithJSON(t, c.method, fmt.Sprintf("%s%s?gen=%d&expect=2", pipeline, c.path, lease.Gen), c.body)), http.StatusConflict)
	}
	stored := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID})
	assert.Len(t, stored.Events, 2)
	assert.False(t, stored.CancelOlder)
	MakeRequest(t, asRunner(NewRequest(t, "GET", pipeline+"/run-preview?gen=x")), http.StatusUnprocessableEntity)
	setMode(agent.PhasePlan)

	// and its repo's Drive, as the turn's driver
	assert.True(t, lease.DocsTools)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	_, _, err = anorak_service.PutDoc(ctx, anorak_service.RepoDrive(repo), anorak_service.DocWriter{Doer: user2}, anorak_service.PutDocOptions{Path: "specs/api.md", Content: strings.NewReader("# API\n\nRetry twice."), Size: -1})
	require.NoError(t, err)
	client := runner.NewClient(srv.URL, creds.UUID, creds.Token)
	drive, err := client.DriveList(ctx, lease.Attempt, lease.Gen, false, 0, 0, false, "specs", "")
	require.NoError(t, err)
	require.Len(t, drive.Files, 1)
	assert.Equal(t, "specs/api.md", drive.Files[0].Path)
	read2, err := client.DriveText(ctx, lease.Attempt, lease.Gen, false, 0, 0, 0, "specs/api.md", "", "")
	require.NoError(t, err)
	require.Len(t, read2.Parts, 1)
	assert.Equal(t, "# API\n\nRetry twice.", read2.Parts[0].Text)
	_, _, err = anorak_service.PutDoc(ctx, anorak_service.PersonalDrive(user2), anorak_service.DocWriter{Doer: user2}, anorak_service.PutDocOptions{Path: "specs/api.md", Content: strings.NewReader("my own notes"), Size: -1})
	require.NoError(t, err)
	mine, err := client.DriveText(ctx, lease.Attempt, lease.Gen, true, 0, 0, 0, "specs/api.md", "", "")
	require.NoError(t, err)
	require.Len(t, mine.Parts, 1)
	assert.Equal(t, "my own notes", mine.Parts[0].Text, "the driver's own Drive, as scope=mine")
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/text?gen=%d&path=specs/api.md&scope=theirs", base, lease.Gen))), http.StatusUnprocessableEntity)
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/file?gen=%d&path=specs/api.md&scope=mine", base, lease.Gen))), http.StatusUnprocessableEntity)
	if _, err := client.DriveSearch(ctx, lease.Attempt, lease.Gen, false, 0, "", "retry", 0, true, false, false); err != nil { // the index may still be opening
		e, ok := errors.AsType[*runner.APIError](err)
		require.True(t, ok, err)
		assert.Equal(t, "search_not_ready", e.Code)
	}
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/search?gen=%d&q=", base, lease.Gen))), http.StatusUnprocessableEntity)
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/text?gen=%d&path=specs/none.md", base, lease.Gen))), http.StatusNotFound)
	var original bytes.Buffer
	fileMeta, err := client.FetchDriveFile(ctx, lease.Attempt, lease.Gen, 0, "Specs/API.md", &original)
	require.NoError(t, err)
	assert.Equal(t, "specs/api.md", fileMeta.Path)
	assert.Equal(t, "text/markdown", fileMeta.MediaType)
	assert.Equal(t, "# API\n\nRetry twice.", original.String())
	assert.True(t, lease.DocsFetch)

	// it publishes an artifact, which the task notes and its readers download from the Drive
	assert.True(t, lease.ArtifactsTools)
	artifact, err := client.PublishArtifact(ctx, lease.Attempt, lease.Gen, "notes/plan.md", "The plan", 7, strings.NewReader("# Plan\n"))
	require.NoError(t, err)
	assert.Equal(t, &agent.ArtifactAnswer{Path: "notes/plan.md", Title: "The plan", MediaType: "text/markdown", Size: 7, Revision: 1}, artifact)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentEvent{RepoID: 1, Kind: string(agent.KindArtifactPublished)})
	_, err = client.PublishArtifact(ctx, lease.Attempt, lease.Gen, "short.md", "", 9, strings.NewReader("short"))
	e, ok := errors.AsType[*runner.APIError](err)
	require.True(t, ok, err)
	assert.Equal(t, "invalid", e.Code)
	raw := loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/drive/-/artifacts/%d/notes/plan.md?raw", lease.Task)), http.StatusOK)
	assert.Equal(t, "# Plan\n", raw.Body.String())
	assert.True(t, strings.HasPrefix(raw.Header().Get("Content-Disposition"), "attachment"))
	for _, p := range []string{fmt.Sprintf("%d/notes/plan.md?raw", lease.Task+1), fmt.Sprintf("%d/short.md?raw", lease.Task)} {
		MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/artifacts/"+p), http.StatusNotFound)
	}
	// the docs tools read an artifact by its task
	assert.True(t, lease.DocsArtifacts)
	planText, err := client.DriveText(ctx, lease.Attempt, lease.Gen, false, lease.Task, 0, 0, "notes/plan.md", "", "")
	require.NoError(t, err)
	assert.Equal(t, lease.Task, planText.Task)
	require.Len(t, planText.Parts, 1)
	assert.Equal(t, "# Plan\n", planText.Parts[0].Text)
	var planFile bytes.Buffer
	_, err = client.FetchDriveFile(ctx, lease.Attempt, lease.Gen, lease.Task, "notes/plan.md", &planFile)
	require.NoError(t, err)
	assert.Equal(t, "# Plan\n", planFile.String())
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/text?gen=%d&path=notes/plan.md", base, lease.Gen))), http.StatusNotFound)
	MakeRequest(t, asRunner(NewRequest(t, "GET", fmt.Sprintf("%s/docs/text?gen=%d&task=x&path=notes/plan.md", base, lease.Gen))), http.StatusUnprocessableEntity)

	// its readers see it on the Artifacts view and its page, a web page in its sandbox; a code writer copies one into
	// the Drive and deletes it, which the task notes
	const webPage = "<!doctype html><p>hi</p>"
	_, err = client.PublishArtifact(ctx, lease.Attempt, lease.Gen, "page.html", "", int64(len(webPage)), strings.NewReader(webPage))
	require.NoError(t, err)
	sess := loginUser(t, "user2")
	htmlPage := func(link string) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
	}
	assert.Equal(t, 2, htmlPage("/user2/repo1/drive/-/artifacts").Find(".docs-artifact-row").Length())
	artifactLink := fmt.Sprintf("/user2/repo1/drive/-/artifacts/%d/", lease.Task)
	assert.Contains(t, htmlPage(artifactLink+"notes/plan.md").Find(".markup h1").Text(), "Plan")
	src, _ := htmlPage(artifactLink + "page.html").Find(`.docs-artifact-sandbox iframe[sandbox="allow-scripts"]`).Attr("src")
	assert.Equal(t, artifactLink+"page.html?inline", src)
	inline := sess.MakeRequest(t, NewRequest(t, "GET", src), http.StatusOK)
	assert.True(t, strings.HasPrefix(inline.Header().Get("Content-Security-Policy"), "sandbox allow-scripts;"))
	plan := unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{RepoID: 1, Kind: "artifact", LowerPath: "notes/plan.md"})
	form := map[string]string{"index": strconv.FormatInt(lease.Task, 10), "id": strconv.FormatInt(plan.ID, 10), "rev": strconv.FormatInt(plan.LatestRevisionID, 10), "folder": "plans", "name": "plan.md"}
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/artifacts/copy", form), http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{RepoID: 1, Kind: "doc", LowerPath: "plans/plan.md"})
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/artifacts/delete", form), http.StatusOK)
	unittest.AssertNotExistsBean(t, &anorak_model.Doc{ID: plan.ID})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentEvent{RepoID: 1, Kind: string(agent.KindArtifactDeleted)})

	MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/deltas", agent.DeltaBatch{Gen: lease.Gen, Deltas: []agent.RunnerDelta{{Kind: agent.KindDeltaMessage, Turn: lease.Turn, Start: true, Text: "Looking"}}})), http.StatusNoContent)
	renewed := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/renew", agent.RenewRequest{Gen: lease.Gen})), http.StatusOK), &agent.RenewResponse{})
	assert.True(t, renewed.ExpiresAt.After(lease.ExpiresAt) || renewed.ExpiresAt.Equal(lease.ExpiresAt))

	event := func(kind agent.Kind, data any) agent.RunnerEvent {
		b, _ := json.Marshal(data)
		return agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: lease.Turn, Data: b}
	}
	batch := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{event(agent.KindMessageAgent, agent.MessageAgent{Text: "Done"}), event(agent.KindTurnCompleted, agent.TurnCompleted{})}}
	acks := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), http.StatusOK), &agent.EventAcks{})
	require.Len(t, acks.Acks, 2)
	again := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), http.StatusOK), &agent.EventAcks{})
	assert.Equal(t, acks.Acks, again.Acks, "a retried batch gets the same acks")

	fenced := MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/renew", agent.RenewRequest{Gen: lease.Gen})), http.StatusConflict)
	assert.Equal(t, "fenced", DecodeJSON(t, fenced, &agent.ProtocolError{}).Code, "the turn's end is the runner's stop")
	MakeRequest(t, asRunner(NewRequest(t, "POST", runnerAPI+"/poll")), http.StatusNoContent)
}
