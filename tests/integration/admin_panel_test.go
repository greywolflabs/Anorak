// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/routers/web/admin"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminPanel(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	admin1 := loginUser(t, "user1")
	resp := admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusOK)
	assert.Equal(t, "no-store", resp.Header().Get("Cache-Control"))
	counts := DecodeJSON(t, resp, &admin.PanelCounts{})
	assert.Equal(t, user_model.CountUsers(t.Context(), nil), counts.Users)
	assert.EqualValues(t, unittest.GetCount(t, &user_model.User{Type: user_model.UserTypeOrganization}), counts.Orgs)

	// both copies of the navbar, lit on the admin pages
	cogs := NewHTMLParser(t, admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/users"), http.StatusOK).Body).Find(".navbar-admin")
	assert.Equal(t, 2, cogs.Length())
	assert.Equal(t, 2, cogs.Filter(".active").Length())
	page := NewHTMLParser(t, admin1.MakeRequest(t, NewRequest(t, "GET", "/explore/repos"), http.StatusOK).Body)
	assert.Equal(t, 0, page.Find(".navbar-admin.active").Length())
	assert.Equal(t, 1, page.Find("#admin-panel").Length())

	user2 := loginUser(t, "user2")
	user2.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusNotFound)
	page = NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/explore/repos"), http.StatusOK).Body)
	assert.Equal(t, 0, page.Find(".navbar-admin, #admin-panel").Length())

	MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusNotFound)

	// an admin's session gets the same account checks as every page: here, a password to change first
	u := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user1"})
	u.MustChangePassword = true
	require.NoError(t, user_model.UpdateUserCols(t.Context(), u, "must_change_password"))
	admin1.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusSeeOther)
}
