// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"

	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakChatQueue: a message sent while the agent works waits on the server for its driver alone, files included,
// until it is taken back or the driver stops the turn for it; Home and the task list say so.
func TestAnorakChatQueue(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2, admin := loginUser(t, "user2"), loginUser(t, "user1")
	key := 0
	post := func(path string, body any, status int) map[string]any {
		t.Helper()
		key++
		req := NewRequestWithJSON(t, "POST", path, body)
		req.SetHeader("Idempotency-Key", fmt.Sprintf("k%d", key))
		return DecodeJSON(t, user2.MakeRequest(t, req, status), map[string]any{})
	}
	created := post("/user2/repo1/agents", api.CreateAgentTaskOption{Title: "Fix the logo", BaseBranch: "master", Engine: "claude", Text: "plan it"}, http.StatusCreated)
	task := fmt.Sprintf("agents/%v", created["index"])
	base := "/user2/repo1/" + task
	type stateOf struct {
		Turn   string `json:"turn"`
		Queued *struct {
			ID          string                `json:"id"`
			Text        string                `json:"text"`
			Mode        string                `json:"mode"`
			Attachments []agent.AttachmentRef `json:"attachments"`
			Held        string                `json:"held"`
		} `json:"queued"`
	}
	state := func(s *TestSession) *stateOf {
		return DecodeJSON(t, s.MakeRequest(t, NewRequest(t, "GET", base+"/state"), http.StatusOK), &stateOf{})
	}
	list := func() string { // the task list, on Home and every AI page
		return user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusOK).Body.String()
	}

	logo := testCreateAttachment(t, user2, "/user2/repo1", task, "logo.png", []byte("\x89PNG fake"), http.StatusOK)
	turn := state(user2).Turn
	require.NotEmpty(t, turn)
	post(base+"/messages", map[string]any{"text": "use this one", "mode": "plan", "when": "queue", "turn": turn, "attachments": []string{logo}}, http.StatusOK)
	queued := state(user2).Queued
	require.NotNil(t, queued)
	assert.Equal(t, "use this one", queued.Text)
	assert.Empty(t, queued.Held)
	assert.Equal(t, []agent.AttachmentRef{{ID: logo, Name: "logo.png", Size: 9}}, queued.Attachments)
	assert.Nil(t, state(admin).Queued, "nobody else's, a site admin's neither")
	assert.NotContains(t, admin.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String(), "use this one")
	user2.MakeRequest(t, NewRequest(t, "POST", base+"/attachments/"+logo+"/remove"), http.StatusNotFound) // it goes with the message

	post(base+"/stop", nil, http.StatusOK)
	assert.Equal(t, "stopped", state(user2).Queued.Held)
	assert.Contains(t, list(), `data-tooltip-content="not sent`)
	assert.Equal(t, "queue_moved", post(base+"/queue/remove", map[string]any{"queued": "other"}, http.StatusConflict)["error"])
	post(base+"/queue/remove", map[string]any{"queued": queued.ID, "keep_files": true}, http.StatusOK)
	assert.Nil(t, state(user2).Queued)

	var head struct {
		Task api.AgentTask `json:"task"`
	}
	DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", base+"/state"), http.StatusOK), &head)
	post(base+"/messages", map[string]any{"text": "go on", "mode": "plan", "after_seq": head.Task.HeadSeq}, http.StatusOK)
	post(base+"/messages", map[string]any{"text": "with it", "mode": "plan", "when": "queue", "turn": state(user2).Turn, "attachments": []string{logo}}, http.StatusOK)
	st := state(user2)
	post(base+"/messages", map[string]any{"mode": "plan", "when": "now", "turn": st.Turn, "queued": st.Queued.ID}, http.StatusOK)
	assert.Nil(t, state(user2).Queued)
	assert.Equal(t, "\x89PNG fake", MakeRequest(t, NewRequest(t, "GET", base+"/attachments/"+logo), http.StatusOK).Body.String(), "sent, so for the task's readers")

	dropped := testCreateAttachment(t, user2, "/user2/repo1", task, "draft.txt", []byte("draft"), http.StatusOK)
	post(base+"/messages", map[string]any{"text": "no", "mode": "plan", "when": "queue", "turn": state(user2).Turn, "attachments": []string{dropped}}, http.StatusOK)
	post(base+"/queue/remove", map[string]any{"queued": state(user2).Queued.ID}, http.StatusOK)
	user2.MakeRequest(t, NewRequest(t, "POST", base+"/attachments/"+dropped+"/remove"), http.StatusNotFound) // gone with it
}
