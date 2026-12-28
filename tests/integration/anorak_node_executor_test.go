// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/builtin"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentReview is the mockup's review node; mode tells the scripted engine what to do, extra adds with: lines.
func agentReview(engine, mode, extra string) string {
	return "on: workflow_call\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n" +
		"          engine: " + engine + "\n          prompt: Review ${{ github.sha }}. MODE:" + mode + "\n          tools: read_pipeline_run\n" +
		"          outputs: |\n            verdict: text\n            notes: text\n          fail-if: outputs.verdict == 'fail'\n" + extra
}

// scriptedMode reads the MODE:<word> a node's prompt gives the scripted engine.
func scriptedMode(s *runnertest.Session) string {
	if _, m, ok := strings.Cut(scriptedPrompt(s), "MODE:"); ok {
		return strings.Fields(m)[0]
	}
	return ""
}

// scriptedPrompt is the prompt a node's turn got.
func scriptedPrompt(s *runnertest.Session) string {
	for _, e := range s.Turn.Conversation {
		var created agent.TaskCreated
		if e.Kind == agent.KindTaskCreated && json.Unmarshal(e.Data, &created) == nil {
			return created.Text
		}
	}
	return ""
}

// mockupSummarize is the mockup's nightly-deps summarize node, a prompt node, as a pipeline file of its own, falling
// back to user2 when no person started the run.
func mockupSummarize(t *testing.T) string {
	b, err := os.ReadFile("../../modules/anorak/pipeline/testdata/pipelines/nightly-deps.yaml")
	require.NoError(t, err)
	_, job, _ := strings.Cut(string(b), "  summarize:\n")
	job, _, _ = strings.Cut(job, "  open-pr:\n")
	job = strings.Replace(job, "    needs: test\n", "", 1)
	return "on: workflow_call\njobs:\n  summarize:\n" + strings.ReplaceAll(job, "greywolflabs", "user2")
}

// withoutLine drops the lines of s that hold sub.
func withoutLine(s, sub string) string {
	lines := strings.SplitAfter(s, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(l string) bool { return strings.Contains(l, sub) }), "")
}

// promptHost is mappingSandbox on a host that runs prompt nodes; the scripted engines start no program.
type promptHost struct{ mappingSandbox }

func (promptHost) StartReview(context.Context, int64, io.Writer, string, ...string) (*runner.Process, error) {
	return nil, errors.New("the scripted engines start no program")
}

var progPosts atomic.Int32

