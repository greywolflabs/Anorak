// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/private"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"github.com/coder/websocket"
)

// TerminalRequest is a person's request for the terminal of their workspace on the repo's host. It names everything
// by number: the host works out the OS user, the folder and the window.
type TerminalRequest struct {
	Host   int64               `json:"host"`
	Person int64               `json:"person"`
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task"`
	Rows   int                 `json:"rows"`
	Cols   int                 `json:"cols"`
	// Login makes it a sign-in terminal on the host, which names no repo, workspace or task.
	Login *agent.TerminalLogin `json:"login,omitempty"`
}

// Check checks a request's numbers and size as the host will.
func (r *TerminalRequest) Check() error {
	if r.Host < 1 {
		return fmt.Errorf("%w: no host", agent.ErrTerminalControl)
	}
	return r.message(strings.Repeat("0", 64)).CheckOpen()
}

func (r *TerminalRequest) message(attachment string) *agent.TerminalControlMessage {
	return &agent.TerminalControlMessage{
		Type: agent.TerminalAttachRequest, Attachment: attachment,
		Person: r.Person, Repo: r.Repo, Kind: r.Kind, Task: r.Task, Rows: r.Rows, Cols: r.Cols, Login: r.Login,
	}
}

var (
	// ErrTerminalAway is a host whose terminal control socket no process holds.
	ErrTerminalAway = errors.New("the host's terminal control socket isn't connected")
	// ErrTerminalBusy is a host or person with as many terminals open as the server carries.
	ErrTerminalBusy = errors.New("too many terminals are open")
	// ErrTerminalTimeout is a host that didn't open the attachment's stream in time.
	ErrTerminalTimeout = errors.New("the host didn't open the terminal in time")
	// ErrTerminalUnknown is a stream for an attachment nobody waits for: unknown, redeemed already, or given up.
	ErrTerminalUnknown = errors.New("no attachment waits for this stream")
)

// TerminalRefusedError is the host saying it couldn't make the attachment, why in Code, one of agent's
// TerminalFailure codes.
type TerminalRefusedError struct{ Code string }

func (e *TerminalRefusedError) Error() string {
	return "the host couldn't open the terminal: " + e.Code
}

// TerminalRedeemTimeout is how long an attachment waits for its host's stream, and TerminalPrepareTimeout how long
// once the host said it is making the person's project folder, which takes a clone. TerminalRelayViaInternal makes
// every attachment go through the internal routes, also to this process, as the tests' other processes.
var (
	TerminalRedeemTimeout    = 15 * time.Second
	TerminalPrepareTimeout   = 10 * time.Minute
	TerminalRelayViaInternal = false
)

// How many attachments the process holding a host's control carries for it, and for each person on it.
const (
	terminalsPerHost   = 64
	terminalsPerPerson = 8
)

// heldTerminalControl is a host's control socket this process holds the claim for, with the attachments it asked
// the host for and waits on.
type heldTerminalControl struct {
	control *TerminalControl
	send    func(context.Context, *agent.TerminalControlMessage) error

	mu      sync.Mutex
	pending map[string]*pendingTerminal // by attachment, until the host's stream redeems it
	people  map[int64]int               // attachments asked for or open, by person
	count   int

	previews previewConns    // a preview's connections, apart from the attachments
	pictures pictureViewings // pictures' viewings
}

type pendingTerminal struct {
	host   chan agent.TerminalEnd // the host's stream, handed over once
	failed chan string            // the host's code when it couldn't make it
	ack    chan string            // the stages the host says it reached
	done   chan struct{}          // closed once the attachment ended
}

var heldTerminalControls = struct {
	sync.Mutex
	byHost map[int64]*heldTerminalControl
}{byHost: map[int64]*heldTerminalControl{}}

// HoldTerminalControl lets attachments go through a host's control socket whose claim this process holds, sending
// with send, until the release it answers. A later claim's socket replaces an earlier one.
func HoldTerminalControl(c *TerminalControl, send func(context.Context, *agent.TerminalControlMessage) error) (release func()) {
	h := &heldTerminalControl{control: c, send: send, pending: map[string]*pendingTerminal{}, people: map[int64]int{}}
	heldTerminalControls.Lock()
	heldTerminalControls.byHost[c.HostID] = h
	heldTerminalControls.Unlock()
	return func() {
		heldTerminalControls.Lock()
		if heldTerminalControls.byHost[c.HostID] == h {
			delete(heldTerminalControls.byHost, c.HostID)
		}
		heldTerminalControls.Unlock()
	}
}

