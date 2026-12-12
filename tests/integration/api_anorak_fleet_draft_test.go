// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	pull_service "gitea.dev/services/pull"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fleetCall[T any](t *testing.T, token, method, path string, body any, status int) *T {
	t.Helper()
	req := NewRequest(t, method, path)
	if body != nil {
		req = NewRequestWithJSON(t, method, path, body)
	}
	resp := MakeRequest(t, req.AddTokenAuth(token), status)
	out := new(T)
	if resp.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), out))
	}
	return out
}

func fleetSaveBody(head, branch string, files ...map[string]any) map[string]any {
	return map[string]any{"head": head, "branch": branch, "files": files}
}

func fleetDraftFile(t *testing.T, d *api.FleetDraft, path string) *api.FleetDraftFile {
	for _, f := range d.Files {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("no %s among the draft's files", path)
	return nil
}

func fleetBlob(t *testing.T, d *api.FleetDraft, path string) string {
	return fleetDraftFile(t, d, path).Blob
}

func (e *fleetEnv) openPull(branch string) *issues_model.PullRequest {
	pr := &issues_model.PullRequest{HeadRepoID: e.repo.ID, BaseRepoID: e.repo.ID, HeadBranch: branch, BaseBranch: e.repo.DefaultBranch, HeadRepo: e.repo, BaseRepo: e.repo, Type: issues_model.PullRequestGitea}
	issue := &issues_model.Issue{RepoID: e.repo.ID, Title: "fleet " + branch, PosterID: e.admin.ID, Poster: e.admin, IsPull: true}
	require.NoError(e.t, pull_service.NewPullRequest(e.ctx, &pull_service.NewPullRequestOptions{Repo: e.repo, Issue: issue, PullRequest: pr}))
	return pr
}

// TestAPIAnorakFleetDraft drafts the fleet and promotes it through the admin API: a save, its stale and existing-draft
// refusals, a promote that applies in one, two admins' drafts with an update, an agent task's draft a site admin
// promotes, the versions, and Restores, also of a version without runners/.
func TestAPIAnorakFleetDraft(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		const base = "/api/v1/admin/actions/fleet/"
		draftOf := func(token, branch string) *api.FleetDraft {
			return fleetCall[api.FleetDraft](t, token, "GET", base+"draft?branch="+url.QueryEscape(branch), nil, http.StatusOK)
		}
		reader := getUserToken(t, "user1", auth_model.AccessTokenScopeReadRepository)
		raw := func(path string, status int) string {
			resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/raw/"+path).AddTokenAuth(reader), status)
			return resp.Body.String()
		}
		promotes := func(state string) int {
			return unittest.GetCount(t, &anorak_model.FleetApply{How: anorak_model.FleetHowPromote, State: state})
		}

		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		other := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteAdmin)
		MakeRequest(t, NewRequest(t, "GET", base+"draft").AddTokenAuth(other), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "POST", base+"promote", map[string]any{"head": "a", "base": "b"}).AddTokenAuth(other), http.StatusForbidden)

		h0 := e.head()
		total0 := fleetCall[api.FleetVersionList](t, admin, "GET", base+"versions", nil, http.StatusOK).Total
		d := draftOf(admin, "")
		assert.Equal(t, []any{"user2/repo1", "drafts/1", "", h0}, []any{d.Repository, d.Branch, d.Head, d.Production})
		assert.Empty(t, d.Files)

		// a save from production starts the draft; a second start or an old head is refused
		tpl := "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n"
		head := fleetCall[api.FleetDraftHead](t, admin, "PUT", base+"draft", fleetSaveBody("", "",
			map[string]any{"path": "runners/fleet.yaml", "op": "create", "content": "go: 1\n"},
			map[string]any{"path": "runners/templates/go.yaml", "op": "create", "content": tpl}), http.StatusOK).Head
		refused := fleetCall[api.FleetDraftError](t, admin, "PUT", base+"draft", fleetSaveBody("", "",
			map[string]any{"path": "runners/fleet.yaml", "op": "create", "content": "go: 2\n"}), http.StatusConflict)
		assert.True(t, refused.DraftExists)
		refused = fleetCall[api.FleetDraftError](t, admin, "PUT", base+"draft", fleetSaveBody(strings.Repeat("0", 40), "",
			map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": "go: 2\n"}), http.StatusConflict)
		assert.True(t, refused.Stale)
		d = draftOf(admin, "")
		assert.Equal(t, []any{head, h0, false}, []any{d.Head, d.Base, d.ProductionMoved})
		assert.ElementsMatch(t, []*api.FleetDraftChange{{Path: "runners/fleet.yaml", Op: "create"}, {Path: "runners/templates/go.yaml", Op: "create"}}, d.Changes)
		assert.Equal(t, "go: 1\n", fleetDraftFile(t, d, "runners/fleet.yaml").Content)
		raw("runners/fleet.yaml", http.StatusNotFound)

		// the dialog's check needs nothing here; the machine shrinking before the promote makes it ask for capacity
		check := fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote", nil, http.StatusOK)
		assert.Equal(t, []any{head, h0, total0 + 1, true}, []any{check.Head, check.Base, check.Version, check.RunsHere})
		assert.Empty(t, check.Confirms)
		assert.Len(t, check.Files, 2)
		e.cpus = 1
		refused = fleetCall[api.FleetDraftError](t, admin, "POST", base+"promote", map[string]any{"head": head, "base": h0}, http.StatusUnprocessableEntity)
		assert.Equal(t, []string{"capacity"}, refused.Needs)
		assert.Zero(t, unittest.GetCount(t, &anorak_model.FleetApply{}))
		assert.Zero(t, unittest.GetCount(t, &issues_model.PullRequest{BaseRepoID: e.repo.ID, HeadBranch: "drafts/1"}))
		assert.True(t, fleetCall[api.FleetDraftError](t, admin, "POST", base+"promote", map[string]any{"head": strings.Repeat("1", 40), "base": h0, "confirm_capacity": true}, http.StatusConflict).Stale)
		assert.True(t, fleetCall[api.FleetDraftError](t, admin, "POST", base+"promote", map[string]any{"head": head, "base": strings.Repeat("1", 40), "confirm_capacity": true}, http.StatusConflict).Behind)

		// Promote merges as the admin with the note and applies, once
		done := fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"head": head, "base": h0, "note": "first fleet", "confirm_capacity": true}, http.StatusOK)
		first, firstPull := e.head(), done.Number
		require.NotNil(t, done.Apply)
		assert.Equal(t, []any{false, first, total0 + 1, "applied", true}, []any{done.Waiting, done.Commit, done.Version, done.Apply.State, done.RunsHere})
		assert.Equal(t, []int{1, 1}, []int{unittest.GetCount(t, &anorak_model.FleetApply{}), promotes(anorak_model.FleetApplyApplied)})
		assert.Equal(t, 1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetApply}))
		pr, err := issues_model.GetPullRequestByIndex(ctx, e.repo.ID, done.Number)
		require.NoError(t, err)
		assert.Equal(t, []any{true, e.admin.ID, "first fleet"}, []any{pr.HasMerged, pr.MergerID, pr.Issue.Title})
		_, err = git.GetBranchCommitID(ctx, e.repo, "drafts/1")
		assert.Error(t, err, "the promoted draft is gone")
		e.cpus = 8

		// two admins draft from the same production; the second promote needs an update, with a choice for the clash
		user2.IsAdmin = true
		require.NoError(t, user_model.UpdateUserCols(ctx, user2, "is_admin"))
		t.Cleanup(func() {
			user2.IsAdmin = false
			require.NoError(t, user_model.UpdateUserCols(context.Background(), user2, "is_admin"))
		})
		blob := fleetBlob(t, draftOf(admin, ""), "runners/fleet.yaml")
		theirs := fleetCall[api.FleetDraftHead](t, other, "PUT", base+"draft", fleetSaveBody("", "",
			map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": "go: 2\n", "blob": blob}), http.StatusOK).Head
		mine := fleetCall[api.FleetDraftHead](t, admin, "PUT", base+"draft", fleetSaveBody("", "",
			map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": "go: 3\n", "blob": blob}), http.StatusOK).Head
		fleetCall[api.FleetPromoteResult](t, other, "POST", base+"promote", map[string]any{"head": theirs, "base": first}, http.StatusOK)
		assert.True(t, fleetCall[api.FleetDraftError](t, admin, "GET", base+"promote", nil, http.StatusConflict).Behind)
		assert.True(t, fleetCall[api.FleetDraftError](t, admin, "POST", base+"promote", map[string]any{"head": mine, "base": first}, http.StatusConflict).Behind)
		clash := fleetCall[api.FleetDraftError](t, admin, "POST", base+"draft/update", map[string]any{"head": mine}, http.StatusConflict)
		assert.Equal(t, []string{"runners/fleet.yaml"}, clash.Conflicts)
		mine = fleetCall[api.FleetDraftHead](t, admin, "POST", base+"draft/update", map[string]any{"head": mine, "choices": map[string]string{"runners/fleet.yaml": "mine"}}, http.StatusOK).Head
		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote", nil, http.StatusOK)
		assert.Equal(t, mine, check.Head)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"head": check.Head, "base": check.Base}, http.StatusOK)
		assert.Equal(t, "applied", done.Apply.State)
		assert.Equal(t, "go: 3\n", raw("runners/fleet.yaml", http.StatusOK))

		// a draft taken back at an old head is refused, at its head it goes
		d = draftOf(admin, "")
		mine = fleetCall[api.FleetDraftHead](t, admin, "PUT", base+"draft", fleetSaveBody("", "",
			map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": "go: 1\n", "blob": fleetBlob(t, d, "runners/fleet.yaml")}), http.StatusOK).Head
		MakeRequest(t, NewRequest(t, "DELETE", base+"draft?head="+strings.Repeat("0", 40)).AddTokenAuth(admin), http.StatusConflict)
		MakeRequest(t, NewRequest(t, "DELETE", base+"draft?head="+mine).AddTokenAuth(admin), http.StatusNoContent)
		assert.Empty(t, draftOf(admin, "").Head)

		// a non-admin driver's task draft: a site admin lists, reads and promotes it, but can't save to it
		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: e.repo.ID, Index: 9101, Title: "fleet task", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 4, DriverID: 4, Engine: "claude"}
		require.NoError(t, db.Insert(ctx, task))
		taskBase := e.head()
		e.change("anorak/fleet-task", fleetFile("update", "runners/fleet.yaml", "go: 2\n"))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: e.repo.ID, CIRepoID: e.repo.ID, Branch: "anorak/fleet-task", BaseSHA: taskBase, State: anorak_model.CIBranchReady}))
		t.Cleanup(func() {
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentCIBranch)))
			_, err := db.DeleteByID[anorak_model.AgentTask](context.Background(), task.ID)
			require.NoError(t, err)
		})
		d = draftOf(admin, "")
		require.Len(t, d.TaskDrafts, 1)
		assert.Equal(t, []any{"anorak/fleet-task", task.ID, "user4"}, []any{d.TaskDrafts[0].Branch, d.TaskDrafts[0].TaskID, d.TaskDrafts[0].Driver.UserName})
		td := draftOf(admin, "anorak/fleet-task")
		require.NotNil(t, td.Task)
		assert.Equal(t, task.ID, td.Task.TaskID)
		fleetCall[api.FleetDraftError](t, admin, "PUT", base+"draft", fleetSaveBody(td.Head, "anorak/fleet-task",
			map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": "go: 1\n", "blob": fleetBlob(t, td, "runners/fleet.yaml")}), http.StatusNotFound)
		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote?branch=anorak/fleet-task", nil, http.StatusOK)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"branch": "anorak/fleet-task", "head": check.Head, "base": check.Base}, http.StatusOK)
		assert.Equal(t, "applied", done.Apply.State)
		assert.Equal(t, "go: 2\n", raw("runners/fleet.yaml", http.StatusOK))

		versions := fleetCall[api.FleetVersionList](t, admin, "GET", base+"versions", nil, http.StatusOK)
		require.Equal(t, total0+4, versions.Total)
		assert.Equal(t, []any{"first fleet", "user1", firstPull}, []any{versions.Versions[3].Note, versions.Versions[3].By.UserName, versions.Versions[3].Pull})
		assert.Equal(t, "user2", versions.Versions[2].By.UserName)

		// Restore puts runners/ back as it was, the extra context file going too, and keeps the files around it
		e.change("", fleetFile("create", "runners/templates/go/notes.txt", "build notes\n"), fleetFile("create", "other.txt", "keep\n"))
		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"restore?commit="+first, nil, http.StatusOK)
		assert.Equal(t, fmt.Sprintf("Restore version %d", total0+1), check.Note)
		var paths []string
		for _, f := range check.Files {
			paths = append(paths, f.Path)
		}
		assert.ElementsMatch(t, []string{"runners/fleet.yaml", "runners/templates/go/notes.txt"}, paths)
		assert.True(t, fleetCall[api.FleetDraftError](t, admin, "POST", base+"restore", map[string]any{"commit": first, "base": strings.Repeat("2", 40)}, http.StatusConflict).Stale)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"restore", map[string]any{"commit": first, "base": check.Base}, http.StatusOK)
		assert.Equal(t, "applied", done.Apply.State)
		assert.Equal(t, "go: 1\n", raw("runners/fleet.yaml", http.StatusOK))
		raw("runners/templates/go/notes.txt", http.StatusNotFound)
		assert.Equal(t, "keep\n", raw("other.txt", http.StatusOK))
		fleetCall[api.FleetDraftError](t, admin, "GET", base+"restore?commit="+first, nil, http.StatusUnprocessableEntity)

		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"restore?commit="+h0, nil, http.StatusOK)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"restore", map[string]any{"commit": h0, "base": check.Base}, http.StatusOK)
		require.NotNil(t, done.Apply)
		raw("runners/fleet.yaml", http.StatusNotFound)
		assert.Equal(t, "keep\n", raw("other.txt", http.StatusOK))
		raw("README.md", http.StatusOK)
		versions = fleetCall[api.FleetVersionList](t, admin, "GET", base+"versions", nil, http.StatusOK)
		assert.Equal(t, fmt.Sprintf("Restore version %d", total0), versions.Versions[0].Note)
	})
}