// StartMCP starts a program MCP server in process: a read that echoes its TOKEN, and a write it counts.
func (promptHost) StartMCP(_ context.Context, _ int64, _ io.Writer, start *runner.MCPStart) (*runner.Process, error) {
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	s := mcp.NewServer(&mcp.Implementation{Name: "prog"}, nil)
	schema := map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}
	s.AddTool(&mcp.Tool{Name: "lookup", Description: "Looks a word up", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Q string `json:"q"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &in)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + in.Q + " with " + start.Env["TOKEN"]}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "post", InputSchema: schema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		progPosts.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Run(ctx, &mcp.IOTransport{Reader: serverIn, Writer: serverOut})
	}()
	stop := func() error {
		cancel()
		_ = serverIn.Close()
		_ = clientIn.Close()
		return nil
	}
	return runner.NewProcess(clientOut, clientIn, func() error { <-done; return nil }, stop), nil
}

// nodeMCPServer is an MCP server with a read, a write and a failing tool, counting its writes and tool lists.
func nodeMCPServer(t *testing.T) (srv *httptest.Server, posts, lists *atomic.Int32) {
	posts, lists = &atomic.Int32{}, &atomic.Int32{}
	s := mcp.NewServer(&mcp.Implementation{Name: "team"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	lookup := map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}, "required": []any{"q"}}
	s.AddTool(&mcp.Tool{Name: "lookup", Description: "Finds a word", Annotations: readOnly, InputSchema: lookup}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Q string `json:"q"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &in)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + in.Q}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "post", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		posts.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, nil
	})
	s.AddTool(&mcp.Tool{Name: "fail", Annotations: readOnly, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "channel not found"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/list"`)) {
			lists.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, posts, lists
}

// TestAnorakNodeExecutor runs agent and prompt nodes through the built-in runner on an agent host with scripted engines.
func TestAnorakNodeExecutor(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&builtin.PollInterval, 50*time.Millisecond)()
		defer test.MockVariableValue(&builtin.ReconcileInterval, 200*time.Millisecond)()
		defer test.MockVariableValue(&anorak_service.NodePollInterval, 100*time.Millisecond)()
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()

		files := map[string]string{"pipelines/nobody.yaml": agentReview("claude", "pass", "          when-no-starter: user2\n"), "pipelines/summarize.yaml": mockupSummarize(t)}
		files["pipelines/summarize-nobody.yaml"] = withoutLine(files["pipelines/summarize.yaml"], "when-no-starter")
		files["pipelines/before.yaml"] = strings.Replace(agentReview("claude", "pass", "          when-no-starter: user2\n"), "on: workflow_call", "on:\n  before_publishing:", 1)
		for _, name := range []string{"security-review", "release-notes", "comment-findings"} { // the mockup's own nodes
			b, err := os.ReadFile("../../modules/anorak/pipeline/testdata/nodes/" + name + ".yaml")
			require.NoError(t, err)
			files["nodes/"+name+".yaml"] = strings.Replace(string(b), "effort: high", "effort: low", 1) // the scripted claude's one effort
		}
		files["nodes/review-pass.yaml"] = "runs:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: Review it. MODE:pass\n    tools: read_pipeline_run\n    outputs: |\n      verdict: text\n      notes: text\n"
		files["nodes/leaky.yaml"] = "inputs:\n  token: {required: true}\nruns:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: Check ${{ inputs.token }}. MODE:leak\n    outputs: |\n      verdict: text\n      notes: text\n      tags: list\n"
		files["nodes/slow.yaml"] = "inputs:\n  t: {default: 5m}\nruns:\n  using: anorak/prompt@v1\n  with:\n    engine: claude\n    prompt: hi\n    timeout: ${{ inputs.t }}\n"
		mcpSrv, mcpPosts, mcpLists := nodeMCPServer(t)
		files["mcp/team.yaml"] = "url: " + mcpSrv.URL + "/mcp\n"
		files["mcp/prog.yaml"] = "command: prog-mcp\nenv:\n  TOKEN: ${{ secrets.PROG_TOKEN }}\n"
		rig := newBuiltinRig(t, "nodeexec", files)
		user2 := rig.user
		enableAnorakAgents(t, rig.codeRepo.ID)

		var toolsScript func(s *runnertest.Session)
		var promptMu sync.Mutex
		var promptSeen []string // each prompt node turn's folder and tools
		var promptText string   // the last prompt node turn's prompt
		var securityPrompt, leakPrompt, beforePrompt string
		script := func(s *runnertest.Session) {
			submit := func(v string) {
				for _, tool := range s.Turn.Tools {
					if tool.Name == "submit_outputs" {
						_, _ = tool.Call(t.Context(), json.Value(v))
					}
				}
			}
			if node := s.Turn.Lease.Node; node != nil && node.NoWorkspace {
				var names []string
				for _, tool := range s.Turn.Tools {
					names = append(names, tool.Name)
				}
				promptMu.Lock()
				promptSeen = append(promptSeen, fmt.Sprintf("%q %v", s.Turn.Worktree.Dir(), names))
				promptText = scriptedPrompt(s)
				promptMu.Unlock()
				body, reason := "- golang.org/x/net 0.30 -> 0.31", ""
				switch scriptedMode(s) {
				case "notes":
					submit(`{"notes":"## Fixed\n- a bug"}`)
					s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
					return
				case "fail":
					body = "fail"
				case "why":
					body, reason = "fail", `,"reason":"The changes list was empty."`
				case "wait":
					select {
					case <-s.Stopped():
					case <-t.Context().Done():
					}
					return
				}
				s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "One bump."})
				submit(`{"body":"` + body + `"` + reason + `}`)
				s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
				return
			}
			switch mode := scriptedMode(s); mode {
			case "wait":
				select {
				case <-s.Stopped():
				case <-t.Context().Done():
				}
				return
			case "pass", "fail":
				s.Event(agent.KindToolCall, agent.ToolCall{CallID: "c1", Tool: "read_pipeline_run", Title: "test #1"})
				s.Event(agent.KindToolResult, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, Output: "ok"})
				s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "No public API changes."})
				submit(`{"verdict":"` + mode + `","notes":"two new tests"}`)
			case "before": // the agent before each push says no
				promptMu.Lock()
				beforePrompt = scriptedPrompt(s)
				promptMu.Unlock()
				submit(`{"ok":false,"reason":"A TODO is left."}`)
			case "secfail":
				promptMu.Lock()
				securityPrompt = scriptedPrompt(s)
				promptMu.Unlock()
				submit(`{"verdict":"fail","findings":"auth.go:12 logs the token"}`)
			case "tools":
				toolsScript(s)
				submit(`{"verdict":"pass","notes":"tools"}`)
			case "bad":
				submit(`{"verdict":3,"notes":"x"}`)
			case "leak":
				promptMu.Lock()
				leakPrompt = scriptedPrompt(s)
				promptMu.Unlock()
				submit(`{"verdict":"pass","notes":"ok","tags":["a","s3\"cr\\et-value"]}`)
			case "long": // more events than one journal page
				for i := range 150 {
					id := fmt.Sprintf("c%d", i)
					s.Event(agent.KindToolCall, agent.ToolCall{CallID: id, Tool: "read_file", Title: id})
					s.Event(agent.KindToolResult, agent.ToolResult{CallID: id, Status: agent.ToolOK, Output: "ok"})
				}
				submit(`{"verdict":"pass","notes":"long"}`)
			}
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}
		claude := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: script, Efforts: []string{"low"}} // the mockup's summarize effort
		codex := &runnertest.Engine{Name: "codex", Login: agent.LoginSubscription, Script: script}
		engines := []runner.Engine{claude, codex}
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		people := mappingSandbox{{ID: user2.ID, OSUser: "anorak-user2", UID: 1002}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 4, engines, people)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, rig.codeRepo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() {
			stopped <- runner.New(cfg, engines, &syncBuffer{}).WithSandbox(promptHost{people}).Run(runCtx)
		}()
		hostRunning := true
		defer func() {
			if hostRunning {
				stopRunner()
				require.NoError(t, <-stopped)
			}
		}()

		startAs := func(file, content string, starter int64) *actions_model.ActionRun {
			run := &actions_model.ActionRun{
				Title: file, RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: file, TriggerUserID: starter,
				Ref: "refs/heads/main", CommitSHA: rig.codeSHA, Event: webhook_module.HookEventPush, TriggerEvent: string(webhook_module.HookEventPush),
				EventPayload: "{}", Status: actions_model.StatusWaiting, IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(content), run, nil))
			return run
		}
		outputs := func(task *actions_model.ActionTask) map[string]string {
			rows, err := actions_model.FindTaskOutputByTaskID(ctx, task.ID)
			require.NoError(t, err)
			out := map[string]string{}
			for _, r := range rows {
				out[r.OutputKey] = r.OutputValue
			}
			return out
		}
		agentTaskOf := func(task *actions_model.ActionTask) *anorak_model.AgentTask {
			var at *anorak_model.AgentTask
			require.Eventually(t, func() bool {
				res, err := anorak_model.GetNodeTask(ctx, task.ID)
				require.NoError(t, err)
				if res == nil || res.AgentTaskIndex == 0 {
					return false
				}
				at, _, err = anorak_model.GetAgentTask(ctx, rig.codeRepo.ID, res.AgentTaskIndex)
				require.NoError(t, err)
				return at != nil
			}, 20*time.Second, 50*time.Millisecond)
			return at
		}
		waitAgentStatus := func(at *anorak_model.AgentTask, want agent.Status) {
			require.Eventually(t, func() bool {
				now, _, err := anorak_model.GetAgentTask(ctx, at.RepoID, at.Index)
				require.NoError(t, err)
				return now.Status == want
			}, 20*time.Second, 50*time.Millisecond, "agent task %d is %s", at.Index, want)
		}
		nodeTasksOf := func(run *actions_model.ActionRun) int64 {
			n, err := db.GetEngine(ctx).Where("repo_id = ? AND node_run_id = ?", rig.codeRepo.ID, run.ID).Count(new(anorak_model.AgentTask))
			require.NoError(t, err)
			return n
		}

		t.Run("ConnectYourAgents", func(t *testing.T) {
			run := rig.start(t, "pipelines/codex-off.yaml", agentReview("codex", "pass", ""), true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "review").ID), "Connect your agents: user2 isn't signed in to codex")
		})
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))

		for _, engine := range []string{"claude", "codex"} {
			t.Run("ReviewPasses/"+engine, func(t *testing.T) {
				run := rig.start(t, "pipelines/review-"+engine+".yaml", agentReview(engine, "pass", ""), true)
				waitRun(t, run, actions_model.StatusSuccess)
				task := builtinTaskOf(t, run, "review")
				assert.Equal(t, map[string]string{"verdict": "pass", "notes": "two new tests"}, outputs(task))
				at := agentTaskOf(task)
				assert.Equal(t, engine, at.Engine)
				assert.Equal(t, user2.ID, at.DriverID, "it runs as the run's starter")
				assert.Equal(t, run.ID, at.NodeRunID)

				nodeRun, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "review", true)
				require.NoError(t, err)
				assert.Equal(t, fmt.Sprintf("%s/agents/%d", rig.codeRepo.Link(), at.Index), nodeRun.TaskLink)
				assert.Contains(t, nodeRun.Transcript, anorak_service.TranscriptRow{Kind: "tool", Name: "read_pipeline_run", Text: "test #1"})
				assert.Contains(t, nodeRun.Transcript, anorak_service.TranscriptRow{Kind: "agent", Name: strings.ToUpper(engine[:1]) + engine[1:], Text: "No public API changes."})
				assert.Contains(t, nodeRun.Transcript, anorak_service.TranscriptRow{Kind: "returned", Text: `notes = "two new tests", verdict = "pass"`})
				hidden, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "review", false)
				require.NoError(t, err)
				assert.Empty(t, hidden.Transcript, "no transcript without Actions read")
			})
		}

		t.Run("FailIfFailsTheRun", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-fail.yaml", agentReview("claude", "fail", ""), true)
			waitRun(t, run, actions_model.StatusFailure)
			task := builtinTaskOf(t, run, "review")
			assert.Equal(t, "fail", outputs(task)["verdict"], "later jobs still see what it returned")
			assert.Contains(t, taskLogText(t, task.ID), "fail-if is true")
		})

		t.Run("BeforePublishing", func(t *testing.T) { // rule 18: the agent before each push runs on the built-in runner as the admin
			dir := t.TempDir()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/user":
					_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
				case r.URL.Path == "/user/repos", strings.HasPrefix(r.URL.Path, "/repositories/"), strings.HasPrefix(r.URL.Path, "/repos/"):
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusCreated)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": 8, "name": "before", "private": true, "default_branch": "main",
						"owner": map[string]string{"login": "tj"}, "permissions": map[string]bool{"push": true},
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			defer anorak_service.MockGitHub(srv.URL, "file://"+dir+"/")()
			enc, err := secret.EncryptSecret(setting.SecretKey, "ghp_before1234")
			require.NoError(t, err)
			require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: user2.ID, Host: "github", Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))
			hostRepo := filepath.Join(dir, "tj", "before.git")
			_, _, err = gitcmd.NewCommand("init", "--bare", "--quiet").AddDynamicArguments(hostRepo).RunStdString(ctx)
			require.NoError(t, err)
			hostRef := func(ref string) string {
				out, _, _ := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref).WithDir(hostRepo).RunStdString(ctx)
				return strings.TrimSpace(out)
			}
			_, err = anorak_service.Publish(ctx, user2, rig.codeRepo, api.PublishOption{Owner: "tj", Name: "before", Private: true, Sync: "all"})
			require.NoError(t, err)
			require.Eventually(t, func() bool { return hostRef("refs/heads/main") == rig.codeSHA }, 20*time.Second, 50*time.Millisecond, "with nothing before each push it goes")

			// the admin saves One agent in the dialog; a push to Anorak then waits for it, and its no holds the push
			admin := loginUser(t, "user2")
			admin.MakeRequest(t, NewRequestWithValues(t, "POST", rig.codeRepo.Link()+"/settings/publish/change", map[string]string{
				"sync": "all", "before_kind": "agent", "before_engine": "claude", "before_prompt": "MODE:before Keep ${{ github.token }} as text.", "before_mode": "check",
			}), http.StatusOK)
			pushed := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "before-check"}, map[string]string{"todo.txt": "TODO"}).Commit.SHA
			var held api.PublishAttempt
			require.Eventually(t, func() bool {
				s, err := anorak_service.GetPublishState(ctx, user2, rig.codeRepo)
				require.NoError(t, err)
				if len(s.Attempts) == 1 && s.Attempts[0].State == "held" {
					held = s.Attempts[0]
					return true
				}
				return false
			}, 30*time.Second, 50*time.Millisecond, "the agent's no holds the push")
			assert.Equal(t, []string{"refs/heads/before-check", "said_no", "A TODO is left.", pushed}, []string{held.Ref, held.Reason, held.Message, held.Commit})
			promptMu.Lock()
			assert.Contains(t, beforePrompt, "Anorak is about to push branch before-check of this repository to GitHub, tj/before")
			assert.Contains(t, beforePrompt, "Keep ${{ github.token }} as text.", "the admin's prompt is text, not an expression")
			promptMu.Unlock()
			runID, err := strconv.ParseInt(path.Base(held.RunURL), 10, 64)
			require.NoError(t, err, held.RunURL)
			run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: runID})
			assert.Equal(t, []any{user2.ID, false}, []any{run.ApprovedBy, run.NeedApproval}, "approved as the admin it runs as")
			assert.Empty(t, hostRef("refs/heads/before-check"), "nothing was pushed")

			admin.MakeRequest(t, NewRequestWithValues(t, "POST", rig.codeRepo.Link()+"/settings/publish/push-anyway", map[string]string{"ref": held.Ref, "attempt": "stale"}), http.StatusConflict)
			admin.MakeRequest(t, NewRequestWithValues(t, "POST", rig.codeRepo.Link()+"/settings/publish/push-anyway", map[string]string{"ref": held.Ref, "attempt": held.Attempt}), http.StatusOK)
			require.Eventually(t, func() bool { return hostRef("refs/heads/before-check") == pushed }, 20*time.Second, 50*time.Millisecond, "Push anyway sends that commit")

			token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
			req := NewRequestWithJSON(t, "PUT", "/api/v1/repos/"+rig.codeRepo.FullName()+"/publish/before-push", api.PublishBeforePushOption{Kind: "nothing"}).AddTokenAuth(token)
			assert.Equal(t, "nothing", DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.PublishState{}).BeforePush.Kind)
			require.NoError(t, anorak_service.StopPublishing(ctx, user2, rig.codeRepo))
		})

		t.Run("BeforePublishingPipeline", func(t *testing.T) { // rule 18: a pipeline before each push, nobody's, decides the push
			dir := t.TempDir()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/user":
					_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
				case r.URL.Path == "/user/repos", strings.HasPrefix(r.URL.Path, "/repositories/"), strings.HasPrefix(r.URL.Path, "/repos/"):
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusCreated)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": 9, "name": "before-pipe", "private": true, "default_branch": "main",
						"owner": map[string]string{"login": "tj"}, "permissions": map[string]bool{"push": true},
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			defer anorak_service.MockGitHub(srv.URL, "file://"+dir+"/")()
			enc, err := secret.EncryptSecret(setting.SecretKey, "ghp_beforepipe1234")
			require.NoError(t, err)
			require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: user2.ID, Host: "github", Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))
			hostRepo := filepath.Join(dir, "tj", "before-pipe.git")
			_, _, err = gitcmd.NewCommand("init", "--bare", "--quiet").AddDynamicArguments(hostRepo).RunStdString(ctx)
			require.NoError(t, err)
			hostRef := func(ref string) string {
				out, _, _ := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(ref).WithDir(hostRepo).RunStdString(ctx)
				return strings.TrimSpace(out)
			}
			_, err = anorak_model.AddCILink(ctx, rig.codeRepo.ID, rig.ciRepo.ID, user2.ID)
			require.NoError(t, err)
			require.NoError(t, anorak_service.SyncStartRules(ctx, rig.ciRepo, anorak_service.TriggerChangeBy{Doer: user2}, false))
			def, err := anorak_service.ReadNodeDefinition(ctx, rig.ciRepo, rig.ciSHA, "pipelines/before.yaml", "review")
			require.NoError(t, err)
			require.NoError(t, anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{OwnerID: rig.ciRepo.OwnerID, CIRepoID: rig.ciRepo.ID, File: "pipelines/before.yaml", Node: "review", UserID: user2.ID, Hash: def.Hash}))
			_, err = anorak_service.Publish(ctx, user2, rig.codeRepo, api.PublishOption{Owner: "tj", Name: "before-pipe", Private: true, Sync: "all"})
			require.NoError(t, err)
			require.Eventually(t, func() bool { return hostRef("refs/heads/main") != "" }, 20*time.Second, 50*time.Millisecond, "with nothing before each push it goes")

			// the dialog lists the pipeline and saves it; a push to Anorak waits for its run, which runs as the node's
			// when-no-starter person, and its pass sends the push
			admin := loginUser(t, "user2")
			var pipelines []api.PublishBeforePipeline
			DecodeJSON(t, admin.MakeRequest(t, NewRequest(t, "GET", rig.codeRepo.Link()+"/settings/publish/pipelines"), http.StatusOK), &pipelines)
			i := slices.IndexFunc(pipelines, func(p api.PublishBeforePipeline) bool { return p.File == "pipelines/before.yaml" })
			require.GreaterOrEqual(t, i, 0, "%+v", pipelines)
			assert.Empty(t, pipelines[i].Problem)
			admin.MakeRequest(t, NewRequestWithValues(t, "POST", rig.codeRepo.Link()+"/settings/publish/change", map[string]string{
				"sync": "all", "before_kind": "pipeline", "before_trigger": strconv.FormatInt(pipelines[i].ID, 10),
			}), http.StatusOK)
			oldMain := hostRef("refs/heads/main")
			pushed := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"notes.txt": "before publishing"}).Commit.SHA
			move := unittest.AssertExistsAndLoadBean(t, &anorak_model.PublishMove{RepoID: rig.codeRepo.ID, NewSHA: pushed})
			assert.Equal(t, []any{oldMain, user2.ID, int64(0)}, []any{move.OldSHA, move.PusherID, move.Run}, "a person's push, recorded as it landed")
			var passed api.PublishAttempt
			require.Eventually(t, func() bool {
				s, err := anorak_service.GetPublishState(ctx, user2, rig.codeRepo)
				require.NoError(t, err)
				for _, a := range s.Attempts {
					if a.Ref == "refs/heads/main" && a.Commit == pushed && a.State == "passed" {
						passed = a
						return true
					}
				}
				return false
			}, 30*time.Second, 50*time.Millisecond, "the pipeline's pass lets the push go")
			require.Eventually(t, func() bool { return hostRef("refs/heads/main") == pushed }, 20*time.Second, 50*time.Millisecond)
			runID, err := strconv.ParseInt(path.Base(passed.RunURL), 10, 64)
			require.NoError(t, err, passed.RunURL)
			run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: runID})
			assert.Equal(t, []any{anorak_service.BeforePublishingEvent, int64(0), true}, []any{run.TriggerEvent, run.TriggerUserID, run.NoStatus})
			runFiles, err := anorak_model.ListRunFiles(ctx, run.ID)
			require.NoError(t, err)
			require.Len(t, runFiles, 1)
			actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: runFiles[0].ActionRunID})
			assert.Equal(t, []any{user_model.ActionsUserID, false}, []any{actionRun.ApprovedBy, actionRun.NeedApproval}, "let go by Anorak, which is nobody")
			assert.Equal(t, user2.ID, agentTaskOf(builtinTaskOf(t, actionRun, "review")).DriverID, "the node's when-no-starter person")

			token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
			req := NewRequest(t, "GET", "/api/v1/repos/"+rig.codeRepo.FullName()+"/publish/before-push/pipelines").AddTokenAuth(token)
			assert.NotEmpty(t, *DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &[]api.PublishBeforePipeline{}))
			req = NewRequestWithJSON(t, "PUT", "/api/v1/repos/"+rig.codeRepo.FullName()+"/publish/before-push", api.PublishBeforePushOption{Kind: "pipeline", Trigger: pipelines[i].ID}).AddTokenAuth(token)
			assert.Equal(t, "pipelines/before.yaml", DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.PublishState{}).BeforePush.Pipeline.File, "the same choice again")
			require.NoError(t, anorak_service.StopPublishing(ctx, user2, rig.codeRepo))
			require.NoError(t, anorak_service.UnlinkCIRepo(ctx, user2, rig.codeRepo, rig.ciRepo.ID))
		})

		t.Run("PromptNodeReturnsBody", func(t *testing.T) { // the mockup's summarize node
			run := rig.start(t, "pipelines/summarize.yaml", files["pipelines/summarize.yaml"], true)
			waitRun(t, run, actions_model.StatusSuccess)
			task := builtinTaskOf(t, run, "summarize")
			assert.Equal(t, map[string]string{"body": "- golang.org/x/net 0.30 -> 0.31"}, outputs(task))
			at := agentTaskOf(task)
			assert.Equal(t, user2.ID, at.DriverID, "it runs as the run's starter")
			assert.Equal(t, "claude-opus-5-5", at.Model)
			assert.True(t, at.Unlisted, "a prompt node's task stays out of the task lists")
			promptMu.Lock()
			assert.Equal(t, []string{`"" [submit_outputs]`}, promptSeen, "no workspace, and no tool but submit_outputs")
			assert.Contains(t, promptText, `{"node":{"job":"summarize","file":"pipelines/summarize.yaml"},"run":{"repository":`+strconv.Quote(rig.codeRepo.FullName()), "it sees the run it's part of")
			assert.Contains(t, promptText, `"started_by":"user2"`)
			assert.Contains(t, promptText, `{"name":"summarize","status":"running"}`)
			promptMu.Unlock()
			nodeRun, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "summarize", true)
			require.NoError(t, err)
			assert.Contains(t, nodeRun.Transcript, anorak_service.TranscriptRow{Kind: "returned", Text: `body = "- golang.org/x/net 0.30 -> 0.31"`})
		})

		t.Run("PromptNodeFailIf", func(t *testing.T) {
			content := strings.Replace(files["pipelines/summarize.yaml"], "for a PR body.", "for a PR body. MODE:why", 1) + "          fail-if: outputs.body == 'fail'\n          explain: true\n          chat: true\n"
			run := rig.start(t, "pipelines/summarize-fail.yaml", content, true)
			waitRun(t, run, actions_model.StatusFailure)
			task := builtinTaskOf(t, run, "summarize")
			assert.Equal(t, map[string]string{"body": "fail", "reason": "The changes list was empty."}, outputs(task), "later jobs still see what it returned")
			assert.Contains(t, taskLogText(t, task.ID), "fail-if is true: outputs.body == 'fail'\nWhy: The changes list was empty.")
			assert.False(t, agentTaskOf(task).Unlisted, "chat: true lists it")
		})

		t.Run("PromptNodeTimeout", func(t *testing.T) {
			content := strings.Replace(files["pipelines/summarize.yaml"], "for a PR body.", "for a PR body. MODE:wait", 1) + "          timeout: 2s\n"
			run := rig.start(t, "pipelines/summarize-slow.yaml", content, true)
			task := builtinTaskOf(t, run, "summarize")
			at := agentTaskOf(task)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, task.ID), "ran out of time")
			waitAgentStatus(at, agent.StatusStopped)
		})

		t.Run("PromptNodeInputs", func(t *testing.T) {
			run := rig.start(t, "pipelines/summarize-tools.yaml", files["pipelines/summarize.yaml"]+"          tools: read_issue\n", true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "summarize").ID), "tools isn't an input of anorak/prompt@v1")
		})

		t.Run("CommentWhenReviewFails", func(t *testing.T) { // the mockup's review and comment nodes, on a pull request's run
			branch := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "reviewed"}, map[string]string{"r.txt": "r"})
			require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{
				Repo:  rig.codeRepo,
				Issue: &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "reviewed", PosterID: user2.ID, Poster: user2, IsPull: true},
				PullRequest: &issues_model.PullRequest{
					HeadRepoID: rig.codeRepo.ID, BaseRepoID: rig.codeRepo.ID, HeadBranch: "reviewed", BaseBranch: "main", HeadRepo: rig.codeRepo, BaseRepo: rig.codeRepo, Type: issues_model.PullRequestGitea,
				},
			}))
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "reviewed"})
			content := agentReview("claude", "fail", "") + "  comment:\n    needs: review\n    if: failure()\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n" +
				"          tool: comment_on_pull_request\n          body: ${{ needs.review.outputs.notes }}\n"
			run := &actions_model.ActionRun{
				Title: "review-comment", RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: "pipelines/review-comment.yaml", TriggerUserID: user2.ID,
				Ref: fmt.Sprintf("refs/pull/%d/head", issue.Index), CommitSHA: branch.Commit.SHA, Event: webhook_module.HookEventPullRequest, TriggerEvent: string(webhook_module.HookEventPullRequest),
				EventPayload: fmt.Sprintf(`{"number":%d}`, issue.Index), Status: actions_model.StatusWaiting, IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(content), run, nil))
			waitRun(t, run, actions_model.StatusFailure)
			assert.Equal(t, actions_model.StatusSuccess, builtinTaskOf(t, run, "comment").Status, "comment runs because review failed")
			comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: issue.ID, Content: "two new tests"}) // the review's notes
			assert.Equal(t, user2.ID, comment.PosterID)
		})

		t.Run("OwnNodes", func(t *testing.T) { // the mockup's security-review, release-notes and comment-findings, from nodes/
			branch := testCreateFileInBranch(t, user2, rig.codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "own-nodes"}, map[string]string{"o.txt": "o"})
			require.NoError(t, pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{
				Repo:  rig.codeRepo,
				Issue: &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "own nodes", PosterID: user2.ID, Poster: user2, IsPull: true},
				PullRequest: &issues_model.PullRequest{
					HeadRepoID: rig.codeRepo.ID, BaseRepoID: rig.codeRepo.ID, HeadBranch: "own-nodes", BaseBranch: "main", HeadRepo: rig.codeRepo, BaseRepo: rig.codeRepo, Type: issues_model.PullRequestGitea,
				},
			}))
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "own nodes"})
			content := "on: workflow_call\njobs:\n" +
				"  security:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/security-review.yaml\n        with:\n          focus: MODE:secfail tokens\n          fail-on: medium\n" +
				"  notes:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/release-notes.yaml\n        with:\n          changes: MODE:notes fixed a bug\n" +
				"  comment:\n    needs: security\n    if: failure()\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/comment-findings.yaml\n        with:\n          findings: ${{ needs.security.outputs.findings }}\n" +
				"  gone:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/gone.yaml\n" +
				"  slow:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/slow.yaml\n        with:\n          t: 1h\n"
			run := &actions_model.ActionRun{
				Title: "own-nodes", RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: "pipelines/own-nodes.yaml", TriggerUserID: user2.ID,
				Ref: fmt.Sprintf("refs/pull/%d/head", issue.Index), CommitSHA: branch.Commit.SHA, Event: webhook_module.HookEventPullRequest, TriggerEvent: string(webhook_module.HookEventPullRequest),
				EventPayload: fmt.Sprintf(`{"number":%d,"pull_request":{"number":%d}}`, issue.Index, issue.Index), Status: actions_model.StatusWaiting, IsScopedRun: true, WorkflowRepoID: rig.ciRepo.ID, WorkflowCommitSHA: rig.ciSHA,
			}
			require.NoError(t, actions_service.PrepareRunAndInsert(ctx, []byte(content), run, nil))
			waitRun(t, run, actions_model.StatusFailure)

			security := builtinTaskOf(t, run, "security")
			assert.Equal(t, map[string]string{"verdict": "fail", "findings": "auth.go:12 logs the token"}, outputs(security))
			securityLog := taskLogText(t, security.ID)
			assert.Contains(t, securityLog, "Uses nodes/security-review.yaml (agent)")
			assert.Contains(t, securityLog, "fail-if is true")
			assert.Equal(t, "claude-opus-5-5", agentTaskOf(security).Model, "the node file's fields")
			promptMu.Lock()
			assert.Contains(t, securityPrompt, fmt.Sprintf("Review pull request #%d of %s", issue.Index, rig.codeRepo.FullName()), "a default from github")
			assert.Contains(t, securityPrompt, "problem of medium severity", "the step's input over the default")
			promptMu.Unlock()

			notes := builtinTaskOf(t, run, "notes")
			assert.Equal(t, actions_model.StatusSuccess, notes.Status)
			assert.Equal(t, map[string]string{"notes": "## Fixed\n- a bug"}, outputs(notes))

			assert.Equal(t, actions_model.StatusSuccess, builtinTaskOf(t, run, "comment").Status)
			comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{IssueID: issue.ID, Content: "auth.go:12 logs the token"})
			assert.Equal(t, user2.ID, comment.PosterID)

			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "gone").ID), "Anorak couldn't read nodes/gone.yaml")
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "slow").ID), "nodes/slow.yaml: runs.with.timeout can be at most 15m")
		})

		t.Run("SharedTools", func(t *testing.T) { // an agent reads and writes through the tool set, as the node's person
			issue := &issues_model.Issue{RepoID: rig.codeRepo.ID, Title: "triage me", PosterID: user2.ID, Poster: user2}
			require.NoError(t, issues_model.NewIssue(ctx, rig.codeRepo, issue, nil, nil))
			n := issue.Index
			got, refusals := map[string]string{}, map[string]string{}
			toolsScript = func(s *runnertest.Session) {
				run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: rig.codeRepo.ID, WorkflowID: "pipelines/review-tools.yaml"}) // the node may run before rig.start returns
				require.NoError(t, db.Insert(ctx, &anorak_model.RunFile{RunID: 4242, File: run.WorkflowID, ActionRunID: run.ID}))                        // an Anorak run's
				call := func(label, name, input string) {
					for _, tool := range s.Turn.Tools {
						if tool.Name == name {
							out, err := tool.Call(t.Context(), json.Value(input))
							if err != nil {
								refusals[label] = err.Error()
							}
							got[label] = out
							return
						}
					}
					refusals[label] = "not offered"
				}
				comment := fmt.Sprintf(`{"number":%d,"body":"triaged"}`, n)
				call("read", "read_issue", fmt.Sprintf(`{"number":%d}`, n))
				call("comment", "comment_on_issue", comment)
				call("push", "push", fmt.Sprintf(`{"branch":"agent-next","sha":%q,"create":true}`, rig.codeSHA))
				call("merge", "merge_pull_request", `{"number":1}`)
				call("bad", "comment_on_issue", fmt.Sprintf(`{"number":%d,"body":"x","labels":["a"]}`, n))

				// the host restarted after the comment was written, before its answer: the same call again reads it back
				row := unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeToolCall{Tool: "comment_on_issue", RepoID: rig.codeRepo.ID})
				_, err := db.GetEngine(ctx).ID(row.ID).Cols("attempt", "call_key", "done", "result").Update(&anorak_model.NodeToolCall{Attempt: "earlier", CallKey: "earlier-key"})
				require.NoError(t, err)
				call("again", "comment_on_issue", comment)
				call("twice", "comment_on_issue", comment) // in the same attempt: written again

				host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: cfg.ID})
				lease := s.Turn.Lease
				_, err = anorak_service.AgentLeaseNodeTool(ctx, host, lease.Attempt, lease.Gen, "merge_pull_request", &agent.NodeToolCall{Key: "k", Input: json.Value(`{}`)})
				refusals["unlisted"] = fmt.Sprint(err)
				adopted := unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeToolCall{ID: row.ID})
				_, err = anorak_service.AgentLeaseNodeTool(ctx, host, lease.Attempt, lease.Gen, "comment_on_issue", &agent.NodeToolCall{Key: adopted.CallKey, Input: json.Value(fmt.Sprintf(`{"number":%d,"body":"other"}`, n))})
				refusals["reused"] = fmt.Sprint(err)

				require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, rig.codeRepo, nil, []unit_model.Type{unit_model.TypeIssues}))
				call("denied", "comment_on_issue", fmt.Sprintf(`{"number":%d,"body":"denied"}`, n))
				require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, rig.codeRepo, []repo_model.RepoUnit{{RepoID: rig.codeRepo.ID, Type: unit_model.TypeIssues, Config: &repo_model.IssuesConfig{}}}, nil))
			}
			content := strings.Replace(agentReview("claude", "tools", ""), "tools: read_pipeline_run", "tools: read_issue, comment_on_issue, push", 1)
			run := rig.start(t, "pipelines/review-tools.yaml", content, true)
			waitRun(t, run, actions_model.StatusSuccess)

			assert.Contains(t, got["read"], "Reference only")
			assert.Contains(t, got["read"], `"title":"triage me"`)
			assert.Empty(t, refusals["comment"])
			assert.Equal(t, "not offered", refusals["merge"], "a tool the node doesn't list")
			assert.Contains(t, refusals["unlisted"], "the node doesn't list the tool merge_pull_request")
			assert.Contains(t, refusals["bad"], "labels isn't a field of comment_on_issue")
			assert.Contains(t, refusals["reused"], "key was given for another call")
			assert.Contains(t, refusals["denied"], "user2 can't read issues in "+rig.codeRepo.FullName(), "a refusal is the tool's error; the node goes on")
			assert.JSONEq(t, got["comment"], got["again"], "read back, not written again") // a map: its keys come in any order
			assert.NotEqual(t, got["comment"], got["twice"])
			assert.Equal(t, 2, unittest.GetCount(t, &issues_model.Comment{IssueID: issue.ID, Content: "triaged", PosterID: user2.ID}))

			branch, err := git_model.GetBranchExisting(ctx, rig.codeRepo.ID, "agent-next")
			require.NoError(t, err)
			assert.Equal(t, rig.codeSHA, branch.CommitID)
			cause, err := anorak_model.FindNodeToolCallCause(ctx, rig.codeRepo.ID, user2.ID, "refs/heads/agent-next", "", rig.codeSHA)
			require.NoError(t, err)
			require.NotNil(t, cause, "the loop guard sees the agent's push")
			assert.EqualValues(t, 4242, cause.RunID)
		})

		t.Run("MCPTools", func(t *testing.T) { // an agent calls its node's MCP tools, as described when the node started
			defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
			got, refusals := map[string]string{}, map[string]string{}
			var described string
			toolsScript = func(s *runnertest.Session) {
				call := func(label, name, input string) {
					for _, tool := range s.Turn.Tools {
						if tool.Name == name {
							out, err := tool.Call(t.Context(), json.Value(input))
							if err != nil {
								refusals[label] = err.Error()
							}
							got[label] = out
							if name == "team__lookup" {
								described = tool.Description
							}
							return
						}
					}
					refusals[label] = "not offered"
				}
				call("read", "team__lookup", `{"q":"otter"}`)
				call("bad", "team__lookup", `{"q":3}`)
				call("fail", "team__fail", `{}`)
				call("post", "team__post", `{"text":"hi"}`)

				// Anorak stopped during an earlier attempt's write: the same call again is never made again
				row := unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeToolCall{Tool: "team.post", RepoID: rig.codeRepo.ID})
				_, err := db.GetEngine(ctx).ID(row.ID).Cols("attempt", "call_key", "done", "result").Update(&anorak_model.NodeToolCall{Attempt: "earlier", CallKey: "earlier-key"})
				require.NoError(t, err)
				call("again", "team__post", `{"text":"hi"}`)

				host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: cfg.ID})
				_, err = anorak_service.AgentLeaseNodeTool(ctx, host, s.Turn.Lease.Attempt, s.Turn.Lease.Gen, "team__echo", &agent.NodeToolCall{Input: json.Value(`{}`)})
				refusals["unlisted"] = fmt.Sprint(err)
			}
			content := strings.Replace(agentReview("claude", "tools", ""), "tools: read_pipeline_run", "tools: team.lookup, team.fail, team.post", 1)
			run := rig.start(t, "pipelines/review-mcp.yaml", content, true)
			waitRun(t, run, actions_model.StatusSuccess)

			assert.Contains(t, described, "Finds a word")
			assert.Contains(t, described, "A tool of the MCP server team")
			assert.Contains(t, got["read"], "Reference only")
			assert.Contains(t, got["read"], "found otter")
			assert.Contains(t, refusals["bad"], "want string")
			assert.Equal(t, "team.fail failed: channel not found", refusals["fail"], "the server's error is the tool's; the node goes on")
			assert.Contains(t, got["post"], "posted")
			assert.Contains(t, refusals["again"], "team.post may already have run before Anorak stopped, so it isn't repeated")
			assert.EqualValues(t, 1, mcpPosts.Load())
			assert.Contains(t, refusals["unlisted"], "the node doesn't list the tool team__echo")

			run = rig.start(t, "pipelines/review-mcp-missing.yaml", strings.Replace(content, "team.post", "team.nope", 1), true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "review").ID), "team has no tool nope")
			assert.EqualValues(t, 0, nodeTasksOf(run), "it fails before its agent starts")
		})

		const token = "prog-token-0123456789"
		_, err = secret_model.InsertEncryptedSecret(ctx, 0, rig.codeRepo.ID, "PROG_TOKEN", token, "")
		require.NoError(t, err)
		for _, engine := range []string{"claude", "codex"} {
			t.Run("ProgramTools/"+engine, func(t *testing.T) { // the host starts a program server for the node, listing and calling it
				server, err := pipeline.ParseMCPServer("mcp/prog.yaml", []byte(files["mcp/prog.yaml"]))
				require.NoError(t, err)
				allow := func() {
					require.NoError(t, anorak_service.AllowMCPProgramAt(ctx, user2, rig.ciRepo, rig.ciSHA, "mcp/prog.yaml", server.ProgramDigest(), false))
				}
				allow()
				posts := progPosts.Load()
				got, refusals := map[string]string{}, map[string]string{}
				toolsScript = func(s *runnertest.Session) {
					call := func(label, name, input string) {
						for _, tool := range s.Turn.Tools {
							if tool.Name == name {
								out, err := tool.Call(t.Context(), json.Value(input))
								if err != nil {
									refusals[label] = err.Error()
								}
								got[label] = out
								return
							}
						}
						refusals[label] = "not offered"
					}
					call("read", "prog__lookup", `{"q":"otter"}`)
					call("post", "prog__post", `{"q":"hi"}`)
					call("bad", "prog__lookup", `{"q":3}`)

					// a call the running program calls a write is reserved at its start, and finishes only with its key
					host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: cfg.ID})
					step := func(c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
						return anorak_service.AgentLeaseNodeTool(ctx, host, s.Turn.Lease.Attempt, s.Turn.Lease.Gen, "prog__lookup", &c)
					}
					in := json.Value(`{"q":"live"}`)
					a, err := step(agent.NodeToolCall{Step: agent.NodeToolStart, Key: "live-1", Input: in, LiveWrite: true})
					require.NoError(t, err)
					assert.Equal(t, agent.NodeToolAnswer{Go: true, Write: true}, *a)
					result := json.Value(`{"content":[{"type":"text","text":"wrote"}]}`)
					_, err = step(agent.NodeToolCall{Step: agent.NodeToolFinish, Input: in, Result: result})
					refusals["keyless"] = fmt.Sprint(err)
					a, err = step(agent.NodeToolCall{Step: agent.NodeToolFinish, Key: "live-1", Input: in, LiveWrite: true, Result: result})
					require.NoError(t, err)
					assert.Equal(t, "wrote", a.Outputs["text"])
					a, err = step(agent.NodeToolCall{Step: agent.NodeToolFinish, Key: "live-1", Input: in, LiveWrite: true, Result: json.Value(`{"content":[{"type":"text","text":"again"}]}`)})
					require.NoError(t, err)
					assert.Equal(t, "wrote", a.Outputs["text"], "a finish whose answer was lost, sent again, answers what was stored")

					// the allowance is taken back mid-turn: the next start and the next call are refused
					require.NoError(t, anorak_model.RemoveMCPAllowance(ctx, user2.ID, rig.ciRepo.ID, "prog"))
					_, err = anorak_service.AgentLeaseNodeMCPEnv(ctx, host, s.Turn.Lease.Attempt, s.Turn.Lease.Gen, "prog")
					refusals["env"] = fmt.Sprint(err)
					call("revoked", "prog__lookup", `{"q":"seal"}`)
					_, err = anorak_service.AgentLeaseNodeTool(ctx, host, s.Turn.Lease.Attempt, s.Turn.Lease.Gen, "prog__lookup", &agent.NodeToolCall{Input: json.Value(`{}`)})
					refusals["stepless"] = fmt.Sprint(err)
					allow()
				}
				content := strings.Replace(agentReview(engine, "tools", ""), "tools: read_pipeline_run", "tools: prog.lookup, prog.post", 1)
				run := rig.start(t, "pipelines/review-prog-"+engine+".yaml", content, true)
				waitRun(t, run, actions_model.StatusSuccess)
				log := taskLogText(t, builtinTaskOf(t, run, "review").ID)
				assert.Contains(t, log, "Starts mcp/prog.yaml on agent host laptop to list its tools")

				assert.Contains(t, got["read"], "found otter with ***")
				assert.NotContains(t, got["read"], token)
				assert.Contains(t, got["post"], "posted")
				assert.Equal(t, posts+1, progPosts.Load(), "one write")
				assert.Contains(t, refusals["bad"], "want string", "checked against the snapshot's schema")
				assert.Contains(t, refusals["env"], "hasn't allowed")
				assert.Contains(t, refusals["revoked"], "hasn't allowed")
				assert.Contains(t, refusals["stepless"], "which the agent host calls itself")
				assert.Contains(t, refusals["keyless"], "finish it with the key its start reserved")
				row := unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeToolCall{Tool: "prog.post", ActionsTaskID: builtinTaskOf(t, run, "review").ID})
				assert.True(t, row.Done)
				assert.Contains(t, row.Result, "posted")
			})
		}

		t.Run("MalformedOutputsFail", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-bad.yaml", agentReview("claude", "bad", ""), true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "review").ID), "returned no outputs")
		})

		t.Run("ListOutputHoldingASecret", func(t *testing.T) {
			_, err := secret_model.InsertEncryptedSecret(ctx, user2.ID, 0, "NODE_SECRET", `s3"cr\et-value`, "")
			require.NoError(t, err)
			content := strings.Replace(agentReview("claude", "leak", ""), "            notes: text\n", "            notes: text\n            tags: list\n", 1)
			run := rig.start(t, "pipelines/review-leak.yaml", content, true)
			waitRun(t, run, actions_model.StatusSuccess)
			task := builtinTaskOf(t, run, "review")
			assert.NotContains(t, outputs(task), "tags", "JSON escaping doesn't hide the secret")
			logText := taskLogText(t, task.ID)
			assert.Contains(t, logText, `output "tags" dropped`)
			assert.NotContains(t, logText, "cr\\et-value")
		})

		t.Run("SecretIntoAnOwnNode", func(t *testing.T) { // a step may pass a secret into a node file's input; the log still hides it
			content := "on: workflow_call\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/leaky.yaml\n        with:\n          token: ${{ secrets.NODE_SECRET }}\n"
			run := rig.start(t, "pipelines/own-leak.yaml", content, true)
			waitRun(t, run, actions_model.StatusSuccess)
			task := builtinTaskOf(t, run, "review")
			assert.NotContains(t, outputs(task), "tags")
			logText := taskLogText(t, task.ID)
			assert.Contains(t, logText, `output "tags" dropped`)
			assert.NotContains(t, logText, "cr\\et-value")
			promptMu.Lock()
			assert.Contains(t, leakPrompt, `Check s3"cr\et-value.`, "the node file got the secret")
			promptMu.Unlock()
		})

		t.Run("LongTranscript", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-long.yaml", agentReview("claude", "long", ""), true)
			waitRun(t, run, actions_model.StatusSuccess)
			nodeRun, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "review", true)
			require.NoError(t, err)
			assert.Contains(t, nodeRun.Transcript, anorak_service.TranscriptRow{Kind: "tool", Name: "read_file", Text: "c149"}, "read past the first page")
			assert.Equal(t, "returned", nodeRun.Transcript[len(nodeRun.Transcript)-1].Kind)
		})

		t.Run("DeniedTool", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-tool.yaml", strings.Replace(agentReview("claude", "pass", ""), "read_pipeline_run", "edit_files", 1), true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "review").ID), `a node can't use the tool "edit_files"`)
		})

		t.Run("TimeoutStopsIt", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-slow.yaml", agentReview("claude", "wait", "          timeout: 2s\n"), true)
			task := builtinTaskOf(t, run, "review")
			at := agentTaskOf(task)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, task.ID), "ran out of time")
			waitAgentStatus(at, agent.StatusStopped)
		})

		t.Run("CancelStopsIt", func(t *testing.T) {
			run := rig.start(t, "pipelines/review-cancel.yaml", agentReview("claude", "wait", ""), true)
			at := agentTaskOf(builtinTaskOf(t, run, "review"))
			waitAgentStatus(at, agent.StatusRunning)
			jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
			require.NoError(t, err)
			_, err = actions_service.CancelRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), jobs)
			require.NoError(t, err)
			waitRun(t, run, actions_model.StatusCancelled)
			waitAgentStatus(at, agent.StatusStopped)
		})

		t.Run("NobodyStartedUsesTheOK", func(t *testing.T) {
			def, err := anorak_service.ReadNodeDefinition(ctx, rig.ciRepo, rig.ciSHA, "pipelines/nobody.yaml", "review")
			require.NoError(t, err)
			require.NoError(t, anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{OwnerID: rig.ciRepo.OwnerID, CIRepoID: rig.ciRepo.ID, File: "pipelines/nobody.yaml", Node: "review", UserID: user2.ID, Hash: def.Hash}))
			run := startAs("pipelines/nobody.yaml", files["pipelines/nobody.yaml"], user_model.ActionsUserID)
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Equal(t, user2.ID, agentTaskOf(builtinTaskOf(t, run, "review")).DriverID)

			def, err = anorak_service.ReadNodeDefinition(ctx, rig.ciRepo, rig.ciSHA, "pipelines/summarize.yaml", "summarize")
			require.NoError(t, err)
			require.NoError(t, anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{OwnerID: rig.ciRepo.OwnerID, CIRepoID: rig.ciRepo.ID, File: "pipelines/summarize.yaml", Node: "summarize", UserID: user2.ID, Hash: def.Hash}))
			run = startAs("pipelines/summarize.yaml", files["pipelines/summarize.yaml"], user_model.ActionsUserID)
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Equal(t, user2.ID, agentTaskOf(builtinTaskOf(t, run, "summarize")).DriverID, "a prompt node takes the same OK")

			run = startAs("pipelines/summarize-nobody.yaml", files["pipelines/summarize-nobody.yaml"], user_model.ActionsUserID)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "summarize").ID), "No person started this run, and the node has no when-no-starter")
		})

		// a node lost by a restart: claimed outside the runner, its state set as the crash left it, then reconciled
		builtinRow := func() *actions_model.ActionRunner {
			row, err := actions_model.GetRunnerByUUID(ctx, actions_model.BuiltinRunnerUUID)
			require.NoError(t, err)
			return row
		}
		lost := func(file, content string, deadline time.Duration, crash func(run *actions_model.ActionRun, task *actions_model.ActionTask, res *anorak_model.NodeTask)) (*actions_model.ActionRun, *actions_model.ActionTask) {
			restoreReconcile := test.MockVariableValue(&builtin.ReconcileInterval, time.Hour)
			restoreLive := test.MockVariableValue(&builtin.MaxLive, 0)
			time.Sleep(300 * time.Millisecond) // a reconcile already under way finishes first
			run := rig.start(t, file, content, true)
			var picked *runnerv1.Task
			require.Eventually(t, func() bool {
				p, ok, _, err := actions_service.TryPickTask(ctx, builtinRow())
				picked = p
				return err == nil && ok
			}, 20*time.Second, 50*time.Millisecond)
			task, err := actions_model.GetTaskByID(ctx, picked.GetId())
			require.NoError(t, err)
			res, err := anorak_model.ReserveNodeTask(ctx, &anorak_model.NodeTask{ActionsTaskID: task.ID, RepoID: rig.codeRepo.ID, ActorID: user2.ID, DeadlineUnix: timeutil.TimeStamp(time.Now().Add(deadline).Unix())})
			require.NoError(t, err)
			crash(run, task, res)
			restoreLive()
			restoreReconcile()
			return run, task
		}
		startByHand := func(run *actions_model.ActionRun, task *actions_model.ActionTask, mode string) *anorak_service.AgentCommandResult {
			start := anorak_service.NodeStart{
				Turn:   agent.NodeTurn{Tools: []string{"read_pipeline_run"}, Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}, {Name: "notes", Type: agent.OutputText}}, MaxTurns: 30, Commit: rig.codeSHA},
				Origin: agent.NodeOrigin{RunID: run.ID, JobID: task.JobID},
			}
			started, err := anorak_service.StartNodeTask(ctx, user2, rig.codeRepo, "review", "Review it. MODE:"+mode, agent.AIModel{Engine: "claude"}, start, fmt.Sprintf("node:%d", task.ID))
			require.NoError(t, err)
			return started
		}

		t.Run("CrashAfterReservation", func(t *testing.T) {
			run, _ := lost("pipelines/crash-reserved.yaml", agentReview("claude", "pass", ""), time.Hour, func(*actions_model.ActionRun, *actions_model.ActionTask, *anorak_model.NodeTask) {})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.EqualValues(t, 1, nodeTasksOf(run))
		})

		t.Run("RestartKeepsTheMCPSnapshot", func(t *testing.T) { // its MCP tools as first described, listed only once
			defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
			var described string
			toolsScript = func(s *runnertest.Session) {
				for _, tool := range s.Turn.Tools {
					if tool.Name == "team__lookup" {
						described = tool.Description
					}
				}
			}
			lists := mcpLists.Load()
			content := strings.Replace(agentReview("claude", "tools", ""), "tools: read_pipeline_run", "tools: team.lookup", 1)
			run, _ := lost("pipelines/crash-mcp.yaml", content, time.Hour, func(_ *actions_model.ActionRun, _ *actions_model.ActionTask, res *anorak_model.NodeTask) {
				res.MCPTools = []agent.NodeMCPTool{{Name: "team.lookup", Description: "As first described", InputSchema: json.Value(`{"type":"object"}`)}}
				_, err := db.GetEngine(ctx).ID(res.ID).Cols("mcp_tools").Update(res)
				require.NoError(t, err)
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, described, "As first described")
			assert.Equal(t, lists, mcpLists.Load())
		})

		t.Run("RestartKeepsTheRunContext", func(t *testing.T) { // the run as first read, so a retry sends the same task
			var prompt string
			toolsScript = func(s *runnertest.Session) { prompt = scriptedPrompt(s) }
			run, _ := lost("pipelines/crash-context.yaml", agentReview("claude", "tools", ""), time.Hour, func(_ *actions_model.ActionRun, _ *actions_model.ActionTask, res *anorak_model.NodeTask) {
				res.RunContext = "As first read"
				_, err := db.GetEngine(ctx).ID(res.ID).Cols("run_context").Update(res)
				require.NoError(t, err)
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, prompt, "\n\n---\nAs first read\n\n---\n")
		})

		t.Run("CrashAfterCreate", func(t *testing.T) {
			run, _ := lost("pipelines/crash-created.yaml", agentReview("claude", "pass", ""), time.Hour, func(run *actions_model.ActionRun, task *actions_model.ActionTask, _ *anorak_model.NodeTask) {
				startByHand(run, task, "pass")
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.EqualValues(t, 1, nodeTasksOf(run), "the receipt's task, not a second one")
		})

		t.Run("RestartReattaches", func(t *testing.T) {
			sessions := len(claude.Sessions())
			run, task := lost("pipelines/crash-stored.yaml", agentReview("claude", "pass", ""), time.Hour, func(run *actions_model.ActionRun, task *actions_model.ActionTask, res *anorak_model.NodeTask) {
				require.NoError(t, anorak_model.SetNodeTaskIndex(ctx, res.ID, startByHand(run, task, "pass").Index))
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.EqualValues(t, 1, nodeTasksOf(run))
			assert.Len(t, claude.Sessions(), sessions+1)
			assert.Equal(t, "pass", outputs(task)["verdict"])
		})

		t.Run("RestartPastTheDeadline", func(t *testing.T) {
			var at *anorak_service.AgentCommandResult
			run, task := lost("pipelines/crash-late.yaml", agentReview("claude", "wait", ""), -time.Second, func(run *actions_model.ActionRun, task *actions_model.ActionTask, res *anorak_model.NodeTask) {
				at = startByHand(run, task, "wait")
				require.NoError(t, anorak_model.SetNodeTaskIndex(ctx, res.ID, at.Index))
			})
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, task.ID), "ran out of time")
			waitAgentStatus(&anorak_model.AgentTask{RepoID: rig.codeRepo.ID, Index: at.Index}, agent.StatusStopped)
		})

		t.Run("RestartAfterALateAnswer", func(t *testing.T) {
			run, task := lost("pipelines/crash-late-answer.yaml", agentReview("claude", "pass", ""), -time.Second, func(run *actions_model.ActionRun, task *actions_model.ActionTask, res *anorak_model.NodeTask) {
				require.NoError(t, anorak_model.SetNodeTaskIndex(ctx, res.ID, startByHand(run, task, "pass").Index))
			})
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, task.ID), "ran out of time", "an answer after the deadline doesn't count")
		})

		t.Run("RestartOwnNodeKeepsItsCommit", func(t *testing.T) { // a resumed node reads its node file at the run's CI commit, not the branch's
			content := "on: workflow_call\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/review-pass.yaml\n"
			run, task := lost("pipelines/crash-own.yaml", content, time.Hour, func(*actions_model.ActionRun, *actions_model.ActionTask, *anorak_model.NodeTask) {
				_, err := files_service.ChangeRepoFiles(ctx, rig.ciRepo, user2, &files_service.ChangeRepoFilesOptions{
					OldBranch: "main", Files: []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "nodes/review-pass.yaml", ContentReader: strings.NewReader("runs: {using: anorak/approval@v1}\n")}},
				})
				require.NoError(t, err)
			})
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Equal(t, "pass", outputs(task)["verdict"])
		})

		t.Run("SweepStopsAnOrphan", func(t *testing.T) {
			var at *anorak_service.AgentCommandResult
			_, task := lost("pipelines/crash-ended.yaml", agentReview("claude", "wait", ""), time.Hour, func(run *actions_model.ActionRun, task *actions_model.ActionTask, _ *anorak_model.NodeTask) {
				at = startByHand(run, task, "wait") // created, its index never stored
				require.NoError(t, actions_model.StopTask(ctx, task.ID, actions_model.StatusCancelled))
			})
			waitAgentStatus(&anorak_model.AgentTask{RepoID: rig.codeRepo.ID, Index: at.Index}, agent.StatusStopped)
			require.Eventually(t, func() bool {
				res, err := anorak_model.GetNodeTask(ctx, task.ID)
				require.NoError(t, err)
				return res.Done
			}, 20*time.Second, 50*time.Millisecond)
		})

		t.Run("UnsupportedHost", func(t *testing.T) {
			stopRunner()
			require.NoError(t, <-stopped)
			hostRunning = false
			host, err := anorak_service.RepoAgentHost(ctx, rig.codeRepo)
			require.NoError(t, err)
			host.Capabilities.Extensions = []string{agent.ExtensionNodeTurns} // as an agent host from before prompt nodes reports
			_, err = db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
			require.NoError(t, err)
			run := rig.start(t, "pipelines/old-host-prompt.yaml", files["pipelines/summarize.yaml"], true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "summarize").ID), "can't run prompt nodes: update the agent host")

			host.Capabilities.Extensions = nil // as an agent host from before node turns reports
			_, err = db.GetEngine(ctx).ID(host.ID).Cols("capabilities").Update(host)
			require.NoError(t, err)
			run = rig.start(t, "pipelines/old-host.yaml", agentReview("claude", "pass", ""), true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "review").ID), "update the agent host")
		})
	})
}
