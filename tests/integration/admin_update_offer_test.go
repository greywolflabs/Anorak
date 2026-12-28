// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/system"
	"gitea.dev/modules/test"
	"gitea.dev/modules/updatechecker"
	"gitea.dev/routers/web/admin"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakAdminUpdateOffer(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.AppVer, "0.3.0-beta.4")()
	offer := func(version string) {
		rel := &updatechecker.Release{Version: version, Date: "2026-12-30", Notes: "https://docs.anorak.sh/changelog/", Highlights: []string{"<b>Code boxes</b>"}}
		require.NoError(t, system.AppState.Set(t.Context(), &updatechecker.CheckerState{Release: rel}))
	}
	offer("0.3.0-beta.5")

	u2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "user2"})
	u2.IsAdmin = true
	require.NoError(t, user_model.UpdateUserCols(t.Context(), u2, "is_admin"))
	admin1, admin2, admin1Again := loginUser(t, "user1"), loginUser(t, "user2"), loginUser(t, "user1")
	dots := func(s *TestSession) int {
		return NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/explore/repos"), http.StatusOK).Body).Find(".navbar-admin-dot").Length()
	}
	card := func(s *TestSession) *HTMLDoc {
		return NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/-/admin"), http.StatusOK).Body)
	}
	panel := func(s *TestSession) *admin.PanelRelease {
		return DecodeJSON(t, s.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusOK), &admin.PanelCounts{}).Release
	}

	// the dot goes for the admin who opened the panel, in both navbars, and stays for the other; a link from another
	// site to the panel's address clears nothing
	assert.Equal(t, 2, dots(admin1))
	fromElsewhere := NewRequest(t, "GET", "/-/admin/panel").SetHeader("Sec-Fetch-Site", "cross-site").SetHeader("Sec-Fetch-Mode", "navigate").SetHeader("Sec-Fetch-Dest", "document")
	admin1.MakeRequest(t, fromElsewhere, http.StatusOK)
	assert.Equal(t, 2, dots(admin1))
	assert.Equal(t, &admin.PanelRelease{Version: "0.3.0-beta.5", Running: "0.3.0-beta.4", Notes: "https://docs.anorak.sh/changelog/", How: "command"}, panel(admin1))
	assert.Zero(t, dots(admin1))
	assert.Equal(t, 2, dots(admin2))

	// the card's highlights are text; Later puts it off for that admin in every browser, never for another admin or
	// the panel's box
	doc := card(admin1)
	assert.Equal(t, "<b>Code boxes</b>", doc.Find("#admin-update li").Text())
	assert.Equal(t, 0, doc.Find("#admin-update li b").Length())
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.5").SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=9.9.9"), http.StatusBadRequest)
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=nonsense"), http.StatusBadRequest)
	assert.Equal(t, 1, card(admin1).Find("#admin-update").Length(), "only the release offered, or an older one, is put off")
	resp := admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.5"), http.StatusOK)
	assert.Empty(t, resp.Body.String())
	assert.Equal(t, 0, card(admin1Again).Find("#admin-update").Length())
	assert.Equal(t, 1, card(admin2).Find("#admin-update").Length())
	assert.NotNil(t, panel(admin1))

	// a newer release brings both back; a Later from a page still showing the older one doesn't hide it, nor does it
	// bring back a card put off for the newer one
	offer("0.3.0-beta.6")
	assert.Equal(t, 2, dots(admin1Again))
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.5"), http.StatusOK)
	assert.Equal(t, 1, card(admin1).Find("#admin-update").Length())
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.6"), http.StatusOK)
	admin1.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.5"), http.StatusOK)
	assert.Equal(t, 0, card(admin1).Find("#admin-update").Length())

	// nobody else gets any of it
	user4 := loginUser(t, "user4")
	assert.Zero(t, dots(user4))
	user4.MakeRequest(t, NewRequest(t, "GET", "/-/admin"), http.StatusForbidden)
	user4.MakeRequest(t, NewRequest(t, "POST", "/-/admin/update/later?version=0.3.0-beta.6"), http.StatusForbidden)
	assert.Zero(t, NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", "/explore/repos"), http.StatusOK).Body).Find(".navbar-admin-dot").Length())
	user4.MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", "/-/admin/panel"), http.StatusNotFound)

	// nothing when this server runs the newest release, or a dev build
	for _, running := range []string{"0.3.0-beta.6", "0.3.0-beta.6+12-gabcdef"} {
		setting.AppVer = running
		assert.Zero(t, dots(admin2), running)
		assert.Nil(t, panel(admin2), running)
		assert.Equal(t, 0, card(admin2).Find("#admin-update").Length(), running)
	}
}
