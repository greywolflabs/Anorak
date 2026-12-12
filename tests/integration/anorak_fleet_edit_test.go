// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetEdit saves the Edit tab's changes as a draft, shows the draft switch, read-only production and the
// Status tab's draft line, promotes the draft with what applying it needs confirmed, discards and updates drafts, keeps
// another person's drafts to themselves and has no Save as pull request any more.
func TestAnorakFleetEdit(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		e := newFleetEnv(t)
		ctx := e.ctx
		const fleetPath, goPath, edit = "runners/fleet.yaml", "runners/templates/go.yaml", "/-/admin/actions/fleet/edit"
		admin := loginUser(t, "user1")
		type page struct {
			Editor struct {
				Branch string `json:"branch"`
				Files  []struct {
					Path    string `json:"path"`
					Blob    string `json:"blob"`
					Content string `json:"content"`
				} `json:"files"`
			} `json:"editor"`
			Bar struct {
				On       string   `json:"on"`
				Head     string   `json:"head"`
				ReadOnly string   `json:"read_only"`
				CanSave  bool     `json:"can_save"`
				Changes  []string `json:"changes"`
			} `json:"bar"`
		}
		open := func(link string) (*page, string) {
			body := admin.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.String()
			raw, ok := NewHTMLParser(t, strings.NewReader(body)).Find("#fleet-editor").Attr("data-editor")
			require.True(t, ok)
			p := new(page)
			require.NoError(t, json.Unmarshal([]byte(raw), p))
			return p, body
		}
		post := func(link string, body any, status int) map[string]any {
			resp := admin.MakeRequest(t, NewRequestWithJSON(t, "POST", link, body), status)
			out := map[string]any{}
			_ = json.Unmarshal(resp.Body.Bytes(), &out)
			return out
		}
		headOf := func(out map[string]any) string {
			h, _ := out["head"].(string)
			return h
		}
		blobOf := func(p *page, path string) string {
			for _, f := range p.Editor.Files {
				if f.Path == path {
					return f.Blob
				}
			}
			return ""
		}

		// the form's edit keeps the comment and writes nothing
		resp := admin.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, map[string]any{
			"file": fleetPath, "content": "# the fleet\ngo: 2\n", "ops": []any{map[string]any{"op": "set_count", "template": "go", "count": 3}},
		}), http.StatusOK)
		var edited anorak_service.FleetEditResult
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &edited))
		assert.Equal(t, anorak_service.FleetEditResult{Content: "# the fleet\ngo: 3\n", Problems: []anorak_service.ProposalFinding{}, Counts: map[string]int{"go": 3}}, edited)

		// no draft: the page is production and takes edits; Save draft starts the draft from it
		e.change("", fleetFile("create", fleetPath, "# the fleet\ngo: 2\n"), fleetFile("create", goPath, "labels: [go]\nimage: {from: golang:1.27}\nresources: {cpu: 2, memory: 3G}\n"))
		h0 := e.head()
		p, body := open(edit)
		assert.Equal(t, []any{"production", true, ""}, []any{p.Bar.On, p.Bar.CanSave, p.Bar.ReadOnly})
		assert.NotContains(t, body, "data-fleet-switch")
		head := headOf(post("/-/admin/actions/fleet/draft", map[string]any{"head": "", "files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "# the fleet\ngo: 5\n", "blob": blobOf(p, fleetPath)},
		}}, http.StatusOK))
		assert.Equal(t, true, post("/-/admin/actions/fleet/draft", map[string]any{"head": "", "files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "go: 6\n", "blob": blobOf(p, fleetPath)},
		}}, http.StatusConflict)["draft_exists"], "a second start, from another tab")

		// the page opens on the draft, with the switch; production is read-only while the draft exists
		p, body = open(edit)
		assert.Equal(t, []any{"draft", "drafts/1", head, true, []string{fleetPath}}, []any{p.Bar.On, p.Editor.Branch, p.Bar.Head, p.Bar.CanSave, p.Bar.Changes})
		assert.Contains(t, body, "data-fleet-switch")
		p, _ = open(edit + "?on=production")
		assert.Equal(t, []any{"production", false, "production"}, []any{p.Bar.On, p.Bar.CanSave, p.Bar.ReadOnly})
		draftLine := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body).Find(`[data-testid="fleet-your-draft"]`).Text()
		assert.Contains(t, draftLine, "1 change not in production")
		assert.NotContains(t, draftLine, "%!")

		// Promote: the dialog's check, refusals for a stale draft, a moved production and a missing confirmation
		var check anorak_service.FleetPromoteCheck
		require.NoError(t, json.Unmarshal(admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet/promote"), http.StatusOK).Body.Bytes(), &check))
		assert.Equal(t, []any{head, h0, true}, []any{check.Head, check.Base, check.RunsHere})
		assert.Equal(t, []string{"capacity"}, []string{check.Confirms[0].Need}, "5 go runners of 2 CPUs on 8")
		promote := map[string]any{"head": head, "base": h0, "note": "five go runners"}
		assert.Equal(t, []any{"capacity"}, post("/-/admin/actions/fleet/promote", promote, http.StatusUnprocessableEntity)["needs"])
		assert.Equal(t, true, post("/-/admin/actions/fleet/promote", map[string]any{"head": strings.Repeat("1", 40), "base": h0, "confirm": []string{"capacity"}}, http.StatusConflict)["stale"])
		assert.Equal(t, true, post("/-/admin/actions/fleet/promote", map[string]any{"head": head, "base": strings.Repeat("1", 40), "confirm": []string{"capacity"}}, http.StatusConflict)["behind"])
		assert.Zero(t, unittest.GetCount(t, &anorak_model.FleetApply{}))

		promote["confirm"] = []string{"capacity"}
		assert.Equal(t, "/-/admin/actions/fleet", post("/-/admin/actions/fleet/promote", promote, http.StatusOK)["redirect"])
		a := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetApply{How: anorak_model.FleetHowPromote})
		assert.Equal(t, []any{anorak_model.FleetApplyApplied, e.head()}, []any{a.State, a.CommitSHA})
		status := admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/actions/fleet"), http.StatusOK).Body.String()
		assert.Contains(t, status, "is in production and applied")
		assert.NotContains(t, status, `data-testid="fleet-your-draft"`)
		_, err := git.GetBranchCommitID(ctx, e.repo, "drafts/1")
		assert.Error(t, err, "the promoted draft is gone")

		// Discard draft at its head
		p, _ = open(edit)
		head = headOf(post("/-/admin/actions/fleet/draft", map[string]any{"files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "# the fleet\ngo: 4\n", "blob": blobOf(p, fleetPath)},
		}}, http.StatusOK))
		post("/-/admin/actions/fleet/draft/discard", map[string]any{"head": strings.Repeat("0", 40)}, http.StatusConflict)
		post("/-/admin/actions/fleet/draft/discard", map[string]any{"head": head}, http.StatusOK)
		p, _ = open(edit)
		assert.Equal(t, []any{"production", ""}, []any{p.Bar.On, p.Bar.Head})

		// Update draft: a clash asks for a choice per file, then takes it
		head = headOf(post("/-/admin/actions/fleet/draft", map[string]any{"files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "# the fleet\ngo: 3\n", "blob": blobOf(p, fleetPath)},
		}}, http.StatusOK))
		e.change("", fleetFile("update", fleetPath, "# the fleet\ngo: 1\n"))
		assert.Equal(t, []any{fleetPath}, post("/-/admin/actions/fleet/draft/update", map[string]any{"head": head}, http.StatusConflict)["conflicts"])
		post("/-/admin/actions/fleet/draft/update", map[string]any{"head": head, "choices": map[string]string{fleetPath: "mine"}}, http.StatusOK)

		// another admin's own draft isn't theirs to open; a task draft someone else drives is read-only to them
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		other := loginUser(t, "user2")
		other.MakeRequest(t, NewRequest(t, "GET", edit), http.StatusForbidden)
		other.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/draft", map[string]any{}), http.StatusForbidden)
		user2.IsAdmin = true
		require.NoError(t, user_model.UpdateUserCols(ctx, user2, "is_admin"))
		t.Cleanup(func() {
			user2.IsAdmin = false
			require.NoError(t, user_model.UpdateUserCols(context.Background(), user2, "is_admin"))
		})
		other.MakeRequest(t, NewRequest(t, "GET", edit+"?draft=drafts/1"), http.StatusNotFound)
		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: e.repo.ID, Index: 9102, Title: "fleet task", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 4, DriverID: 4, Engine: "claude"}
		require.NoError(t, db.Insert(ctx, task))
		taskBase := e.head()
		e.change("anorak/fleet-task", fleetFile("update", fleetPath, "# the fleet\ngo: 2\n"))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: e.repo.ID, CIRepoID: e.repo.ID, Branch: "anorak/fleet-task", BaseSHA: taskBase, State: anorak_model.CIBranchReady}))
		t.Cleanup(func() {
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentCIBranch)))
			_, err := db.DeleteByID[anorak_model.AgentTask](context.Background(), task.ID)
			require.NoError(t, err)
		})
		p, body = open(edit + "?draft=anorak/fleet-task")
		assert.Equal(t, []any{"task", false, "task"}, []any{p.Bar.On, p.Bar.CanSave, p.Bar.ReadOnly})
		assert.Contains(t, body, `data-testid="fleet-switch-task"`)
		post("/-/admin/actions/fleet/draft", map[string]any{"branch": "anorak/fleet-task", "head": p.Bar.Head, "files": []any{
			map[string]any{"path": fleetPath, "op": "update", "content": "go: 9\n", "blob": blobOf(p, fleetPath)},
		}}, http.StatusNotFound)
		post("/-/admin/actions/fleet/draft/discard", map[string]any{"branch": "anorak/fleet-task", "head": p.Bar.Head}, http.StatusNotFound)

		// Save as pull request is gone
		admin.MakeRequest(t, NewRequestWithJSON(t, "POST", "/-/admin/actions/fleet/propose", map[string]any{}), http.StatusNotFound)
	})
}
