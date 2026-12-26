// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/coder/websocket"
)

// TerminalSandbox is a sandbox that gives people terminals into their workspaces.
type TerminalSandbox interface {
	// TerminalsAvailable reports whether the admin's config lets terminals run.
	TerminalsAvailable() bool
	// StartTerminals lets people's terminal servers start, lasting until ctx ends or StopTerminals.
	StartTerminals(ctx context.Context)
	// StopTerminals ends every terminal server and every shell in it.
	StopTerminals()
	// OpenTerminal attaches to the terminal of the person's workspace the request names, making its window if it has
	// none, and their project folder when the request may and they have none. It refuses with ErrTerminalUnmapped or
	// ErrTerminalNoWorkspace.
	OpenTerminal(ctx context.Context, req TerminalOpen) (Terminal, error)
	// TerminalWindows are the workspaces with a terminal window, under every OS user, which the host reports so the
	// server can say which to close.
	TerminalWindows() ([]agent.TerminalWindowReport, error)
	// CloseTerminalWindows asks the windows of that workspace to end, without waiting, also as an OS user the admin's
	// config no longer maps; one still open is asked again at the next heartbeat.
	CloseTerminalWindows(ctx context.Context, w agent.TerminalWindowReport) error
}

// EngineLoginSandbox is a sandbox that runs an engine's own sign-in, or sign-out, for a person on a terminal, outside
// any workspace.
type EngineLoginSandbox interface {
	// EngineLoginsAvailable reports whether the admin's config names a program of an engine it signs in to.
	EngineLoginsAvailable() bool
	// OpenEngineLogin runs it on a terminal the relay carries, which closing ends with the program. It refuses with
	// ErrTerminalUnmapped.
	OpenEngineLogin(ctx context.Context, req EngineLoginOpen) (Terminal, error)
}

// EngineLoginOpen is the sign-in terminal the server asked for.
type EngineLoginOpen struct {
	Person         int64
	Engine, Action string
	Rows, Cols     int
}

// TerminalOpen is the attachment the server asked for, by number.
type TerminalOpen struct {
	Person, Repo int64
	Kind         agent.WorkspaceKind
	Task         int64
	Rows, Cols   int
	// Project, for a project folder, lets the sandbox make the person's first one from CloneURL, calling Making just
	// before.
	Project  *agent.TerminalProject
	CloneURL string
	Making   func()
}

// Terminal is an attachment the sandbox made: the terminal's input and sizes go in, and its output, its ready and its
// closed, the last, come out. Closing it ends only the attachment.
type Terminal interface {
	Send(input []byte) error
	Resize(rows, cols int) error
	Receive() (agent.TerminalFrame, error)
	Close() error
	// Drained reports whether the sandbox ended it because the window was being closed.
	Drained() bool
}

var (
	// ErrTerminalUnmapped is a person the sandbox maps to no OS user.
	ErrTerminalUnmapped = errors.New("the host maps the person to no OS user")
	// ErrTerminalNoWorkspace is a workspace that isn't there and ready, or that a save or removal holds.
	ErrTerminalNoWorkspace = errors.New("no ready workspace for a terminal")
)

// maxTerminals bounds the attachments a host carries at once.
const maxTerminals = 64

// TerminalReconnectStart and TerminalReconnectMax bound the wait before the host connects its terminal control socket
// again: from the first, doubling to the last, each with jitter, and the last at once after a refusal. A connection
// that lasted terminalStable starts from the first again. Tests shorten them.
var (
	TerminalReconnectStart = 500 * time.Millisecond
	TerminalReconnectMax   = 30 * time.Second
)

const (
	terminalStable        = time.Minute
	terminalHelloTimeout  = 10 * time.Second
	terminalControlRefuse = 4400 // up to and including the server's codes for a refused host: protocol, credentials
)

// errTerminalRefused is a control socket the server refused for the host's credentials, state or protocol, which
// another try soon wouldn't change.
var errTerminalRefused = errors.New("the server refused the terminal control socket")

// runTerminals keeps the host's terminal control socket connected until ctx ends.
func (r *Runner) runTerminals(ctx context.Context) {
	wait := TerminalReconnectStart
	for {
		start := time.Now()
		err := r.terminalControl(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) >= terminalStable {
			wait = TerminalReconnectStart
		}
		if errors.Is(err, errTerminalRefused) {
			wait = TerminalReconnectMax
		}
		if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.Status == http.StatusNotFound {
			// agents are off, so no terminal may run: every shell ends, and terminals can start again once they're on
			if t := r.terminals(); t != nil {
				t.StopTerminals()
				t.StartTerminals(ctx)
			}
		}
		r.log.Warn("terminal control socket ended; connecting again", "err", err, "after", wait.String())
		timer := time.NewTimer(wait/2 + rand.N(wait/2+1))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		wait = min(wait*2, TerminalReconnectMax)
	}
}

