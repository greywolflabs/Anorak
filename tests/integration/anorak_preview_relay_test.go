// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_runner_router "gitea.dev/routers/api/anorak/runner"
	anorak_service "gitea.dev/services/anorak"

	gitea_ws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoApp stands in for a task's app: it answers what it reads, closes after "bye" with "goodbye", on "flood" sends
// until the other side gives up on it, so no queue or socket buffer of any machine holds it all, and once the other side finished sending answers "eof" and closes. It notes
// each connection the other side finished or closed.
type echoApp struct {
	ln     net.Listener
	closed atomic.Int32
}

func newEchoApp(t *testing.T) *echoApp {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	a := &echoApp{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go a.serve(c)
		}
	}()
	return a
}

func (a *echoApp) port() int { return int(netip.MustParseAddrPort(a.ln.Addr().String()).Port()) }

func (a *echoApp) serve(c net.Conn) {
	defer c.Close()
	buf := make([]byte, 64*1024)
	for {
		n, err := c.Read(buf)
		if err != nil {
			if errors.Is(err, io.EOF) {
				a.closed.Add(1)
				_, _ = c.Write([]byte("eof")) // to a side that only finished sending
			}
			return
		}
		switch got := buf[:n]; {
		case bytes.Equal(got, []byte("bye")):
			_, _ = c.Write([]byte("goodbye"))
			return
		case bytes.Equal(got, []byte("flood")):
			chunk := make([]byte, 64*1024)
			for {
				if _, err := c.Write(chunk); err != nil {
					return // noted nowhere, whenever the host gives up on it
				}
			}
		default:
			_, _ = c.Write(got)
		}
	}
}

// previewsSandbox is a mappingSandbox whose host runs one app, user2's for task 1 of repo1, listening on its app's
// port, and refuses everything else as the sandbox does.
type previewsSandbox struct {
	mappingSandbox
	run   string
	app   *echoApp
	dials atomic.Int32
}

func (*previewsSandbox) PreviewsAvailable() bool                                      { return true }
func (*previewsSandbox) StartApps(context.Context)                                    {}
func (*previewsSandbox) StopApps()                                                    {}
func (*previewsSandbox) SetAppsChanged(func())                                        {}
func (*previewsSandbox) SetReservedPorts([]int)                                       {}
func (*previewsSandbox) AppReports(context.Context) ([]agent.AppReport, error)        { return nil, nil }
func (*previewsSandbox) StopAppRuns(context.Context, []agent.AppStop, []string) error { return nil }

func (s *previewsSandbox) AppOutput(_ context.Context, run string) ([]byte, error) {
	if run != s.run {
		return nil, runner.ErrAppNotFound
	}
	return bytes.Repeat([]byte("a line of output\n"), 10*1024), nil // several messages
}

func (s *previewsSandbox) DialApp(ctx context.Context, d runner.AppDial) (*net.TCPConn, error) {
	s.dials.Add(1)
	if d.Person != 2 || d.Run != s.run || d.Repo != 1 || d.Task != 1 || d.Port != s.app.port() {
		return nil, runner.ErrAppNotFound // a port the app doesn't listen on too
	}
	var dialer net.Dialer
	return dialer.DialTCP(ctx, "tcp4", netip.AddrPort{}, (&net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: d.Port}).AddrPort())
}

// runPreviewHost registers and runs a host with the sandbox until the test ends, once its control socket is held.
func runPreviewHost(t *testing.T, u *url.URL, name string, sandbox runner.Sandbox, people mappingSandbox, logged io.Writer) *runner.Config {
	ctx := t.Context()
	_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
	require.NoError(t, err)
	cfg, err := runner.RegisterRunner(ctx, u.String(), regToken, name, 1, nil, people)
	require.NoError(t, err)
	cfg.SpoolDir = filepath.Join(t.TempDir(), "spool")
	runCtx, stopRunner := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- runner.New(cfg, nil, logged).WithSandbox(sandbox).Run(runCtx) }()
	t.Cleanup(func() {
		stopRunner()
		require.NoError(t, <-stopped)
	})
	require.Eventually(t, func() bool {
		c, has, err := anorak_model.GetAgentTerminalControl(ctx, cfg.ID)
		return err == nil && has && c.Live(timeutil.TimeStampNow())
	}, 10*time.Second, 20*time.Millisecond)
	return cfg
}