// detach asks the host to end an attachment nobody waits for any more, by its own bounded context, as the requester's
// may be gone.
func (h *heldTerminalControl) detach(attachment string) {
	ctx, cancel := context.WithTimeout(context.Background(), terminalDetachTimeout)
	defer cancel()
	_ = h.send(ctx, &agent.TerminalControlMessage{Type: agent.TerminalDetachRequest, Attachment: attachment})
}

const terminalDetachTimeout = 5 * time.Second

// heldControl is the host's control socket held here, while its claim may still be used.
func heldControl(hostID int64) *heldTerminalControl {
	heldTerminalControls.Lock()
	h := heldTerminalControls.byHost[hostID]
	heldTerminalControls.Unlock()
	if h == nil || !h.control.Live() {
		return nil
	}
	return h
}

// TerminalAttachMessage takes the host saying an attachment it was asked for couldn't be made, or where it stands.
func TerminalAttachMessage(hostID int64, m *agent.TerminalControlMessage) {
	h := heldControl(hostID)
	if h == nil {
		return
	}
	h.mu.Lock()
	p := h.pending[m.Attachment]
	h.mu.Unlock()
	if p == nil {
		return
	}
	to, what := p.failed, m.Code
	if m.Type == agent.TerminalAttachAck {
		to, what = p.ack, m.Stage
	}
	select {
	case to <- what:
	default:
	}
}

