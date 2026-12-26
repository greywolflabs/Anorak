// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/services/pubsub"

	"github.com/coder/websocket"
)

// PictureRequest is a viewing of a picture of a port of a task's app on its host, for the person it runs as
// (docs/anorak/agents.md, "The picture's stream"). The caller has checked the person may see it.
type PictureRequest struct {
	Host   int64               `json:"host"`
	Person int64               `json:"person"`
	Repo   int64               `json:"repo"`
	Kind   agent.WorkspaceKind `json:"kind"`
	Task   int64               `json:"task"`
	Run    string              `json:"run,omitempty"`
	Window string              `json:"window,omitempty"`
	Port   int                 `json:"port"`
	Pic    string              `json:"pic"`
	Path   string              `json:"path"`
	View   agent.PictureView   `json:"view"`
}

// Check checks a request as the host will.
func (r *PictureRequest) Check() error {
	if r.Host < 1 {
		return fmt.Errorf("%w: no host", agent.ErrTerminalControl)
	}
	return r.message(strings.Repeat("0", 64)).CheckPictureOpen()
}

func (r *PictureRequest) message(conn string) *agent.TerminalControlMessage {
	view := r.View
	return &agent.TerminalControlMessage{
		Type: agent.PictureOpenRequest, Conn: conn, Person: r.Person, Repo: r.Repo, Kind: r.Kind, Task: r.Task, Run: r.Run,
		Window: r.Window, Port: r.Port, Pic: r.Pic, Path: r.Path, View: &view,
	}
}

// PreviewSwitchTopic is the pubsub topic told whenever Preview is switched for the instance or a repository, so open
// pictures check again at once.
const PreviewSwitchTopic = "anorak-previews"

// PublishPreviewSwitch tells open pictures, on every server process, that Preview was switched.
func PublishPreviewSwitch() { pubsub.DefaultBroker.Publish(PreviewSwitchTopic, []byte("{}")) }

// ErrPictureUnsupported is a host that doesn't list agent.ExtensionPreviewBrowser, which is never asked.
var ErrPictureUnsupported = errors.New("the agent host shows no pictures")

// PictureRedeemTimeout is how long a viewing waits for its host's stream: a host's first picture waits while its
// preview browser starts. PictureRelayViaInternal sends every viewing through the internal routes, also to this
// process.
var (
	PictureRedeemTimeout    = 30 * time.Second
	PictureRelayViaInternal = false
	// picturesPerHost bounds the viewings the holding process carries for a host: its pictures, and one taking over
	// from another of the same picture.
	picturesPerHost = 2 * agent.MaxPicturesOnHost
)

// pictureViewings are the viewings a held control socket carries, guarded by the holder's mu.
type pictureViewings struct {
	pending map[string]*pendingPicture // by viewing, until the host's stream redeems it
	count   int
}

type pendingPicture struct {
	host   chan agent.PictureEnd
	failed chan string
	done   chan struct{}
	why    error
}

// picturesSupported refuses a host that shows no pictures, before anything is sent to it.
func picturesSupported(ctx context.Context, hostID int64) error {
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
	switch {
	case err != nil:
		return err
	case !has:
		return ErrTerminalAway
	case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviewBrowser):
		return ErrPictureUnsupported
	}
	return nil
}

// pictureFailed takes the host saying a viewing it was asked for couldn't be made, answering whether it was one.
func pictureFailed(h *heldTerminalControl, m *agent.TerminalControlMessage) bool {
	h.mu.Lock()
	p := h.pictures.pending[m.Conn]
	h.mu.Unlock()
	if p == nil {
		return false
	}
	select {
	case p.failed <- m.Code:
	default:
	}
	return true
}

