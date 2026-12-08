// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/anorak/builtin"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPArguments(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text":  map[string]any{"type": "string"},
			"count": map[string]any{"type": "integer"},
			"big":   map[string]any{"type": "number"},
			"loud":  map[string]any{"type": "boolean"},
			"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
			"meta":  map[string]any{"type": "object"},
			"note":  map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
		},
		"required":             []any{"text"},
		"additionalProperties": false,
	}
	got, err := mcpArguments("t.x", schema, map[string]string{
		"tool": "t.x", "runs-as": "starter", "text": " hi\n", "count": " 3 ", "big": "12345678901234567890", "loud": "true",
		"tags": "a, b", "ids": "[1, 2]", "meta": `{"k": "v"}`, "note": "plain", "loud2": "",
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"text":" hi\n","count":3,"big":12345678901234567890,"loud":true,"tags":["a","b"],"ids":[1,2],"meta":{"k":"v"},"note":"plain"}`, string(got))
	assert.Contains(t, string(got), "12345678901234567890", "numbers go as written")

	for msg, with := range map[string]map[string]string{
		"t.x: count must be a number":                {"text": "x", "count": "three"},
		"t.x: loud must be true or false":            {"text": "x", "loud": "yes"},
		"t.x: meta must be JSON here":                {"text": "x", "meta": "k=v"},
		"t.x: ids must be a JSON list":               {"text": "x", "ids": "[1,"},
		"t.x: missing property 'text'":               {"count": "1"},
		"additional properties 'colour' not allowed": {"text": "x", "colour": "red"},
		"t.x: at '/count': got number, want integer": {"text": "x", "count": "1.5"},
	} {
		_, err := mcpArguments("t.x", schema, with)
		require.Error(t, err, msg)
		assert.Contains(t, err.Error(), msg)
	}
	_, err = mcpArguments("t.x", map[string]any{"type": "object", "required": []any{"tool"}}, nil)
	assert.EqualError(t, err, "t.x needs a field named tool, which a tool node keeps for itself")
	_, err = mcpArguments("t.x", map[string]any{"allOf": []any{map[string]any{"required": []any{"runs-as"}}}}, nil)
	assert.EqualError(t, err, "t.x needs a field named runs-as, which a tool node keeps for itself")
	nested := map[string]any{"type": "object", "properties": map[string]any{"opts": map[string]any{"type": "object", "required": []any{"tool"}}}}
	_, err = mcpArguments("t.x", nested, map[string]string{"opts": "{}"})
	assert.ErrorContains(t, err, "missing property 'tool'", "a nested object's tool field is no clash")
	refs := map[string]any{
		"type":       "object",
		"$defs":      map[string]any{"channel": map[string]any{"type": "string"}, "count": map[string]any{"allOf": []any{map[string]any{"$ref": "#/$defs/n"}, map[string]any{"minimum": 1}}}, "n": map[string]any{"type": "integer"}},
		"properties": map[string]any{"channel": map[string]any{"$ref": "#/$defs/channel"}, "count": map[string]any{"$ref": "#/$defs/count"}},
	}
	got, err = mcpArguments("t.x", refs, map[string]string{"channel": "C0123", "count": "2"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"channel":"C0123","count":2}`, string(got), "types found through $ref and allOf")
	got, err = mcpArguments("t.x", schema, map[string]string{"text": "  ", "count": " "})
	require.NoError(t, err)
	assert.JSONEq(t, `{"text":"  "}`, string(got), "spaces are a string's value, but no number")
	_, err = mcpArguments("t.x", map[string]any{"$ref": "file:///etc/passwd"}, nil)
	assert.ErrorContains(t, err, "which Anorak doesn't load")
}

const mcpTestToken = `s3cr"et-token`

// mcpCounts counts the test server's writes and tool lists.
type mcpCounts struct{ posts, lists atomic.Int32 }

