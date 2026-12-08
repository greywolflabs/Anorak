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
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakTriggerWebhook: a shared pipeline's webhook URL is shown once on its page, a POST to it starts the trigger with
// the body's inputs, and Regenerate stops the old URL.
func TestAnorakTriggerWebhook(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-hook", map[string]string{
			"deploy.yaml": "on:\n  workflow_dispatch:\n    inputs:\n      env:\n        type: choice\n        options: [staging, prod]\n        default: staging\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo deploy\n",
		})
		trigger, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "deploy", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "deploy.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "repository_dispatch"}},
		})
		require.NoError(t, err)
		session := loginUser(t, user2.Name)
		page := fmt.Sprintf("/%s/pipelines/shared/%d", codeRepo.FullName(), trigger.ID)
		shownURL := func() (full, masked string) {
			doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
			full, _ = doc.Find(".pipeline-webhook-new input").Attr("value")
			masked, _ = doc.Find(".pipeline-webhook-masked").Attr("value")
			return full, masked
		}
		full, masked := shownURL()
		require.Empty(t, full, "no URL until one is made")
		require.Empty(t, masked)

		session.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/triggers/%d/webhook", codeRepo.FullName(), trigger.ID)), http.StatusOK)
		hookURL, _ := shownURL()
		require.True(t, anorak_service.IsNewWebhookURL(hookURL), hookURL)
		full, masked = shownURL()
		assert.Empty(t, full, "shown once")
		assert.True(t, strings.HasSuffix(masked, hookURL[len(hookURL)-4:]), masked)
		path := "/" + anorak_service.WebhookURLPath + hookURL[len(hookURL)-40:]

		var res struct {
			Code  string `json:"code"`
			RunID int64  `json:"run_id"`
		}
		resp := MakeRequest(t, NewRequestWithBody(t, "POST", path, strings.NewReader(`{"inputs": {"env": "prod"}, "status": "down"}`)), http.StatusAccepted)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &res))
		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: res.RunID, TriggerID: trigger.ID})
		assert.Equal(t, "repository_dispatch", run.TriggerEvent)
		assert.True(t, run.NoStatus)
		assert.Zero(t, run.TriggerUserID, "nobody starts it")
		assert.Equal(t, "prod", run.Params["env"])
		unittest.AssertExistsAndLoadBean(t, &anorak_model.TriggerHistory{TriggerID: trigger.ID, Action: anorak_model.TriggerHistoryEvent, RunID: run.ID})

		MakeRequest(t, NewRequestWithBody(t, "POST", path, strings.NewReader(`{"inputs": {"env": "qa"}}`)), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithBody(t, "POST", path, strings.NewReader(`{"ref": "nope"}`)), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithBody(t, "POST", path, strings.NewReader("{"+strings.Repeat(" ", anorak_service.MaxWebhookBody)+"}")), http.StatusRequestEntityTooLarge)
		MakeRequest(t, NewRequest(t, "GET", path), http.StatusMethodNotAllowed)
		MakeRequest(t, NewRequest(t, "POST", "/"+anorak_service.WebhookURLPath+strings.Repeat("0", 40)), http.StatusNotFound)

		session.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/triggers/%d/webhook", codeRepo.FullName(), trigger.ID)), http.StatusOK)
		newURL, _ := shownURL()
		require.NotEqual(t, hookURL, newURL)
		MakeRequest(t, NewRequest(t, "POST", path), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "POST", "/"+anorak_service.WebhookURLPath+newURL[len(newURL)-40:]), http.StatusAccepted)
		count, err := db.GetEngine(t.Context()).Where("trigger_id = ?", trigger.ID).Count(new(anorak_model.Run))
		require.NoError(t, err)
		assert.EqualValues(t, 2, count)
	})
}