// RelayPicture asks the host, whose control socket this process holds, for the viewing, and carries it between the
// panel and the host's stream until either ends it, a side falls behind, or the control's claim is lost; it calls
// connected first, once the host's stream came. A panel's side ending with a *agent.PictureEndError (its checks
// failed) closes the picture's tab; one that left (agent.ErrPictureLeft) leaves it for its next viewing.
func RelayPicture(ctx context.Context, req PictureRequest, panel agent.PictureEnd, connected func() error) error {
	if err := req.Check(); err != nil {
		return err
	}
	if err := picturesSupported(ctx, req.Host); err != nil {
		return err
	}
	h := heldControl(req.Host)
	if h == nil {
		return ErrTerminalAway
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	p := &pendingPicture{host: make(chan agent.PictureEnd, 1), failed: make(chan string, 1), done: make(chan struct{})}
	h.mu.Lock()
	if h.pictures.count >= picturesPerHost {
		h.mu.Unlock()
		return ErrPreviewBusy
	}
	if h.pictures.pending == nil {
		h.pictures.pending = map[string]*pendingPicture{}
	}
	h.pictures.count++
	h.pictures.pending[id] = p
	h.mu.Unlock()
	var why error
	defer func() {
		h.mu.Lock()
		delete(h.pictures.pending, id)
		h.pictures.count--
		h.mu.Unlock()
		p.why = why
		close(p.done)
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(h.control.Context(), cancel) // a lost claim ends its viewings
	defer stop()
	if why = h.send(ctx, req.message(id)); why != nil {
		return why
	}
	timer := time.NewTimer(PictureRedeemTimeout)
	defer timer.Stop()
	select {
	case host := <-p.host:
		if why = connected(); why == nil {
			why = agent.PumpPicture(ctx, host, panel)
		}
		if end, ok := errors.AsType[*agent.PictureEndError](why); ok && end.Reason == agent.PictureClosed {
			h.closePicture(req.Pic)
		}
	case code := <-p.failed:
		why = &PreviewRefusedError{Code: code}
	case <-timer.C:
		why = ErrPreviewTimeout // a tab the host still opens closes unwatched
	case <-ctx.Done():
		why = ctx.Err()
	}
	if h.control.Context().Err() != nil {
		why = ErrTerminalAway
	}
	return why
}

// closePicture asks the host to close a picture's tab, by its own bounded context.
func (h *heldTerminalControl) closePicture(pic string) {
	ctx, cancel := context.WithTimeout(context.Background(), terminalDetachTimeout)
	defer cancel()
	_ = h.send(ctx, &agent.TerminalControlMessage{Type: agent.PictureCloseRequest, Pic: pic})
}

// AcceptPictureStream hands the host's stream for the viewing, once, to the RelayPicture waiting for it in this
// process, calling found first when it is there, and waits until the viewing ended, answering why.
func AcceptPictureStream(ctx context.Context, hostID int64, conn string, host agent.PictureEnd, found func() error) error {
	h := heldControl(hostID)
	if h == nil {
		return ErrTerminalAway
	}
	h.mu.Lock()
	p := h.pictures.pending[conn]
	delete(h.pictures.pending, conn) // once
	h.mu.Unlock()
	if p == nil {
		return ErrTerminalUnknown
	}
	if found != nil {
		if err := found(); err != nil {
			select {
			case p.failed <- agent.PreviewError:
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

// PictureStream takes a host's stream for a viewing: here when this process holds its control socket, and otherwise
// carried to the process that does.
func PictureStream(ctx context.Context, hostID int64, conn string, host agent.PictureEnd) error {
	if !PictureRelayViaInternal && heldControl(hostID) != nil {
		return AcceptPictureStream(ctx, hostID, conn, host, nil)
	}
	header := http.Header{}
	header.Set(TerminalHostHeader, strconv.FormatInt(hostID, 10))
	owner, err := dialTerminalOwner(ctx, hostID, "anorak/preview/picture/stream/"+conn, header)
	if err != nil {
		return err
	}
	defer owner.CloseNow() //nolint:errcheck // best-effort close
	ownerEnd := agent.NewPictureSocketEnd(owner)
	defer ownerEnd.Stop()
	if err := PictureOwnerErr(agent.ReadPreviewConnected(ctx, owner)); err != nil {
		return err
	}
	why := PictureOwnerErr(agent.PumpPicture(ctx, host, ownerEnd))
	ClosePictureSocket(owner, why)
	return why
}

// CarryPicture carries a viewing between the panel and the host's stream, wherever the host's control socket is
// held: here, or through the internal route of the process holding it. It answers why the viewing ended.
func CarryPicture(ctx context.Context, req PictureRequest, panel agent.PictureEnd) error {
	if err := req.Check(); err != nil {
		return err
	}
	if !PictureRelayViaInternal && heldControl(req.Host) != nil {
		return RelayPicture(ctx, req, panel, func() error { return nil })
	}
	if err := picturesSupported(ctx, req.Host); err != nil {
		return err
	}
	b, err := json.Marshal(&req)
	if err != nil {
		return err
	}
	owner, err := dialTerminalOwner(ctx, req.Host, "anorak/preview/picture/open", nil)
	if err != nil {
		return err
	}
	defer owner.CloseNow() //nolint:errcheck // best-effort close
	ownerEnd := agent.NewPictureSocketEnd(owner)
	defer ownerEnd.Stop()
	if err := owner.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	if err := PictureOwnerErr(agent.ReadPreviewConnected(ctx, owner)); err != nil {
		return err
	}
	why := PictureOwnerErr(agent.PumpPicture(ctx, ownerEnd, panel))
	ClosePictureSocket(owner, why) // so the holder learns whether the tab is to close
	return why
}

// ClosePictureSocket closes a picture's socket for why its viewing ended: the picture's own reasons, or a refusal
// before it started.
func ClosePictureSocket(conn *websocket.Conn, why error) {
	_, isEnd := errors.AsType[*agent.PictureEndError](why)
	if why == nil || isEnd || errors.Is(why, agent.ErrPictureLeft) || errors.Is(why, agent.ErrTerminalOverflow) || errors.Is(why, context.Canceled) {
		agent.ClosePictureSocket(conn, why)
		return
	}
	ClosePreviewSocket(conn, why)
}

// PictureOwnerErr is why a picture's socket to another process or the host ended, as this process's own error.
func PictureOwnerErr(err error) error {
	if mapped := agent.PictureSocketErr(err); mapped != err { //nolint:errorlint // only what it mapped
		return mapped
	}
	return previewOwnerErr(err)
}