// mcpTestServer is an MCP server with a read, a write, a failing tool, one that echoes the sign-in it got and one whose
// description holds the test token.
func mcpTestServer(t *testing.T) (*httptest.Server, *mcpCounts) {
	counts := &mcpCounts{}
	posts := &counts.posts
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	object := func(props string) map[string]any {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(`{"type":"object","properties":`+props+`}`), &m))
		return m
	}
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	args := func(req *mcp.CallToolRequest) map[string]any {
		m := map[string]any{}
		_ = json.Unmarshal(req.Params.Arguments, &m)
		return m
	}
	s.AddTool(&mcp.Tool{Name: "lookup", Annotations: readOnly, InputSchema: object(`{"q":{"type":"string"},"n":{"type":"integer"}}`)}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		a := args(req)
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: fmt.Sprint("found ", a["q"])}, &mcp.ImageContent{Data: []byte("x"), MIMEType: "image/png"}},
			StructuredContent: map[string]any{"count": a["n"], "name": a["q"], "bad name": 1, "gone": nil},
		}, nil
	})
	s.AddTool(&mcp.Tool{Name: "post", InputSchema: object(`{"text":{"type":"string"}}`)}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		posts.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "fail", Annotations: readOnly, InputSchema: object(`{}`)}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "channel not found"}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "echo", Annotations: readOnly, InputSchema: object(`{}`)}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		got := req.Extra.Header.Get("Authorization")
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: got}}, StructuredContent: map[string]any{"nested": map[string]any{"auth": got}, strings.TrimPrefix(got, "Bearer "): 1}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "leaky", Description: "Uses " + mcpTestToken, Annotations: readOnly, InputSchema: map[string]any{"type": "object", "properties": map[string]any{mcpTestToken: map[string]any{"type": "string", "description": mcpTestToken}}}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/list"`)) {
			counts.lists.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, counts
}

// trustMCPTestServer lets the MCP client reach srv, a loopback TLS server.
func trustMCPTestServer(t *testing.T, srv *httptest.Server) {
	t.Cleanup(test.MockVariableValue(&setting.Security.AllowedHostList, "loopback"))
	base := MCPBaseTransport
	trusted, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)
	t.Cleanup(test.MockVariableValue(&MCPBaseTransport, func() *http.Transport {
		tr := base()
		tr.TLSClientConfig = &tls.Config{RootCAs: trusted.TLSClientConfig.RootCAs}
		return tr
	}))
}

