// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentConnections lists the hosts whose report maps the doer, with their sign-ins there: never a retiring host, a
// host mapping only others, the built-in host for anyone but the owner, which comes first, or a repo's host that no repo
// whose agents they may run uses, since any repo admin can register a host claiming to map anyone.
func TestAgentConnections(t *testing.T) {
	f := newAgentsFixture(t)
	laptop := fixtureRunner(t, f) // maps user 2, who has Claude connected on it
	laptop.Name = "laptop"
	laptop.Capabilities.Engines = append(laptop.Capabilities.Engines, agent.EngineInfo{Name: "codex", Version: "0.167.2", Logins: []agent.Login{agent.LoginSubscription}})
	laptop.Capabilities.Extensions = []string{agent.ExtensionEngineLogin}
	_, err := db.GetEngine(f.ctx).ID(laptop.ID).Cols("name", "capabilities").Update(laptop)
	require.NoError(t, err)
	host := func(name string, state anorak_model.HostState, builtin bool, users ...int64) *anorak_model.AgentRunner {
		h := &anorak_model.AgentRunner{
			Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Name: name, State: state, Builtin: builtin,
			Capabilities: agent.Capabilities{Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}}},
		}
		if name == "repo-box" {
			h.Level, h.RepoID = anorak_model.HostLevelRepo, f.repo.ID
		}
		require.NoError(t, db.Insert(f.ctx, h))
		require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, h, hostUsers(users...), agent.ReportFormat2))
		return h
	}
	host("built-in", anorak_model.HostActive, true, 2)
	host("going", anorak_model.HostRetiring, false, 2)
	host("theirs", anorak_model.HostActive, false, 4)
	repoBox := host("repo-box", anorak_model.HostActive, false, 2, 4)

	names := func(userID int64) (names []string) {
		list, err := AgentConnections(f.ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID}))
		require.NoError(t, err)
		for _, h := range list {
			names = append(names, h.Name)
		}
		return names
	}
	assert.Equal(t, []string{"laptop"}, names(2), "the built-in host maps the owner only, and there is none")
	assert.Equal(t, []string{"theirs"}, names(4))
	assert.Empty(t, names(5))

	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 2, anorak_model.AgentPolicyWriters))
	assert.Equal(t, []string{"built-in", "laptop"}, names(2))
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, repoBox.ID))
	assert.Equal(t, []string{"built-in", "laptop", "repo-box"}, names(2), "their repo runs its agents on it")
	assert.Equal(t, []string{"theirs"}, names(4), "a repo whose agents they can't run")
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, laptop.ID))
	before, err := AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.Nil(t, before[1].Engines[1].Connection, "never signed in")
	_, err = anorak_model.SetAgentConnection(f.ctx, 2, laptop.ID, agent.ConnectionReport{Engine: "codex", Login: agent.LoginSubscription})
	require.NoError(t, err)

	list, err := AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	got := list[1]
	assert.True(t, got.Online)
	assert.True(t, got.SignIn)
	assert.False(t, list[0].SignIn, "a host that doesn't say it opens sign-in terminals")
	require.Len(t, got.Engines, 2)
	assert.Equal(t, "claude", got.Engines[0].Name)
	require.NotNil(t, got.Engines[0].Connection)
	assert.True(t, got.Engines[0].Connection.Connected)
	assert.Equal(t, agent.LoginSubscription, got.Engines[0].Connection.Login)
	require.NotNil(t, got.Engines[1].Connection, "signed out")
	assert.False(t, got.Engines[1].Connection.Connected)
	assert.NotZero(t, got.Engines[1].Connection.Checked)
	assert.Equal(t, []string{"claude"}, RunnableEngines(list))

	_, err = anorak_model.SetAgentConnection(f.ctx, 2, laptop.ID, agent.ConnectionReport{Engine: "codex", Result: agent.SignInUnusable, Note: "not eligible"})
	require.NoError(t, err)
	list, err = AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.Equal(t, ConnectionState{Login: agent.LoginSubscription, Checked: list[1].Engines[1].Connection.Checked, Unusable: true, Note: "not eligible"}, *list[1].Engines[1].Connection)
	assert.Equal(t, []string{"claude"}, RunnableEngines(list), "an unusable sign-in runs nothing")

	_, err = anorak_model.SetAgentConnection(f.ctx, 2, laptop.ID, agent.ConnectionReport{Engine: "codex", Connected: true, Login: agent.LoginAPIKey})
	require.NoError(t, err)
	list, err = AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.True(t, list[1].Engines[1].Connection.Connected)
	assert.False(t, list[1].Engines[1].Connection.Runnable, "the host runs codex on subscriptions only")
	assert.Equal(t, []string{"claude"}, RunnableEngines(list))

	laptop.Capabilities.Engines[0].Problem = agent.EngineMissing
	_, err = db.GetEngine(f.ctx).ID(laptop.ID).Cols("capabilities").Update(laptop)
	require.NoError(t, err)
	list, err = AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.Equal(t, agent.EngineMissing, list[1].Engines[0].Problem)
	assert.True(t, list[1].Engines[0].Connection.Connected, "the sign-in stays as the host last found it")
	assert.False(t, list[1].Engines[0].Connection.Runnable, "but its program can't start there")
	assert.Empty(t, RunnableEngines(list))
}

