// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/coder/websocket"
)

// PreviewRequest is a connection to a port of a task's app on its host, for the person it runs as
// (docs/anorak/agents.md, "The relay"): an agent's app by its run, one started in the Terminal by its window's
// execution. The caller has checked the person may open it.
type PreviewRequest struct {
	Host   int64               `json:"host"`
	Person int64               `json:"person"`
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task"`
	Run    string              `json:"run,omitempty"`
	Window string              `json:"window,omitempty"`
	Port   int                 `json:"port"`
	// Output asks for this much of the end of an agent's app's kept output instead of a connection.
	Output int `json:"output,omitempty"`
	// PictureFile asks instead for a file of picture Pic's to cross: agent.PictureDownloadRequest for the download
	// File, agent.PictureUploadRequest for an upload to the file picker File, Name of Size bytes.
	PictureFile string `json:"picture_file,omitempty"`
	Pic         string `json:"pic,omitempty"`
	File        string `json:"file,omitempty"`
	Name        string `json:"name,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// Check checks a request as the host will.
func (r *PreviewRequest) Check() error {
	if r.Host < 1 {
		return fmt.Errorf("%w: no host", agent.ErrTerminalControl)
	}
	m := r.message(strings.Repeat("0", 64))
	switch {
	case r.PictureFile != "":
		return m.CheckPictureFile()
	case r.Output != 0:
		return m.CheckAppOutput()
	}
	return m.CheckAppOpen()
}

func (r *PreviewRequest) message(conn string) *agent.TerminalControlMessage {
	if r.PictureFile != "" {
		return &agent.TerminalControlMessage{Type: r.PictureFile, Req: conn, Person: r.Person, Pic: r.Pic, File: r.File, Name: r.Name, Size: r.Size}
	}
	if r.Output != 0 {
		return &agent.TerminalControlMessage{Type: agent.AppOutputRequest, Req: conn, Run: r.Run, Max: r.Output}
	}
	return &agent.TerminalControlMessage{
		Type: agent.AppOpenRequest, Conn: conn, Person: r.Person, Repo: r.Repo, Kind: r.Kind, Task: r.Task, Run: r.Run, Window: r.Window, Port: r.Port,
	}
}

// app names the request's app, or picture, among the connections the holding process counts.
func (r *PreviewRequest) app() string { return r.Run + r.Window + r.Pic }

var (
	// ErrPreviewUnsupported is a host that doesn't list agent.ExtensionPreviews, which is never asked.
	ErrPreviewUnsupported = errors.New("the agent host doesn't run apps")
	// ErrPreviewBusy is an app or a host with as many connections open as the server carries.
	ErrPreviewBusy = errors.New("too many connections to the app are open")
	// ErrPreviewTimeout is a host that didn't open the connection's stream in time.
	ErrPreviewTimeout = errors.New("the agent host didn't open the connection in time")
)

// PreviewRefusedError is the host saying it couldn't make the connection, why in Code, one of agent's Preview codes.
type PreviewRefusedError struct{ Code string }

func (e *PreviewRefusedError) Error() string {
	return "the agent host refused the connection: " + e.Code
}

// PreviewRedeemTimeout is how long a connection waits for its host's stream: the dial and the proof take at most a few
// seconds of it. PreviewRelayViaInternal sends every connection through the internal routes, also to this process.
var (
	PreviewRedeemTimeout    = 15 * time.Second
	PreviewRelayViaInternal = false
	// previewsPerApp and previewsPerHost bound the connections the holding process carries; tests lower them.
	previewsPerApp  = agent.MaxPreviewConnsPerRun
	previewsPerHost = agent.MaxPreviewConnsPerHost
)

// previewConns are the connections a held control socket carries, guarded by the holder's mu.
type previewConns struct {
	pending map[string]*pendingPreview // by connection, until the host's stream redeems it
	byApp   map[string]int             // asked for or open, by run or window
	count   int
}

type pendingPreview struct {
	host   chan agent.PreviewEnd // the host's stream, handed over once
	failed chan string           // the host's code when it couldn't make it
	done   chan struct{}         // closed once the connection ended, why in why
	why    error
}

// previewsSupported refuses a host that doesn't run apps, before anything is sent to it.
func previewsSupported(ctx context.Context, hostID int64) error {
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
	switch {
	case err != nil:
		return err
	case !has:
		return ErrTerminalAway
	case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews):
		return ErrPreviewUnsupported
	}
	return nil
}

// PreviewAppMessage takes the host saying a connection, an output or a picture's viewing it was asked for couldn't be
// made.
func PreviewAppMessage(hostID int64, m *agent.TerminalControlMessage) {
	h := heldControl(hostID)
	if h == nil || pictureFailed(h, m) {
		return
	}
	h.mu.Lock()
	p := h.previews.pending[m.Conn+m.Req]
	h.mu.Unlock()
	if p == nil {
		return
	}
	select {
	case p.failed <- m.Code:
	default:
	}
}

// RelayPreview asks the host, whose control socket this process holds, for the connection, and carries it between
// requester and the host's stream until either ends it, a side falls behind, or the control's claim is lost; it calls
// connected first, once the host's stream came. It answers why, agent.ErrPreviewEnded for a clean end.
func RelayPreview(ctx context.Context, req PreviewRequest, requester agent.PreviewEnd, connected func() error) error {
	if err := req.Check(); err != nil {
		return err
	}
	if err := previewsSupported(ctx, req.Host); err != nil {
		return err
	}
	h := heldControl(req.Host)
	if h == nil {
		return ErrTerminalAway
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	p := &pendingPreview{host: make(chan agent.PreviewEnd, 1), failed: make(chan string, 1), done: make(chan struct{})}
	app := req.app()
	h.mu.Lock()
	if h.previews.count >= previewsPerHost || h.previews.byApp[app] >= previewsPerApp {
		h.mu.Unlock()
		return ErrPreviewBusy
	}
	if h.previews.pending == nil {
		h.previews.pending, h.previews.byApp = map[string]*pendingPreview{}, map[string]int{}
	}
	h.previews.count++
	h.previews.byApp[app]++
	h.previews.pending[id] = p
	h.mu.Unlock()
	var why error
	defer func() {
		h.mu.Lock()
		delete(h.previews.pending, id)
		h.previews.count--
		if h.previews.byApp[app]--; h.previews.byApp[app] == 0 {
			delete(h.previews.byApp, app)
		}
		h.mu.Unlock()
		p.why = why
		close(p.done)
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(h.control.Context(), cancel) // a lost claim ends its connections
	defer stop()
	if why = h.send(ctx, req.message(id)); why != nil {
		return why
	}
	timer := time.NewTimer(PreviewRedeemTimeout)
	defer timer.Stop()
	select {
	case host := <-p.host:
		if why = connected(); why == nil {
			why = agent.PumpPreview(ctx, requester, host)
		}
	case code := <-p.failed:
		why = &PreviewRefusedError{Code: code}
	case <-timer.C:
		h.closeApp(id)
		why = ErrPreviewTimeout
	case <-ctx.Done():
		h.closeApp(id) // the host may still be proving it, holding one of its slots
		why = ctx.Err()
	}
	return why
}

// closeApp asks the host to end a connection nobody waits for any more, by its own bounded context.
func (h *heldTerminalControl) closeApp(conn string) {
	ctx, cancel := context.WithTimeout(context.Background(), terminalDetachTimeout)
	defer cancel()
	_ = h.send(ctx, &agent.TerminalControlMessage{Type: agent.AppCloseRequest, Conn: conn})
}

// AcceptPreviewStream hands the host's stream for the connection, once, to the RelayPreview waiting for it in this
// process, calling found first when it is there, and waits until the connection ended, answering why.
func AcceptPreviewStream(ctx context.Context, hostID int64, conn string, host agent.PreviewEnd, found func() error) error {
	h := heldControl(hostID)
	if h == nil {
		return ErrTerminalAway
	}
	h.mu.Lock()
	p := h.previews.pending[conn]
	delete(h.previews.pending, conn) // once
	h.mu.Unlock()
	if p == nil {
		return ErrTerminalUnknown
	}
	if found != nil {
		if err := found(); err != nil {
			select {
			case p.failed <- agent.PreviewError: // the host's stream is gone: its RelayPreview gives up now
			default:
			}
			return err
		}
	}
	p.host <- host
	select {
	case <-p.done:
		return p.why
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PreviewStream takes a host's stream for a connection: here when this process holds its control socket, and
// otherwise carried to the process that does.
func PreviewStream(ctx context.Context, hostID int64, conn string, host agent.PreviewEnd) error {
	if !PreviewRelayViaInternal && heldControl(hostID) != nil {
		return AcceptPreviewStream(ctx, hostID, conn, host, nil)
	}
	header := http.Header{}
	header.Set(TerminalHostHeader, strconv.FormatInt(hostID, 10))
	owner, err := dialTerminalOwner(ctx, hostID, "anorak/preview/stream/"+conn, header)
	if err != nil {
		return err
	}
	defer owner.CloseNow() //nolint:errcheck // best-effort close
	if err := previewOwnerErr(agent.ReadPreviewConnected(ctx, owner)); err != nil {
		return err // before a byte goes, so its code reaches the host as it is
	}
	why := previewOwnerErr(agent.PumpPreview(ctx, agent.NewPreviewSocketEnd(owner), host))
	ClosePreviewSocket(owner, why) // so the holder learns why, as the host would
	return why
}

// DialPreview opens a connection to a port of a task's app wherever its host's control socket is held: here, or
// through the internal route of the process holding it. It answers once the host made and proved the connection; the
// connection then lasts until it is closed, whatever becomes of ctx.
func DialPreview(ctx context.Context, req PreviewRequest) (*PreviewConn, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	if err := previewsSupported(ctx, req.Host); err != nil {
		return nil, err
	}
	mine, theirs := newPreviewPipe()
	pc := newPreviewConn(mine)
	if !PreviewRelayViaInternal && heldControl(req.Host) != nil {
		live, end := context.WithCancel(context.WithoutCancel(ctx))
		dialing := context.AfterFunc(ctx, end) // until connected
		ready := make(chan struct{})
		go func() {
			defer end()
			theirs.p.end(RelayPreview(live, req, theirs, func() error {
				if !dialing() {
					return context.Canceled
				}
				close(ready)
				return nil
			}))
		}()
		select {
		case <-ready:
			return pc, nil
		case <-theirs.p.done:
			select {
			case <-ready: // connected, and ended already: its bytes are still there to read
				return pc, nil
			default:
				return nil, pc.Cause()
			}
		}
	}
	b, err := json.Marshal(&req)
	if err != nil {
		return nil, err
	}
	owner, err := dialTerminalOwner(ctx, req.Host, "anorak/preview/open", nil)
	if err != nil {
		return nil, err
	}
	err = owner.Write(ctx, websocket.MessageText, b)
	if err == nil {
		err = previewOwnerErr(agent.ReadPreviewConnected(ctx, owner))
	}
	if err != nil {
		_ = owner.CloseNow()
		return nil, err
	}
	go func() {
		why := agent.PumpPreview(context.WithoutCancel(ctx), agent.NewPreviewSocketEnd(owner), theirs)
		theirs.p.end(previewOwnerErr(why))
		ClosePreviewSocket(owner, why)
	}()
	return pc, nil
}

// ReadAppOutput reads the last limit bytes of what an agent's app run's host kept of its output, redacted there: for
// the run's driver alone, whom the caller checked, and never kept here.
func ReadAppOutput(ctx context.Context, hostID int64, run string, limit int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, PreviewRedeemTimeout)
	defer cancel()
	conn, err := DialPreview(ctx, PreviewRequest{Host: hostID, Run: run, Output: limit})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetReadDeadline(deadline)
	b, err := io.ReadAll(io.LimitReader(conn, int64(limit)))
	return strings.ToValidUTF8(string(b), ""), err
}

// Close codes of the preview's stream and internal routes, so the requester learns why the holder gave up.
const (
	closePreviewAway        websocket.StatusCode = 4404
	closePreviewBusy        websocket.StatusCode = 4429
	closePreviewTimeout     websocket.StatusCode = 4408
	closePreviewRefused     websocket.StatusCode = 4403 // the reason is the host's code
	closePreviewUnsupported websocket.StatusCode = 4406
)

// ClosePreviewSocket closes a preview's socket for why its connection ended: the close carries codes only, never a
// byte of the connection.
func ClosePreviewSocket(conn *websocket.Conn, why error) {
	refused, isRefused := errors.AsType[*PreviewRefusedError](why)
	switch {
	case why == nil || errors.Is(why, agent.ErrPreviewEnded):
		_ = conn.Close(websocket.StatusNormalClosure, "")
	case errors.Is(why, agent.ErrTerminalOverflow):
		_ = conn.Close(agent.PreviewCloseOverflow, "overflow")
	case errors.Is(why, ErrTerminalAway), errors.Is(why, ErrTerminalUnknown):
		_ = conn.Close(closePreviewAway, "away")
	case errors.Is(why, ErrPreviewBusy):
		_ = conn.Close(closePreviewBusy, "busy")
	case errors.Is(why, ErrPreviewTimeout):
		_ = conn.Close(closePreviewTimeout, "timeout")
	case errors.Is(why, ErrPreviewUnsupported):
		_ = conn.Close(closePreviewUnsupported, "unsupported")
	case isRefused:
		_ = conn.Close(closePreviewRefused, refused.Code)
	default:
		_ = conn.Close(websocket.StatusInternalError, "failed")
	}
}

// previewOwnerErr is why a socket to the holder ended, as the holder's own error.
func previewOwnerErr(err error) error {
	ce, ok := errors.AsType[websocket.CloseError](err)
	if !ok {
		return err
	}
	switch ce.Code {
	case websocket.StatusNormalClosure:
		return agent.ErrPreviewEnded
	case agent.PreviewCloseOverflow:
		return agent.ErrTerminalOverflow
	case closePreviewAway:
		return ErrTerminalAway
	case closePreviewBusy:
		return ErrPreviewBusy
	case closePreviewTimeout:
		return ErrPreviewTimeout
	case closePreviewUnsupported:
		return ErrPreviewUnsupported
	case closePreviewRefused:
		if agent.ValidPictureFailure(ce.Reason) {
			return &PreviewRefusedError{Code: ce.Reason}
		}
		return &PreviewRefusedError{Code: agent.PreviewError}
	}
	return err
}
