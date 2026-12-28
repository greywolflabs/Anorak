// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentRouteFirstMatch(t *testing.T) {
	for _, c := range []struct {
		method, path, body, group string
	}{
		{"POST", "/api/v1/markdown/raw", "", routeRead},
		{"POST", "/api/v1/admin/actions/fleet/apply", "", routeRefused},
		{"PUT", "/api/v1/repos/o/r/drive/storage", "", routeRefused},
		{"POST", "/api/v1/user/drive/storage/test", "", routeRefused},
		{"POST", "/api/v1/repos/o/r/drive/storage/check", "", routeRefused},
		{"POST", "/api/v1/repos/alex/webapp/publish", `{"owner": "alex", "name": "webapp"}`, routeRefused},
		{"POST", "/api/v1/repos/alex/webapp/publish/push", "", routeRefused},
		{"DELETE", "/api/v1/repos/alex/webapp/publish", "", routeRefused},
		{"POST", "/api/v1/admin/actions/runners/registration-token", "", agent.GroupSiteAdmin},
		{"DELETE", "/api/v1/admin/users/Alex", "", routeRefused},
		{"POST", "/api/v1/admin/users/alex/keys", "", routeRefused},
		{"DELETE", "/api/v1/admin/users/sam", "", agent.GroupSiteAdmin},
		{"POST", "/api/v1/users/sam/tokens", "", routeRefused},
		{"PATCH", "/api/v1/repos/alex/webapp", `{"description": "x"}`, agent.GroupRepoSettings},
		{"PATCH", "/api/v1/repos/alex/webapp", `{"description": "x", "Archived": false}`, agent.GroupDelete},
		{"PATCH", "/api/v1/repos/alex/webapp", `archived=true`, agent.GroupDelete},
		{"PATCH", "/api/v1/repos/alex/webapp", ``, agent.GroupRepoSettings},
		{"DELETE", "/api/v1/repos/alex/webapp", "", agent.GroupDelete},
		{"POST", "/api/v1/repos/alex/webapp/transfer/accept", "", agent.GroupDelete},
		{"POST", "/api/v1/repos/alex/webapp/hooks/git/pre-receive", "", agent.GroupSiteAdmin},
		{"PATCH", "/api/v1/repos/alex/webapp/hooks/git/pre-receive", "", agent.GroupSiteAdmin},
		{"POST", "/api/v1/repos/alex/webapp/hooks/3/tests", "", agent.GroupRepoSettings},
		{"POST", "/api/v1/repos/alex/webapp/actions/runners/registration-token", "", agent.GroupRepoSettings},
		{"PUT", "/api/v1/repos/alex/webapp/actions/secrets/TOKEN", "", agent.GroupSecrets},
		{"POST", "/api/v1/repos/alex/webapp/actions/runs/3/rerun", "", agent.GroupPipelines},
		{"PATCH", "/api/v1/repos/alex/webapp/actions/permissions", "", agent.GroupRepoSettings},
		{"PATCH", "/api/v1/orgs/acme/actions/permissions", "", agent.GroupRepoSettings},
		{"PUT", "/api/v1/repos/alex/webapp/actions/collaborative_owners/sam", "", agent.GroupAccess},
		{"PUT", "/api/v1/repos/alex/webapp/public_access", "", agent.GroupRepoSettings},
		{"DELETE", "/api/v1/repos/alex/webapp/lfs/objects/abc", "", agent.GroupDelete},
		{"POST", "/api/v1/repos/alex/webapp/releases/generate-notes", "", routeRead},
		{"POST", "/api/v1/repos/alex/webapp/deleted_branches/3/restore", "", agent.GroupEveryday},
		{"PUT", "/api/v1/repos/alex/webapp/subscription/options", "", agent.GroupEveryday},
		{"POST", "/api/v1/repos/alex/webapp/actions/approve-all-checks", "", agent.GroupPipelines},
		{"POST", "/api/v1/repos/alex/webapp/transfer/cancel", "", agent.GroupDelete},
		{"POST", "/api/v1/teams/3/leave", "", agent.GroupAccess},
		{"POST", "/api/v1/teams/3/invites", "", agent.GroupAccess},
		{"POST", "/api/v1/repos/alex/webapp/actions/workflows/ci.yml/dispatches", "", agent.GroupPipelines},
		{"POST", "/api/v1/repos/alex/webapp/pipelines", "", agent.GroupPipelines},
		{"POST", "/api/v1/repos/alex/webapp/statuses/abc", "", agent.GroupPipelines},
		{"POST", "/api/v1/repos/alex/webapp/pulls/3/merge", "", agent.GroupEveryday},
		{"DELETE", "/api/v1/repos/alex/webapp/pulls/3/merge", "", agent.GroupEveryday},
		{"POST", "/api/v1/repos/alex/webapp/pulls/3/reviews", "", agent.GroupEveryday},
		{"DELETE", "/api/v1/repos/alex/webapp/collaborators/sam", "", agent.GroupAccess},
		{"POST", "/api/v1/repos/alex/webapp/wiki/new", "", agent.GroupDrive},
		{"PUT", "/api/v1/repos/alex/webapp/drive/files/notes/plan.md", "", agent.GroupDrive},
		{"DELETE", "/api/v1/repos/alex/webapp/drive/files/notes/plan.md", "", agent.GroupDrive},
		{"DELETE", "/api/v1/user/drive/folders/notes", "", agent.GroupDrive},
		{"POST", "/api/v1/repos/alex/webapp/drive/bin/7/restore", "", agent.GroupDrive},
		{"DELETE", "/api/v1/repos/alex/webapp/drive/bin/7", "", agent.GroupDelete},
		{"DELETE", "/api/v1/user/drive/bin", "", agent.GroupDelete},
		{"DELETE", "/api/v1/repos/alex/webapp/drive/artifacts/3/files/report.md", "", agent.GroupDelete},
		{"POST", "/api/v1/repos/Alex/WebApp/Issues", "", agent.GroupEveryday},
		{"POST", "/api/v1/repos/alex/webapp%2Fissues", "", agent.GroupDelete}, // an escaped slash stays in its segment, as the router reads it
		{"POST", "/api/v1/repos/alex/webapp/no-such-route", "", agent.GroupDelete},
		{"POST", "/api/v1/user/agents/projects", `{"name": "Home lab plans"}`, agent.GroupEveryday},
		{"PATCH", "/api/v1/user/agents/projects", "", routeRefused},
		{"POST", "/api/v1/user/agents/projects/3", "", routeRefused},
		{"PATCH", "/api/v1/repos/alex/notes/agents/project", `{"name": "Notes"}`, agent.GroupRepoSettings},
		{"POST", "/api/v1/repos/alex/notes/agents/project", "", routeRefused},
		{"PUT", "/api/v1/repos/alex/notes/agents/project/pick", `{"workspace_mode": "own_branch"}`, routeRefused}, // a person picks how their chats work
	} {
		t.Run(c.method+c.path, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			group := agent.GroupDelete
			segs, ok := apiPathSegments(req.URL.EscapedPath(), true)
			require.True(t, ok)
			if r := matchAgentRoute(c.method, segs, "alex", func() bool { return bodyArchives(req) }); r != nil {
				group = r.group
			}
			assert.Equal(t, c.group, group)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, c.body, string(body), "the handler still reads the whole body")
		})
	}
}

