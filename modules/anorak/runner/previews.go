// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"

	"github.com/coder/websocket"
)

// appDialTimeout bounds connecting to an app's port and proving the connection, within the server's wait for the
// connection's stream.
const appDialTimeout = 5 * time.Second

// previewSession is the preview connections one control socket's session carries (docs/anorak/agents.md, "The
// relay"), each ending with it.
type previewSession struct {
	mu    sync.Mutex
	open  map[string]context.CancelFunc // by connection
	byApp map[string]int                // by run or window
}

func newPreviewSession() *previewSession {
	return &previewSession{open: map[string]context.CancelFunc{}, byApp: map[string]int{}}
}

// appOpen takes the server's ask for a connection to a port of a task's app, or for its output: within the caps, it
// carries it on a stream of its own, or tells the server why it can't.
func (r *Runner) appOpen(session context.Context, control *websocket.Conn, open *sync.WaitGroup, s *previewSession, m *agent.TerminalControlMessage) {
	a := r.apps()
	if a == nil { // the server asks only a host listing ext:previews; one that stopped listing it answers so
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	app, id := m.Run+m.Window+m.Pic, m.Conn+m.Req
	s.mu.Lock()
	_, dup := s.open[id]
	busy := dup || len(s.open) >= agent.MaxPreviewConnsPerHost || s.byApp[app] >= agent.MaxPreviewConnsPerRun
	var ctx context.Context
	if !busy {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(session)
		s.open[id] = cancel
		s.byApp[app]++
	}
	s.mu.Unlock()
	if busy {
		r.appFailed(session, control, m, agent.PreviewBusy)
		return
	}
	open.Go(func() {
		switch m.Type {
		case agent.AppOutputRequest:
			r.sendAppOutput(ctx, session, control, a, m)
		case agent.PictureDownloadRequest:
			r.sendPictureFile(ctx, session, control, m)
		case agent.PictureUploadRequest:
			r.takePictureFile(ctx, session, control, m)
		default:
			r.carryApp(ctx, session, control, a, m)
		}
		s.mu.Lock()
		s.open[id]()
		delete(s.open, id)
		if s.byApp[app]--; s.byApp[app] == 0 {
			delete(s.byApp, app)
		}
		s.mu.Unlock()
	})
}

// appClose ends a connection the server no longer waits for.
func (s *previewSession) appClose(conn string) {
	s.mu.Lock()
	if cancel := s.open[conn]; cancel != nil {
		cancel()
	}
	s.mu.Unlock()
}

// carryApp connects to the app's port, which the sandbox proves is the app's before a byte goes either way, then
// carries the connection on a stream of its own until either side ends it. Its logs name the app, the port and a code,
// never what the connection carries.
func (r *Runner) carryApp(ctx, session context.Context, control *websocket.Conn, a AppSandbox, m *agent.TerminalControlMessage) {
	dialCtx, cancel := context.WithTimeout(ctx, appDialTimeout)
	app, err := a.DialApp(dialCtx, AppDial{Person: m.Person, Repo: m.Repo, Kind: m.Kind, Task: m.Task, Run: m.Run, Window: m.Window, Port: m.Port})
	cancel()
	if err != nil {
		code := agent.PreviewError
		switch {
		case errors.Is(err, ErrAppNotFound):
			code = agent.PreviewNoApp
		case errors.Is(err, ErrNotTheApp):
			code = agent.PreviewNotTheApp
		case errors.Is(err, ErrAppRefused):
			code = agent.PreviewRefused
		}
		r.log.Info("a preview's connection refused", "run", m.Run, "window", m.Window, "port", m.Port, "code", code)
		r.appFailed(session, control, m, code)
		return
	}
	defer app.Close()
	dialCtx, cancel = context.WithTimeout(ctx, terminalHelloTimeout)
	stream, err := r.client.DialPreviewStream(dialCtx, m.Conn)
	cancel()
	if err != nil {
		r.log.Warn("dial a preview's stream", "run", m.Run, "window", m.Window, "port", m.Port, "code", agent.PreviewError)
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	why := agent.PumpPreview(ctx, agent.NewPreviewSocketEnd(stream), &agent.PreviewConnEnd{Conn: app})
	switch {
	case errors.Is(why, agent.ErrPreviewEnded):
		_ = stream.Close(websocket.StatusNormalClosure, "")
	case errors.Is(why, agent.ErrTerminalOverflow):
		_ = stream.Close(agent.PreviewCloseOverflow, "overflow")
	default:
		_ = stream.Close(websocket.StatusInternalError, "failed")
	}
}

// appOutputTimeout bounds reading an app's output and sending it, within the server's wait for it.
const appOutputTimeout = 15 * time.Second

// sendAppOutput answers the server's ask for an app's output (decision I): plain text, redacted here before it leaves
// the host, never in its log.
func (r *Runner) sendAppOutput(ctx, session context.Context, control *websocket.Conn, a AppSandbox, m *agent.TerminalControlMessage) {
	ctx, cancel := context.WithTimeout(ctx, appOutputTimeout)
	defer cancel()
	b, err := a.AppOutput(ctx, m.Run)
	if err != nil {
		code := agent.PreviewError
		if errors.Is(err, ErrAppNotFound) {
			code = agent.PreviewNoApp
		}
		r.log.Info("an app's output not read", "run", m.Run, "code", code)
		r.appFailed(session, control, m, code)
		return
	}
	text := []byte(agent.OutputTail(r.redact.string(agent.PlainOutput(b)), m.Max))
	stream, err := r.client.DialAppOutput(ctx, m.Req)
	if err != nil {
		r.log.Warn("dial an app's output's stream", "run", m.Run, "code", agent.PreviewError)
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPreviewSocketEnd(stream)
	for chunk := range slices.Chunk(text, agent.MaxPreviewData) {
		if end.WriteFrame(ctx, chunk) != nil {
			return
		}
	}
	if end.WriteFrame(ctx, nil) == nil {
		_, _ = end.ReadFrame(ctx) // the server closes it once it has it all
	}
}

// appFailed tells the server a connection or an output it asked for couldn't be made.
func (r *Runner) appFailed(ctx context.Context, control *websocket.Conn, m *agent.TerminalControlMessage, code string) {
	r.terminalSay(ctx, control, &agent.TerminalControlMessage{Type: agent.AppOpenFailed, Conn: m.Conn, Req: m.Req, Code: code})
}