// RelayTerminal asks the host, whose control socket this process holds, for the attachment, and carries it between
// requester and the host's stream until either ends: the requester leaving, the terminal closing, a side falling
// behind, or the control's claim being lost. It answers why, agent.ErrTerminalEnded when the terminal closed.
func RelayTerminal(ctx context.Context, req TerminalRequest, requester agent.TerminalEnd) error {
	if err := req.Check(); err != nil {
		return err
	}
	h := heldControl(req.Host)
	if h == nil {
		return ErrTerminalAway
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	p := &pendingTerminal{host: make(chan agent.TerminalEnd, 1), failed: make(chan string, 1), ack: make(chan string, 2), done: make(chan struct{})}
	h.mu.Lock()
	if h.count >= terminalsPerHost || h.people[req.Person] >= terminalsPerPerson {
		h.mu.Unlock()
		return ErrTerminalBusy
	}
	h.count++
	h.people[req.Person]++
	h.pending[id] = p
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.count--
		if h.people[req.Person]--; h.people[req.Person] == 0 {
			delete(h.people, req.Person)
		}
		h.mu.Unlock()
		close(p.done)
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(h.control.Context(), cancel) // a lost claim ends its attachments
	defer stop()
	msg := req.message(id)
	if req.Kind == agent.WorkspaceProjectFolder {
		project, err := terminalFirstUse(ctx, req, h.control.Generation)
		if err != nil && !errors.Is(err, errTerminalNothingToFetch) {
			return err
		}
		msg.Project = project
	}
	if err := h.send(ctx, msg); err != nil {
		return err
	}
	timer := time.NewTimer(TerminalRedeemTimeout)
	defer timer.Stop()
	for {
		select {
		case host := <-p.host:
			return agent.PumpTerminal(ctx, requester, host)
		case code := <-p.failed:
			return &TerminalRefusedError{Code: code}
		case stage := <-p.ack:
			if stage == agent.TerminalPreparing {
				timer.Reset(TerminalPrepareTimeout)
			} else {
				timer.Reset(TerminalRedeemTimeout)
			}
		case <-timer.C:
			h.detach(id)
			return ErrTerminalTimeout
		case <-ctx.Done():
			h.detach(id) // the host may still be making it, holding one of its slots
			return ctx.Err()
		}
	}
}

// AcceptTerminalStream hands the host's stream for the attachment, once, to the RelayTerminal waiting for it in this
// process, and waits until the attachment ended.
func AcceptTerminalStream(ctx context.Context, hostID int64, attachment string, host agent.TerminalEnd) error {
	h := heldControl(hostID)
	if h == nil {
		return ErrTerminalAway
	}
	h.mu.Lock()
	p := h.pending[attachment]
	delete(h.pending, attachment) // once
	h.mu.Unlock()
	if p == nil {
		return ErrTerminalUnknown
	}
	p.host <- host
	select {
	case <-p.done:
	case <-ctx.Done():
	}
	return nil
}

// OpenTerminal asks for the attachment wherever the host's control socket is held: here, or through the internal
// route of the process holding it, which the claim names.
func OpenTerminal(ctx context.Context, req TerminalRequest, requester agent.TerminalEnd) error {
	if !TerminalRelayViaInternal && heldControl(req.Host) != nil {
		return RelayTerminal(ctx, req, requester)
	}
	b, err := json.Marshal(&req)
	if err != nil {
		return err
	}
	conn, err := dialTerminalOwner(ctx, req.Host, "anorak/terminal/open", nil)
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	return terminalOwnerErr(agent.PumpTerminal(ctx, requester, &ownerEnd{agent.NewTerminalSocketEnd(conn, agent.FromTerminal)}))
}

// ownerEnd is the owner's internal socket as an end, whose close reads as the owner's own error, so whatever the pump
// stops for, the requester learns why.
type ownerEnd struct{ *agent.TerminalSocketEnd }

func (e *ownerEnd) ReadFrame(ctx context.Context) (agent.TerminalFrame, error) {
	f, err := e.TerminalSocketEnd.ReadFrame(ctx)
	return f, terminalOwnerErr(err)
}

// TerminalStream takes a host's stream for an attachment: here when this process holds its control socket, and
// otherwise carried to the process that does.
func TerminalStream(ctx context.Context, hostID int64, attachment string, host agent.TerminalEnd) error {
	if !TerminalRelayViaInternal && heldControl(hostID) != nil {
		return AcceptTerminalStream(ctx, hostID, attachment, host)
	}
	header := http.Header{}
	header.Set(TerminalHostHeader, strconv.FormatInt(hostID, 10))
	conn, err := dialTerminalOwner(ctx, hostID, "anorak/terminal/stream/"+attachment, header)
	if err != nil {
		return err
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	return agent.PumpTerminal(ctx, agent.NewTerminalSocketEnd(conn, agent.ToTerminal), host)
}

// TerminalHostHeader names, on the internal stream route, the host whose stream it carries.
const TerminalHostHeader = "X-Anorak-Host"

// Close codes of the internal terminal routes, so the requester's process learns why the owner gave up.
const (
	closeTerminalAway    websocket.StatusCode = 4404
	closeTerminalBusy    websocket.StatusCode = 4429
	closeTerminalTimeout websocket.StatusCode = 4408
	closeTerminalRefused websocket.StatusCode = 4403 // the reason is the host's code
)

// CloseTerminalSocket closes a terminal socket for why its attachment ended, nil once the attachment it handed over
// ended, so the other side learns it.
func CloseTerminalSocket(conn *websocket.Conn, why error) {
	refused, isRefused := errors.AsType[*TerminalRefusedError](why)
	switch {
	case why == nil || errors.Is(why, agent.ErrTerminalEnded):
		_ = conn.Close(websocket.StatusNormalClosure, "")
	case errors.Is(why, ErrTerminalAway), errors.Is(why, ErrTerminalUnknown):
		_ = conn.Close(closeTerminalAway, "away")
	case errors.Is(why, ErrTerminalBusy):
		_ = conn.Close(closeTerminalBusy, "busy")
	case errors.Is(why, ErrTerminalTimeout):
		_ = conn.Close(closeTerminalTimeout, "timeout")
	case isRefused:
		_ = conn.Close(closeTerminalRefused, refused.Code)
	default:
		_ = conn.Close(websocket.StatusInternalError, "failed")
	}
}

// terminalOwnerErr is why the owner's internal socket ended, as the owner's own error.
func terminalOwnerErr(err error) error {
	ce, ok := errors.AsType[websocket.CloseError](err)
	if !ok {
		return err
	}
	switch ce.Code {
	case websocket.StatusNormalClosure:
		return agent.ErrTerminalEnded
	case closeTerminalAway:
		return ErrTerminalAway
	case closeTerminalBusy:
		return ErrTerminalBusy
	case closeTerminalTimeout:
		return ErrTerminalTimeout
	case closeTerminalRefused:
		switch ce.Reason {
		case agent.TerminalFailureUnmapped, agent.TerminalFailureNoWorkspace, agent.TerminalFailureBusy:
			return &TerminalRefusedError{Code: ce.Reason}
		}
		return &TerminalRefusedError{Code: agent.TerminalFailureError}
	}
	return err
}

// dialTerminalOwner dials an internal route of the process holding the host's control, with the internal token.
func dialTerminalOwner(ctx context.Context, hostID int64, path string, header http.Header) (*websocket.Conn, error) {
	c, has, err := anorak_model.GetAgentTerminalControl(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if !has || !c.Live(timeutil.TimeStampNow()) {
		return nil, ErrTerminalAway
	}
	if header == nil {
		header = http.Header{}
	}
	header.Set("X-Gitea-Internal-Auth", "Bearer "+setting.InternalToken)
	target := strings.TrimSuffix(c.Endpoint, "/") + "/api/internal/" + path
	client := &http.Client{
		Transport:     private.InternalTransportFor(target),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // the token stays here
	}
	conn, resp, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("dial the terminal's owner: %w", err)
	}
	return conn, nil
}