func TestPermissionsResolve(t *testing.T) {
	full := agent.Permissions{"everyday": "ask", "delete": "maybe", "nope": "do"}.Resolve(true)
	assert.Len(t, full, len(agent.PermissionGroups))
	assert.Equal(t, agent.PermissionAsk, full[agent.GroupEveryday])
	assert.Equal(t, agent.PermissionAsk, full[agent.GroupDelete], "an unknown answer has the starting setting")
	assert.Equal(t, agent.PermissionDo, full[agent.GroupCommands], "commands from allow-all while the map has none")
	assert.Equal(t, agent.PermissionNever, agent.Permissions{"commands": "never"}.Resolve(true)[agent.GroupCommands])
	assert.Equal(t, agent.PermissionAsk, agent.Permissions(nil).Resolve(false)[agent.GroupCommands])
}

// setAllowAll writes the older allow-all setting, which only an earlier box wrote.
func setAllowAll(ctx context.Context, t *testing.T, userID int64, on bool) {
	t.Helper()
	require.NoError(t, user_model.SetUserSetting(ctx, userID, settingAllowAll, strconv.FormatBool(on)))
	t.Cleanup(func() { assert.NoError(t, user_model.DeleteUserSetting(context.Background(), userID, settingAllowAll)) })
}

func second[T any](_ T, err error) error { return err }