// TestModelServers: a person's own model servers beside their sign-in on one host, checked from the host through its
// polls, saved only from a check of the same address and key, and fenced against results that come after a change.
func TestModelServers(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	host.Capabilities.Engines = []agent.EngineInfo{
		{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}, {Name: "codex", Logins: []agent.Login{agent.LoginSubscription}}, {Name: "opencode", Logins: []agent.Login{agent.LoginAPIKey}},
	}
	host.Capabilities.Extensions = []string{agent.ExtensionModelServers}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)

	claim := func(want int) []agent.ModelServerCheck {
		lease, err := PollAgentHost(f.ctx, host, &agent.PollRequest{ModelCheckRoom: 4})
		if want == 0 {
			require.ErrorIs(t, err, ErrNoAgentWork)
			return nil
		}
		require.NoError(t, err)
		require.Len(t, lease.ModelServerChecks, want)
		assert.Empty(t, lease.Attempt, "the checks alone")
		return lease.ModelServerChecks
	}
	answers := &agent.ModelServerCheckResult{
		Answered: true, Millis: 200, Models: []agent.ModelInfo{{ID: "qwen3-coder:30b"}, {ID: "bad id"}},
		Kinds: map[agent.ModelServerKind]string{agent.KindAnthropic: agent.KindWorks, agent.KindResponses: agent.KindWorks, agent.KindChat: agent.KindMissing},
	}
	add := func(name, url, key string) *anorak_model.ModelServer {
		form := &ModelServerForm{Host: host.ID, Name: name, URL: url, Key: key, Engines: []string{"claude", "codex", "opencode", "gemini"}}
		id, err := CheckModelServerForm(f.ctx, f.user, form)
		require.NoError(t, err)
		job := claim(1)[0]
		assert.Equal(t, agent.ModelServerCheck{ID: id, ClaimGen: 1, Person: 2, URL: url, Key: key, Full: true, ExpiresAt: job.ExpiresAt}, job)
		assertAgentErr(t, ApplyModelServerCheck(f.ctx, host, id, &agent.ModelServerCheckResult{ClaimGen: 0}), "fenced")
		res := *answers
		res.ClaimGen = 1
		require.NoError(t, ApplyModelServerCheck(f.ctx, host, id, &res))
		form.Check = id
		s, err := SaveModelServer(f.ctx, f.user, form)
		require.NoError(t, err)
		return s
	}

	id, err := CheckModelServerForm(f.ctx, f.user, &ModelServerForm{Host: host.ID, URL: "http://192.168.1.20:11434/v1/", Key: "sk-1"})
	require.NoError(t, err)
	job := claim(1)[0]
	require.NoError(t, ApplyModelServerCheck(f.ctx, host, id, &agent.ModelServerCheckResult{ClaimGen: job.ClaimGen, Busy: true}))
	job = claim(1)[0]
	assert.Equal(t, int64(2), job.ClaimGen, "a busy host gives it back")
	res := *answers
	res.ClaimGen = 2
	require.NoError(t, ApplyModelServerCheck(f.ctx, host, id, &res))
	view, err := ModelServerFormCheck(f.ctx, f.user, id)
	require.NoError(t, err)
	assert.Equal(t, []agent.ModelServerKind{agent.KindAnthropic, agent.KindResponses}, view.Kinds)
	assert.Equal(t, []agent.ModelInfo{{ID: "qwen3-coder:30b"}}, view.Result.Models)
	form := &ModelServerForm{Host: host.ID, Name: "home-ollama", URL: "http://192.168.1.20:11434", Key: "sk-2", Engines: []string{"claude", "codex", "opencode"}, Check: id}
	_, err = SaveModelServer(f.ctx, f.user, form)
	assertAgentErr(t, err, "changed")
	form.Key, form.URL = "sk-1", "http://192.168.1.21:11434"
	_, err = SaveModelServer(f.ctx, f.user, form)
	assertAgentErr(t, err, "changed")
	form.URL = "http://192.168.1.20:11434"
	ollama, err := SaveModelServer(f.ctx, f.user, form)
	require.NoError(t, err)
	gpu := add("", "http://10.1.2.9:8000", "")
	assert.Equal(t, "10.1.2.9", gpu.Name, "named after its host")
	assert.Equal(t, []string{"claude", "codex", "opencode"}, gpu.Engines, "engines that run on none are left out")

	signIns := func() (n int64) {
		n, err := db.GetEngine(f.ctx).Where(builder.Eq{"owner_id": 2, "runner_id": host.ID}).Count(new(anorak_model.AgentConnection))
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, int64(7), signIns(), "the sign-in and three rows for each server")
	_, err = anorak_model.SetAgentConnection(f.ctx, 2, host.ID, agent.ConnectionReport{Engine: "codex", Connected: true, Login: agent.LoginSubscription})
	require.NoError(t, err)
	assert.Equal(t, int64(8), signIns(), "a host's report touches only sign-in rows")
	logins, err := eligibleLogins(f.ctx, f.repo, 2, "claude")
	require.NoError(t, err)
	assert.Equal(t, []agent.Login{agent.LoginSubscription}, logins, "a sign-in turn takes the sign-in row")

	list, err := AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, list, 1)
	got := list[0]
	assert.Equal(t, []ServerEngine{{"claude", agent.KindAnthropic}, {"codex", agent.KindResponses}, {"opencode", agent.KindChat}}, got.ServerEngines)
	require.Len(t, got.ModelServers, 2)
	assert.Equal(t, "10.1.2.9", got.ModelServers[0].Name)
	assert.Equal(t, ModelServerRow{
		ID: ollama.ID, Name: "home-ollama", Source: "own", On: true, URL: "http://192.168.1.20:11434", Status: anorak_model.ModelServerAnswers, Checked: ollama.CheckedUnix,
		Answered: ollama.AnsweredUnix, ModelCount: 1, Engines: []string{"claude", "codex", "opencode"}, Kinds: []agent.ModelServerKind{agent.KindAnthropic, agent.KindResponses},
		Usable: []string{"claude", "codex"}, KeySet: true,
	}, got.ModelServers[1])
	assert.True(t, got.Engines[0].Connection.Connected)
	assert.Equal(t, []string{"10.1.2.9", "home-ollama"}, got.Engines[0].Servers)
	assert.Empty(t, got.Engines[2].Servers, "no server speaks OpenCode's kind")
	b, err := json.Marshal(list)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "sk-1")
	assert.NotContains(t, string(b), ollama.KeyEnc)

	// a list check queued before an edit, or before a delete, lands on its check only
	require.NoError(t, queueServerCheck(f.ctx, ollama))
	require.NoError(t, queueServerCheck(f.ctx, ollama), "one at a time")
	require.NoError(t, queueServerCheck(f.ctx, gpu))
	jobs := claim(2)
	assert.False(t, jobs[0].Full)
	_, err = SaveModelServer(f.ctx, f.user, &ModelServerForm{Host: host.ID, ID: ollama.ID, Name: "home-ollama", URL: ollama.URL, Engines: []string{"claude"}})
	require.NoError(t, err, "a new name or ticks need no check")
	require.NoError(t, DeleteOwnModelServer(f.ctx, f.user, gpu.ID))
	for _, j := range jobs {
		require.NoError(t, ApplyModelServerCheck(f.ctx, host, j.ID, &agent.ModelServerCheckResult{ClaimGen: j.ClaimGen, Problem: agent.ProblemNoAnswer}))
	}
	after := unittest.AssertExistsAndLoadBean(t, &anorak_model.ModelServer{ID: ollama.ID})
	assert.Equal(t, anorak_model.ModelServerAnswers, after.Status)
	assert.Equal(t, ollama.Revision+1, after.Revision)
	assert.Equal(t, int64(5), signIns(), "the deleted server's rows go, the other's and the sign-ins stay")
	conn := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentConnection{ModelServerID: ollama.ID, Engine: "codex"})
	assert.Equal(t, anorak_model.ConnectionDisconnected, conn.Status, "unticked")
	assert.Equal(t, agent.LoginModelServer, conn.Login)

	// a check whose claim lapsed lets a newer one run; its late result lands on its check only
	require.NoError(t, queueServerCheck(f.ctx, after))
	old := claim(1)[0]
	_, err = db.GetEngine(f.ctx).ID(old.ID).Cols("expires_unix").Update(&anorak_model.ModelServerCheck{ExpiresUnix: 1})
	require.NoError(t, err)
	require.NoError(t, queueServerCheck(f.ctx, after))
	newer := claim(1)[0]
	require.Greater(t, newer.ID, old.ID)
	require.NoError(t, ApplyModelServerCheck(f.ctx, host, newer.ID, &agent.ModelServerCheckResult{ClaimGen: newer.ClaimGen, Answered: true, Models: []agent.ModelInfo{{ID: "devstral:24b"}}}))
	require.NoError(t, ApplyModelServerCheck(f.ctx, host, old.ID, &agent.ModelServerCheckResult{ClaimGen: old.ClaimGen, Problem: agent.ProblemNoAnswer}))
	latest := unittest.AssertExistsAndLoadBean(t, &anorak_model.ModelServer{ID: ollama.ID})
	assert.Equal(t, anorak_model.ModelServerAnswers, latest.Status)
	assert.Equal(t, []agent.ModelInfo{{ID: "devstral:24b"}}, latest.Models)
	assert.Equal(t, newer.ID, latest.AppliedCheckID)
	oldRow := unittest.AssertExistsAndLoadBean(t, &anorak_model.ModelServerCheck{ID: old.ID})
	assert.Equal(t, anorak_model.ModelCheckDone, oldRow.State)
	assert.Equal(t, agent.ProblemNoAnswer, oldRow.Result.Problem)
}

