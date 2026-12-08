// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakChatAttachments: the driver uploads files to a task and sends them with a message, or with a new task's
// first instruction, which links them to the task for its readers; until then only they hold them, and a file is sent
// once.
func TestAnorakChatAttachments(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	post := func(path, key string, body any, status int) map[string]any {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", path, body)
		req.SetHeader("Idempotency-Key", key)
		return DecodeJSON(t, user2.MakeRequest(t, req, status), map[string]any{})
	}
	created := post("/user2/repo1/agents", "create", api.CreateAgentTaskOption{Title: "Fix the logo", BaseBranch: "master", Engine: "claude", Text: "plan it"}, http.StatusCreated)
	task := fmt.Sprintf("agents/%v", created["index"])
	base := "/user2/repo1/" + task
	post(base+"/stop", "stop", nil, http.StatusOK) // waiting on its driver, who may send a message
	head := func() int64 {
		var st struct {
			Task api.AgentTask `json:"task"`
		}
		return DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", base+"/state"), http.StatusOK), &st).Task.HeadSeq
	}

	logo := testCreateAttachment(t, user2, "/user2/repo1", task, "logo.png", []byte("\x89PNG fake"), http.StatusOK)
	require.NotEmpty(t, logo)
	testCreateAttachment(t, user4, "/user2/repo1", task, "x.png", []byte("x"), http.StatusForbidden) // not the driver
	MakeRequest(t, NewRequest(t, "GET", base+"/attachments/"+logo), http.StatusNotFound)             // not sent yet
	gone := testCreateAttachment(t, user2, "/user2/repo1", task, "draft.txt", []byte("draft"), http.StatusOK)
	user2.MakeRequest(t, NewRequest(t, "POST", base+"/attachments/"+gone+"/remove"), http.StatusNoContent)

	post(base+"/messages", "m1", api.AgentMessageOption{Text: "make it blue", Mode: "plan", AfterSeq: head(), Attachments: []string{logo}}, http.StatusOK)
	type eventOf struct {
		Kind string `json:"kind"`
		Data struct {
			Attachments []agent.AttachmentRef `json:"attachments"`
		} `json:"data"`
	}
	events := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/events?after=0"), http.StatusOK), &struct {
		Events []eventOf `json:"events"`
	}{}).Events
	i := slices.IndexFunc(events, func(e eventOf) bool { return e.Kind == "message.user" })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []agent.AttachmentRef{{ID: logo, Name: "logo.png", Size: 9}}, events[i].Data.Attachments)
	assert.Equal(t, "\x89PNG fake", MakeRequest(t, NewRequest(t, "GET", base+"/attachments/"+logo), http.StatusOK).Body.String(), "for the task's readers, anonymous ones of a public repo too")

	post(base+"/stop", "stop2", nil, http.StatusOK)
	assert.Equal(t, "invalid_attachment", post(base+"/messages", "m2", api.AgentMessageOption{Text: "again", Mode: "plan", AfterSeq: head(), Attachments: []string{logo}}, http.StatusUnprocessableEntity)["error"], "sent once")
	user2.MakeRequest(t, NewRequest(t, "POST", base+"/attachments/"+logo+"/remove"), http.StatusNotFound) // sent, so the task's
	testDeleteIssueAttachment(t, user2, "/user2/repo1", logo, http.StatusForbidden)                       // Gitea's remove leaves it too
	many := make([]string, 6)
	for i := range many {
		many[i] = testCreateAttachment(t, user2, "/user2/repo1", task, fmt.Sprintf("f%d.txt", i), []byte("f"), http.StatusOK)
	}
	assert.Equal(t, "invalid_attachment", post(base+"/messages", "m3", api.AgentMessageOption{Text: "all", Mode: "plan", AfterSeq: head(), Attachments: many}, http.StatusUnprocessableEntity)["error"], "at most MAX_FILES")

	// a new task's first instruction carries files too, once the repo's host gives them to the first turn
	mockup := testCreateAttachment(t, user2, "/user2/repo1", "agents", "mockup.png", []byte("\x89PNG mock"), http.StatusOK)
	testCreateAttachment(t, user4, "/user2/repo1", "agents", "x.png", []byte("x"), http.StatusForbidden) // can't run its agents
	start := api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "match the mockup", Attachments: []string{mockup}}
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), "agent-attach")
	homeAttach := func() *shared_anorak.StartAttach { // what Home's box reads for the repo
		return DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start"), http.StatusOK), &shared_anorak.StartAnswer{}).Attach
	}
	assert.Nil(t, homeAttach())
	assert.Equal(t, "host_too_old", post("/user2/repo1/agents", "c1", start, http.StatusUnprocessableEntity)["error"])
	host, err := anorak_service.RepoAgentHost(t.Context(), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}))
	require.NoError(t, err)
	host.Capabilities.Extensions = []string{agent.ExtensionFirstTurnAttachments}
	_, err = db.GetEngine(t.Context()).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), `data-attach-url="/user2/repo1/agents/attachments"`)
	assert.NotNil(t, homeAttach())
	user4.MakeRequest(t, NewRequest(t, "POST", "/user2/repo1/agents/attachments/"+mockup+"/remove"), http.StatusNotFound) // not theirs
	first := fmt.Sprintf("/user2/repo1/agents/%v", post("/user2/repo1/agents", "c2", start, http.StatusCreated)["index"])
	events = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", first+"/events?after=0"), http.StatusOK), &struct {
		Events []eventOf `json:"events"`
	}{}).Events
	require.NotEmpty(t, events)
	assert.Equal(t, "task.created", events[0].Kind)
	assert.Equal(t, []agent.AttachmentRef{{ID: mockup, Name: "mockup.png", Size: 9}}, events[0].Data.Attachments)
	assert.Equal(t, "\x89PNG mock", MakeRequest(t, NewRequest(t, "GET", first+"/attachments/"+mockup), http.StatusOK).Body.String())
	unsent := testCreateAttachment(t, user2, "/user2/repo1", "agents", "draft.txt", []byte("draft"), http.StatusOK)
	user2.MakeRequest(t, NewRequest(t, "POST", "/user2/repo1/agents/attachments/"+unsent+"/remove"), http.StatusNoContent)
}
