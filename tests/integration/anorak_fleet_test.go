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
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakFleetPage shows the empty state with no fleet repository, then the instance fleet's repository with the
// runner templates on its default branch.
func TestAnorakFleetPage(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.Fleet))) })
		admin, owner := loginUser(t, "user1"), loginUser(t, "user2")
		const page = "/-/admin/actions/fleet"
		show := func() string { return admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String() }
		push := func(files ...*files_service.ChangeRepoFile) {
			_, err := files_service.ChangeRepoFiles(ctx, repo, user2, &files_service.ChangeRepoFilesOptions{OldBranch: repo.DefaultBranch, Files: files})
			require.NoError(t, err)
		}
		file := func(op, path, content string) *files_service.ChangeRepoFile {
			return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
		}

		owner.MakeRequest(t, NewRequest(t, "GET", page), http.StatusForbidden)
		body := show()
		assert.Contains(t, body, "No fleet yet")
		assert.Contains(t, body, `href="/-/admin/actions/fleet/edit">`, "Write templates opens the Edit tab")
		assert.NotContains(t, body, "pipeline repositor", "no picker, no pipeline repository needed")
		admin.MakeRequest(t, NewRequestWithValues(t, "POST", page, map[string]string{"repo_id": "1"}), http.StatusMethodNotAllowed)

		require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, repo.ID))
		body = show()
		assert.NotContains(t, body, "No fleet yet")
		assert.Contains(t, body, "has no templates yet. No fleet is applied yet.")
		assert.Contains(t, body, "hidden from lists")
		assert.Regexp(t, `production: version [0-9]+`, body)
		assert.Contains(t, body, "Clone the fleet repository")
		assert.Contains(t, body, repo.CloneLink(ctx, nil).HTTPS)

		// the one-time line about the move at upgrade, until dismissed; a failed move says why
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedHow: anorak_model.FleetMovedCopied, MovedFrom: "org3/ci"}, "moved_how", "moved_from"))
		assert.Contains(t, show(), "The fleet moved into its own hidden repository, user2/repo1. org3/ci keeps its pipelines")
		admin.MakeRequest(t, NewRequest(t, "POST", page+"/moved/dismiss"), http.StatusSeeOther)
		assert.NotContains(t, show(), "moved into its own hidden repository")
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MoveError: "the old repo moved on"}, "move_error"))
		assert.Contains(t, show(), "until the next start tries again: the old repo moved on")
		require.NoError(t, anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{}, "move_error"))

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
	})
}
