// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var inviteLinkRE = regexp.MustCompile(`/user/invite/([A-Za-z0-9_-]{43})`)

func TestInvites(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Service.DisableRegistration, true)()
	const invitesURL = "/-/admin/users/invites"
	const password = "Join-the-team!1"
	admin := loginUser(t, "user1")
	newInvite := func(email string) string {
		resp := admin.MakeRequest(t, NewRequestWithValues(t, "POST", invitesURL+"/new", map[string]string{"email": email, "days": "7"}), http.StatusOK)
		m := inviteLinkRE.FindStringSubmatch(resp.Body.String())
		require.Len(t, m, 2, "the new link is shown once")
		return "/user/invite/" + m[1]
	}
	join := func(link, email, name string) int {
		return MakeRequest(t, NewRequestWithValues(t, "POST", link, map[string]string{
			"email": email, "user_name": name, "password": password, "retype": password,
		}), NoExpectedStatus).Code
	}

	loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", invitesURL), http.StatusForbidden)
	link := newInvite("friend@example.com")
	resp := admin.MakeRequest(t, NewRequest(t, "GET", invitesURL), http.StatusOK)
	assert.NotContains(t, resp.Body.String(), link, "only the hash is kept")
	MakeRequest(t, NewRequestWithValues(t, "POST", "/user/sign_up", map[string]string{
		"user_name": "walkin", "email": "walkin@example.com", "password": password, "retype": password,
	}), http.StatusForbidden)

	resp = MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK)
	assert.Equal(t, "no-referrer", resp.Header().Get("Referrer-Policy"))
	assert.Contains(t, resp.Body.String(), `value="friend"`, "the username suggested from the locked email")
	req := NewRequestWithValues(t, "POST", link, map[string]string{"user_name": "x", "password": password, "retype": password})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	MakeRequest(t, req, http.StatusForbidden)
	assert.Equal(t, http.StatusOK, join(link, "", "user2"), "a taken name is shown as an error")
	MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK) // and the link still works
	assert.Equal(t, http.StatusSeeOther, join(link, "other@example.com", ""), "signed in")
	friend := unittest.AssertExistsAndLoadBean(t, &user_model.User{Name: "friend"})
	assert.Equal(t, "friend@example.com", friend.Email, "the invite's email, whatever was posted")
	assert.True(t, friend.IsActive)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Invite{UsedByID: friend.ID})
	MakeRequest(t, NewRequest(t, "GET", link), http.StatusGone)
	assert.Equal(t, http.StatusGone, join(link, "friend2@example.com", "friend2"))
	unittest.AssertNotExistsBean(t, &user_model.User{Name: "friend2"})

	raced := newInvite("")
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for n := range codes {
		wg.Go(func() { codes[n] = join(raced, fmt.Sprintf("racer%d@example.com", n), fmt.Sprintf("racer%d", n)) })
	}
	wg.Wait()
	assert.ElementsMatch(t, []int{http.StatusSeeOther, http.StatusGone}, codes, "one account per link")

	revoked := newInvite("")
	invites, err := anorak_model.ListInvites(t.Context())
	require.NoError(t, err)
	admin.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/%d/revoke", invitesURL, invites[0].ID)), http.StatusOK)
	MakeRequest(t, NewRequest(t, "GET", revoked), http.StatusGone)

	_, expired, err := anorak_model.CreateInvite(t.Context(), 1, "", 0)
	require.NoError(t, err)
	resp = MakeRequest(t, NewRequest(t, "GET", "/user/invite/"+expired), http.StatusGone)
	assert.Contains(t, resp.Body.String(), "has expired")

	for range 20 {
		MakeRequest(t, NewRequest(t, "GET", "/user/invite/not-a-real-token"), http.StatusNotFound)
	}
	MakeRequest(t, NewRequest(t, "GET", "/user/invite/not-a-real-token"), http.StatusTooManyRequests)
}
