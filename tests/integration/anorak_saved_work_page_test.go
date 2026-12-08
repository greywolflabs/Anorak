// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/storage"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSavedWorkPage lists and downloads saved agent work for whoever may see it, on the page and through the
// API: admins see everyone's, a person their own while they can read the code, a reader without either sees none, and
// the AI sub-menu links the page only for those who see some.
func TestAnorakSavedWorkPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	bundles := map[int64][]byte{}
	save := func(userID int64, op string) *anorak_model.AgentSave {
		content := []byte("bundle of user " + op)
		path := "test/" + op + ".bundle"
		_, err := storage.AnorakSavedWork.Save(path, bytes.NewReader(content), int64(len(content)))
		require.NoError(t, err)
		s := &anorak_model.AgentSave{
			Operation: op, SubjectKey: op, OwnerID: 2, RepoID: 1, HostID: 1, UserID: userID, OSUser: "anorak-u", OSUID: 1002, Kind: agent.WorkspaceBuild,
			Task: 3, Gen: 1, Reason: agent.SaveRetired, State: anorak_model.SaveComplete, Tasks: []int64{3}, Size: int64(len(content)), Checksum: "abc",
			StoragePath: path, Manifest: &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceBuild, Branch: "task/3-fix", Head: "0123456789abcdef0123456789abcdef01234567"},
		}
		require.NoError(t, db.Insert(ctx, s))
		bundles[s.ID] = content
		return s
	}
	owners, authors := save(2, "01a1eb52-d2a5-71c2-82d5-86848515dcd1"), save(4, "01a1eb52-d2a5-71c2-82d5-86848515dcd2")
	const page = "/user2/repo1/agents/saved"

	admin, author, reader := loginUser(t, "user2"), loginUser(t, "user4"), loginUser(t, "user5")
	body := admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	assert.Contains(t, body, fmt.Sprintf("/agents/saved/%d/download", owners.ID))
	assert.Contains(t, body, fmt.Sprintf("/agents/saved/%d/download", authors.ID), "admins see everyone's")
	assert.Contains(t, body, "task/3-fix")
	body = author.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	assert.Contains(t, body, fmt.Sprintf("/agents/saved/%d/download", authors.ID))
	assert.NotContains(t, body, fmt.Sprintf("/agents/saved/%d/download", owners.ID), "a person sees their own")
	assert.Contains(t, author.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), `href="/user2/repo1/agents/saved"`)
	assert.Equal(t, bundles[authors.ID], author.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/download", page, authors.ID)), http.StatusOK).Body.Bytes())
	author.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/download", page, owners.ID)), http.StatusNotFound)

	assert.Contains(t, reader.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "no saved work here that you can see")
	assert.NotContains(t, reader.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), `href="/user2/repo1/agents/saved"`)
	reader.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d/download", page, authors.ID)), http.StatusNotFound)

	token := getUserToken(t, "user4", auth_model.AccessTokenScopeReadRepository)
	list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents/saved").AddTokenAuth(token), http.StatusOK), &[]api.AgentSavedWork{})
	require.Len(t, *list, 1)
	assert.Equal(t, authors.ID, (*list)[0].ID)
	MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/saved/%d", owners.ID)).AddTokenAuth(token), http.StatusNotFound)
	got := MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/saved/%d/download", authors.ID)).AddTokenAuth(token), http.StatusOK)
	assert.Equal(t, bundles[authors.ID], got.Body.Bytes())

	adminToken := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
	resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents/saved?limit=1").AddTokenAuth(adminToken), http.StatusOK)
	assert.Equal(t, []int64{authors.ID}, savedIDs(t, resp), "newest first")
	link := resp.Header().Get("Link")
	require.Contains(t, link, fmt.Sprintf("before=%d", authors.ID))
	resp = MakeRequest(t, NewRequest(t, "GET", strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`)).AddTokenAuth(adminToken), http.StatusOK)
	assert.Equal(t, []int64{owners.ID}, savedIDs(t, resp))
	assert.Empty(t, resp.Header().Get("Link"), "the last page links none")

	// the author loses read access: the repo goes private without them
	_, err := db.GetEngine(ctx).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	author.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/saved/%d/download", authors.ID)).AddTokenAuth(token), http.StatusNotFound)
}

func savedIDs(t *testing.T, resp *httptest.ResponseRecorder) (ids []int64) {
	for _, s := range *DecodeJSON(t, resp, &[]api.AgentSavedWork{}) {
		ids = append(ids, s.ID)
	}
	return ids
}
