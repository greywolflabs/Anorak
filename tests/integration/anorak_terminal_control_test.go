// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_runner_router "gitea.dev/routers/api/anorak/runner"
	repo_router "gitea.dev/routers/web/repo"
	anorak_service "gitea.dev/services/anorak"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// terminalsSandbox is a mappingSandbox whose terminals are available.
type terminalsSandbox struct {
	mappingSandbox
	started, stopped atomic.Bool
	mu               sync.Mutex
	projects         map[int64]*agent.TerminalProject // the project each repo's folder was made from
	cloneURLs        map[int64]string                 // and the URL it was cloned from
}

func (*terminalsSandbox) TerminalsAvailable() bool         { return true }
func (s *terminalsSandbox) StartTerminals(context.Context) { s.started.Store(true) }
func (s *terminalsSandbox) StopTerminals()                 { s.stopped.Store(true) }

// OpenTerminal opens an echoing terminal for user2's project folder, making it from the request's project the first
// time, and refuses anything else as the sandbox does.
func (s *terminalsSandbox) OpenTerminal(_ context.Context, req runner.TerminalOpen) (runner.Terminal, error) {
	switch {
	case req.Person != 2:
		return nil, runner.ErrTerminalUnmapped
	case req.Kind != agent.WorkspaceProjectFolder:
		return nil, runner.ErrTerminalNoWorkspace
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projects[req.Repo] == nil && req.Project != nil {
		req.Making()
		if s.projects == nil {
			s.projects, s.cloneURLs = map[int64]*agent.TerminalProject{}, map[int64]string{}
		}
		s.projects[req.Repo], s.cloneURLs[req.Repo] = req.Project, req.CloneURL
	}
	t := &echoTerminal{out: make(chan agent.TerminalFrame, 16), closed: make(chan struct{})}
	t.out <- agent.TerminalFrame{Type: agent.TerminalReady}
	return t, nil
}

func (*terminalsSandbox) TerminalWindows() ([]agent.TerminalWindowReport, error) { return nil, nil }

func (*terminalsSandbox) CloseTerminalWindows(context.Context, agent.TerminalWindowReport) error {
	return nil
}

// echoTerminal says ready, then answers each input with it echoed and each resize with its size, and closes on
// "exit".
type echoTerminal struct {
	out       chan agent.TerminalFrame
	closed    chan struct{}
	closeOnce sync.Once
}

func (t *echoTerminal) Send(input []byte) error {
	if string(input) == "exit" {
		t.out <- agent.TerminalFrame{Type: agent.TerminalClosed, Reason: agent.TerminalEnded}
		return nil
	}
	t.out <- agent.TerminalFrame{Type: agent.TerminalData, Data: append([]byte("echo:"), input...)}
	return nil
}

func (t *echoTerminal) Resize(rows, cols int) error {
	t.out <- agent.TerminalFrame{Type: agent.TerminalData, Data: fmt.Appendf(nil, "size %d %d", rows, cols)}
	return nil
}

func (t *echoTerminal) Receive() (agent.TerminalFrame, error) {
	select {
	case f := <-t.out:
		return f, nil
	case <-t.closed:
		return agent.TerminalFrame{}, io.EOF
	}
}

func (*echoTerminal) Drained() bool { return false }

func (t *echoTerminal) Close() error {
	t.closeOnce.Do(func() { close(t.closed) })
	return nil
}

// browserEnd stands in for a browser's socket: what the test sends goes to the terminal, and what the terminal sends
// comes out.
type browserEnd struct {
	in, out chan agent.TerminalFrame
}

func (b *browserEnd) ReadFrame(ctx context.Context) (agent.TerminalFrame, error) {
	select {
	case f, ok := <-b.in:
		if !ok {
			return agent.TerminalFrame{}, io.EOF
		}
		return f, nil
	case <-ctx.Done():
		return agent.TerminalFrame{}, ctx.Err()
	}
}

func (b *browserEnd) WriteFrame(ctx context.Context, f agent.TerminalFrame) error {
	select {
	case b.out <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestAnorakTerminalRelay carries a terminal between a browser and its host: through the process holding the host's
// control socket, and through the internal routes as another process would, which the host's stream also takes. The
// host's refusals and an absent host come back as errors.
func TestAnorakTerminalRelay(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		sandbox := &terminalsSandbox{mappingSandbox: mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, nil, sandbox.mappingSandbox)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, nil, &syncBuffer{}).WithSandbox(sandbox).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()
		require.Eventually(t, func() bool {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
			return err == nil && has && c.Live(timeutil.TimeStampNow())
		}, 10*time.Second, 20*time.Millisecond)

		open := func(req anorak_service.TerminalRequest) (*browserEnd, chan error) {
			b := &browserEnd{in: make(chan agent.TerminalFrame, 4), out: make(chan agent.TerminalFrame, 4)}
			done := make(chan error, 1)
			go func() { done <- anorak_service.OpenTerminal(ctx, req, b) }()
			return b, done
		}
		next := func(b *browserEnd) agent.TerminalFrame {
			select {
			case f := <-b.out:
				return f
			case <-time.After(10 * time.Second):
				require.FailNow(t, "the terminal sent nothing")
				return agent.TerminalFrame{}
			}
		}
		project := anorak_service.TerminalRequest{Host: cfg.ID, Person: 2, Repo: 1, Kind: agent.WorkspaceProjectFolder, Rows: 30, Cols: 100}
		for _, viaInternal := range []bool{false, true} {
			t.Run(fmt.Sprintf("ViaInternal=%v", viaInternal), func(t *testing.T) {
				defer test.MockVariableValue(&anorak_service.TerminalRelayViaInternal, viaInternal)()
				b, done := open(project)
				assert.Equal(t, agent.TerminalReady, next(b).Type)
				b.in <- agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("hi")}
				assert.Equal(t, "echo:hi", string(next(b).Data))
				b.in <- agent.TerminalFrame{Type: agent.TerminalResize, Rows: 40, Cols: 120}
				assert.Equal(t, "size 40 120", string(next(b).Data))
				b.in <- agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("exit")}
				assert.Equal(t, agent.TerminalClosed, next(b).Type)
				require.ErrorIs(t, <-done, agent.ErrTerminalEnded)

				_, done = open(anorak_service.TerminalRequest{Host: cfg.ID, Person: 4, Repo: 1, Kind: agent.WorkspaceProjectFolder, Rows: 30, Cols: 100})
				var refused *anorak_service.TerminalRefusedError
				require.ErrorAs(t, <-done, &refused)
				assert.Equal(t, agent.TerminalFailureUnmapped, refused.Code)
				_, done = open(anorak_service.TerminalRequest{Host: cfg.ID, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: 9, Rows: 30, Cols: 100})
				require.ErrorAs(t, <-done, &refused)
				assert.Equal(t, agent.TerminalFailureNoWorkspace, refused.Code)
			})
		}

		_, done := open(anorak_service.TerminalRequest{Host: cfg.ID + 1000, Person: 2, Repo: 1, Kind: agent.WorkspaceProjectFolder, Rows: 30, Cols: 100})
		require.ErrorIs(t, <-done, anorak_service.ErrTerminalAway)

		t.Run("FirstUse", func(t *testing.T) {
			// a first terminal in the private repo2: evidence first, then the project, whose token fetches repo2 only
			enableAnorakAgents(t, 2)
			repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
			require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo2, cfg.ID))
			b, done := open(anorak_service.TerminalRequest{Host: cfg.ID, Person: 2, Repo: 2, Kind: agent.WorkspaceProjectFolder, Rows: 30, Cols: 100})
			assert.Equal(t, agent.TerminalReady, next(b).Type)
			close(b.in)
			require.Error(t, <-done)
			_, has, err := anorak_model.GetAgentHostWorkspace(ctx, cfg.ID, 2, 2)
			require.NoError(t, err)
			assert.True(t, has, "the server's evidence")
			sandbox.mu.Lock()
			project, cloneURL := sandbox.projects[2], sandbox.cloneURLs[2]
			sandbox.mu.Unlock()
			require.NotNil(t, project)
			assert.Equal(t, repo2.DefaultBranch, project.Branch)
			assert.Equal(t, "user2", project.Owner)
			assert.Equal(t, "repo2", project.Name)
			assert.Equal(t, u.String()+"user2/repo2.git", cloneURL, "from the server the host was registered with")
			grant, ok := anorak_model.AgentTerminalTokenGrant(project.Token)
			require.True(t, ok)
			assert.Equal(t, anorak_model.AgentTerminalGrant{Host: cfg.ID, Person: 2, Repo: 2, Generation: grant.Generation, Expires: grant.Expires}, grant)

			fetch := func(path, token string) *httptest.ResponseRecorder {
				return MakeRequest(t, NewRequest(t, "GET", path).AddBasicAuth("user2", token), NoExpectedStatus)
			}
			assert.Equal(t, http.StatusOK, fetch("/user2/repo2.git/info/refs?service=git-upload-pack", project.Token).Code)
			assert.Equal(t, http.StatusForbidden, fetch("/user2/repo2.git/info/refs?service=git-receive-pack", project.Token).Code, "it never pushes")
			assert.Equal(t, http.StatusForbidden, fetch("/user2/repo1.git/info/refs?service=git-upload-pack", project.Token).Code, "only its repo")
			assert.Equal(t, http.StatusForbidden, fetch("/user2/repo2.agents.git/info/refs?service=git-upload-pack", project.Token).Code, "not its agents store")
			expired := grant
			expired.Expires = timeutil.TimeStampNow() - 1
			assert.Equal(t, http.StatusUnauthorized, fetch("/user2/repo2.git/info/refs?service=git-upload-pack", anorak_model.AgentTerminalToken(expired)).Code)
			stale := grant
			stale.Generation++
			assert.Equal(t, http.StatusForbidden, fetch("/user2/repo2.git/info/refs?service=git-upload-pack", anorak_model.AgentTerminalToken(stale)).Code, "only under its claim")
		})
	})
}

