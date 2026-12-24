// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	issue_service "gitea.dev/services/issue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakEventValues: a pipeline file's if: and inputs: under an event, for a file called with settings and one
// dispatched with them. The comment's text reaches both as text, never as an expression.
func TestAnorakEventValues(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		file := func(event string) string {
			return `on:
  issue_comment:
    types: [created]
    if: startsWith(github.event.comment.body, '/deploy') && github.event.sender_can_write
    inputs:
      environment: ${{ github.event.command.args }}
      note: ${{ github.event.comment.body }}
  ` + event + `:
    inputs:
      environment:
        type: string
        required: true
      note:
        type: string
jobs:
  job:
    runs-on: ubuntu-latest
    steps:
      - run: echo
`
		}
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-values", map[string]string{"called.yaml": file("workflow_call"), "dispatched.yaml": file("workflow_dispatch")})
		require.NoError(t, anorak_service.LinkCIRepo(t.Context(), user2, codeRepo, ciRepo))
		issue := &issues_model.Issue{RepoID: codeRepo.ID, Repo: codeRepo, Title: "release", PosterID: user2.ID, Poster: user2}
		require.NoError(t, issue_service.NewIssue(t.Context(), codeRepo, issue, nil, nil, nil, nil))
		comment := func(user, body string) {
			token := getUserToken(t, user, auth_model.AccessTokenScopeWriteIssue)
			req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/issues/%d/comments", codeRepo.FullName(), issue.Index), &api.CreateIssueCommentOption{Body: body}).AddTokenAuth(token)
			MakeRequest(t, req, http.StatusCreated)
		}
		comment("user4", "/deploy prod")
		comment("user2", "looks good")
		unittest.AssertNotExistsBean(t, &anorak_model.Run{RepoID: codeRepo.ID})

		const body = "/deploy it's ${{ github.repository }}"
		comment("user2", body)
		want := map[string]any{"environment": "it's ${{ github.repository }}", "note": body}
		inputsOf := func(payload string) map[string]any {
			var p struct {
				Inputs map[string]any `json:"inputs"`
			}
			require.NoError(t, json.Unmarshal([]byte(payload), &p))
			return p.Inputs
		}
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: codeRepo.ID, File: "called.yaml"})
		for user, sees := range map[string]bool{"user2": true, "user4": false} {
			page := loginUser(t, user).MakeRequest(t, NewRequestf(t, "GET", "/%s/triggers/%d/history", codeRepo.FullName(), trigger.ID), http.StatusOK).Body.String()
			assert.Equal(t, sees, strings.Contains(page, "github.event.command.args"), "%s: a setting's value, also one the event fills, shows only to those who may run it", user)
		}

		var runs []*anorak_model.Run
		require.NoError(t, db.GetEngine(t.Context()).Where("repo_id = ?", codeRepo.ID).Find(&runs))
		require.Len(t, runs, 2)
		for _, run := range runs {
			assert.Equal(t, want, run.Params)
			f := unittest.AssertExistsAndLoadBean(t, &anorak_model.RunFile{RunID: run.ID})
			if run.PipelinePath == "called.yaml" {
				caller := &actions_model.ActionRunJob{}
				require.Eventually(t, func() bool {
					has, err := db.GetEngine(t.Context()).Where("run_id = ? AND call_payload <> ''", f.ActionRunID).Get(caller)
					return err == nil && has
				}, 10*time.Second, 50*time.Millisecond)
				assert.Equal(t, want, inputsOf(caller.CallPayload))
				continue
			}
			actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: f.ActionRunID})
			assert.Equal(t, want, inputsOf(actionRun.EventPayload))
			assert.Contains(t, actionRun.EventPayload, `"command":{`, "the event's own fields stay beside the settings")
		}
	})
}