// terminalControl connects the control socket once, says hello, and keeps it until it ends. Reading answers the
// server's pings.
func (r *Runner) terminalControl(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, terminalHelloTimeout)
	conn, err := r.client.DialTerminalControl(dialCtx)
	cancel()
	if apiErr, ok := errors.AsType[*APIError](err); ok && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusNotFound) {
		return errors.Join(errTerminalRefused, err)
	}
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	conn.SetReadLimit(agent.MaxTerminalControlMessage)

	helloCtx, cancel := context.WithTimeout(ctx, terminalHelloTimeout)
	defer cancel()
	b, err := json.Marshal(&agent.TerminalControlMessage{Type: agent.TerminalHello, Protocol: agent.TerminalControlProtocol})
	if err != nil {
		return err
	}
	if err := conn.Write(helloCtx, websocket.MessageText, b); err != nil {
		return controlEnded(err)
	}
	hello, err := readTerminalControl(helloCtx, conn)
	if err != nil {
		return controlEnded(err)
	}
	if err := hello.CheckServerHello(); err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "bad hello")
		return errors.Join(errTerminalRefused, err)
	}
	r.log.Info("terminal control socket connected", "generation", hello.Generation)
	// every attachment ends with the socket it was asked for on, before this returns; the shells stay
	var open sync.WaitGroup
	defer open.Wait()
	sessionCtx, endSession := context.WithCancel(ctx)
	defer endSession()
	detach := map[string]context.CancelFunc{}
	var detachMu sync.Mutex
	previews := newPreviewSession()
	pictures := newPictureSession()
	defer func() { // every picture the session opened closes with it, also one that was still opening
		endSession()
		open.Wait()
		pictures.closeAll(r)
	}()
	for {
		m, err := readTerminalControl(sessionCtx, conn)
		if err != nil {
			return controlEnded(err)
		}
		switch m.Type {
		case agent.TerminalAttachRequest:
			if m.CheckOpen() != nil {
				break
			}
			detachMu.Lock()
			busy := len(detach) >= maxTerminals
			_, dup := detach[m.Attachment]
			var attachCtx context.Context
			if !busy && !dup {
				var cancel context.CancelFunc
				attachCtx, cancel = context.WithCancel(sessionCtx)
				detach[m.Attachment] = cancel
			}
			detachMu.Unlock()
			if busy || dup {
				r.terminalFailed(sessionCtx, conn, m.Attachment, agent.TerminalFailureBusy)
				continue
			}
			open.Go(func() {
				r.openTerminal(attachCtx, sessionCtx, conn, m)
				detachMu.Lock()
				detach[m.Attachment]()
				delete(detach, m.Attachment)
				detachMu.Unlock()
			})
			continue
		case agent.TerminalDetachRequest:
			if m.CheckDetach() != nil {
				break
			}
			detachMu.Lock()
			if cancel := detach[m.Attachment]; cancel != nil {
				cancel()
			}
			detachMu.Unlock()
			continue
		case agent.AppOpenRequest:
			if m.CheckAppOpen() != nil {
				break
			}
			r.appOpen(sessionCtx, conn, &open, previews, m)
			continue
		case agent.AppOutputRequest:
			if m.CheckAppOutput() != nil {
				break
			}
			r.appOpen(sessionCtx, conn, &open, previews, m)
			continue
		case agent.AppCloseRequest:
			if m.CheckAppClose() != nil {
				break
			}
			previews.appClose(m.Conn)
			continue
		case agent.PictureOpenRequest:
			if m.CheckPictureOpen() != nil {
				break
			}
			r.pictureOpen(sessionCtx, conn, &open, pictures, m)
			continue
		case agent.PictureDownloadRequest, agent.PictureUploadRequest:
			if m.CheckPictureFile() != nil {
				break
			}
			r.appOpen(sessionCtx, conn, &open, previews, m)
			continue
		case agent.PictureCloseRequest:
			if m.CheckPictureClose() != nil {
				break
			}
			r.pictureClose(m)
			continue
		}
		_ = conn.Close(websocket.StatusPolicyViolation, "unexpected message")
		return agent.ErrTerminalControl
	}
}

