// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakAgentHostPages registers hosts from the admin, org and repo settings pages, and picks the repo's host.
func TestAnorakAgentHostPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	admin, owner, outsider := loginUser(t, "user1"), loginUser(t, "user2"), loginUser(t, "user4")
	const instancePage, orgPage, repoPage = "/-/admin/agents", "/org/org3/settings/agents", "/user2/repo1/settings/agents"

	t.Run("Off", func(t *testing.T) { // the hosts stay in view, as retiring ones still finish; nothing registers
		assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusOK).Body.String(), "Agents are switched off")
		page := owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String()
		assert.NotContains(t, page, "workspace-worktree", "no work controls")
		assert.NotContains(t, page, "Create registration token")
		owner.MakeRequest(t, NewRequest(t, "POST", repoPage+"/tokens"), http.StatusNotFound)
	})
	enableAnorakAgents(t, 1)

	tokenRe := regexp.MustCompile(`--token (anorak-reg-[0-9A-Za-z_-]+)`)
	register := func(session *TestSession, page string) int64 {
		body := session.MakeRequest(t, NewRequest(t, "POST", page+"/tokens"), http.StatusOK).Body.String()
		m := tokenRe.FindStringSubmatch(body)
		require.Len(t, m, 2, "the page shows the registration command")
		assert.NotContains(t, session.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), m[1], "the token is shown once")
		resp, err := anorak_service.RegisterRunner(t.Context(), &agent.RegisterRequest{Token: m[1], Name: "host-" + page, Capabilities: agent.Capabilities{
			Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1,
		}})
		require.NoError(t, err)
		return resp.ID
	}
	instance, org, own := register(admin, instancePage), register(owner, orgPage), register(owner, repoPage)

	outsider.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusForbidden)
	outsider.MakeRequest(t, NewRequest(t, "GET", orgPage), http.StatusNotFound)
	outsider.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusNotFound)
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusOK).Body.String(), "host-"+instancePage)

	t.Run("KeepSessions", func(t *testing.T) { // whoever manages the host switches it on its page
		switchOn := regexp.MustCompile(`id="agent-host-keep-sessions"[^>]* checked>`)
		for _, c := range []struct {
			session *TestSession
			page    string
			id      int64
			refused int
		}{{admin, instancePage, instance, http.StatusForbidden}, {owner, orgPage, org, http.StatusNotFound}, {owner, repoPage, own, http.StatusNotFound}} {
			hostPage := fmt.Sprintf("%s/hosts/%d", c.page, c.id)
			set := func(session *TestSession, on string, status int) {
				session.MakeRequest(t, NewRequestWithValues(t, "POST", hostPage+"/keep-sessions", map[string]string{"on": on}), status)
			}
			body := c.session.MakeRequest(t, NewRequest(t, "GET", hostPage), http.StatusOK).Body.String()
			assert.Contains(t, body, `id="agent-host-keep-sessions"`, c.page)
			assert.Regexp(t, switchOn, body, "on while nobody set it")
			set(outsider, "false", c.refused)
			assert.Empty(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: c.id}).KeepSessions)
			set(c.session, "false", http.StatusOK)
			assert.Equal(t, anorak_model.KeepSessionsOff, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: c.id}).KeepSessions)
			assert.NotRegexp(t, switchOn, c.session.MakeRequest(t, NewRequest(t, "GET", hostPage), http.StatusOK).Body.String())
			set(c.session, "true", http.StatusOK)
			assert.Equal(t, anorak_model.KeepSessionsOn, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: c.id}).KeepSessions)
		}

		// what the host says of itself: an older one reads only its file, a newer one's file line wins
		ownPage := fmt.Sprintf("%s/hosts/%d", repoPage, own)
		row := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: own})
		defer func() {
			_, err := db.GetEngine(t.Context()).ID(own).Cols("version", "capabilities").Update(row)
			require.NoError(t, err)
		}()
		older := *row
		older.Version = "1.0.0"
		_, err := db.GetEngine(t.Context()).ID(own).Cols("version").Update(&older)
		require.NoError(t, err)
		assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", ownPage), http.StatusOK).Body.String(), "keeps sessions only if its own file turns them on")
		newer := older
		newer.Capabilities.Extensions = append(slices.Clone(row.Capabilities.Extensions), agent.ExtensionKeepSessions)
		newer.Capabilities.KeepSessions = new(true)
		_, err = db.GetEngine(t.Context()).ID(own).Cols("capabilities").Update(&newer)
		require.NoError(t, err)
		body := owner.MakeRequest(t, NewRequest(t, "GET", ownPage), http.StatusOK).Body.String()
		assert.Contains(t, body, "own file turns kept sessions <strong>on</strong>, whatever this switch says")
		assert.Contains(t, body, ".anorak-runner.json")
		assert.NotContains(t, body, "keeps sessions only if its own file turns them on")
	})

	t.Run("PersonHost", func(t *testing.T) { // site admins see people's hosts; no other page lists or offers them
		require.NoError(t, anorak_model.SetAgentMode(t.Context(), anorak_model.AgentModeMulti))
		person, _, err := anorak_service.EnsurePersonHost(t.Context(), 2)
		require.NoError(t, err)
		personPage := fmt.Sprintf("%s/hosts/%d", instancePage, person.ID)
		assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", personPage), http.StatusOK).Body.String(), `id="agent-host-keep-sessions"`)
		admin.MakeRequest(t, NewRequestWithValues(t, "POST", personPage+"/keep-sessions", map[string]string{"on": "true"}), http.StatusOK)
		assert.Equal(t, anorak_model.KeepSessionsOn, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: person.ID}).KeepSessions)
		defer func() {
			require.NoError(t, anorak_model.DeleteAgentHosts(t.Context(), builder.Eq{"id": person.ID}))
			require.NoError(t, anorak_model.SetAgentMode(t.Context(), anorak_model.AgentModeSingle))
		}()
		assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusOK).Body.String(), fmt.Sprintf("/-/admin/agents/hosts/%d", person.ID))
		for _, page := range []string{orgPage, repoPage} {
			assert.NotRegexp(t, fmt.Sprintf(`hosts/%d"|data-value="%d"`, person.ID, person.ID), owner.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), page)
		}

		// a repo admin picks each person's own container instead of a host
		assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), `data-value="personal"`)
		owner.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/host", map[string]string{"host_id": "personal"}), http.StatusOK)
		assert.Equal(t, anorak_model.RunsInPersonal, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRepoSetting{RepoID: 1}).RunsIn)
		page := owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String()
		assert.Contains(t, page, `name="host_id" value="personal"`)
		assert.NotContains(t, page, "Agents aren't set up")
		_, err = db.GetEngine(t.Context()).Where("repo_id = 1").Delete(new(anorak_model.AgentRepoSetting))
		require.NoError(t, err)

		// only site admins remove one, on their page or through the API, which retires it
		owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/hosts/%d/delete", orgPage, person.ID)), http.StatusOK)
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: person.ID}).Active())
		admin.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/hosts/%d/delete", instancePage, person.ID)), http.StatusOK)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: person.ID}).Active())
		other, _, err := anorak_service.EnsurePersonHost(t.Context(), 4)
		require.NoError(t, err)
		defer func() { require.NoError(t, anorak_model.DeleteAgentHosts(t.Context(), builder.Eq{"id": other.ID})) }()
		token := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/admin/agents/hosts/%d", other.ID)).AddTokenAuth(token), http.StatusAccepted)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: other.ID}).Active())
	})

	// the picker offers the instance's host and the repo's own, not org3's, and refuses org3's
	page := owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String()
	assert.Contains(t, page, "Agents aren't set up")
	assert.NotContains(t, page, `data-value="personal"`, "a single-user install has no people's containers")
	for id, offered := range map[int64]bool{instance: true, own: true, org: false} {
		assert.Equal(t, offered, regexp.MustCompile(fmt.Sprintf(`data-value="%d"`, id)).MatchString(page), "host %d", id)
	}
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/host", map[string]string{"host_id": strconv.FormatInt(org, 10)}), http.StatusOK)
	setting, err := anorak_model.GetAgentRepoSetting(t.Context(), 1)
	require.NoError(t, err)
	assert.Zero(t, setting.HostID)
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/host", map[string]string{"host_id": strconv.FormatInt(instance, 10)}), http.StatusOK)
	page = owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String()
	assert.Regexp(t, fmt.Sprintf(`name="host_id" value="%d"`, instance), page)
	assert.NotContains(t, page, "is offline", "registration was its first report")
	_, err = db.GetEngine(t.Context()).ID(instance).Cols("users_unix").Update(&anorak_model.AgentRunner{})
	require.NoError(t, err)
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), "is offline", "a host that stopped reporting")
	_, err = db.GetEngine(t.Context()).ID(own).Cols("blocked_workspaces").Update(&anorak_model.AgentRunner{BlockedWorkspaces: 2})
	require.NoError(t, err)
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), "2 folders need its admin")
	ownPage := fmt.Sprintf("%s/hosts/%d", repoPage, own)
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", ownPage), http.StatusOK).Body.String(), "version doesn", "an older host only counts them")
	blockers := &agent.BlockerReport{Total: 2, Entries: []agent.InventoryEntry{{
		WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 3},
		State:           "refused", Blocker: &agent.Blocker{Code: agent.BlockerAccountCollision, Detail: "/srv/sandboxes/hidden-path"},
	}}}
	_, err = db.GetEngine(t.Context()).ID(own).Cols("blockers", "blockers_unix").Update(&anorak_model.AgentRunner{Blockers: blockers, BlockersUnix: timeutil.TimeStampNow()})
	require.NoError(t, err)
	body := owner.MakeRequest(t, NewRequest(t, "GET", ownPage), http.StatusOK).Body.String()
	assert.Contains(t, body, `id="needs-admin"`)
	assert.Contains(t, body, "user2/repo1")
	assert.Contains(t, body, "Give the person an OS user of their own", "with the step that clears it")
	assert.Contains(t, body, "1 more")
	assert.NotContains(t, body, "hidden-path", "the host's own words are for site admins")
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/hosts/%d", instancePage, own)), http.StatusOK).Body.String(), "hidden-path")

	// where agents work: a worktree per task until the owner picks the project folder, and nothing else
	assert.Contains(t, page, `value="worktree" id="workspace-worktree" checked`)
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/workspace", map[string]string{"workspace_mode": "project"}), http.StatusOK)
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/workspace", map[string]string{"workspace_mode": "shared"}), http.StatusOK)
	setting, err = anorak_model.GetAgentRepoSetting(t.Context(), 1)
	require.NoError(t, err)
	assert.Equal(t, agent.WorkspaceProject, setting.WorkspaceMode)
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), `value="project" id="workspace-project" checked`)
	outsider.MakeRequest(t, NewRequestWithValues(t, "POST", repoPage+"/workspace", map[string]string{"workspace_mode": "worktree"}), http.StatusNotFound)

	// a level's admin removes only its own hosts, which retires them
	owner.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/hosts/%d/delete", orgPage, instance)), http.StatusOK)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: instance}).Active())
	admin.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/hosts/%d/delete", instancePage, instance)), http.StatusOK)
	assert.Equal(t, anorak_model.HostRetiring, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: instance}).State)
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), "is retiring and runs nothing more")
}

