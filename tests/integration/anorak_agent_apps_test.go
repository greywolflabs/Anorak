// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_saved_work_test && linux

package integration

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// appTestName is the name this test binary runs under as a task's app: listen serves HTTP on a loopback port, exit
// ends at once with the status it is given.
const appTestName = "anorak-test-app"

func init() {
	if filepath.Base(os.Args[0]) != appTestName || len(os.Args) < 2 {
		return
	}
	if os.Args[1] == "exit" {
		n, _ := strconv.Atoi(os.Args[2])
		os.Exit(n)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(3)
	}
	fmt.Println("listening on", l.Addr())
	hello := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}
	_ = http.Serve(l, http.HandlerFunc(hello)) //nolint:gosec // the test's app, on loopback
	os.Exit(0)
}

// promptOf is what the turn was asked: the task's text, or the last message's.
func promptOf(conv []agent.Envelope) string {
	for i := len(conv) - 1; i >= 0; i-- {
		if conv[i].Kind == agent.KindMessageUser || conv[i].Kind == agent.KindTaskCreated {
			var d struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(conv[i].Data, &d)
			return d.Text
		}
	}
	return ""
}

// TestAnorakAgentApps: an agent on a real host starts the task's app under its card, the app outlives the turn, a
// later identical start is the driver's Always for this task and answers the app that runs, another command asks
// again, an app that ends before it listens writes nothing to the journal, and stop_app ends it: the journal says each
// start and stop once, and the task's page data follows. A planning turn has no app tools.
func TestAnorakAgentApps(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		// an earlier test's save of a task with this host's ID and this task's number would have the folder removed
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentSave)))
		defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(true))()
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		t.Cleanup(runner.SetE2ETimings(100*time.Millisecond, 100*time.Millisecond))
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)

		bin := t.TempDir()
		exe, err := os.Executable()
		require.NoError(t, err)
		require.NoError(t, os.Symlink(exe, filepath.Join(bin, appTestName)))
		me, err := user.Current()
		require.NoError(t, err)
		cfgPath := filepath.Join(t.TempDir(), "sandbox.json")
		b, err := json.Marshal(sandbox.AdminConfig{
			Users: map[string]string{"2": me.Username}, Root: filepath.Join(t.TempDir(), "sandboxes"), Engines: map[string]string{"sh": "/bin/sh"},
			Path: bin + ":/usr/bin:/bin", Previews: true,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(cfgPath, b, 0o644))
		sb, restore, err := sandbox.NewCurrentUserForE2E(cfgPath)
		t.Cleanup(restore)
		require.NoError(t, err)
		spool := t.TempDir()
		require.NoError(t, os.Chmod(spool, 0o700))
		sb.KeepRecordsIn(filepath.Join(spool, "workspace-records"))
		sb.KeepSavesIn(filepath.Join(spool, "saved-work"), 0, 0)

		asked, said := make(chan string, 4), make(chan string, 8)
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			defer s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			tools := map[string]*runner.Tool{}
			for i := range s.Turn.Tools {
				tools[s.Turn.Tools[i].Name] = &s.Turn.Tools[i]
			}
			if tools[agent.ToolStartApp] == nil || tools[agent.ToolAppStatus] == nil || tools[agent.ToolStopApp] == nil {
				said <- "no app tools"
				return
			}
			call := func(name, input string) string {
				tool, in := tools[name], json.Value(input)
				if tool.Asks {
					callID := "c-" + uuid.NewString()[:8]
					allowed, err := tool.Ask(ctx, callID, in, func(card runner.Asked) (string, bool, error) {
						id := uuid.Must(uuid.NewV7()).String()
						s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
							RequestID: id, CallID: callID, Tool: name, Summary: card.Summary, Options: agent.ToolOptions(name), Pin: card.Pin, Seal: card.Seal,
						})
						asked <- id
						a, ok := s.WaitAnswer()
						return id, ok && a.Decision != agent.Deny, nil
					})
					if err != nil || !allowed {
						return fmt.Sprintf("not allowed: %v", err)
					}
				}
				out, err := tool.Call(ctx, in)
				if err != nil {
					return "error: " + err.Error()
				}
				return out
			}
			for step := range strings.SplitSeq(promptOf(s.Turn.Conversation), " then ") {
				switch step {
				case "start":
					said <- call(agent.ToolStartApp, `{"command":["`+appTestName+`","listen"],"wait":30}`)
				case "crash":
					said <- call(agent.ToolStartApp, `{"command":["`+appTestName+`","exit","3"],"wait":30}`)
				case "status":
					said <- call(agent.ToolAppStatus, `{}`)
				case "stop":
					said <- call(agent.ToolStopApp, `{}`)
				}
			}
		}}
		people, err := sb.People()
		require.NoError(t, err)
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = spool
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		var logged syncBuffer
		t.Cleanup(func() {
			if t.Failed() {
				t.Log("agent host log:\n" + logged.String())
			}
		})
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(sb).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()
		require.Eventually(t, func() bool { // the host says it runs apps with its first heartbeat
			host := anorak_model.AgentRunner{ID: cfg.ID}
			has, err := db.GetEngine(ctx).Get(&host)
			return err == nil && has && len(host.Capabilities.Extensions) > 0
		}, 10*time.Second, 50*time.Millisecond)

		wait := func(ch <-chan string) string {
			t.Helper()
			select {
			case v := <-ch:
				return v
			case <-time.After(30 * time.Second):
				t.Fatalf("the engine never got there; log:\n%s", logged.String())
				return ""
			}
		}
		answer := func(index int64, requestID string, decision agent.ApprovalDecision) {
			t.Helper()
			require.Eventually(t, func() bool { // once the host's batch carrying the card is in
				_, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: requestID, Decision: decision, IdempotencyKey: uuid.NewString()})
				return err == nil
			}, 10*time.Second, 50*time.Millisecond, "log:\n%s", logged.String())
		}
		idle := func() {
			t.Helper()
			require.Eventually(t, func() bool {
				active, err := db.Exist[anorak_model.AgentLease](ctx, builder.Eq{"state": anorak_model.LeaseActive})
				require.NoError(t, err)
				return !active
			}, 30*time.Second, 50*time.Millisecond, "the turn ended; log:\n%s", logged.String())
		}
		task := func(index int64) *anorak_model.AgentTask {
			t.Helper()
			task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			require.NoError(t, err)
			require.True(t, has)
			return task
		}
		message := func(index int64, text string, mode agent.Phase) {
			t.Helper()
			_, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, index, anorak_service.AgentCommand{Op: anorak_service.OpMessage, Text: text, Mode: mode, AfterSeq: task(index).HeadSeq, IdempotencyKey: uuid.NewString()})
			require.NoError(t, err)
		}
		journal := func(index int64) (out []string) {
			t.Helper()
			events, _, err := anorak_service.ListAgentEvents(ctx, repo, index, 0, 0)
			require.NoError(t, err)
			for _, e := range events {
				if strings.HasPrefix(string(e.Kind), "x.preview.") {
					out = append(out, string(e.Kind))
				}
			}
			return out
		}
		apps := func(taskID int64) (rows []*anorak_model.AgentApp) {
			t.Helper()
			require.NoError(t, db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID}).Asc("id").Find(&rows))
			return rows
		}

		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "Shop", BaseBranch: "master", Engine: "claude", Text: "start then status", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		index := created.Index
		answer(index, wait(asked), agent.AllowTask)
		up := wait(said)
		require.Contains(t, up, "The app is up, on port ", "log:\n%s", logged.String())
		assert.Contains(t, wait(said), "The app is running, on port ", "%+v", apps(task(index).ID))
		idle()
		id := task(index).ID
		rows := apps(id)
		require.Len(t, rows, 1)
		require.Equal(t, agent.AppRunning, rows[0].State, "the app outlives the turn: %+v", rows[0])
		require.Len(t, rows[0].Ports, 1)
		get := func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", rows[0].Ports[0]), nil)
			require.NoError(t, err)
			res, err := http.DefaultClient.Do(req)
			if err == nil {
				res.Body.Close()
			}
			return err
		}
		require.NoError(t, get())
		assert.Equal(t, []string{"x.preview.started"}, journal(index))
		assert.Equal(t, &agent.TaskApp{Run: rows[0].ID, State: agent.AppRunning, Ports: rows[0].Ports, Path: "/", Source: agent.AppSourceAgent}, task(index).App)
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		req := NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d", index)).AddTokenAuth(token)
		page := DecodeJSON(t, MakeRequest(t, req, http.StatusOK), map[string]any{})
		assert.Equal(t, map[string]any{"run": rows[0].ID, "state": "running", "ports": []any{float64(rows[0].Ports[0])}, "path": "/", "source": "agent", "mine": true}, page["app"])

		message(index, "start", agent.PhaseBuild) // the driver's Always for this task: no card
		assert.Contains(t, wait(said), "The task's app runs already")
		idle()
		assert.Len(t, apps(id), 1)

		message(index, "stop then crash", agent.PhaseBuild)
		assert.Equal(t, "The app stopped.", wait(said))
		answer(index, wait(asked), agent.AllowOnce) // another command asks again
		assert.Contains(t, wait(said), "The app ended before it listened, crashing with status 3")
		idle()
		assert.Equal(t, []string{"x.preview.started", "x.preview.stopped"}, journal(index), "a run that never listened writes nothing")
		app := task(index).App
		require.NotNil(t, app)
		assert.Equal(t, agent.AppStopped, app.State)
		assert.Equal(t, agent.AppStopAgent, app.Reason)
		assert.Error(t, get(), "the app is gone")

		message(index, "start", agent.PhasePlan)
		assert.Equal(t, "no app tools", wait(said), "a planning turn")
		idle()
	})
}