// openTerminal makes the attachment the server asked for and carries it on a stream of its own until either ends,
// telling the server, on the control socket, when it can't be made. It writes there by the session's context, not the
// attachment's: a detach cancelling a write in progress would drop the whole socket.
func (r *Runner) openTerminal(ctx, session context.Context, control *websocket.Conn, m *agent.TerminalControlMessage) {
	if m.Login != nil {
		r.openEngineLogin(ctx, session, control, m)
		return
	}
	terminals := r.terminals()
	if terminals == nil { // a host that signs people in without tmux
		r.terminalFailed(session, control, m.Attachment, agent.TerminalFailureError)
		return
	}
	req := TerminalOpen{Person: m.Person, Repo: m.Repo, Kind: m.Kind, Task: m.Task, Rows: m.Rows, Cols: m.Cols}
	making := false
	if p := m.Project; p != nil {
		req.Project, req.CloneURL = p, p.CloneURL(r.cfg.URL) // only ever this host's own server
		req.Making = func() {
			making = true
			r.terminalAck(session, control, m.Attachment, agent.TerminalPreparing)
		}
	}
	t, err := terminals.OpenTerminal(ctx, req)
	if err == nil && making {
		r.terminalAck(session, control, m.Attachment, agent.TerminalPrepared)
	}
	if err != nil {
		code := agent.TerminalFailureError
		switch {
		case errors.Is(err, ErrTerminalUnmapped):
			code = agent.TerminalFailureUnmapped
		case errors.Is(err, ErrTerminalNoWorkspace):
			code = agent.TerminalFailureNoWorkspace
		default:
			r.log.Warn("open a terminal", "person", m.Person, "repo", m.Repo, "kind", m.Kind, "task", m.Task, "err", err)
		}
		r.terminalFailed(session, control, m.Attachment, code)
		return
	}
	r.carryTerminal(ctx, session, control, m.Attachment, t)
}

// carryTerminal carries an attachment on a stream of its own until either ends, then closes it.
func (r *Runner) carryTerminal(ctx, session context.Context, control *websocket.Conn, attachment string, t Terminal) {
	defer func() {
		if err := t.Close(); err != nil && !t.Drained() { // a launcher's failure is in its standard error only
			r.log.Warn("a terminal's launcher failed", "err", err)
		}
	}()
	dialCtx, cancel := context.WithTimeout(ctx, terminalHelloTimeout)
	stream, err := r.client.DialTerminalStream(dialCtx, attachment)
	cancel()
	if err != nil {
		r.log.Warn("dial a terminal's stream", "err", err)
		r.terminalFailed(session, control, attachment, agent.TerminalFailureError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	why := agent.PumpTerminal(ctx, agent.NewTerminalSocketEnd(stream, agent.ToTerminal), &terminalEnd{t: t})
	if errors.Is(why, agent.ErrTerminalEnded) {
		_ = stream.Close(websocket.StatusNormalClosure, "")
	}
}

// signInEnded lets the person's next sign-in terminal for the engine open, and checks the sign-in again at once.
func (r *Runner) signInEnded(k connKey) {
	r.mu.Lock()
	delete(r.signingIn, k)
	r.rechecks[k] = true
	r.mu.Unlock()
	select {
	case r.recheckNow <- struct{}{}:
	default:
	}
}

// openEngineLogin runs the person's sign-in to an engine, or sign-out, one at a time for each of their engines, carries
// it as openTerminal carries a workspace's terminal, and checks their sign-in again once it ended, for the next
// heartbeat, which it sends at once.
func (r *Runner) openEngineLogin(ctx, session context.Context, control *websocket.Conn, m *agent.TerminalControlMessage) {
	k := connKey{person: m.Person, engine: m.Login.Engine}
	logins := r.engineLogins()
	if _, has := r.engineMap()[k.engine]; logins == nil || !has {
		r.terminalFailed(session, control, m.Attachment, agent.TerminalFailureError)
		return
	}
	r.mu.Lock()
	busy := r.signingIn[k]
	r.signingIn[k] = true
	r.mu.Unlock()
	if busy {
		r.terminalFailed(session, control, m.Attachment, agent.TerminalFailureBusy)
		return
	}
	defer r.signInEnded(k)
	if m.Login.Action == agent.EngineLogin && r.acpPending(k.engine) && r.mapped(m.Person) && r.connectPinned(k.engine) {
		r.terminalFailed(session, control, m.Attachment, agent.TerminalFailureInstalling)
		return
	}
	t, err := logins.OpenEngineLogin(ctx, EngineLoginOpen{Person: m.Person, Engine: k.engine, Action: m.Login.Action, Rows: m.Rows, Cols: m.Cols})
	if err != nil {
		code := agent.TerminalFailureError
		if errors.Is(err, ErrTerminalUnmapped) {
			code = agent.TerminalFailureUnmapped
		} else {
			r.log.Warn("open a sign-in terminal", "person", m.Person, "engine", k.engine, "action", m.Login.Action, "err", err)
		}
		r.terminalFailed(session, control, m.Attachment, code)
		return
	}
	r.carryTerminal(ctx, session, control, m.Attachment, t)
}

// mapped reports whether the sandbox maps the person to an OS user, before a sign-in installs anything for them.
func (r *Runner) mapped(person int64) bool {
	people, err := r.sandbox.People()
	return err == nil && slices.ContainsFunc(people, func(p agent.HostUser) bool { return p.ID == person })
}

// terminalFailed tells the server an attachment it asked for couldn't be made.
func (r *Runner) terminalFailed(ctx context.Context, control *websocket.Conn, attachment, code string) {
	r.terminalSay(ctx, control, &agent.TerminalControlMessage{Type: agent.TerminalAttachFailed, Attachment: attachment, Code: code})
}

// terminalAck tells the server where an attachment it asked for stands.
func (r *Runner) terminalAck(ctx context.Context, control *websocket.Conn, attachment, stage string) {
	r.terminalSay(ctx, control, &agent.TerminalControlMessage{Type: agent.TerminalAttachAck, Attachment: attachment, Stage: stage})
}

func (r *Runner) terminalSay(ctx context.Context, control *websocket.Conn, m *agent.TerminalControlMessage) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, terminalHelloTimeout)
	defer cancel()
	_ = control.Write(writeCtx, websocket.MessageText, b) // a socket that broke ends the session, and the server with it
}

