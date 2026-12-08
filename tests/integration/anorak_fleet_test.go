// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetSetting saves the instance fleet's CI repo on the admin Fleet page, which checks the runner templates
// on its default branch.
func TestAnorakFleetSetting(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
		ctx := t.Context()
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, repo.ID))
		t.Cleanup(func() {
			require.NoError(t, anorak_model.UnmarkPipelineRepo(context.Background(), repo.ID))
			require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.Fleet)))
		})
		admin, owner := loginUser(t, "user1"), loginUser(t, "user2")
		const page = "/-/admin/actions/fleet"
		save := func(repoID string) string {
			admin.MakeRequest(t, NewRequestWithValues(t, "POST", page, map[string]string{"repo_id": repoID}), http.StatusSeeOther)
			flash := admin.GetCookieFlashMessage()
			return flash.SuccessMsg + flash.ErrorMsg
		}
		show := func() string { return admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String() }
		fleetRepoID := func() int64 {
			id, err := anorak_model.GetFleetRepoID(ctx, 0)
			require.NoError(t, err)
			return id
		}
		push := func(files ...*files_service.ChangeRepoFile) {
			_, err := files_service.ChangeRepoFiles(ctx, repo, user2, &files_service.ChangeRepoFilesOptions{OldBranch: repo.DefaultBranch, Files: files})
			require.NoError(t, err)
		}
		file := func(op, path, content string) *files_service.ChangeRepoFile {
			return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
		}

		owner.MakeRequest(t, NewRequest(t, "GET", page), http.StatusForbidden)
		assert.Equal(t, "Pick a pipeline repository.", save("1"))
		assert.Zero(t, fleetRepoID())

		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo))
		assert.Contains(t, show(), `<option value="1">user2/repo1</option>`)
		assert.Equal(t, "The fleet repository is saved.", save("1"))
		assert.EqualValues(t, 1, fleetRepoID())
		body := show()
		assert.Contains(t, body, `<option value="1" selected>user2/repo1</option>`)
		assert.Contains(t, body, "has no templates yet. No fleet is applied yet.")
		assert.Equal(t, 1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetRepoSet}))
		owner.MakeRequest(t, NewRequestWithValues(t, "POST", page, map[string]string{"repo_id": "0"}), http.StatusForbidden)
		assert.EqualValues(t, 1, fleetRepoID(), "a non-admin changes nothing")

		push(file("create", "runners/fleet.yaml", "go: 2\n"),
			file("create", "runners/templates/go.yaml", "labels: [go]\nimage: {from: golang:1.27}\n"),
			file("create", "runners/templates/bad.yaml", "labels: [bad]\nimage: {from: Bad}\n"))
		body = show()
		assert.Contains(t, body, "has problems. Fix them in the repository or on the Edit tab")
		assert.Contains(t, body, "runners/templates/bad.yaml:2: image.from: must be an image reference like golang:1.27")
		push(file("delete", "runners/templates/bad.yaml", ""))
		assert.Contains(t, show(), `<span class="fl-n">go</span><span>new, 2 runners</span>`)
		fragment := admin.MakeRequest(t, NewRequest(t, "GET", page+"?refresh=1"), http.StatusOK).Body.String()
		assert.True(t, strings.HasPrefix(fragment, `<div id="fleet-status"`), "the page's poll gets the status part only")
		assert.NotContains(t, fragment, "<html")
		push(file("update", "runners/fleet.yaml", "go: 3\n"))
		assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", page+"?refresh=1"), http.StatusOK).Body.String(), `<span>new, 3 runners</span>`, "and sees a push without a reload")

		assert.Equal(t, "The instance has no fleet repository now.", save("0"))
		assert.Zero(t, fleetRepoID())
		assert.Equal(t, 1, unittest.GetCount(t, &audit_model.Event{Action: audit_model.SystemAnorakFleetRepoClear}))
	})
}