// TestAnorakTerminalControl runs a host with terminals against the server: it claims its control socket once it has
// reported in, a second connection of the host is refused while the first holds it, and revoking the host's token
// closes the socket at the next check, releasing the claim.
func TestAnorakTerminalControl(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&anorak_runner_router.TerminalControlCheck, 200*time.Millisecond)()
		defer test.MockVariableValue(&runner.TerminalReconnectMax, time.Hour)() // a refused host doesn't come back within the test

		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		sandbox := &terminalsSandbox{mappingSandbox: mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, nil, sandbox.mappingSandbox)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, nil, &syncBuffer{}).WithSandbox(sandbox).Run(runCtx) }()

		claim := func() *anorak_model.AgentTerminalControl {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
			require.NoError(t, err)
			if !has {
				return nil
			}
			return c
		}
		require.Eventually(t, func() bool {
			c := claim()
			return c != nil && c.Live(timeutil.TimeStampNow())
		}, 10*time.Second, 20*time.Millisecond)
		assert.True(t, sandbox.started.Load())
		host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: cfg.ID})
		assert.Contains(t, host.Capabilities.Extensions, agent.ExtensionTerminals)

		header := http.Header{}
		header.Set(agent.RunnerUUIDHeader, cfg.UUID)
		header.Set("Authorization", "Bearer "+cfg.Token)
		second, resp, err := gitea_ws.Dial(ctx, u.Scheme+"://"+u.Host+agent.RunnerAPIPrefix+agent.TerminalControlPath, &gitea_ws.DialOptions{HTTPHeader: header})
		require.NoError(t, err)
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		_, _, err = second.Read(ctx)
		assert.Equal(t, gitea_ws.StatusCode(4409), gitea_ws.CloseStatus(err), "a second connection of the host waits for the first")
		_ = second.CloseNow()

		_, err = db.GetEngine(ctx).ID(cfg.ID).Cols("token_hash").Update(&anorak_model.AgentRunner{TokenHash: "revoked"})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			c := claim()
			return c != nil && !c.Live(timeutil.TimeStampNow())
		}, 5*time.Second, 20*time.Millisecond, "the next check closes it and releases the claim")

		stopRunner()
		require.NoError(t, <-stopped)
		assert.True(t, sandbox.stopped.Load(), "stopping the host ends its terminals")
	})
}

