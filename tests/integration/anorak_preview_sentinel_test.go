// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/pubsub"

	gitea_ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPreviewSentinel sends a random sentinel, which no redaction rule matches, through a preview's connection
// to a task's app and back, here and through the internal routes, and in malformed messages to a host's control socket
// and the internal route; then it finds it in none of the places agent content goes: events and the journal,
// published events and deltas, the host's spool, kept while a turn runs, and log, the server's logs, and no close
// reason. That turn shows each of those places live.
func TestAnorakPreviewSentinel(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute) // every socket exchange is bounded
		defer cancel()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		defer test.MockVariableValue(&runner.PollEvery, 50*time.Millisecond)()
		sentinel := "zqsentinel" + strings.ToLower(rand.Text())
		for _, rule := range agent.BuiltinRules {
			require.NotRegexp(t, rule.Pattern, sentinel)
		}
		recorder := &recordingBroker{Broker: pubsub.DefaultBroker}
		defer test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, recorder)()
		checkLogs := checkLogsHoldNone(t, []string{sentinel})
		routerLive, cancelRouterLive := test.NewLogChecker("router")
		defer cancelRouterLive()
		routerLive.Filter(agent.RunnerAPIPrefix) // the host's calls, all the time

		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		release := make(chan struct{})
		engine := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: func(s *runnertest.Session) {
			s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: strings.Repeat("control delta ", 1000), End: true})
			s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "control event"})
			<-release // the turn runs, its spool kept, while the preview carries the sentinel
			s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		}}
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		people := mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}
		sandbox := &previewsSandbox{mappingSandbox: people, run: uuid.Must(uuid.NewV7()).String(), app: newEchoApp(t)}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, []runner.Engine{engine}, people)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo, cfg.ID))
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		var logged syncBuffer
		runCtx, stopRunner := context.WithCancel(t.Context())
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, []runner.Engine{engine}, &logged).WithSandbox(sandbox).Run(runCtx) }()
		released := false
		defer func() {
			if !released {
				close(release)
			}
			stopRunner()
			require.NoError(t, <-stopped)
		}()
		require.Eventually(t, func() bool {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
			return err == nil && has && c.Live(timeutil.TimeStampNow())
		}, 10*time.Second, 20*time.Millisecond)

		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Control", BaseBranch: "master", Engine: "claude", Text: "plan it", IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		require.Eventually(t, func() bool { return len(engine.Sessions()) == 1 }, 10*time.Second, 20*time.Millisecond)
		attempt := engine.Sessions()[0].Turn.Lease.Attempt
		spool := func() (string, error) {
			root, err := os.OpenRoot(cfg.SpoolDir)
			if errors.Is(err, fs.ErrNotExist) {
				return "", nil
			}
			if err != nil {
				return "", err
			}
			defer root.Close()
			entries, err := fs.ReadDir(root.FS(), ".")
			if err != nil {
				return "", err
			}
			var all strings.Builder
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".spool-") {
					continue
				}
				b, err := root.ReadFile(e.Name())
				if errors.Is(err, fs.ErrNotExist) {
					continue // gone since the listing
				}
				if err != nil {
					return "", err
				}
				all.Write(b)
			}
			return all.String(), nil
		}
		require.Eventually(t, func() bool {
			kept, err := spool()
			return err == nil && strings.Contains(kept, attempt)
		}, 10*time.Second, 20*time.Millisecond, "the running turn's spool is kept")

		// the preview carries the sentinel to the app and back, here and through the internal routes
		req := anorak_service.PreviewRequest{Host: cfg.ID, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Run: sandbox.run, Port: sandbox.app.port()}
		for _, viaInternal := range []bool{false, true} {
			func() {
				defer test.MockVariableValue(&anorak_service.PreviewRelayViaInternal, viaInternal)()
				c, err := anorak_service.DialPreview(ctx, req)
				require.NoError(t, err)
				defer c.Close()
				_, err = c.Write([]byte(sentinel))
				require.NoError(t, err)
				got := make([]byte, len(sentinel))
				require.NoError(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
				_, err = io.ReadFull(c, got)
				require.NoError(t, err)
				assert.Equal(t, sentinel, string(got), "the app answers it")
			}()
		}

		closeOf := func(conn *gitea_ws.Conn) gitea_ws.CloseError {
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					ce, ok := errors.AsType[gitea_ws.CloseError](err)
					require.True(t, ok, "%v", err)
					return ce
				}
			}
		}
		// malformed preview messages carrying it, which end their sockets without repeating it: to a host's control
		// socket...
		_, regToken, err = anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		other, err := runner.RegisterRunner(ctx, u.String(), regToken, "desktop", 1, nil, nil)
		require.NoError(t, err)
		header := http.Header{}
		header.Set(agent.RunnerUUIDHeader, other.UUID)
		header.Set("Authorization", "Bearer "+other.Token)
		conn, resp, err := gitea_ws.Dial(ctx, u.Scheme+"://"+u.Host+agent.RunnerAPIPrefix+agent.TerminalControlPath, &gitea_ws.DialOptions{HTTPHeader: header})
		require.NoError(t, err)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		require.NoError(t, conn.Write(ctx, gitea_ws.MessageText, []byte(`{"type":"hello","protocol":1}`)))
		_, _, err = conn.Read(ctx) // the server's hello
		require.NoError(t, err)
		require.NoError(t, conn.Write(ctx, gitea_ws.MessageText, []byte(`{"type":"app_failed","conn":"`+sentinel+`","code":"`+sentinel+`"}`)))
		ce := closeOf(conn)
		assert.Equal(t, gitea_ws.StatusCode(4400), ce.Code)
		assert.NotContains(t, ce.Reason, sentinel)
		// ...to the host's stream route, as a connection nobody asked for...
		header = http.Header{}
		header.Set(agent.RunnerUUIDHeader, cfg.UUID)
		header.Set("Authorization", "Bearer "+cfg.Token)
		conn, resp, err = gitea_ws.Dial(ctx, u.Scheme+"://"+u.Host+agent.RunnerAPIPrefix+agent.PreviewStreamPath+strings.Repeat("ab", 32), &gitea_ws.DialOptions{HTTPHeader: header})
		require.NoError(t, err)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		_ = conn.Write(ctx, gitea_ws.MessageBinary, []byte(sentinel))
		assert.NotContains(t, closeOf(conn).Reason, sentinel)
		// ...and to the internal route another process opens
		header = http.Header{}
		header.Set("X-Gitea-Internal-Auth", "Bearer "+setting.InternalToken)
		conn, resp, err = gitea_ws.Dial(ctx, u.Scheme+"://"+u.Host+"/api/internal/anorak/preview/open", &gitea_ws.DialOptions{HTTPHeader: header})
		require.NoError(t, err)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		require.NoError(t, conn.Write(ctx, gitea_ws.MessageText, []byte(`{"host":1,"run":"`+sentinel+`"}`)))
		assert.NotContains(t, closeOf(conn).Reason, sentinel)

		// none of it reached the running turn's spool; then the turn ends
		kept, err := spool()
		require.NoError(t, err)
		assert.Contains(t, kept, attempt)
		assert.NotContains(t, kept, sentinel, "the host's spool holds no connection bytes")
		close(release)
		released = true
		require.Eventually(t, func() bool {
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
			return err == nil && task.Status == agent.StatusIdle
		}, 10*time.Second, 20*time.Millisecond)

		// nor any other place agent content goes, which the turn shows live
		events, _, err := anorak_service.ListAgentEvents(ctx, repo, created.Index, 0, 0)
		require.NoError(t, err)
		journal, err := json.Marshal(events)
		require.NoError(t, err)
		commits, _, err := gitcmd.NewCommand("log", "-p", "--glob=refs/anorak/*").WithRepo(repo.AgentsStorageRepo()).RunStdString(ctx)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return strings.Contains(recorder.String(), "control delta") }, 5*time.Second, 20*time.Millisecond)
		for _, sink := range []struct{ name, text, live string }{
			{"events", string(journal), "control event"},
			{"journal", commits, "control event"},
			{"published events and deltas", recorder.String(), "control delta"},
			{"host log", logged.String(), "terminal control socket connected"},
		} {
			assert.Contains(t, sink.text, sink.live, "the %s are live", sink.name)
			assert.NotContains(t, sink.text, sentinel, "the %s hold no connection bytes", sink.name)
		}
		checkLogs()
		found, _ := routerLive.Check(time.Second)
		assert.Equal(t, []bool{true}, found, "the router log is live")
	})
}
