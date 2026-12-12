// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetHistory lists the fleet's versions on History: pushes, a promote and an agent task's draft, newest
// first with who made each, Restore only where a version had a fleet, the History links, a Restore with its stale and
// already-there refusals, one waiting for review that is approved and one taken back, and no page for non-admins.
func TestAnorakFleetHistory(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		const fleetPath, goPath, history = "runners/fleet.yaml", "runners/templates/go.yaml", "/-/admin/actions/fleet/history"
		tpl := "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n"
		admin := loginUser(t, "user1")
		token := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})

		type row struct {
			number, text, commit string
			live, canRestore     bool
		}
		page := func() (*HTMLDoc, []row) {
			doc := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", history), http.StatusOK).Body)
			var rows []row
			doc.Find("[data-version]").Each(func(_ int, s *goquery.Selection) {
				commit, _ := s.Find("[data-fleet-restore]").Attr("data-fleet-restore")
				number, _ := s.Attr("data-version")
				rows = append(rows, row{
					number: number, text: strings.Join(strings.Fields(s.Text()), " "), commit: commit,
					live: s.Find(".fl-tag-live").Length() > 0, canRestore: commit != "",
				})
			})
			return doc, rows
		}
		post := func(link string, body any, status int) map[string]any {
			out := map[string]any{}
			_ = json.Unmarshal(admin.MakeRequest(t, NewRequestWithJSON(t, "POST", link, body), status).Body.Bytes(), &out)
			return out
		}
		checkOf := func(link string) *anorak_service.FleetPromoteCheck {
			c := new(anorak_service.FleetPromoteCheck)
			require.NoError(t, json.Unmarshal(admin.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.Bytes(), c))
			return c
		}
		push := func(message string, files ...*files_service.ChangeRepoFile) string {
			_, err := files_service.ChangeRepoFiles(ctx, e.repo, e.admin, &files_service.ChangeRepoFilesOptions{OldBranch: e.repo.DefaultBranch, Message: message, Files: files})
			require.NoError(t, err)
			return e.head()
		}

		// pushes: a fleet, none, runners/ as a file, a commit Anorak marks as its own, and the fleet again
		first := push("a fleet", fleetFile("create", fleetPath, "go: 1\n"), fleetFile("create", goPath, tpl))
		push("no fleet", fleetFile("delete", fleetPath, ""), fleetFile("delete", goPath, ""))
		push("runners as a file", fleetFile("create", "runners", "not a folder\n"))
		push("Anorak's own\n\n"+anorak_service.FleetTrailer+": add-runners", fleetFile("delete", "runners", ""))
		push("the fleet again", fleetFile("create", fleetPath, "go: 2\n"), fleetFile("create", goPath, tpl))

		// the admin's draft promoted with a note, then a non-admin driver's agent task draft
		d := fleetCall[api.FleetDraft](t, token, "GET", "/api/v1/admin/actions/fleet/draft", nil, http.StatusOK)
		post("/-/admin/actions/fleet/draft", map[string]any{"head": "", "files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "go: 3\n", "blob": fleetBlob(t, d, fleetPath)},
		}}, http.StatusOK)
		check := checkOf("/-/admin/actions/fleet/promote")
		post("/-/admin/actions/fleet/promote", map[string]any{"head": check.Head, "base": check.Base, "note": "three go runners"}, http.StatusOK)
		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: e.repo.ID, Index: 9102, Title: "fleet task", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 4, DriverID: 4, Engine: "claude"}
		require.NoError(t, db.Insert(ctx, task))
		taskBase := e.head()
		e.change("anorak/fleet-task", fleetFile("update", fleetPath, "go: 4\n"))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: e.repo.ID, CIRepoID: e.repo.ID, Branch: "anorak/fleet-task", BaseSHA: taskBase, State: anorak_model.CIBranchReady}))
		t.Cleanup(func() {
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentCIBranch)))
			_, err := db.DeleteByID[anorak_model.AgentTask](context.Background(), task.ID)
			require.NoError(t, err)
		})
		check = checkOf("/-/admin/actions/fleet/promote?branch=anorak/fleet-task")
		post("/-/admin/actions/fleet/promote", map[string]any{"branch": "anorak/fleet-task", "head": check.Head, "base": check.Base}, http.StatusOK)

		_, rows := page()
		require.Greater(t, len(rows), 7)
		assert.Equal(t, []bool{true, false}, []bool{rows[0].live, rows[0].canRestore})
		assert.Contains(t, rows[0].text, "drafted by Claude for "+user4.GetDisplayName())
		assert.Contains(t, rows[1].text, "three go runners")
		for i, want := range []struct {
			pushed, canRestore bool
		}{{false, true}, {false, true}, {true, true}, {false, false}, {true, false}, {true, false}, {true, true}} {
			assert.Equal(t, want.pushed, strings.Contains(rows[i].text, "pushed with git"), "row %d: %s", i, rows[i].text)
			if i > 0 {
				assert.Equal(t, want.canRestore, rows[i].canRestore, "row %d: %s", i, rows[i].text)
				assert.False(t, rows[i].live)
			}
		}
		assert.Equal(t, first, rows[6].commit)

		// the History links: the Status bar, and the Edit tab's bar on production
		status := admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body.String()
		assert.Contains(t, status, `href="/-/admin/actions/fleet/history" data-testid="fleet-history-link"`)
		raw, ok := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet/edit"), http.StatusOK).Body).Find("#fleet-editor").Attr("data-editor")
		require.True(t, ok)
		var edit struct {
			Bar struct {
				HistoryLink string `json:"history_link"`
			} `json:"bar"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &edit))
		assert.Equal(t, history, edit.Bar.HistoryLink)

		// Restore the first version: its check, a moved production refused, then a new version; again is refused
		check = checkOf("/-/admin/actions/fleet/restore?commit=" + first)
		assert.Equal(t, "Restore version "+rows[6].number, check.Note)
		assert.Equal(t, true, post("/-/admin/actions/fleet/restore", map[string]any{"commit": first, "base": strings.Repeat("1", 40)}, http.StatusConflict)["stale"])
		assert.Equal(t, "/-/admin/actions/fleet", post("/-/admin/actions/fleet/restore", map[string]any{"commit": first, "base": check.Base}, http.StatusOK)["redirect"])
		_, rows = page()
		assert.True(t, rows[0].live)
		assert.Contains(t, rows[0].text, check.Note)
		refused := map[string]any{}
		require.NoError(t, json.Unmarshal(admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet/restore?commit="+first), http.StatusForbidden).Body.Bytes(), &refused))
		assert.Contains(t, refused["errorMessage"], "already as it was")

		// production asking for an approval: the Restore waits, History says so and offers no other Restore
		rule := &git_model.ProtectedBranch{RepoID: e.repo.ID, RuleName: e.repo.DefaultBranch, RequiredApprovals: 1}
		require.NoError(t, pull_service.CreateOrUpdateProtectedBranch(ctx, e.repo, rule, git_model.WhitelistOptions{}))
		t.Cleanup(func() { require.NoError(t, git_model.DeleteProtectedBranch(context.Background(), e.repo, rule.ID)) })
		restoreWaiting := func(commit string) *issues_model.PullRequest {
			c := checkOf("/-/admin/actions/fleet/restore?commit=" + commit)
			require.NotNil(t, c.Review)
			var confirm []string
			for _, n := range c.Confirms {
				confirm = append(confirm, n.Need)
			}
			assert.Equal(t, history, post("/-/admin/actions/fleet/restore", map[string]any{"commit": commit, "base": c.Base, "confirm": confirm, "reviewers": []int64{2}}, http.StatusOK)["redirect"])
			pr, has, err := anorak_service.RestorePull(ctx, e.repo, e.admin.ID)
			require.NoError(t, err)
			require.True(t, has)
			return pr
		}
		pr := restoreWaiting(rows[2].commit)
		doc, rows := page()
		assert.Equal(t, 1, doc.Find(`[data-testid="fleet-restore-waiting"]`).Length())
		for _, r := range rows {
			assert.False(t, r.canRestore, r.text)
		}
		assert.Equal(t, true, post("/-/admin/actions/fleet/restore", map[string]any{"commit": first, "base": e.head()}, http.StatusConflict)["waiting"])

		// approved and merged, it shows who reviewed it
		_, err := pull_model.DeleteScheduledAutoMerge(ctx, pr.ID)
		require.NoError(t, err)
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/reviews", pr.Index), &api.CreatePullReviewOptions{Event: api.ReviewStateApproved, Body: "fine"}).
			AddTokenAuth(getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)), http.StatusOK)
		require.NoError(t, pull_service.Merge(ctx, pr.ID, e.admin, repo_model.MergeStyleMerge, "", pr.Issue.Title, false))
		_, rows = page()
		assert.Contains(t, rows[0].text, "reviewed by "+user2.GetDisplayName())

		// one taken back is gone, and Restore is offered again
		restoreWaiting(rows[2].commit)
		admin.MakeRequest(t, NewRequest(t, "POST", "/-/admin/actions/fleet/restore/take-back"), http.StatusSeeOther)
		doc, rows = page()
		assert.Zero(t, doc.Find(`[data-testid="fleet-restore-waiting"]`).Length())
		assert.True(t, rows[1].canRestore)

		other := loginUser(t, "user2")
		other.MakeRequest(t, NewRequest(t, "GET", history), http.StatusForbidden)
		other.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/restore", map[string]any{"commit": first, "base": e.head()}), http.StatusForbidden)
	})
}
