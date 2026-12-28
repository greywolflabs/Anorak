// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakAgentUsageLimits: each person reads only their own plan limits, hosts whose windows match share a card
// and others don't, and a host that stops mapping the person drops out.
func TestAPIAnorakAgentUsageLimits(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	both := []agent.HostUser{{ID: 2, OSUser: "anorak-u2"}, {ID: 4, OSUser: "anorak-u4"}}
	hosts := make([]*anorak_model.AgentRunner, 3)
	for i := range hosts {
		h := &anorak_model.AgentRunner{
			Name: fmt.Sprint("host", i+1), Level: anorak_model.HostLevelInstance, UUID: uuid.Must(uuid.NewV7()).String(), TokenHash: uuid.NewString(),
			Capabilities: agent.Capabilities{Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}}},
		}
		require.NoError(t, db.Insert(ctx, h))
		require.NoError(t, anorak_model.SetAgentHostUsers(ctx, h, both, agent.ReportFormat2))
		for _, u := range both {
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: u.ID, RunnerID: h.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		}
		hosts[i] = h
	}
	resets := time.Now().Add(2 * time.Hour).Unix()
	report := func(person int64, used int, age int64) agent.LimitReport {
		return agent.LimitReport{Person: person, Engine: "claude", Windows: []agent.LimitWindow{{Name: "five_hour", UsedPercent: used, Minutes: 300, Resets: resets, Age: age}}}
	}
	beat := func(h *anorak_model.AgentRunner, users []agent.HostUser, reports ...agent.LimitReport) {
		_, err := anorak_service.RunnerHeartbeat(ctx, h, &agent.HeartbeatRequest{Users: users, Limits: reports})
		require.NoError(t, err)
	}
	beat(hosts[0], both, report(2, 40, 60), report(4, 90, 0))
	beat(hosts[1], both, report(2, 41, 0))
	beat(hosts[2], both, report(2, 70, 120))

	get := func(user string) *api.AgentUsageLimits {
		token := getUserToken(t, user, auth_model.AccessTokenScopeReadUser)
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/usage/limits").AddTokenAuth(token), http.StatusOK), &api.AgentUsageLimits{})
	}
	hostNames := func(c *api.AgentLimitCard) (names []string) {
		for _, h := range c.Hosts {
			names = append(names, h.Name)
		}
		return names
	}
	mine := get("user2")
	require.Len(t, mine.Engines, 2)
	assert.Equal(t, []string{"host1", "host2"}, hostNames(mine.Engines[0]), "within 2 points and the same reset")
	assert.Equal(t, 41, *mine.Engines[0].Windows[0].UsedPercent, "the latest check")
	assert.Equal(t, []string{"host3"}, hostNames(mine.Engines[1]))
	require.NotNil(t, mine.Checked)
	assert.WithinDuration(t, time.Now().Add(-2*time.Minute), *mine.Checked, 5*time.Second, "the oldest check shown: host1's older one is not")

	session := loginUser(t, "user2")
	web := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/agents/usage/limits"), http.StatusOK), &api.AgentUsageLimits{})
	require.Len(t, web.Engines, 2, "the page's usage button reads the same")
	assert.Equal(t, hostNames(mine.Engines[0]), hostNames(web.Engines[0]))
	assert.Equal(t, 41, *web.Engines[0].Windows[0].UsedPercent)
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/usage/limits"), http.StatusSeeOther)
	session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/usage"), http.StatusOK) // the All usage page, which reads the same
	MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/usage"), http.StatusSeeOther)

	theirs := get("user4")
	require.Len(t, theirs.Engines, 1, "only their own")
	assert.Equal(t, []string{"host1"}, hostNames(theirs.Engines[0]))
	assert.Equal(t, 90, *theirs.Engines[0].Windows[0].UsedPercent)

	beat(hosts[2], both[1:])
	mine = get("user2")
	require.Len(t, mine.Engines, 1, "host3 no longer maps them")
	assert.Equal(t, []string{"host1", "host2"}, hostNames(mine.Engines[0]))
	assert.Empty(t, get("user5").Engines)

	// a window a report wrote as the sign-out went through isn't shown
	_, err := db.GetEngine(ctx).Where("owner_id = 2 AND runner_id = ?", hosts[1].ID).Cols("status").Update(&anorak_model.AgentConnection{Status: anorak_model.ConnectionDisconnected})
	require.NoError(t, err)
	mine = get("user2")
	require.Len(t, mine.Engines, 1)
	assert.Equal(t, []string{"host1"}, hostNames(mine.Engines[0]))

	_, err = anorak_service.RunnerHeartbeat(ctx, hosts[1], &agent.HeartbeatRequest{Users: both, Connections: []agent.ConnectionReport{
		{Person: 2, Engine: "claude", Connected: true, Login: agent.LoginSubscription},
	}})
	require.NoError(t, err)
	mine = get("user2")
	require.Len(t, mine.Engines, 1)
	assert.Equal(t, []string{"host1"}, hostNames(mine.Engines[0]), "nor once they sign in again")
}

// TestAPIAnorakAgentUsageTokens: each person reads only their own token totals, by day in the time zone they name, and a
// range or time zone the API doesn't know is refused.
func TestAPIAnorakAgentUsageTokens(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentTokenUsage)))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTokenUsage{
		TurnID: uuid.NewString(), UserID: 2, EndedUnix: time.Now().Unix(), RepoID: 1, TaskID: 999_999_999, Engine: "claude", Model: "claude-opus", InputTokens: 10, OutputTokens: 2, CacheReadTokens: 30,
	}))
	get := func(user, query string, status int) *api.AgentUsageTokens {
		token := getUserToken(t, user, auth_model.AccessTokenScopeReadUser)
		resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/agents/usage/tokens"+query).AddTokenAuth(token), status)
		if status != http.StatusOK {
			return nil
		}
		return DecodeJSON(t, resp, &api.AgentUsageTokens{})
	}
	mine := get("user2", "?range=today&tz=Pacific/Kiritimati", http.StatusOK)
	assert.Equal(t, "today", mine.Range)
	assert.Equal(t, "Pacific/Kiritimati", mine.TimeZone)
	assert.Equal(t, int64(42), mine.Total.Tokens)
	require.Len(t, mine.Models, 1)
	assert.Equal(t, 71, mine.Models[0].CachedPercent)
	require.Len(t, mine.Tasks, 1)
	assert.Nil(t, mine.Tasks[0].Task, "its task is gone")

	week := get("user2", "", http.StatusOK)
	assert.Equal(t, "7d", week.Range)
	assert.Equal(t, "UTC", week.TimeZone)
	assert.Len(t, week.Days, 7)

	assert.Zero(t, get("user4", "?range=30d", http.StatusOK).Total.Tokens, "only their own")
	get("user2", "?range=1y", http.StatusUnprocessableEntity)
	get("user2", "?tz=Mars/Olympus", http.StatusUnprocessableEntity)

	session := loginUser(t, "user2")
	web := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/agents/usage/tokens?range=today&tz=Pacific/Kiritimati"), http.StatusOK), &api.AgentUsageTokens{})
	assert.Equal(t, mine, web, "the page's usage popup reads the same")
	session.MakeRequest(t, NewRequest(t, "GET", "/user/agents/usage/tokens?tz=Local"), http.StatusUnprocessableEntity)
}