// TestAnorakPreviewRelay carries a connection between a requester and a task's app through its host: through the
// process holding the host's control socket and through the internal routes as another process would. Each side's
// finish crosses it while the other way goes on, either side closing ends it, a requester that doesn't read is
// closed, every refusal comes back as its own error, a host without previews is never asked, and a host's stream
// takes only its own connections.
func TestAnorakPreviewRelay(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		defer test.MockVariableValue(&setting.AnorakAgents.TerminalRelayURL, u.String())()
		defer test.MockVariableValue(&anorak_runner_router.TerminalControlCheck, 200*time.Millisecond)()
		defer test.MockVariableValue(&runner.TerminalReconnectMax, time.Hour)() // a refused host doesn't come back within the test
		people := mappingSandbox{{ID: 2, OSUser: "anorak-user2", UID: 1002}}
		sandbox := &previewsSandbox{mappingSandbox: people, run: uuid.Must(uuid.NewV7()).String(), app: newEchoApp(t)}
		cfg := runPreviewHost(t, u, "laptop", sandbox, people, &syncBuffer{})
		host := anorak_model.AgentRunner{ID: cfg.ID}
		has, err := db.GetEngine(ctx).Get(&host)
		require.NoError(t, err)
		require.True(t, has)
		assert.Contains(t, host.Capabilities.Extensions, agent.ExtensionPreviews)

		req := anorak_service.PreviewRequest{Host: cfg.ID, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Run: sandbox.run, Port: sandbox.app.port()}
		exchange := func(t *testing.T, c net.Conn, send, want string) {
			_, err := c.Write([]byte(send))
			require.NoError(t, err)
			got := make([]byte, len(want))
			require.NoError(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
			_, err = io.ReadFull(c, got)
			require.NoError(t, err)
			assert.Equal(t, want, string(got))
		}
		for _, viaInternal := range []bool{false, true} {
			t.Run(fmt.Sprintf("ViaInternal=%v", viaInternal), func(t *testing.T) {
				defer test.MockVariableValue(&anorak_service.PreviewRelayViaInternal, viaInternal)()
				defer test.MockVariableValue(&agent.TerminalWriteTimeout, 300*time.Millisecond)()

				// the app's answer comes back; the app finishing leaves the requester's way open until it finishes too
				c, err := anorak_service.DialPreview(ctx, req)
				require.NoError(t, err)
				exchange(t, c, "hello", "hello")
				big := bytes.Repeat([]byte("0123456789abcdef"), 8*1024) // 128 KiB: several messages each way
				exchange(t, c, string(big), string(big))
				exchange(t, c, "bye", "goodbye")
				_, err = c.Read(make([]byte, 1))
				require.ErrorIs(t, err, io.EOF)
				assert.NoError(t, c.Cause(), "only the app's way finished")
				require.NoError(t, c.CloseWrite())
				require.Eventually(t, func() bool { return c.Cause() != nil }, 5*time.Second, 20*time.Millisecond)
				require.ErrorIs(t, c.Cause(), agent.ErrPreviewEnded)

				// the requester finishing reaches the app, whose answer still comes back
				closed := sandbox.app.closed.Load()
				c, err = anorak_service.DialPreview(ctx, req)
				require.NoError(t, err)
				exchange(t, c, "hi", "hi")
				require.NoError(t, c.CloseWrite())
				require.NoError(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
				rest, err := io.ReadAll(c)
				require.NoError(t, err)
				assert.Equal(t, "eof", string(rest))
				assert.Equal(t, closed+1, sandbox.app.closed.Load())
				require.Eventually(t, func() bool { return c.Cause() != nil }, 5*time.Second, 20*time.Millisecond)
				require.ErrorIs(t, c.Cause(), agent.ErrPreviewEnded)

				// the requester closing ends the app's connection
				c, err = anorak_service.DialPreview(ctx, req)
				require.NoError(t, err)
				exchange(t, c, "hi", "hi")
				require.NoError(t, c.Close())
				require.Eventually(t, func() bool { return sandbox.app.closed.Load() == closed+2 }, 5*time.Second, 20*time.Millisecond)

				// a requester that doesn't read is closed rather than buffered without end
				c, err = anorak_service.DialPreview(ctx, req)
				require.NoError(t, err)
				flooded := c
				t.Cleanup(func() { _ = flooded.Close() }) // the app writes until its side closes
				_, err = c.Write([]byte("flood"))
				require.NoError(t, err)
				require.Eventually(t, func() bool { return c.Cause() != nil }, 10*time.Second, 20*time.Millisecond) // cut off while unread
				assert.NotErrorIs(t, c.Cause(), agent.ErrPreviewEnded)
				require.NoError(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
				n, err := io.Copy(io.Discard, c)
				assert.Less(t, n, int64(64*1024*1024), "what the app sends beyond the queues and the sockets' buffers is never carried")
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				_ = c.Close()

				// an app's output, in several messages, and none of a run the host doesn't have
				text, err := anorak_service.ReadAppOutput(ctx, cfg.ID, sandbox.run, agent.MaxAppOutput)
				require.NoError(t, err)
				assert.Equal(t, strings.Repeat("a line of output\n", 10*1024), text)
				text, err = anorak_service.ReadAppOutput(ctx, cfg.ID, sandbox.run, 20)
				require.NoError(t, err)
				assert.Equal(t, "a line of output\n", text)

				// refusals: a port the app doesn't listen on, another person's app, an unknown run, nothing in between
				var refused *anorak_service.PreviewRefusedError
				other := req
				other.Port = sandbox.app.port() + 1
				_, err = anorak_service.DialPreview(ctx, other)
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, agent.PreviewNoApp, refused.Code)
				other = req
				other.Person = 4
				_, err = anorak_service.DialPreview(ctx, other)
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, agent.PreviewNoApp, refused.Code)
				other = req
				other.Run = uuid.Must(uuid.NewV7()).String()
				_, err = anorak_service.DialPreview(ctx, other)
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, agent.PreviewNoApp, refused.Code)
				_, err = anorak_service.ReadAppOutput(ctx, cfg.ID, other.Run, 100)
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, agent.PreviewNoApp, refused.Code)
			})
		}

		// the per-run cap, on the server: the host is asked for no more
		open := make([]*anorak_service.PreviewConn, 0, agent.MaxPreviewConnsPerRun)
		for range agent.MaxPreviewConnsPerRun {
			c, err := anorak_service.DialPreview(ctx, req)
			require.NoError(t, err)
			open = append(open, c)
		}
		dials := sandbox.dials.Load()
		_, err = anorak_service.DialPreview(ctx, req)
		require.ErrorIs(t, err, anorak_service.ErrPreviewBusy)
		assert.Equal(t, dials, sandbox.dials.Load())
		for _, c := range open[1:] {
			require.NoError(t, c.Close())
		}

		// a host without previews is never asked: its control socket stays as it was
		plain := &terminalsSandbox{mappingSandbox: people}
		plainCfg := runPreviewHost(t, u, "desktop", plain, people, &syncBuffer{})
		before, _, err := anorak_model.GetAgentTerminalControl(ctx, plainCfg.ID)
		require.NoError(t, err)
		other := req
		other.Host = plainCfg.ID
		_, err = anorak_service.DialPreview(ctx, other)
		require.ErrorIs(t, err, anorak_service.ErrPreviewUnsupported)
		defer test.MockVariableValue(&anorak_service.PreviewRelayViaInternal, true)()
		_, err = anorak_service.DialPreview(ctx, other)
		require.ErrorIs(t, err, anorak_service.ErrPreviewUnsupported)
		after, _, err := anorak_model.GetAgentTerminalControl(ctx, plainCfg.ID)
		require.NoError(t, err)
		assert.Equal(t, before.Generation, after.Generation)
		assert.True(t, after.Live(timeutil.TimeStampNow()))

		// a host's stream takes only its own connections: the laptop can't take one asked of another host
		_, regToken, err := anorak_service.CreateRunnerRegistrationToken(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance})
		require.NoError(t, err)
		rawCfg, err := runner.RegisterRunner(ctx, u.String(), regToken, "raw", 1, nil, nil)
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).ID(rawCfg.ID).Cols("capabilities").Update(&anorak_model.AgentRunner{Capabilities: agent.Capabilities{Extensions: []string{agent.ExtensionPreviews}}})
		require.NoError(t, err)
		dialAs := func(cfg *runner.Config, path string) *gitea_ws.Conn {
			header := http.Header{}
			header.Set(agent.RunnerUUIDHeader, cfg.UUID)
			header.Set("Authorization", "Bearer "+cfg.Token)
			conn, resp, err := gitea_ws.Dial(ctx, u.Scheme+"://"+u.Host+agent.RunnerAPIPrefix+path, &gitea_ws.DialOptions{HTTPHeader: header})
			require.NoError(t, err)
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			t.Cleanup(func() { _ = conn.CloseNow() })
			return conn
		}
		control := dialAs(rawCfg, agent.TerminalControlPath)
		require.NoError(t, control.Write(ctx, gitea_ws.MessageText, []byte(`{"type":"hello","protocol":1}`)))
		_, _, err = control.Read(ctx) // the server's hello
		require.NoError(t, err)
		rawReq := req
		rawReq.Host = rawCfg.ID
		dialed := make(chan error, 1)
		go func() {
			_, err := anorak_service.DialPreview(ctx, rawReq)
			dialed <- err
		}()
		var asked agent.TerminalControlMessage
		for asked.Type != agent.AppOpenRequest {
			_, b, err := control.Read(ctx)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(b, &asked))
		}
		_, _, err = dialAs(cfg, agent.PreviewStreamPath+asked.Conn).Read(ctx)
		assert.Equal(t, gitea_ws.StatusCode(4404), gitea_ws.CloseStatus(err))
		require.NoError(t, control.Write(ctx, gitea_ws.MessageText, []byte(`{"type":"app_failed","conn":"`+asked.Conn+`","code":"no_app"}`)))
		var refused *anorak_service.PreviewRefusedError
		require.ErrorAs(t, <-dialed, &refused)
		assert.Equal(t, agent.PreviewNoApp, refused.Code)

		// the control socket's checks hold for its connections too: revoking the host ends the one still open
		c := open[0]
		_, err = db.GetEngine(ctx).ID(cfg.ID).Cols("token_hash").Update(&anorak_model.AgentRunner{TokenHash: "revoked"})
		require.NoError(t, err)
		require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second))) // well within the shortened checks
		_, err = c.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF, "closed, not timed out")
		_ = c.Close()
	})
}
