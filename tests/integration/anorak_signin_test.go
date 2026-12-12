// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	repo_router "gitea.dev/routers/web/repo"
	anorak_service "gitea.dev/services/anorak"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signInSandbox is a terminalsSandbox that signs user2 in to its engines on an echoing terminal, which first says
// what it runs.
type signInSandbox struct{ *terminalsSandbox }

func (signInSandbox) EngineLoginsAvailable() bool { return true }

func (signInSandbox) OpenEngineLogin(_ context.Context, req runner.EngineLoginOpen) (runner.Terminal, error) {
	if req.Person != 2 {
		return nil, runner.ErrTerminalUnmapped
	}
	t := &echoTerminal{out: make(chan agent.TerminalFrame, 16), closed: make(chan struct{})}
	t.out <- agent.TerminalFrame{Type: agent.TerminalReady}
	t.out <- agent.TerminalFrame{Type: agent.TerminalData, Data: fmt.Appendf(nil, "%s %s", req.Engine, req.Action)}
	return t, nil
}

// TestAnorakSignInTerminal carries a sign-in terminal between a browser and the host that maps the person, through
// the server's relay as a workspace's terminal is: one at a time per person and engine, never for a person the host
// doesn't map, and only through a socket of the doer's own that the host may serve.
func TestAnorakSignInTerminal(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		sandbox := signInSandbox{&terminalsSandbox{mappingSandbox: mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}}}
		engines := []runner.Engine{&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription}}
		cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "laptop", 1, engines, sandbox.mappingSandbox)
		require.NoError(t, err)
		cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
		runCtx, stopRunner := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- runner.New(cfg, engines, &syncBuffer{}).WithSandbox(sandbox).Run(runCtx) }()
		defer func() {
			stopRunner()
			require.NoError(t, <-stopped)
		}()
		require.Eventually(t, func() bool {
			c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
			host, hostErr := anorak_service.GetAgentRunner(ctx, cfg.ID)
			return err == nil && has && c.Live(timeutil.TimeStampNow()) && hostErr == nil && slices.Contains(host.Capabilities.Extensions, agent.ExtensionEngineLogin)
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
		signIn := anorak_service.TerminalRequest{Host: cfg.ID, Person: 2, Rows: 30, Cols: 100, Login: &agent.TerminalLogin{Engine: "claude", Action: agent.EngineLogin}}
		for _, viaInternal := range []bool{false, true} {
			t.Run(fmt.Sprintf("ViaInternal=%v", viaInternal), func(t *testing.T) {
				defer test.MockVariableValue(&anorak_service.TerminalRelayViaInternal, viaInternal)()
				b, done := open(signIn)
				assert.Equal(t, agent.TerminalReady, next(b).Type)
				assert.Equal(t, "claude login", string(next(b).Data), "the host runs the sign-in the request names")

				_, busy := open(signIn)
				var refused *anorak_service.TerminalRefusedError
				require.ErrorAs(t, <-busy, &refused, "one sign-in per person and engine")
				assert.Equal(t, agent.TerminalFailureBusy, refused.Code)

				b.in <- agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("exit")}
				assert.Equal(t, agent.TerminalClosed, next(b).Type)
				require.ErrorIs(t, <-done, agent.ErrTerminalEnded)

				unmapped := signIn
				unmapped.Person = 4
				_, done = open(unmapped)
				require.ErrorAs(t, <-done, &refused)
				assert.Equal(t, agent.TerminalFailureUnmapped, refused.Code)
			})
		}

		origin := strings.TrimSuffix(setting.AppURL, "/")
		dial := func(t *testing.T, query string, session *TestSession, withOrigin bool) (*gitea_ws.Conn, int, error) {
			header := http.Header{}
			if withOrigin {
				header.Set("Origin", origin)
			}
			c := session.GetRawCookie(setting.SessionConfig.CookieName)
			header.Set("Cookie", c.Name+"="+c.Value)
			conn, resp, err := gitea_ws.Dial(t.Context(), fmt.Sprintf("ws://%s/user/settings/agents/login?%s", u.Host, query), &gitea_ws.DialOptions{HTTPHeader: header})
			if resp == nil {
				return conn, 0, err
			}
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			return conn, resp.StatusCode, err
		}
		closedWith := func(t *testing.T, conn *gitea_ws.Conn) (gitea_ws.StatusCode, string) {
			readCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second) // a socket left open fails rather than hangs
			defer cancel()
			for {
				if _, _, err := conn.Read(readCtx); err != nil {
					ce, _ := errors.AsType[gitea_ws.CloseError](err)
					return ce.Code, ce.Reason
				}
			}
		}
		query := func(host int64, engine string) string {
			return fmt.Sprintf("host=%d&engine=%s&action=login&rows=30&cols=100", host, engine)
		}

		user2 := loginUser(t, "user2")
		_, status, err := dial(t, query(cfg.ID, "claude"), user2, false)
		require.Error(t, err)
		assert.Equal(t, http.StatusForbidden, status, "a handshake from no origin, or another")
		for name, c := range map[string]struct {
			query   string
			session *TestSession
			code    gitea_ws.StatusCode
			reason  string
		}{
			"no such host":               {query(cfg.ID+1000, "claude"), user2, 4412, agent.TerminalFailureUnmapped}, // nothing to learn about it
			"engine not on host":         {query(cfg.ID, "codex"), user2, 4412, "unsupported"},
			"not mapped":                 {query(cfg.ID, "claude"), loginUser(t, "user4"), 4412, agent.TerminalFailureUnmapped},
			"not mapped, no such engine": {query(cfg.ID, "codex"), loginUser(t, "user4"), 4412, agent.TerminalFailureUnmapped}, // not unsupported: that's for whom it maps
			"no such action":             {strings.Replace(query(cfg.ID, "claude"), "action=login", "action=setup-token", 1), user2, 4400, "bad request"},
		} {
			conn, _, err := dial(t, c.query, c.session, true)
			require.NoError(t, err, name)
			code, reason := closedWith(t, conn)
			assert.Equal(t, c.code, code, name)
			assert.Equal(t, c.reason, reason, name)
		}

		conn, _, err := dial(t, query(cfg.ID, "claude"), user2, true)
		require.NoError(t, err)
		typ, msg, err := conn.Read(t.Context())
		require.NoError(t, err)
		require.Equal(t, gitea_ws.MessageBinary, typ)
		f, err := agent.DecodeTerminalFrame(msg)
		require.NoError(t, err)
		assert.Equal(t, agent.TerminalReady, f.Type)
		exit, err := agent.EncodeTerminalFrame(agent.TerminalFrame{Type: agent.TerminalData, Data: []byte("exit")})
		require.NoError(t, err)
		require.NoError(t, conn.Write(t.Context(), gitea_ws.MessageBinary, exit))
		code, _ := closedWith(t, conn)
		assert.Equal(t, gitea_ws.StatusNormalClosure, code)

		// the Agents page lists the hosts that map the doer, with their sign-ins there, and nobody else's
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: cfg.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected, Account: "max"}))
		connections := func(session *TestSession, status int) []anorak_service.HostConnections {
			resp := session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/connections"), status)
			if status != http.StatusOK {
				return nil
			}
			return DecodeJSON(t, resp, &struct {
				Hosts []anorak_service.HostConnections `json:"hosts"`
			}{}).Hosts
		}
		hosts := connections(user2, http.StatusOK)
		require.Len(t, hosts, 1)
		assert.Equal(t, cfg.ID, hosts[0].ID)
		assert.True(t, hosts[0].Online)
		assert.True(t, hosts[0].SignIn)
		require.Len(t, hosts[0].Engines, 1)
		require.NotNil(t, hosts[0].Engines[0].Connection)
		assert.Equal(t, "max", hosts[0].Engines[0].Connection.Account)
		assert.Empty(t, connections(loginUser(t, "user4"), http.StatusOK), "a host that doesn't map them")
		assert.Empty(t, hosts[0].ModelServers)
		check := NewRequestWithValues(t, "POST", "/user/settings/agents/model-servers/check", map[string]string{"host": strconv.FormatInt(cfg.ID, 10), "url": "http://localhost:11434"})
		assert.Equal(t, "host", DecodeJSON(t, user2.MakeRequest(t, check, http.StatusConflict), &api.AgentError{}).Error, "a host that checks no model servers")
		user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/model-servers/checks/1"), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/connections"), http.StatusSeeOther) // to sign in
		settingsLink := `href="` + setting.AppSubURL + `/user/settings/agents"`
		assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusOK).Body.String(), settingsLink)

		// the instance's policy no longer letting the doer use agents refuses a sign-in, and closes an open one within a
		// check, as no repo's access does for it
		defer test.MockVariableValue(&repo_router.AgentsLiveCheckInterval, 200*time.Millisecond)()
		conn, _, err = dial(t, query(cfg.ID, "claude"), user2, true)
		require.NoError(t, err)
		_, _, err = conn.Read(t.Context()) // ready
		require.NoError(t, err)
		require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 1, anorak_model.AgentPolicyOwner))
		defer func() { require.NoError(t, anorak_model.SetAgentInstance(ctx, 1, 1, anorak_model.AgentPolicyWriters)) }()
		code, reason := closedWith(t, conn)
		assert.Equal(t, gitea_ws.StatusCode(4404), code, reason)
		conn, _, err = dial(t, query(cfg.ID, "claude"), user2, true)
		require.NoError(t, err)
		code, _ = closedWith(t, conn)
		assert.Equal(t, gitea_ws.StatusCode(4404), code, "only the owner uses agents now")
		connections(user2, http.StatusNotFound)
		user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusNotFound)
		assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings"), http.StatusOK).Body.String(), settingsLink)
	})
}
