// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPersonalMCPTools: a lookup goes to the server with its connection and tool, its answer marked as the person's
// own; a write is in "Your connected services", sends what its card pinned, and an unanswered write keeps its key for
// the same call again.
func TestPersonalMCPTools(t *testing.T) {
	var looked []agent.PersonalMCPCall
	listing := &agent.PersonalMCPListing{Tools: []agent.PersonalMCPTool{
		{NodeToolSpec: agent.NodeToolSpec{Name: "my_slack__search", InputSchema: json.Value(`{"type":"object"}`)}, Connection: 7, Tool: "search"},
		{NodeToolSpec: agent.NodeToolSpec{Name: "my_slack__post", InputSchema: json.Value(`{"type":"object"}`), Write: true}, Connection: 7, Tool: "post"},
	}}
	caller := func(_ context.Context, name string, call agent.PersonalMCPCall) (*agent.NodeToolAnswer, error) {
		looked = append(looked, call)
		return &agent.NodeToolAnswer{Outputs: map[string]string{"text": name}}, nil
	}
	fail := true
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) {
		if fail {
			fail = false
			return nil, &APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "busy", Message: "try again"}}
		}
		return agent.NodeToolAnswer{Outputs: map[string]string{"text": "posted"}}, nil
	}}
	tools := personalMCPTools(listing, cards.calls(), caller)
	require.Len(t, tools, 2)
	search, post := tools[0], tools[1]
	assert.Empty(t, search.Group)
	assert.Nil(t, search.Card)
	assert.Equal(t, agent.GroupConnections, post.Group)

	out, err := search.Call(t.Context(), json.Value(`{"q":"x"}`))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, agent.PersonalMCPReference), out)
	assert.Equal(t, []agent.PersonalMCPCall{{Input: json.Value(`{"q":"x"}`), Connection: 7, Tool: "search"}}, looked, "a lookup has no key")

	approved := approvedCtx(t.Context(), jsonText(cards.request("my_slack__post")))
	_, err = post.Call(approved, json.Value(`{"text":"hi"}`))
	assert.EqualError(t, err, "try again")
	out, err = post.Call(approved, json.Value(`{ "text": "hi" }`))
	require.NoError(t, err)
	assert.Equal(t, agent.PersonalMCPReference+`{"text":"posted"}`, out)
	require.Len(t, cards.sent, 2)
	keys := make([]string, 2)
	for i, sent := range cards.sent {
		var call agent.PersonalMCPCall
		require.NoError(t, json.Unmarshal(sent.req.Body, &call))
		keys[i] = call.Key
	}
	assert.NotEmpty(t, keys[0])
	assert.Equal(t, keys[0], keys[1], "the same write again finishes the unanswered call")

	never := applyGroups(personalMCPTools(listing, cards.calls(), caller), agent.Permissions{agent.GroupConnections: agent.PermissionNever}.Resolve(false))
	_, err = never[1].Call(t.Context(), json.Value(`{}`))
	assert.EqualError(t, err, `"Your connected services" is set to Never: agents don't do this for you.`)
	assert.Len(t, cards.sent, 2, "nothing reached the server")
}
