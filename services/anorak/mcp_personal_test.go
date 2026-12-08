// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	webhook_module "gitea.dev/modules/webhook"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/anorak/mcpfake"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// personalMCPFake is the OAuth fake serving MCP tools to a token it gave: whoami answers and records the sign-in it
// got, post is a write it counts.
func personalMCPFake(t *testing.T) (f *mcpfake.Server, seen *atomic.Value, posts *atomic.Int32) {
	f = mcpOAuthFake(t)
	seen, posts = &atomic.Value{}, &atomic.Int32{}
	s := mcp.NewServer(&mcp.Implementation{Name: "slack"}, nil)
	object := map[string]any{"type": "object"}
	s.AddTool(&mcp.Tool{Name: "whoami", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: object}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		got := req.Extra.Header.Get("Authorization")
		seen.Store(got)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: got}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "post", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		posts.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	f.Set(func(s *mcpfake.Server) { s.MCP = handler })
	return f, seen, posts
}

func tokenOf(t *testing.T, u *user_model.User, url string) string {
	cred, err := mcpPersonalToken(t.Context(), u, url)
	require.NoError(t, err)
	return cred.Token
}

// TestToolNodePersonalMCP: a tool node calls a sign-in: person server with its person's own token; without a
// connection, or with one that lacks the file's scopes, it fails at once and the person's Home lists the need until a
// connection serves it; a refused token is renewed once.
func TestToolNodePersonalMCP(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	f, seen, _ := personalMCPFake(t)
	files := map[string]string{
		"mcp/slack.yaml":  "url: " + f.MCPURL() + "\nsign-in: person\n",
		"mcp/scoped.yaml": "url: " + f.MCPURL() + "\nsign-in: person\noauth:\n  client-id: app-1\n  scopes: [write]\n",
	}
	exec := toolExecutor{readCIFile: func(_ context.Context, _ *actions_model.ActionRun, p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("%s isn't at this commit", p)
	}}
	run := func(taskID int64, tool string) (builtin.Result, string) {
		var log strings.Builder
		r := &actions_model.ActionRun{RepoID: repo.ID, Repo: repo, TriggerUserID: user2.ID, WorkflowID: "pipelines/notify.yaml", WorkflowRepoID: repo.ID, WorkflowCommitSHA: "abc", Event: webhook_module.HookEventPush, EventPayload: "{}"}
		job := &builtin.Job{
			Kind: pipeline.KindTool, Inputs: map[string]string{"tool": tool}, Run: r,
			Task: &actions_model.ActionTask{ID: taskID, Job: &actions_model.ActionRunJob{JobID: "notify", Run: r}},
			Log:  func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) },
		}
		res, err := exec.Run(ctx, job)
		require.NoError(t, err)
		return res, log.String()
	}

	res, log := run(9201, "slack.whoami")
	assert.Equal(t, actions_model.StatusFailure, res.Status)
	assert.True(t, strings.HasPrefix(log, "Runs as user2\nuser2 hasn't connected slack ("+f.MCPURL()+"), which this node uses with each person's own account.\nConnect it in Settings → Agents: "), log)
	assert.NotContains(t, log, "uses user2's slack connection", "it never got to use one")
	assert.Nil(t, seen.Load(), "nothing reached the server")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Node: "notify", Server: "slack"})
	home, err := homeMCPNeedList(ctx, user2)
	require.NoError(t, err)
	require.Len(t, home, 1)
	assert.Equal(t, "slack", home[0].Server)
	assert.Equal(t, repo.FullName()+" › notify › notify", home[0].Nodes[0].Where)

	connectMCPFake(t, user2, f)
	unittest.AssertNotExistsBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Server: "slack"}) // the connection serves it
	res, log = run(9202, "slack.whoami")
	require.Equal(t, actions_model.StatusSuccess, res.Status, log)
	assert.Contains(t, log, "Runs as user2 · uses user2's slack connection")
	assert.Equal(t, "Bearer "+tokenOf(t, user2, f.MCPURL()), seen.Load(), "the person's own token reached the server")
	assert.Equal(t, "Bearer ***", res.Outputs["text"], "and its echo is hidden")

	res, log = run(9203, "scoped.whoami")
	assert.Equal(t, actions_model.StatusFailure, res.Status)
	assert.Contains(t, log, "user2's scoped connection ("+f.MCPURL()+") can't serve this node: it doesn't allow write, so reconnect scoped to allow write.")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Server: "scoped", Scopes: "write", ClientID: "app-1"})
	connectMCPFake(t, user2, f) // still only read, so the need stays
	unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Server: "scoped"})

	refreshes := f.Stats().Refreshes
	f.DropAccess()
	res, log = run(9204, "slack.whoami")
	require.Equal(t, actions_model.StatusSuccess, res.Status, log)
	assert.Equal(t, refreshes+1, f.Stats().Refreshes, "the refused token was renewed once")
	assert.Equal(t, "Bearer "+tokenOf(t, user2, f.MCPURL()), seen.Load())

	f.Set(func(s *mcpfake.Server) { s.FailRefresh = true })
	f.DropAccess()
	res, log = run(9205, "slack.whoami")
	assert.Equal(t, actions_model.StatusFailure, res.Status)
	assert.Contains(t, log, "user2's slack connection ("+f.MCPURL()+") needs reconnecting")
	conn := unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnection{OwnerID: user2.ID, URL: f.MCPURL()})
	assert.Equal(t, anorak_model.MCPConnectionBroken, conn.Status)
}

