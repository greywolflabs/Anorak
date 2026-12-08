// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelineStartsOn opens the Starts on page of a pipeline of user2/son's own store.
func TestAnorakPipelineStartsOn(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		owner := loginUser(t, "user2")
		code, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "son", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		if !code.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		store, _, err := anorak_service.EnsureOwnStore(ctx, user2, code)
		require.NoError(t, err)
		const job = "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		require.NoError(t, createOrReplaceFileInBranch(user2, store, "build.yaml", "main", "on:\n  push:\n    branches: [main]\n  pull_request:\nanorak:\n  cancel-older: true\n"+job))
		require.NoError(t, createOrReplaceFileInBranch(user2, store, "lib.yaml", "main", "on: workflow_call\n"+job))
		rows, err := anorak_model.ListFileTriggers(ctx, code.ID, store.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1)

		page := owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines/build.yaml/~on"), http.StatusOK)
		raw, ok := NewHTMLParser(t, page.Body).Find("#pb-starts-on").Attr("data-editor")
		require.True(t, ok)
		var editor struct {
			Rule struct {
				Status      string `json:"status"`
				CancelOlder bool   `json:"cancel_older"`
			} `json:"rule"`
			Switch struct {
				On   bool   `json:"on"`
				Can  bool   `json:"can"`
				Link string `json:"link"`
			} `json:"switch"`
			Events []struct {
				Name string `json:"name"`
			} `json:"events"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &editor))
		assert.Equal(t, "build", editor.Rule.Status)
		assert.True(t, editor.Rule.CancelOlder)
		assert.True(t, editor.Switch.On)
		assert.True(t, editor.Switch.Can)
		assert.Contains(t, fmt.Sprint(editor.Events), "drive", "every event a pipeline can start on")

		list := owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines?file=build.yaml"), http.StatusOK).Body.String()
		assert.Contains(t, list, "Push: main · Pull request", "the list says what starts it")
		assert.Contains(t, list, "not started", "lib.yaml starts nothing")
		assert.Contains(t, list, "build.yaml/~on", "the graph's first card opens the page")

		assert.Equal(t, "/"+code.FullName()+"/pipelines/build.yaml/~on",
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+store.FullName()+"/pipelines/build.yaml/~on"), http.StatusFound).Header().Get("Location"), "the store's own address opens its repository's")
		shared := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID})
		_, err = anorak_model.AddCILink(ctx, 1, shared.ID, 2) // user2/repo1 links the store as a shared pipeline repo: not its own
		require.NoError(t, err)
		owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines/build.yaml/~on?ci="+url.QueryEscape(store.FullName())), http.StatusFound) // another repo's store: its own tab

		reader := loginUser(t, "user4") // reads the public repository, can't flip the switch
		readerPage := reader.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines/build.yaml/~on"), http.StatusOK)
		raw, _ = NewHTMLParser(t, readerPage.Body).Find("#pb-starts-on").Attr("data-editor")
		require.NoError(t, json.Unmarshal([]byte(raw), &editor))
		assert.False(t, editor.Switch.Can)
		reader.MakeRequest(t, NewRequest(t, "POST", editor.Switch.Link+"disable"), http.StatusNotFound)

		owner.MakeRequest(t, NewRequest(t, "POST", editor.Switch.Link+"disable"), http.StatusOK)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: rows[0].ID}).Enabled, "the On switch works at once")
		assert.True(t, strings.HasPrefix(editor.Switch.Link, "/"+code.FullName()+"/triggers/"))
	})
}