// TestAnorakRetiringHostPages shows a retiring host on its level's pages, also while agents are off: where its
// retirement stands, what is left and why, the repo that still names it, and the site admin's list of those whose repo
// is gone; and forgets it there only under the retirement the page showed.
func TestAnorakRetiringHostPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
	enableAnorakAgents(t, 1)
	admin, owner, outsider := loginUser(t, "user1"), loginUser(t, "user2"), loginUser(t, "user4")
	const repoPage, instancePage = "/user2/repo1/settings/agents", "/-/admin/agents"
	_, token, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelRepo, RepoID: 1})
	require.NoError(t, err)
	reg, err := anorak_service.RegisterRunner(ctx, &agent.RegisterRequest{Token: token, Name: "old-laptop", Capabilities: agent.Capabilities{
		Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1,
		Extensions: []string{agent.ExtensionRetirementInventory},
	}})
	require.NoError(t, err)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, reg.ID))
	host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: reg.ID})
	hostPage := fmt.Sprintf("%s/hosts/%d", repoPage, reg.ID)
	owner.MakeRequest(t, NewRequest(t, "POST", hostPage+"/forget?retirement_id=01a1eb52-d2a5-71c2-82d5-86848515dcf0"), http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: reg.ID}) // an active host is never forgotten
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String(), "retiring: remove it first")
	id, err := anorak_service.RetireAgentHost(ctx, host)
	require.NoError(t, err)
	entry := agent.InventoryEntry{
		WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-user2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 3, Gen: 1},
		State:           "ready", Blocker: &agent.Blocker{Code: agent.BlockerSpoolFull, Detail: "no <b>room</b> left"},
	}
	gone := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 999, OSUser: "anorak-gone", OSUID: 1999, Repo: 999, Kind: agent.WorkspaceProjectFolder, Gen: 2}, State: "ready"}
	_, err = anorak_service.ReceiveRetirementPage(ctx, host, &agent.RetirementPage{Retirement: id, Records: []agent.InventoryEntry{entry, gone}})
	require.NoError(t, err)

	page := owner.MakeRequest(t, NewRequest(t, "GET", repoPage), http.StatusOK).Body.String()
	assert.Contains(t, page, "is retiring and runs nothing more", "the repo still names it")
	assert.NotContains(t, page, "Agents aren't set up", "which the retiring host's notice already says")
	assert.Contains(t, page, "0 of 2 accounted for")
	page = owner.MakeRequest(t, NewRequest(t, "GET", hostPage), http.StatusOK).Body.String()
	for _, want := range []string{
		"spool_full", "user2/repo1", "generation 1", "User 2", "User 999", "Repository 999", "the host to register everything it holds", "Forget it now",
	} {
		assert.Contains(t, page, want)
	}
	assert.NotContains(t, page, "room&lt;", "the host's own words are for site admins")
	assert.NotContains(t, page, "Deleted user", "nor whether someone the host doesn't map still exists")
	assert.Equal(t, hostPage+"?page=1", owner.MakeRequest(t, NewRequest(t, "GET", hostPage+"?page=5"), http.StatusSeeOther).Header().Get("Location"), "a page past the end")
	outsider.MakeRequest(t, NewRequest(t, "GET", hostPage), http.StatusNotFound)
	outsider.MakeRequest(t, NewRequest(t, "POST", hostPage+"/forget?retirement_id="+id), http.StatusNotFound)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: reg.ID})

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", hostPage), http.StatusOK).Body.String(), "Forget it now", "also while agents are off")

	// its repo gone, only site admins still see it, and forget it under the retirement the page showed
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentRunner)).ID(reg.ID).Update(map[string]any{"repo_id": 99999})
	require.NoError(t, err)
	page = admin.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusOK).Body.String()
	assert.Contains(t, page, "Retiring agent hosts no other page lists")
	assert.Contains(t, page, "old-laptop")
	adminHost := fmt.Sprintf("%s/hosts/%d", instancePage, reg.ID)
	page = admin.MakeRequest(t, NewRequest(t, "GET", adminHost), http.StatusOK).Body.String()
	for _, want := range []string{"no &lt;b&gt;room&lt;/b&gt; left", "Deleted user 999", "Deleted repository 999"} {
		assert.Contains(t, page, want)
	}
	admin.MakeRequest(t, NewRequest(t, "POST", adminHost+"/forget?retirement_id=01a1eb52-d2a5-71c2-82d5-86848515dcf0"), http.StatusOK)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: reg.ID}) // a stale confirmation forgets nothing
	admin.MakeRequest(t, NewRequest(t, "POST", adminHost+"/forget?retirement_id="+id), http.StatusOK)
	unittest.AssertNotExistsBean(t, &anorak_model.AgentRunner{ID: reg.ID})
	page = admin.MakeRequest(t, NewRequest(t, "GET", instancePage), http.StatusOK).Body.String()
	assert.Contains(t, page, "Forgot agent host old-laptop.")
	assert.NotContains(t, page, "Retiring agent hosts no other page lists")
}