// TestAgentNodePersonalMCP: the snapshot fails a node whose person hasn't connected; lease calls use the node task's
// person, check the connection before reserving a write, and a refused one fails the node for that lease attempt
// only; the editor lists tools per viewer.
func TestAgentNodePersonalMCP(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	f, seen, posts := personalMCPFake(t)
	files := map[string]string{"mcp/slack.yaml": "url: " + f.MCPURL() + "\nsign-in: person\n"}
	read := func(_ context.Context, _ *actions_model.ActionRun, p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("%s isn't at this commit", p)
	}
	run := &actions_model.ActionRun{RepoID: repo.ID, Repo: repo, WorkflowID: "pipelines/review.yaml", WorkflowRepoID: repo.ID, WorkflowCommitSHA: "abc"}
	task := &actions_model.ActionTask{ID: 9301, Job: &actions_model.ActionRunJob{JobID: "review", Run: run}}
	turn := agent.NodeTurn{Tools: []string{"slack.whoami"}, Outputs: []agent.NodeOutput{{Name: "v", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40)}

	_, failure, err := snapshotMCPTools(ctx, read, run, task, turn, user2, nil)
	require.NoError(t, err)
	assert.Contains(t, failure, "user2 hasn't connected slack", "the node fails before its agent starts")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Node: "review"})
	conn := connectMCPFake(t, user2, f)
	snapshot, failure, err := snapshotMCPTools(ctx, read, run, task, turn, user2, nil)
	require.NoError(t, err)
	require.Empty(t, failure)
	require.Len(t, snapshot, 1)

	// the node's agent task, whose lease attempt a1 runs the turn
	at := &anorak_model.AgentTask{OwnerID: repo.OwnerID, RepoID: repo.ID, Index: 9301, Phase: agent.PhaseNode, Status: agent.StatusRunning, CreatorID: user2.ID, DriverID: user2.ID}
	require.NoError(t, db.Insert(ctx, at))
	lease := &anorak_model.AgentLease{OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: at.ID, AttemptID: "a1", Gen: 1, RunnerID: 1, State: anorak_model.LeaseActive, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	require.NoError(t, db.Insert(ctx, lease))
	node, err := anorak_model.ReserveNodeTask(ctx, &anorak_model.NodeTask{ActionsTaskID: task.ID, RepoID: repo.ID, ActorID: user2.ID, AgentTaskIndex: at.Index})
	require.NoError(t, err)
	moveLease := func(attempt string, gen int64) {
		lease.AttemptID, lease.Gen = attempt, gen
		_, err := db.GetEngine(ctx).ID(lease.ID).Cols("attempt_id", "gen").Update(lease)
		require.NoError(t, err)
	}
	call := func(attempt string, gen int64, tool string, write bool) *agent.NodeToolAnswer {
		c := &toolCall{spec: pipeline.ToolSpec{Name: "slack." + tool, Write: write}, actor: user2, repo: repo, mcp: &mcpCall{
			tool: &agent.NodeMCPTool{Name: "slack." + tool, Write: write, InputSchema: json.Value(`{"type":"object"}`)}, run: run, task: task, actor: user2, read: read,
		}}
		answer, err := leaseNodeMCPTool(ctx, nil, attempt, gen, "slack__"+tool, c, node, &agent.NodeToolCall{Key: "k-" + attempt, Input: json.Value(`{}`)})
		require.NoError(t, err)
		return answer
	}
	connFailed := func() string {
		msg, err := nodeConnFailed(ctx, node, at)
		require.NoError(t, err)
		return msg
	}

	answer := call("a1", 1, "whoami", false)
	assert.Equal(t, "Bearer ***", answer.Outputs["text"])
	assert.Equal(t, "Bearer "+tokenOf(t, user2, f.MCPURL()), seen.Load(), "the node task's person's token")

	require.NoError(t, DisconnectMCP(ctx, user2, conn.ID))
	moveLease("a2", 2) // a retry started
	answer = call("a1", 1, "post", true)
	assert.Contains(t, answer.Refused, "user2 hasn't connected slack")
	assert.Contains(t, answer.Refused, "The node fails whatever you answer")
	assert.Empty(t, connFailed(), "a late failure of the old attempt leaves the retry alone")
	answer = call("a2", 2, "post", true)
	assert.Contains(t, answer.Refused, "user2 hasn't connected slack")
	unittest.AssertNotExistsBean(t, &anorak_model.NodeToolCall{ActionsTaskID: task.ID}) // checked before any write was reserved
	assert.EqualValues(t, 0, posts.Load())
	assert.Contains(t, connFailed(), "user2 hasn't connected slack", "the node fails when the attempt's turn ends")
	moveLease("a3", 3)
	assert.Empty(t, connFailed(), "a retry of the turn starts clean")

	// the editor lists a personal server's tools with each viewer's own connection, never another's
	connectMCPFake(t, user2, f)
	reader := func(p string) ([]byte, error) { return read(ctx, run, p) }
	list, err := ListMCPTools(ctx, user2, repo, repo, reader, "slack")
	require.NoError(t, err)
	require.Empty(t, list.Error)
	assert.Len(t, list.Tools, 2)
	list, err = ListMCPTools(ctx, user4, repo, repo, reader, "slack")
	require.NoError(t, err)
	assert.Empty(t, list.Tools, "user2's list isn't user4's")
	require.NotNil(t, list.Connect)
	assert.Equal(t, f.MCPURL(), list.Connect.URL)
	assert.Contains(t, list.Error, "you haven't connected it")
}
