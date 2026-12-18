// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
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

// TestAnorakLinkedPipelines: two code repos link one pipeline repo, one of them already using a file of it by hand.
func TestAnorakLinkedPipelines(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const job = "jobs:\n  b:\n    runs-on: x\n    steps: [{run: make}]\n"
		a, ci, _ := newAnorakRepos(t, user2, "linked", map[string]string{"build.yaml": "on: push\n" + job, "lib.yaml": "on: workflow_call\n" + job})
		b, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "linked-b", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		if !b.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: b.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		rows := func(code *repo_model.Repository) map[string]*anorak_model.Trigger {
			list, err := anorak_model.ListFileTriggers(ctx, code.ID, ci.ID)
			require.NoError(t, err)
			out := map[string]*anorak_model.Trigger{}
			for _, r := range list {
				out[r.File] = r
			}
			return out
		}

		use, err := anorak_service.CreateTrigger(ctx, a, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "mine", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "build.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "pull_request"}},
		})
		require.NoError(t, err)
		require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, a, ci))
		require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, b, ci))
		assert.Equal(t, []string{"lib.yaml"}, slices.Sorted(maps.Keys(rows(a))), "the file used by hand keeps its own use")
		got := rows(b)
		require.Len(t, got, 2)
		assert.Equal(t, "push", got["build.yaml"].Events[0].Type)
		assert.True(t, got["build.yaml"].Enabled)
		assert.Equal(t, "workflow_dispatch", got["lib.yaml"].Events[0].Type, "only ▶ Run now starts it")

		sess := loginUser(t, "user2")
		startsIn := func() map[string]startsInCard {
			raw, ok := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines/build.yaml/~on"), http.StatusOK).Body).Find("#pb-starts-on").Attr("data-editor")
			require.True(t, ok)
			var editor struct {
				StartsIn []startsInCard `json:"starts_in"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &editor))
			out := map[string]startsInCard{}
			for _, r := range editor.StartsIn {
				out[r.Repo] = r
			}
			return out
		}
		in := startsIn()
		require.Len(t, in, 2)
		assert.Equal(t, "mine", in[a.FullName()].Blocked)
		assert.True(t, in[b.FullName()].On)
		toLinked := in[a.FullName()].ToLinked
		require.NotEmpty(t, toLinked)

		sess.MakeRequest(t, NewRequest(t, "POST", toLinked), http.StatusOK)
		unittest.AssertNotExistsBean(t, &anorak_model.Trigger{ID: use.ID})
		assert.Contains(t, rows(a), "build.yaml", "Switch to linked makes the linked row")
		assert.Empty(t, startsIn()[a.FullName()].Blocked)

		require.NoError(t, createOrReplaceFileInBranch(user2, ci, "test.yaml", "main", "on: push\n"+job))
		assert.Contains(t, rows(a), "test.yaml", "a save reaches every linked repo")
		assert.Contains(t, rows(b), "test.yaml")

		_, err = anorak_model.RemoveCILink(ctx, b.ID, ci.ID) // as if the unlink had stopped before removing the rows
		require.NoError(t, err)
		require.NoError(t, anorak_service.ReconcileStartRules(ctx))
		assert.Empty(t, rows(b), "the periodic check removes an unlinked repo's rows")
		assert.Len(t, rows(a), 3)
		n, err := db.GetEngine(ctx).Where("repo_id = ?", b.ID).Count(new(anorak_model.LinkSync))
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

type startsInCard struct {
	Repo     string `json:"repo"`
	On       bool   `json:"on"`
	Blocked  string `json:"blocked"`
	ToLinked string `json:"to_linked"`
}