// TestAnorakTerminalSocket attaches a browser to its person's terminal through the terminal socket: only from the
// site's own origin, only for someone who may run the repo's agents, and with the host's frames both ways.
func TestAnorakTerminalSocket(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		sandbox := &terminalsSandbox{mappingSandbox: mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, nil, sandbox.mappingSandbox)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo1, cfg.ID))
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, nil, &syncBuffer{}).WithSandbox(sandbox).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()
		require.Eventually(t, func() bool {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
			return err == nil && has && c.Live(timeutil.TimeStampNow())
		}, 10*time.Second, 20*time.Millisecond)

		origin := strings.TrimSuffix(setting.AppURL, "/")
		dial := func(t *testing.T, query string, session *TestSession, withOrigin bool) (*gitea_ws.Conn, int, error) {
			header := http.Header{}
			if withOrigin {
				header.Set("Origin", origin)
			}
			c := session.GetRawCookie(setting.SessionConfig.CookieName)
			header.Set("Cookie", c.Name+"="+c.Value)
			conn, resp, err := gitea_ws.Dial(t.Context(), fmt.Sprintf("ws://%s/user2/repo1/agents/terminal?%s", u.Host, query), &gitea_ws.DialOptions{HTTPHeader: header})
			if resp == nil {
				return conn, 0, err
			}
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			return conn, resp.StatusCode, err
		}
		closedWith := func(t *testing.T, conn *gitea_ws.Conn) gitea_ws.StatusCode {
			for {
				if _, _, err := conn.Read(t.Context()); err != nil {
					return gitea_ws.CloseStatus(err)
				}
			}
		}
		send := func(t *testing.T, conn *gitea_ws.Conn, f agent.TerminalFrame) {
			msg, err := agent.EncodeTerminalFrame(f)
			require.NoError(t, err)
			require.NoError(t, conn.Write(t.Context(), gitea_ws.MessageBinary, msg))
		}
		next := func(t *testing.T, conn *gitea_ws.Conn) agent.TerminalFrame {
			typ, msg, err := conn.Read(t.Context())
			require.NoError(t, err)
			require.Equal(t, gitea_ws.MessageBinary, typ)
			f, err := agent.DecodeTerminalFrame(msg)
			require.NoError(t, err)
			return f
		}

		user2 := loginUser(t, "user2")
		_, status, err := dial(t, "rows=30&cols=100", user2, false)
		require.Error(t, err)
		assert.Equal(t, http.StatusForbidden, status, "a handshake from no origin, or another")

		conn, _, err := dial(t, "rows=30&cols=100", loginUser(t, "user4"), true)
		require.NoError(t, err)
		assert.Equal(t, gitea_ws.StatusCode(4404), closedWith(t, conn), "a reader can't use the repo's agents")

		conn, _, err = dial(t, "task=999&rows=30&cols=100", user2, true)
		require.NoError(t, err)
		assert.Equal(t, gitea_ws.StatusCode(4404), closedWith(t, conn), "no such task")

		conn, _, err = dial(t, "rows=30&cols=100", user2, true)
		require.NoError(t, err)
		assert.Equal(t, agent.TerminalReady, next(t, conn).Type)
		send(t, conn, agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("hi")})
		assert.Equal(t, "echo:hi", string(next(t, conn).Data))
		send(t, conn, agent.TerminalFrame{Type: agent.TerminalResize, Rows: 40, Cols: 120})
		assert.Equal(t, "size 40 120", string(next(t, conn).Data))
		send(t, conn, agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("exit")})
		assert.Equal(t, agent.TerminalClosed, next(t, conn).Type)
		assert.Equal(t, gitea_ws.StatusNormalClosure, closedWith(t, conn))

		// a project folder's Terminal is opened from the doer's own task, once it attached, and not by the page itself
		for index, driver := range map[int64]int64{61: 2, 62: 2, 63: 4, 64: 2} {
			task := &anorak_model.AgentTask{ID: index, OwnerID: 2, RepoID: 1, Index: index, DriverID: driver, Title: "Shop", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceProject}
			if index == 64 {
				task.WorkspaceMode = agent.WorkspaceWorktree
			}
			require.NoError(t, db.Insert(ctx, task))
		}
		opening := func(query string, attaches bool) *anorak_model.AgentFolderOpening {
			conn, _, err := dial(t, query+"&rows=30&cols=100", user2, true)
			require.NoError(t, err)
			if attaches {
				assert.Equal(t, agent.TerminalReady, next(t, conn).Type, query)
				send(t, conn, agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("exit")})
			}
			closedWith(t, conn)
			o, err := anorak_model.GetAgentFolderOpening(ctx, 2, 1, cfg.ID)
			require.NoError(t, err)
			require.NotNil(t, o)
			return o
		}
		first := opening("task=61", true)
		assert.EqualValues(t, 61, first.TaskID)
		assert.Equal(t, first, opening("task=62&again=1", true), "the page's own reconnect")
		assert.Equal(t, first, opening("task=64", false), "a build folder's")
		last := opening("task=63", true)
		assert.Zero(t, last.TaskID, "someone else's task")
		assert.Equal(t, first.Opening+1, last.Opening)

		// the repo moving to another host that would let the doer in too still ends an attachment to the first
		defer test.MockVariableValue(&repo_router.AgentsLiveCheckInterval, 200*time.Millisecond)()
		conn, _, err = dial(t, "rows=30&cols=100", user2, true)
		require.NoError(t, err)
		assert.Equal(t, agent.TerminalReady, next(t, conn).Type)
		_, regToken, err = anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		other := &terminalsSandbox{mappingSandbox: sandbox.mappingSandbox}
		otherCfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "desktop", 1, nil, other.mappingSandbox)
		require.NoError(t, err)
		otherCfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		otherCtx, stopOther := context.WithCancel(ctx)
		otherStopped := make(chan error, 1)
		go func() { otherStopped <- runner.New(otherCfg, nil, &syncBuffer{}).WithSandbox(other).Run(otherCtx) }()
		defer func() {
			stopOther()
			require.NoError(t, <-otherStopped)
		}()
		require.Eventually(t, func() bool {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, otherCfg.ID)
			return err == nil && has && c.Live(timeutil.TimeStampNow())
		}, 10*time.Second, 20*time.Millisecond)
		require.NoError(t, anorak_service.SetRepoAgentHost(ctx, repo1, otherCfg.ID))
		readCtx, cancelRead := context.WithTimeout(ctx, 5*time.Second) // well within the shortened checks, far below 25 seconds
		defer cancelRead()
		for {
			if _, _, err = conn.Read(readCtx); err != nil {
				break
			}
		}
		closeErr, ok := errors.AsType[gitea_ws.CloseError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, gitea_ws.StatusCode(4409), closeErr.Code)
		assert.Equal(t, "host_changed", closeErr.Reason)
	})
}