// TestAdminModelServer: the host admin's one model server for everyone on the host, checked as the host's own account,
// with connection rows for each of its people who left it on, and offered and resolved only for them.
func TestAdminModelServer(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	host.Capabilities.Engines = []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}, {Name: "codex", Logins: []agent.Login{agent.LoginSubscription}}}
	host.Capabilities.Extensions = []string{agent.ExtensionModelServers}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, host, hostUsers(2, 4), agent.ReportFormat2))
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})

	checked := func(f2 *ModelServerForm) *ModelServerForm {
		id, err := CheckAdminModelServerForm(f.ctx, f.user, host, f2)
		require.NoError(t, err)
		lease, err := PollAgentHost(f.ctx, host, &agent.PollRequest{ModelCheckRoom: 4})
		require.NoError(t, err)
		require.Len(t, lease.ModelServerChecks, 1)
		job := lease.ModelServerChecks[0]
		assert.Equal(t, int64(0), job.Person, "checked as the host's own account")
		require.NoError(t, ApplyModelServerCheck(f.ctx, host, id, &agent.ModelServerCheckResult{
			ClaimGen: job.ClaimGen, Answered: true, Models: []agent.ModelInfo{{ID: "qwen3-coder:480b"}},
			Kinds: map[agent.ModelServerKind]string{agent.KindAnthropic: agent.KindWorks, agent.KindResponses: agent.KindWorks},
		}))
		f2.Check = id
		return f2
	}
	s, err := SaveAdminModelServer(f.ctx, f.user, host, checked(&ModelServerForm{Name: "GPU", URL: "http://10.1.2.9:8000", Key: "shared-key", Engines: []string{"claude", "codex"}}))
	require.NoError(t, err)
	assert.Equal(t, int64(0), s.OwnerID)
	_, err = SaveAdminModelServer(f.ctx, f.user, host, checked(&ModelServerForm{URL: "http://10.1.2.10:8000"}))
	assertAgentErr(t, err, "one")

	rows := func() map[int64]int {
		var conns []*anorak_model.AgentConnection
		require.NoError(t, db.GetEngine(f.ctx).Where(builder.Eq{"model_server_id": s.ID, "status": anorak_model.ConnectionConnected}).Find(&conns))
		n := map[int64]int{}
		for _, c := range conns {
			n[c.OwnerID]++
		}
		return n
	}
	assert.Equal(t, map[int64]int{2: 2, 4: 2}, rows(), "each of the host's people, for each engine")
	card, ok, err := AdminModelServerCard(f.ctx, host)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, card.ModelServers, 1)
	assert.Equal(t, 2, card.ModelServers[0].UsedBy)
	assert.Equal(t, 2, card.ModelServers[0].People)
	assert.True(t, card.ModelServers[0].KeySet)
	b, err := json.Marshal(card)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "shared-key")

	// the person's own server of the same name stays apart from the admin's
	own := &anorak_model.ModelServer{
		RunnerID: host.ID, OwnerID: 2, Name: "gpu", LowerName: "gpu", URL: "http://192.168.1.20:11434", Engines: []string{"claude"},
		Kinds: []agent.ModelServerKind{agent.KindAnthropic}, Status: anorak_model.ModelServerAnswers,
	}
	require.NoError(t, db.Insert(f.ctx, own))
	resolve := func(userID int64, source string) int64 {
		got, err := resolveServer(f.ctx, host, userID, agent.AIModel{Engine: "claude", Model: "m", Server: "GPU", ServerSource: source})
		require.NoError(t, err)
		if got == nil {
			return 0
		}
		return got.ID
	}
	assert.Equal(t, own.ID, resolve(2, agent.ServerOwn))
	assert.Equal(t, s.ID, resolve(2, agent.ServerAdmin))

	// turning it off takes its rows, its models and its key out of that person's turns only
	require.NoError(t, SetAdminModelServerOn(f.ctx, user4, s.ID, false))
	assert.Equal(t, map[int64]int{2: 2}, rows())
	assert.Equal(t, int64(0), resolve(4, agent.ServerAdmin))
	assert.Equal(t, s.ID, resolve(2, agent.ServerAdmin))
	card, _, err = AdminModelServerCard(f.ctx, host)
	require.NoError(t, err)
	assert.Equal(t, 1, card.ModelServers[0].UsedBy)
	list, err := AgentConnections(f.ctx, user4)
	require.NoError(t, err)
	require.Len(t, list[0].ModelServers, 1)
	assert.Equal(t, agent.ServerAdmin, list[0].ModelServers[0].Source)
	assert.False(t, list[0].ModelServers[0].On)
	assert.Empty(t, list[0].Engines[0].Servers)
	list, err = AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, list[0].ModelServers, 2)
	assert.Equal(t, []string{"own", "admin"}, []string{list[0].ModelServers[0].Source, list[0].ModelServers[1].Source}, "theirs first")
	assert.Equal(t, []string{"gpu", "GPU"}, list[0].Engines[0].Servers)

	// the host's people and engines as its heartbeats report them
	require.NoError(t, SetAdminModelServerOn(f.ctx, user4, s.ID, true))
	caps := runnerCapabilities("claude", "codex")
	caps.Extensions = []string{agent.ExtensionModelServers}
	beat := func(caps agent.Capabilities, people ...int64) {
		_, err := RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &caps, Users: hostUsers(people...)})
		require.NoError(t, err)
	}
	beat(caps, 2, 4)
	assert.Equal(t, map[int64]int{2: 2, 4: 2}, rows())
	beat(caps, 2, 4, 5)
	assert.Equal(t, map[int64]int{2: 2, 4: 2, 5: 2}, rows(), "a person the host maps now")
	hostUserIDs := func() []int64 {
		var ids []int64
		require.NoError(t, db.GetEngine(f.ctx).Table(new(anorak_model.AgentHostUser)).Where("host_id = ?", host.ID).OrderBy("id").Cols("id").Find(&ids))
		return ids
	}
	ids := hostUserIDs()
	beat(caps, 5, 2, 4)
	assert.Equal(t, ids, hostUserIDs(), "an unchanged report rewrites no rows")
	changed, err := anorak_model.ReplaceAgentHostUsers(f.ctx, host, []agent.HostUser{{ID: 2, OSUser: "anorak-two"}, {ID: 4, OSUser: "anorak-u4"}, {ID: 5, OSUser: "anorak-u5"}}, agent.ReportFormat2)
	require.NoError(t, err)
	assert.False(t, changed, "the same people")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostUser{HostID: host.ID, UserID: 2, OSUser: "anorak-two"})
	beat(caps, 2)
	assert.Equal(t, map[int64]int{2: 2}, rows(), "people it no longer maps")
	assertAgentErr(t, SetAdminModelServerOn(f.ctx, user4, s.ID, false), "not_found")
	beat(runnerCapabilities("claude"), 2)
	assert.Empty(t, rows(), "an engine gone, and the extension with it")
	caps.Engines = caps.Engines[:1]
	beat(caps, 2)
	assert.Equal(t, map[int64]int{2: 1}, rows(), "the engine it still runs")

	person := *host
	person.Level = anorak_model.HostLevelPerson
	_, err = CheckAdminModelServerForm(f.ctx, f.user, &person, &ModelServerForm{URL: "http://10.1.2.9:8000"})
	assertAgentErr(t, err, "host")
	_, ok, err = AdminModelServerCard(f.ctx, &person)
	require.NoError(t, err)
	assert.False(t, ok, "no card on a person's own host")

	require.NoError(t, SetAdminModelServerOn(f.ctx, f.user, s.ID, false))
	require.NoError(t, DeleteAdminModelServer(f.ctx, host))
	assert.Empty(t, rows())
	unittest.AssertNotExistsBean(t, &anorak_model.ModelServerOff{ServerID: s.ID})
}
