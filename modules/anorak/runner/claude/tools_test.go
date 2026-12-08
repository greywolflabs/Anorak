// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"errors"
	"testing"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolServer(t *testing.T) {
	srv := &toolServer{tools: []runner.Tool{
		{Name: "echo", Call: func(_ context.Context, in json.Value) (string, error) { return string(in), nil }},
		{Name: "broken", Call: func(context.Context, json.Value) (string, error) { return "", errors.New("it broke") }},
	}}
	for _, tc := range []struct{ msg, want string }{
		{`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`, `"id":0,"result":{"protocolVersion":"2024-11-05","capabilities":{"tools":{}},"serverInfo":{"name":"anorak","version":"1"}}`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","result":{}}`},
		{`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"after":"x"}}}`, `"result":{"content":[{"type":"text","text":"{\"after\":\"x\"}"}]}`},
		{`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo"}}`, `"text":"{}"`},
		{`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"broken"}}`, `"text":"it broke"}],"isError":true`},
		{`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"other"}}`, `"text":"no such tool: other"}],"isError":true`},
		{`{"jsonrpc":"2.0","id":7,"method":"resources/list"}`, `"error":{"code":-32601`},
	} {
		resp, err := srv.handle(t.Context(), &MCPMessage{ServerName: toolServerName, Message: json.Value(tc.msg)})
		require.NoError(t, err, tc.msg)
		assert.Contains(t, string(resp), tc.want, tc.msg)
	}
	_, err := srv.handle(t.Context(), &MCPMessage{ServerName: "theirs", Message: json.Value(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)})
	assert.Error(t, err, "only the runner's server answers here")
}