// TestAPIAnorakFleetPromoteGuards covers what keeps a promote safe: a merge onto a moved production refused at the
// push, a machine without runner containers leaving the apply waiting, promotes a restart cut short, and production
// asking for approvals first.
func TestAPIAnorakFleetPromoteGuards(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteAdmin)
		const base = "/api/v1/admin/actions/fleet/"
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		noContainers := func() func() {
			return test.MockVariableValue(&runners.ConfigPath, filepath.Join(e.home, "none.json"))
		}
		saveDraft := func(content string) {
			d := fleetCall[api.FleetDraft](t, admin, "GET", base+"draft", nil, http.StatusOK)
			fleetCall[api.FleetDraftHead](t, admin, "PUT", base+"draft", fleetSaveBody("", "",
				map[string]any{"path": "runners/fleet.yaml", "op": "update", "content": content, "blob": fleetBlob(t, d, "runners/fleet.yaml")}), http.StatusOK)
		}
		e.change("", fleetFile("create", "runners/fleet.yaml", "go: 1\n"),
			fleetFile("create", "runners/templates/go.yaml", "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 1, memory: 1G}\n"))

		// a draft written with git that changes more than runners/ isn't promoted
		e.change("drafts/1", fleetFile("update", "runners/fleet.yaml", "go: 2\n"), fleetFile("create", "notes.md", "not the fleet\n"))
		refused := fleetCall[api.FleetDraftError](t, admin, "GET", base+"promote", nil, http.StatusUnprocessableEntity)
		assert.Contains(t, refused.Message, "doesn't take: notes.md")
		d := fleetCall[api.FleetDraft](t, admin, "GET", base+"draft", nil, http.StatusOK)
		MakeRequest(t, NewRequest(t, "DELETE", base+"draft?head="+d.Head).AddTokenAuth(admin), http.StatusNoContent)

		// a promote's merge onto a production that moved since is refused at the push
		e.change("fleet-cas", fleetFile("update", "runners/fleet.yaml", "go: 2\n"))
		pr := e.openPull("fleet-cas")
		stale := &anorak_model.FleetApply{RepoID: e.repo.ID, DoerID: e.admin.ID, How: anorak_model.FleetHowPromote, State: anorak_model.FleetApplyMerging, PullID: pr.ID, BaseSHA: strings.Repeat("0", 40)}
		require.NoError(t, db.Insert(ctx, stale))
		before := e.head()
		err := pull_service.Merge(ctx, pr.ID, e.admin, repo_model.MergeStyleMerge, "", "fleet cas", false)
		assert.ErrorContains(t, err, "production changed while promoting")
		assert.Equal(t, before, e.head())
		_, err = db.DeleteByID[anorak_model.FleetApply](ctx, stale.ID)
		require.NoError(t, err)

		// on a machine without runner containers the promote still merges, and its apply waits
		saveDraft("go: 2\n")
		restore := noContainers()
		check := fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote", nil, http.StatusOK)
		assert.False(t, check.RunsHere)
		assert.Contains(t, check.NotHere, "no runner containers start on this machine")
		done := fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"head": check.Head, "base": check.Base}, http.StatusOK)
		restore()
		require.NotNil(t, done.Apply)
		assert.Equal(t, []any{false, "waiting", e.head()}, []any{done.RunsHere, done.Apply.State, done.Commit})
		assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.FleetApply{How: anorak_model.FleetHowPromote, State: anorak_model.FleetApplyWaiting}))

		// a restart finds a promote whose pull request merged applied, and one that never merged dropped
		e.change("fleet-cut", fleetFile("update", "runners/fleet.yaml", "go: 3\n"))
		cut := e.openPull("fleet-cut")
		require.NoError(t, pull_service.Merge(ctx, cut.ID, user2, repo_model.MergeStyleMerge, "", "fleet cut", false))
		cut = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: cut.ID})
		merging := func(pullID int64) *anorak_model.FleetApply {
			row := &anorak_model.FleetApply{RepoID: e.repo.ID, DoerID: e.admin.ID, How: anorak_model.FleetHowPromote, State: anorak_model.FleetApplyMerging, PullID: pullID, BaseSHA: before}
			require.NoError(t, db.Insert(ctx, row))
			return row
		}
		recovered, never := merging(cut.ID), merging(999999)
		audits := unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetApply})
		anorak_service.ApplyPendingFleetMerges(ctx)
		row := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{ID: recovered.ID})
		assert.Equal(t, []any{anorak_model.FleetApplyApplied, cut.MergedCommitID}, []any{row.State, row.CommitSHA})
		assert.Equal(t, audits+1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetApply}))
		unittest.AssertNotExistsBean(t, &anorak_model.FleetApply{ID: never.ID})

		// a recovered promote waits without runner containers, and for a confirmation the machine now needs
		e.change("", fleetFile("update", "runners/fleet.yaml", "go: 4\n"))
		pending := func() *anorak_model.FleetApply {
			row := &anorak_model.FleetApply{RepoID: e.repo.ID, DoerID: e.admin.ID, How: anorak_model.FleetHowPromote, State: anorak_model.FleetApplyPending, CommitSHA: e.head()}
			require.NoError(t, db.Insert(ctx, row))
			anorak_service.ApplyPendingFleetMerges(ctx)
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{ID: row.ID})
		}
		restore = noContainers()
		assert.Equal(t, anorak_model.FleetApplyWaiting, pending().State)
		restore()
		e.cpus = 1
		row = pending()
		assert.Equal(t, anorak_model.FleetApplyWaiting, row.State)
		assert.NotZero(t, row.Needs&anorak_model.FleetNeedsCapacity)
		e.cpus = 8

		// a promote retried on the open pull request of one a restart cut short takes the place of its merging row
		saveDraft("go: 6\n")
		left := merging(e.openPull("drafts/1").ID)
		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote", nil, http.StatusOK)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"head": check.Head, "base": check.Base}, http.StatusOK)
		assert.Equal(t, "applied", done.Apply.State)
		unittest.AssertNotExistsBean(t, &anorak_model.FleetApply{ID: left.ID})
		assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.FleetApply{PullID: left.PullID}))

		// production asking for approvals: the promote asks the picked reviewer and waits; their approval and a site
		// admin's merge apply it by the ordinary rule
		rule := &git_model.ProtectedBranch{RepoID: e.repo.ID, RuleName: e.repo.DefaultBranch, RequiredApprovals: 1}
		require.NoError(t, pull_service.CreateOrUpdateProtectedBranch(ctx, e.repo, rule, git_model.WhitelistOptions{}))
		t.Cleanup(func() { require.NoError(t, git_model.DeleteProtectedBranch(context.Background(), e.repo, rule.ID)) })
		saveDraft("go: 5\n")
		check = fleetCall[api.FleetPromoteCheck](t, admin, "GET", base+"promote", nil, http.StatusOK)
		require.NotNil(t, check.Review)
		assert.EqualValues(t, 1, check.Review.Approvals)
		done = fleetCall[api.FleetPromoteResult](t, admin, "POST", base+"promote", map[string]any{"head": check.Head, "base": check.Base, "reviewers": []int64{2}}, http.StatusOK)
		assert.True(t, done.Waiting)
		assert.Nil(t, done.Apply)
		d = fleetCall[api.FleetDraft](t, admin, "GET", base+"draft", nil, http.StatusOK)
		require.NotNil(t, d.Pull)
		assert.Equal(t, []any{done.Number, "waiting", true}, []any{d.Pull.Number, d.Pull.State, d.Pull.Auto})
		waiting, err := issues_model.GetPullRequestByIndex(ctx, e.repo.ID, done.Number)
		require.NoError(t, err)
		_, err = pull_model.DeleteScheduledAutoMerge(ctx, waiting.ID)
		require.NoError(t, err)
		MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/reviews", done.Number), &api.CreatePullReviewOptions{Event: api.ReviewStateApproved, Body: "fine"}).
			AddTokenAuth(getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)), http.StatusOK)
		require.NoError(t, pull_service.Merge(ctx, waiting.ID, e.admin, repo_model.MergeStyleMerge, "", "fleet go 5", false))
		row = unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{How: anorak_model.FleetHowMerge})
		assert.Equal(t, []any{anorak_model.FleetApplyApplied, e.head()}, []any{row.State, row.CommitSHA})
		versions := fleetCall[api.FleetVersionList](t, admin, "GET", base+"versions", nil, http.StatusOK)
		assert.Len(t, versions.Versions[0].ReviewedBy, 1)
	})
}