// terminalEnd is a sandbox's attachment as an end of a pump: closing it once the pump stops, or a write's deadline
// passes, ends a Receive or a Send in progress.
type terminalEnd struct {
	t        Terminal
	stopOnce sync.Once
}

func (e *terminalEnd) ReadFrame(ctx context.Context) (agent.TerminalFrame, error) {
	stop := context.AfterFunc(ctx, func() { e.stopOnce.Do(func() { _ = e.t.Close() }) })
	defer stop()
	f, err := e.t.Receive()
	if err == nil && f.Type == agent.TerminalClosed && f.Reason == agent.TerminalEnded && e.t.Drained() {
		f.Reason = agent.TerminalReset // so the person reads why
	}
	return f, err
}

func (e *terminalEnd) WriteFrame(ctx context.Context, f agent.TerminalFrame) error {
	// a launcher that takes no input for the write's deadline is closed, which ends the write
	stop := context.AfterFunc(ctx, func() { e.stopOnce.Do(func() { _ = e.t.Close() }) })
	defer stop()
	if f.Type == agent.TerminalResize {
		return e.t.Resize(int(f.Rows), int(f.Cols))
	}
	return e.t.Send(f.Data)
}

func readTerminalControl(ctx context.Context, conn *websocket.Conn) (*agent.TerminalControlMessage, error) {
	typ, b, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m agent.TerminalControlMessage
	if typ != websocket.MessageText || json.Unmarshal(b, &m) != nil {
		return nil, agent.ErrTerminalControl
	}
	return &m, nil
}

// controlEnded is why the socket ended: refused when the server closed it for the host's protocol or credentials.
func controlEnded(err error) error {
	if code := websocket.CloseStatus(err); code >= terminalControlRefuse && code <= terminalControlRefuse+1 {
		return errors.Join(errTerminalRefused, err)
	}
	return err
}

// terminalReportLocked is a page of the host's terminal windows, at most MaxTerminalWindows, from where the last page
// ended, so a host with more reports all of them in turns. Call it with r.mu held.
func (r *Runner) terminalReportLocked(all []agent.TerminalWindowReport) []agent.TerminalWindowReport {
	if len(all) <= agent.MaxTerminalWindows {
		r.terminalsFrom = 0
		return all
	}
	from := r.terminalsFrom % len(all)
	page := make([]agent.TerminalWindowReport, 0, agent.MaxTerminalWindows)
	for i := range agent.MaxTerminalWindows {
		page = append(page, all[(from+i)%len(all)])
	}
	r.terminalsFrom = (from + agent.MaxTerminalWindows) % len(all)
	return page
}

// closeTerminals ends the windows the server said to, logging those that fail, which the next heartbeat asks again.
func (r *Runner) closeTerminals(ctx context.Context, windows []agent.TerminalWindowReport) {
	t := r.terminals()
	if t == nil {
		return
	}
	for _, w := range windows {
		if !w.Valid() {
			continue
		}
		if err := t.CloseTerminalWindows(ctx, w); err != nil {
			r.log.Warn("close a terminal window the server said to", "person", w.Person, "repo", w.Repo, "kind", w.Kind, "task", w.Task, "err", err)
		}
	}
}