func TestAgentPermissionsAnswers(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, user_model.SetUserSetting(f.ctx, f.user.ID, settingPermissions, `{"repo_settings": "do", "access": "never", "site_admin": "do", "x": "do"`))
	perms, err := AgentPermissionsOf(f.ctx, f.user)
	require.NoError(t, err)
	assert.Equal(t, agent.PermissionAsk, perms[agent.GroupRepoSettings], "a setting that doesn't read is ignored")
	require.NoError(t, user_model.SetUserSetting(f.ctx, f.user.ID, settingPermissions, `{"repo_settings": "do", "access": "never", "delete": "do", "secrets": "never", "site_admin": "do", "x": "do", "drive": 3}`))
	setAllowAll(f.ctx, t, f.user.ID, true)
	perms, err = AgentPermissionsOf(f.ctx, f.user)
	require.NoError(t, err)
	assert.Equal(t, agent.Permissions{
		"commands": "do", "everyday": "do", "pipelines": "ask", "drive": "do", "connections": "ask", "repo_settings": "do", "access": "never",
		"secrets": "never", "delete": "do", "site_admin": "never",
	}, perms, "site administration is Never for someone who isn't a site admin")

	// saving: refused whole on a bad key or answer, merged over the current answers, allow-all carried and removed
	assertAgentErr(t, second(SetAgentPermissions(f.ctx, f.user, map[string]string{"delete": "ask", "x": "do"})), "invalid")
	assertAgentErr(t, second(SetAgentPermissions(f.ctx, f.user, map[string]string{"delete": "maybe"})), "invalid")
	assertAgentErr(t, second(SetAgentPermissions(f.ctx, f.user, map[string]string{"site_admin": "ask"})), "invalid")
	perms, err = SetAgentPermissions(f.ctx, f.user, map[string]string{"delete": "never", "site_admin": "never"})
	require.NoError(t, err)
	assert.Equal(t, agent.PermissionDo, perms[agent.GroupCommands], "allow-all carried into commands")
	assert.Equal(t, agent.PermissionNever, perms[agent.GroupDelete])
	assert.Equal(t, agent.PermissionNever, perms[agent.GroupSecrets], "a group left out keeps its answer")
	settings, err := user_model.GetSettings(f.ctx, f.user.ID, []string{settingPermissions, settingAllowAll})
	require.NoError(t, err)
	assert.NotContains(t, settings, settingAllowAll, "the old setting goes")
	again, err := AgentPermissionsOf(f.ctx, f.user)
	require.NoError(t, err)
	assert.Equal(t, perms, again)
	admin, err := user_model.GetUserByID(f.ctx, 1)
	require.NoError(t, err)
	perms, err = SetAgentPermissions(f.ctx, admin, map[string]string{"site_admin": "ask"})
	require.NoError(t, err)
	assert.Equal(t, agent.PermissionAsk, perms[agent.GroupSiteAdmin], "a site admin may")
	require.NoError(t, user_model.SetUserSetting(f.ctx, f.user.ID, settingPermissions, `{"repo_settings": "do", "access": "never", "delete": "do", "secrets": "never"}`))

	index := f.create()
	attempt, _ := f.lease(index)
	check := func(method, path, body string) error {
		return CheckAgentAPIAccess(f.ctx, f.user, attempt, httptest.NewRequest(method, path, strings.NewReader(body)))
	}
	require.NoError(t, check("PATCH", "/api/v1/repos/user2/repo1", `{"description": "x"}`), "Do it")
	var ae *AgentError
	require.ErrorAs(t, check("PUT", "/api/v1/repos/user2/repo1%2Factions/secrets/TOKEN", ""), &ae)
	assert.Equal(t, []string{"refused", agent.GroupSecrets}, []string{ae.Code, ae.Group}, "the stricter of the escaped and decoded readings")
	require.ErrorAs(t, check("PUT", "/api/v1/repos/user2/repo1/collaborators/user4", ""), &ae)
	assert.Equal(t, []string{"refused", agent.GroupAccess}, []string{ae.Code, ae.Group})
	assertAgentErr(t, check("POST", "/api/v1/admin/users", ""), "refused")
	assertAgentErr(t, check("POST", "/api/v1/user/keys", ""), "refused")
	require.NoError(t, check("GET", "/api/v1/user/git-hosts", ""), "an agent reads its driver's Git hosts")
	assertAgentErr(t, check("POST", "/api/v1/user/git-hosts", `{"host": "github", "token": "ghp_x"}`), "refused")
	assertAgentErr(t, check("POST", "/api/v1/user/git-hosts/github/check", ""), "refused")
	assertAgentErr(t, check("DELETE", "/api/v1/user/git-hosts/github", ""), "refused")
	assertAgentErr(t, check("POST", "/api/v1/repos/user2/repo1/pipelines", ""), "needs_approval")
	require.NoError(t, check("POST", "/api/v1/repos/user2/repo1/issues", ""))

	task := f.task(index)
	task.Permissions = nil // projected before the groups
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	assertAgentErr(t, check("PATCH", "/api/v1/repos/user2/repo1", `{"description": "x"}`), "needs_approval")
	require.ErrorAs(t, check("PATCH", "/api/v1/repos/user2/repo1", `{"archived": true}`), &ae)
	assert.Equal(t, []string{"needs_approval", agent.GroupDelete}, []string{ae.Code, ae.Group})
	assert.Contains(t, ae.Msg, `"Delete and move" is set to Ask me`)
	require.NoError(t, check("POST", "/api/v1/repos/user2/repo1/issues", ""), "the starting settings")
}
