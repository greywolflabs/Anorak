// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type agentLanguages struct {
	Name      string         `json:"name"`
	Languages []string       `json:"languages"`
	Icons     map[string]int `json:"icons"`
	SVGs      []string       `json:"svgs"`
}

// TestAnorakAgentLanguages: the code box menu gets a repository's languages biggest first and one icon per plain file
// name, only when the doer may read its code; a project lists none.
func TestAnorakAgentLanguages(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		for i, lang := range []string{"other", "Go", "Shell", "Dockerfile", "Fancy"} { // stored in any order, read by size
			require.NoError(t, db.Insert(ctx, &repo_model.LanguageStat{RepoID: 1, Language: lang, Size: int64([]int{900, 500, 100, 50, 700}[i])}))
		}
		session := loginUser(t, "user2")
		files := "x.go," + strings.Repeat("x.go,", 3) + "Dockerfile,x.txt,a/b.go,..\\c.go,bad\x01.go," + strings.Repeat("y", 101)
		got := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/languages?"+url.Values{"files": {files}}.Encode()), http.StatusOK), &agentLanguages{})
		assert.Equal(t, "repo1", got.Name)
		assert.Equal(t, []string{"Fancy", "Go", "Shell", "Dockerfile"}, got.Languages)
		assert.Len(t, got.Icons, 3, "each plain name once, no paths, control characters or long names")
		assert.Len(t, got.SVGs, 3)
		assert.Contains(t, got.SVGs[got.Icons["Dockerfile"]], "svg-mfi-docker")
		assert.Contains(t, got.SVGs[got.Icons["x.go"]], "svg-mfi-go")

		many := strings.Repeat("a.go,", 3000) // over the query's limit: cut, not refused
		session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/languages?"+url.Values{"files": {many}}.Encode()), http.StatusOK)

		enableAnorakAgents(t, 2)
		loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/agents/languages"), http.StatusNotFound) // may not read it

		code := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeCode})
		_, err := db.DeleteByID[repo_model.RepoUnit](ctx, code.ID)
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Insert(ctx, code)) }()
		session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/languages"), http.StatusNotFound) // its code can't be read

		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
		project := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/projects", api.CreateAgentProjectOption{Name: "Notes"}).AddTokenAuth(token), http.StatusCreated), &api.Repository{})
		require.NoError(t, db.Insert(ctx, &repo_model.LanguageStat{RepoID: project.ID, Language: "Go", Size: 10}))
		got = DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/agents/languages?files=x.go", project.FullName)), http.StatusOK), &agentLanguages{})
		assert.Empty(t, got.Languages, "a project has no code")
		assert.Len(t, got.Icons, 1)
	})
}