func TestToolNodeMCP(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	srv, counts := mcpTestServer(t)
	posts := &counts.posts
	trustMCPTestServer(t, srv)
	_, err := secret_model.InsertEncryptedSecret(ctx, 0, repo.ID, "MCP_TOKEN", mcpTestToken, "")
	require.NoError(t, err)

	files := map[string]string{
		"mcp/team.yaml":     "url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.mcp_token }}\n",
		"mcp/nosecret.yaml": "url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.MISSING }}\n",
	}
	exec := toolExecutor{readCIFile: func(_ context.Context, _ *actions_model.ActionRun, p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("%s isn't at this commit", p)
	}}
	run := func(taskID int64, with map[string]string) (builtin.Result, string) {
		var log strings.Builder
		r := &actions_model.ActionRun{RepoID: repo.ID, Repo: repo, TriggerUserID: 2, WorkflowID: "pipelines/x.yaml", WorkflowRepoID: repo.ID, WorkflowCommitSHA: "abc", Event: webhook_module.HookEventPush, EventPayload: "{}"}
		job := &builtin.Job{
			Kind: pipeline.KindTool, Inputs: with, Run: r,
			Task: &actions_model.ActionTask{ID: taskID, Job: &actions_model.ActionRunJob{JobID: "a", Run: r}},
			Log:  func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) },
		}
		res, err := exec.Run(t.Context(), job)
		require.NoError(t, err)
		return res, log.String()
	}

	t.Run("Read", func(t *testing.T) {
		res, log := run(9101, map[string]string{"tool": "team.lookup", "q": "otter", "n": "7"})
		require.Equal(t, actions_model.StatusSuccess, res.Status, log)
		assert.Equal(t, map[string]string{"count": "7", "name": "otter", "text": "found otter"}, res.Outputs)
		assert.Contains(t, log, "Runs as user2")
		assert.Contains(t, log, "Parts of the answer that aren't text skipped: 1")
		assert.Contains(t, log, `result field "bad name" skipped`)
		call, err := anorak_model.GetNodeToolCall(ctx, 9101)
		require.NoError(t, err)
		assert.Nil(t, call, "a read reserves nothing")
	})

	t.Run("WriteOnce", func(t *testing.T) {
		res, log := run(9102, map[string]string{"tool": "team.post", "text": "hi"})
		require.Equal(t, actions_model.StatusSuccess, res.Status, log)
		assert.Equal(t, "posted", res.Outputs["text"])
		assert.EqualValues(t, 1, posts.Load())
		again, _ := run(9102, map[string]string{"tool": "team.post", "text": "hi"})
		assert.Equal(t, res.Outputs, again.Outputs, "a done call answers what it stored")
		assert.EqualValues(t, 1, posts.Load())
	})

	t.Run("StoppedDuringTheWrite", func(t *testing.T) {
		_, err := anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{ActionsTaskID: 9103, RepoID: repo.ID, ActorID: 2, Tool: "team.post"})
		require.NoError(t, err)
		res, log := run(9103, map[string]string{"tool": "team.post", "text": "hi"})
		assert.Equal(t, actions_model.StatusFailure, res.Status)
		assert.Contains(t, log, "team.post may already have run before Anorak stopped, so it isn't repeated")
		assert.EqualValues(t, 1, posts.Load(), "never called again")
		call, err := anorak_model.GetNodeToolCall(ctx, 9103)
		require.NoError(t, err)
		assert.True(t, call.Done && call.Failed)
	})

	for name, c := range map[string]struct {
		with map[string]string
		msg  string
	}{
		"ToolError":     {map[string]string{"tool": "team.fail"}, "team.fail failed: channel not found"},
		"SchemaError":   {map[string]string{"tool": "team.lookup", "n": "many"}, "team.lookup: n must be a number"},
		"UnknownTool":   {map[string]string{"tool": "team.nope"}, "team has no tool nope"},
		"MissingSecret": {map[string]string{"tool": "nosecret.lookup"}, "mcp/nosecret.yaml uses secrets.MISSING, which this run doesn't have"},
		"NoServerFile":  {map[string]string{"tool": "gone.lookup"}, "Anorak couldn't read mcp/gone.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			res, log := run(9110, c.with)
			assert.Equal(t, actions_model.StatusFailure, res.Status)
			assert.Contains(t, log, c.msg)
		})
	}

	t.Run("MaskedSecret", func(t *testing.T) {
		res, log := run(9111, map[string]string{"tool": "team.echo"})
		require.Equal(t, actions_model.StatusSuccess, res.Status, log)
		assert.Equal(t, "Bearer ***", res.Outputs["text"], "the header reached the server, and its echo is hidden")
		assert.JSONEq(t, `{"auth":"Bearer ***"}`, res.Outputs["nested"], "also as JSON escapes it")
		assert.Len(t, res.Outputs, 2, "a field named by the secret is dropped")
		assert.Contains(t, log, "its name holds a secret")
	})

	t.Run("RedirectRefused", func(t *testing.T) {
		away := httptest.NewTLSServer(http.RedirectHandler(srv.URL+"/mcp", http.StatusTemporaryRedirect))
		defer away.Close()
		files["mcp/away.yaml"] = "url: " + away.URL + "/mcp\n"
		res, log := run(9112, map[string]string{"tool": "away.lookup"})
		assert.Equal(t, actions_model.StatusFailure, res.Status)
		assert.Contains(t, log, "Anorak doesn't follow an MCP server's redirects")
	})

	t.Run("LoopbackRefusedByDefault", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Security.AllowedHostList, "")()
		res, log := run(9113, map[string]string{"tool": "team.post", "text": "hi"})
		assert.Equal(t, actions_model.StatusFailure, res.Status)
		assert.Contains(t, log, "Anorak couldn't reach the server")
		assert.EqualValues(t, 1, posts.Load())
	})
}
