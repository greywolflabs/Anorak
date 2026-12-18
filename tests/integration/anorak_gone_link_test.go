// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"strings"
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	user_service "gitea.dev/services/user"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakGoneLinkPage opens pages a phone notification links to after they're gone: each says so the same way, a
// deleted task, a deleted repo, a private one and a renamed private owner alike, and links Home.
func TestAnorakGoneLinkPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	outsider := loginUser(t, "user4")
	page := func(s *TestSession, path string) string {
		req := NewRequest(t, "GET", path).SetHeader("Accept", "text/html")
		if s == nil {
			return MakeRequest(t, req, http.StatusNotFound).Body.String()
		}
		return s.MakeRequest(t, req, http.StatusNotFound).Body.String()
	}
	for _, path := range []string{"/user2/repo1/agents/9999", "/user2/no-such-repo/agents/1", "/user2/repo2/issues/1", "/user2/repo1/pulls/9999"} {
		body := page(outsider, path)
		assert.Contains(t, body, "may have been deleted", path)
		assert.Contains(t, body, `href="/">Go to Home</a>`, path)
	}
	assert.NotContains(t, page(outsider, "/user2/repo1/src/branch/no-such-branch"), "may have been deleted", "other pages keep the plain 404")
	plain := outsider.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/9999"), http.StatusNotFound).Body.String()
	assert.Equal(t, "Not found.\n", plain, "not a browser: no page")

	org := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "privated_org"})
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	require.NoError(t, user_service.RenameUser(t.Context(), org, "privated_org_renamed", admin))
	renamed, never := page(nil, "/privated_org/any/agents/1"), page(nil, "/no-such-owner/any/agents/1")
	assert.Contains(t, renamed, "may have been deleted", "signed out, the old name of a private owner")
	assert.NotContains(t, renamed, "privated_org_renamed", "nothing says where it went")
	assert.Equal(t, strings.Count(never, "may have been deleted"), strings.Count(renamed, "may have been deleted"))

	defer test.MockVariableValue(&setting.AppSubURL, "/sub")()
	assert.Contains(t, page(outsider, "/user2/repo1/agents/9999"), `href="/sub/">Go to Home</a>`)
}
