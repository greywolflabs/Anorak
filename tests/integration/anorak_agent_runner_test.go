// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/pubsub"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncBuffer collects what several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestAnorakAgentRunner runs the agent runner against the server with a scripted engine. The first turn streams and
// says secrets, asks for an approval and finishes once the driver answers; the second is stopped by its driver while
// it runs. Nothing the runner sends or logs holds a secret.
func TestAnorakAgentRunner(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		defer test.MockVariableValue(&runner.RenewEvery, 200*time.Millisecond)()
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		run := func(index int64, cmd anorak_service.AgentCommand) int64 {
			cmd.IdempotencyKey = uuid.NewString()
			r, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, index, cmd)
			require.NoError(t, err)
			return r.Index
		}
		task := func(index int64) *anorak_model.AgentTask {
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			require.NoError(t, err)
			return task
		}

		requestID := uuid.Must(uuid.NewV7()).String()
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			if s.Turn.Lease.Task != 1 {
				<-s.Stopped()
				return
			}
			for _, fx := range agenttest.SecretFixtures {
				if fx.Secret == agenttest.RegisteredSecret {
					continue // a task registers its real token, which the line after the loop says
				}
				cut := strings.Index(fx.Text, fx.Secret) + len(fx.Secret)/2
				s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: fx.Text[:cut]})
				// plain text past what any sanitizer holds back, which the server never shows
				s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Text: fx.Text[cut:] + strings.Repeat(" plain", 1000), End: true})
				s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "said " + fx.Text})
			}
			s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "pushing with " + s.Turn.Lease.GitToken})
			s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: "bash", Summary: "run it", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}})
			if a, ok := s.WaitAnswer(); ok && a.RequestID == requestID {
				for _, tool := range s.Turn.Tools {
					if tool.Name == "close_task" { // the person asked to close the task: it closes once the turn ends
						_, _ = tool.Call(t.Context(), json.Value(`{}`))
					}
				}
				s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
			}
		}}

		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		people := mappingSandbox{{ID: user2.ID, OSUser: "anorak-user2", UID: 1002}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people) // maps user2 before any task
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: user2.ID, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		live, unsubscribe := pubsub.DefaultBroker.Subscribe(anorak_service.AgentTaskTopic(repo.ID, 1))
		defer unsubscribe()
		var published syncBuffer
		go func() {
			for msg := range live {
				_, _ = published.Write(msg)
			}
		}()
		var logged syncBuffer
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() {
			stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(people).Run(runCtx)
		}()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()

		first := run(0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, Title: "Fix it", BaseBranch: "master", Engine: "claude", Text: "plan it"})
		require.Eventually(t, func() bool { return task(first).Status == agent.StatusNeedsYou }, 10*time.Second, 20*time.Millisecond)
		run(first, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
		require.Eventually(t, func() bool { return task(first).Status == agent.StatusDone }, 10*time.Second, 20*time.Millisecond, "the answer reached the engine, which finished the turn and closed the task")

		events, _, err := anorak_service.ListAgentEvents(ctx, repo, first, 0, 0)
		require.NoError(t, err)
		journal, err := json.Marshal(events)
		require.NoError(t, err)
		assert.Contains(t, string(journal), "said export ANTHROPIC_API_KEY=[REDACTED:anthropic_key]")
		assert.Contains(t, string(journal), "pushing with [REDACTED:")
		assert.Equal(t, agent.KindTurnCompleted, events[len(events)-2].Kind, "the turn ends first")
		assert.Equal(t, agent.KindTaskClosed, events[len(events)-1].Kind)
		assert.JSONEq(t, `{"reason":"agent"}`, string(events[len(events)-1].Data))
		assert.NotContains(t, string(journal), anorak_model.AgentPushToken(engine.Sessions()[0].Turn.Lease.Attempt))
		require.Eventually(t, func() bool { return strings.Contains(published.String(), `"kind":"delta.message"`) }, 5*time.Second, 20*time.Millisecond)
		for _, out := range []string{string(journal), published.String(), logged.String()} {
			agenttest.AssertNoSecrets(t, out)
		}

		// the driver stops the second turn while its engine runs: the runner's next renewal is fenced, and it stops the
		// engine
		second := run(0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, Title: "Then this", BaseBranch: "master", Engine: "claude", Text: "plan it"})
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 2 }, 10*time.Second, 20*time.Millisecond)
		run(second, anorak_service.AgentCommand{Op: anorak_service.OpStop})
		select {
		case <-engine.Sessions()[1].Stopped():
		case <-time.After(5 * time.Second):
			t.Fatal("the runner did not stop the engine of a stopped task")
		}
	})
}

// mappingSandbox is a sandbox that maps people for the host to report and makes no workspace the scripted engine needs.
type mappingSandbox []agent.HostUser

func (s mappingSandbox) People() ([]agent.HostUser, error) { return s, nil }

func (mappingSandbox) Prepare(context.Context, *agent.Lease, bool) (runner.Workspace, *runner.WorkspaceNote, error) {
	return noWorkspace{}, nil, nil
}

func (mappingSandbox) Workspaces() ([]agent.WorkspaceReport, error) { return nil, nil }

func (mappingSandbox) Inventory() ([]runner.InventoryEntry, error) { return nil, nil }

func (mappingSandbox) BindSave(context.Context, runner.SaveInstruction) error { return nil }

func (mappingSandbox) Cleanup(context.Context, agent.WorkspaceRemoval) (string, error) {
	return "", nil
}

func (mappingSandbox) Reconcile(context.Context) ([]runner.SavedWork, error) { return nil, nil }

type noWorkspace struct{}

func (noWorkspace) Dir() string { return "" }

func (noWorkspace) Start(context.Context, io.Writer, string, ...string) (*runner.Process, error) {
	return nil, errors.New("the scripted engine starts no program")
}
