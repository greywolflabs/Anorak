// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"maps"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	pull_service "gitea.dev/services/pull"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetPropose edits the fleet's files as the Fleet editor does and turns the draft into a pull request by the
// site admin, refuses stale, invalid and misplaced drafts and anyone else, and applies the fleet when the admin merges.
func TestAnorakFleetPropose(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		const fleetPath, goPath = "runners/fleet.yaml", "runners/templates/go.yaml"
		e.change("", fleetFile("create", fleetPath, "# the fleet\ngo: 2\n"), fleetFile("create", goPath, "labels: [go]\nimage: {from: golang:1.27}\n"))
		base := e.head()
		gitRepo, err := git.OpenRepository(ctx, e.repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		commit, err := gitRepo.GetCommit(ctx, base)
		require.NoError(t, err)
		entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, fleetPath)
		require.NoError(t, err)
		blob := entry.ID.String()
		admin := loginUser(t, "user1")

		// the form's edit keeps the comment
		resp := admin.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/edit", map[string]any{
			"file": fleetPath, "content": "# the fleet\ngo: 2\n", "ops": []any{map[string]any{"op": "set_count", "template": "go", "count": 3}},
		}), http.StatusOK)
		var edited anorak_service.FleetEditResult
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &edited))
		assert.Equal(t, anorak_service.FleetEditResult{Content: "# the fleet\ngo: 3\n", Problems: []anorak_service.ProposalFinding{}, Counts: map[string]int{"go": 3}}, edited)

		link := "/-/admin/actions/fleet/propose"
		update := func(content string) map[string]any {
			return map[string]any{"path": fleetPath, "op": "update", "content": content, "blob": blob}
		}
		post := func(sess *TestSession, status int, fields map[string]any, files ...map[string]any) map[string]any {
			if len(files) == 0 {
				files = []map[string]any{update(edited.Content)}
			}
			body := map[string]any{"repo_id": e.repo.ID, "branch": e.repo.DefaultBranch, "files": files}
			maps.Copy(body, fields)
			resp := sess.MakeRequest(t, NewRequestWithJSON(t, "POST", link, body), status)
			var out map[string]any
			_ = json.Unmarshal(resp.Body.Bytes(), &out)
			return out
		}

		check := post(admin, http.StatusOK, map[string]any{"check": true})
		assert.Equal(t, []any{"fleet/go-3", "ci(runners): set go to 3 runners", []any{}}, []any{check["branch"], check["title"], check["apply_notes"]})
		missing := post(admin, http.StatusOK, map[string]any{"check": true}, map[string]any{
			"path": "runners/templates/maven.yaml", "op": "create", "content": "labels: [maven]\nimage: {from: maven:3}\nrepos: [user2/nope]\n",
		})
		assert.Equal(t, []any{"runners/templates/maven.yaml: repository user2/nope doesn't exist"}, missing["apply_notes"], "it doesn't stop the pull request")

		stale := post(admin, http.StatusConflict, map[string]any{"check": true}, map[string]any{"path": fleetPath, "op": "update", "content": edited.Content, "blob": "0123456789abcdef0123456789abcdef01234567"})
		assert.Equal(t, fleetPath, stale["file"])
		assert.Equal(t, true, post(admin, http.StatusConflict, map[string]any{"check": true, "repo_id": 2})["stale"], "the fleet repository changed")
		assert.Equal(t, true, post(admin, http.StatusConflict, map[string]any{"check": true, "branch": "develop"})["stale"], "its default branch changed")
		invalid := post(admin, http.StatusUnprocessableEntity, map[string]any{"check": true}, update("# the fleet\ngo: 33\n"))
		assert.Equal(t, []any{map[string]any{"file": fleetPath, "line": float64(2), "node": "go", "field": "go", "message": "must be a whole number of runners from 0 to 32"}}, invalid["errors"])
		post(admin, http.StatusBadRequest, map[string]any{"check": true}, map[string]any{"path": "pipelines/x.yaml", "op": "create", "content": "on: push\n"})
		post(loginUser(t, "user2"), http.StatusForbidden, map[string]any{"check": true})
		exist, err := git_model.IsBranchExist(ctx, e.repo.ID, "fleet/go-3")
		require.NoError(t, err)
		assert.False(t, exist, "nothing was written")

		// the default branch moving on in a fleet file the draft leaves alone keeps the draft: it's validated with the new
		// head's files, and proposed on that head
		e.change("", fleetFile("update", goPath, "labels: [go]\nimage: {from: golang:1.27}\nlifetime: forever\n"))
		broken := post(admin, http.StatusUnprocessableEntity, map[string]any{"check": true})
		assert.Equal(t, []any{map[string]any{"file": goPath, "line": float64(3), "node": "go", "field": "lifetime", "message": "must be per-job or long-lived"}}, broken["errors"])
		const movedGo = "labels: [go, golang]\nimage: {from: golang:1.28}\n"
		e.change("", fleetFile("update", goPath, movedGo))
		moved := e.head()
		opened := post(admin, http.StatusOK, map[string]any{"new_branch": "fleet/go-3", "title": "ci(runners): set go to 3 runners"})
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: e.repo.ID, HeadBranch: "fleet/go-3"})
		require.NoError(t, pr.LoadIssue(ctx))
		assert.EqualValues(t, pr.Index, opened["number"])
		assert.Equal(t, []any{e.repo.DefaultBranch, e.admin.ID, "ci(runners): set go to 3 runners", "Proposed from the Fleet page: changes `runners/fleet.yaml` (go 2 → 3)."},
			[]any{pr.BaseBranch, pr.Issue.PosterID, pr.Issue.Title, pr.Issue.Content})
		head, err := gitRepo.GetBranchCommit(ctx, "fleet/go-3")
		require.NoError(t, err)
		parent, err := head.ParentID(0)
		require.NoError(t, err)
		assert.Equal(t, []any{1, moved}, []any{head.ParentCount(), parent.String()})
		assert.Equal(t, e.admin.NewGitSig().Email, head.Author.Email)
		got, err := head.GetFileContent(ctx, gitRepo, fleetPath, 1024)
		require.NoError(t, err)
		assert.Equal(t, edited.Content, got)
		got, err = head.GetFileContent(ctx, gitRepo, goPath, 1024)
		require.NoError(t, err)
		assert.Equal(t, movedGo, got, "the new head's template")

		// a site admin's merge of it applies the fleet
		assert.Zero(t, unittest.GetCount(t, &anorak_model.FleetApply{}))
		require.NoError(t, pull_service.Merge(ctx, pr.ID, e.admin, repo_model.MergeStyleMerge, "", "ci(runners): set go to 3 runners", false))
		merged := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID})
		a := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{CommitSHA: merged.MergedCommitID})
		assert.Equal(t, []any{anorak_model.FleetApplyApplied, anorak_model.FleetHowMerge, e.admin.ID}, []any{a.State, a.How, a.DoerID})

		// pull requests off, then no fleet repository
		_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", e.repo.ID, unit_model.TypePullRequests).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
		post(admin, http.StatusForbidden, map[string]any{"check": true})
		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, 0))
		post(admin, http.StatusNotFound, map[string]any{"check": true})
	})
}
