// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakRefTriggers: a new branch runs the trigger once for its push and once as created, on its commit with its
// status; deleting it runs it on the default branch's head with no commit status, listed in the trigger's History.
func TestAnorakRefTriggers(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-refs", map[string]string{
			"env.yaml": "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo env\n",
		})
		trigger, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "env", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "env.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{
				{Type: "push", Branches: []string{"preview/**"}}, {Type: "create", Branches: []string{"preview/**"}}, {Type: "delete", Branches: []string{"preview/**"}},
			},
		})
		require.NoError(t, err)
		runs := func(event string) (out []*anorak_model.Run) {
			require.NoError(t, db.GetEngine(t.Context()).Where("repo_id = ? AND trigger_event = ?", codeRepo.ID, event).Asc("id").Find(&out))
			return out
		}
		hasStatus := func(sha string) bool {
			statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, sha, db.ListOptionsAll)
			require.NoError(t, err)
			return slices.ContainsFunc(statuses, func(s *git_model.CommitStatus) bool { return s.Context == "anorak/env" })
		}

		sha := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "preview/x"}, map[string]string{"app.txt": "x"}).Commit.SHA
		require.Eventually(t, func() bool { return len(runs("create")) == 1 }, 10*time.Second, 50*time.Millisecond)
		created := runs("create")[0]
		assert.Equal(t, sha, created.CommitSHA)
		assert.Equal(t, "refs/heads/preview/x", created.Ref)
		assert.False(t, created.NoStatus)
		assert.True(t, hasStatus(sha))
		require.Eventually(t, func() bool { return len(runs("push")) == 1 }, 10*time.Second, 50*time.Millisecond)
		assert.Equal(t, sha, runs("push")[0].CommitSHA, "a trigger with push and create runs once for each, as in Actions")

		token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		main := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+codeRepo.FullName()+"/branches/main").AddTokenAuth(token), http.StatusOK), &api.Branch{})
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/"+codeRepo.FullName()+"/branches/preview/x").AddTokenAuth(token), http.StatusNoContent)
		require.Eventually(t, func() bool { return len(runs("delete")) == 1 }, 10*time.Second, 50*time.Millisecond)
		deleted := runs("delete")[0]
		assert.Equal(t, main.Commit.ID, deleted.CommitSHA)
		assert.Equal(t, "refs/heads/main", deleted.Ref)
		assert.True(t, deleted.NoStatus)
		assert.False(t, hasStatus(main.Commit.ID), "an event without a commit of its own posts no status")
		unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerHistory{TriggerID: trigger.ID, Action: anorak_model.TriggerHistoryEvent, RunID: deleted.ID})
	})
}
