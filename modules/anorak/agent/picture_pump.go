// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"context"
	"errors"
	"io"
	"sync"

	"gitea.dev/modules/json"

	"github.com/coder/websocket"
)

// PictureMsg is one stream message: a picture's image (binary) or a PictureMessage (text).
type PictureMsg struct {
	Text bool
	Data []byte
}

// PictureEnd is one end of a picture's stream: the host's tab, a stream socket, the panel's socket.
type PictureEnd interface {
	ReadMsg(ctx context.Context) (PictureMsg, error)
	WriteMsg(ctx context.Context, m PictureMsg) error
}

// PictureEndError is a picture's stream that ended, why in Reason: a ValidPictureClose reason, or a code a host
// refused the picture with.
type PictureEndError struct{ Reason string }

func (e *PictureEndError) Error() string { return "the picture ended: " + e.Reason }

// PictureCloseCode closes a stream socket for a PictureEndError, its reason the close's.
const PictureCloseCode websocket.StatusCode = 4410

// ErrPictureLeft is the panel's side leaving a viewing: the tab stays open for its next one, as a normal close says.
var ErrPictureLeft = errors.New("the picture's viewer left")

// pictureQueueMessages bounds the messages waiting each way, beside MaxPictureQueue's bytes.
const pictureQueueMessages = 64

// PumpPicture carries a picture's stream between the side holding its tab (host, toward the panel: images and
// notes) and the panel's side (input), until either ends it, a write takes longer than TerminalWriteTimeout, or a way's
// queue would pass its bounds (ErrTerminalOverflow: the panel is slow). Every message is checked for the side it goes
// to, and a text one goes on as it was read back, so nothing but its known fields passes. Frames are never queued
// (docs/anorak/agents.md, "Never queued"): one is in flight toward the panel until the panel acknowledges its
// sequence, and at most one waits meanwhile, a newer one replacing it.
func PumpPicture(ctx context.Context, tab, panel PictureEnd) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	g := &pictureGate{ready: make(chan struct{}, 1)}
	toPanel, toTab := newPictureQueue(), newPictureQueue()
	var wg sync.WaitGroup
	wg.Go(func() { // the tab's images and notes
		for {
			m, err := tab.ReadMsg(ctx)
			if err != nil {
				cancel(err)
				return
			}
			if !m.Text {
				img, err := DecodePictureImage(m.Data)
				if err != nil {
					cancel(err)
					return
				}
				if img.Kind == PictureKindFrame {
					if !g.offer(img.Seq, m, &toPanel.bytes) {
						cancel(ErrTerminalOverflow)
						return
					}
					continue
				}
			} else if m.Data, err = recheck(m.Data, false); err != nil {
				cancel(err)
				return
			}
			if !toPanel.put(m) {
				cancel(ErrTerminalOverflow)
				return
			}
		}
	})
	wg.Go(func() { // the panel's input
		for {
			m, err := panel.ReadMsg(ctx)
			if err == nil && !m.Text {
				err = ErrPictureMessage
			}
			var pm *PictureMessage
			if err == nil {
				pm, err = ParsePictureMessage(m.Data, true)
			}
			if err != nil {
				cancel(err)
				return
			}
			if pm.T == PictureMsgAck {
				g.ack(pm.Seq)
			}
			m.Data, _ = json.Marshal(pm)
			if !toTab.put(m) {
				cancel(ErrTerminalOverflow)
				return
			}
		}
	})
	write := func(dst PictureEnd, m PictureMsg) bool {
		writeCtx, stop := context.WithTimeout(ctx, TerminalWriteTimeout)
		err := dst.WriteMsg(writeCtx, m)
		stop()
		if err != nil {
			if errors.Is(writeCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				err = ErrTerminalOverflow // a side that takes no more is slow
			}
			cancel(err)
			return false
		}
		return true
	}
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-toPanel.ch:
				toPanel.took(m)
				if !write(panel, m) {
					return
				}
			case <-g.ready:
				if m, ok := g.next(&toPanel.bytes); ok && !write(panel, m) {
					return
				}
			}
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-toTab.ch:
				toTab.took(m)
				if !write(tab, m) {
					return
				}
			}
		}
	})
	wg.Wait()
	return context.Cause(ctx)
}

// recheck reads a text message back and writes it again, so only its known fields go on.
func recheck(b []byte, toHost bool) ([]byte, error) {
	m, err := ParsePictureMessage(b, toHost)
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// pictureQueue is one way's messages waiting, bounded by count and bytes.
type pictureQueue struct {
	ch    chan PictureMsg
	bytes pictureBytes
}

type pictureBytes struct {
	mu sync.Mutex
	n  int
}

func (b *pictureBytes) add(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n+n > MaxPictureQueue {
		return false
	}
	b.n += n
	return true
}

func (b *pictureBytes) sub(n int) {
	b.mu.Lock()
	b.n -= n
	b.mu.Unlock()
}

func newPictureQueue() *pictureQueue {
	return &pictureQueue{ch: make(chan PictureMsg, pictureQueueMessages)}
}

func (q *pictureQueue) put(m PictureMsg) bool {
	if !q.bytes.add(len(m.Data)) {
		return false
	}
	select {
	case q.ch <- m:
		return true
	default:
		q.bytes.sub(len(m.Data))
		return false
	}
}

func (q *pictureQueue) took(m PictureMsg) { q.bytes.sub(len(m.Data)) }

// pictureGate keeps one frame in flight toward the panel and one waiting.
type pictureGate struct {
	mu       sync.Mutex
	inflight bool
	seq      uint32
	waiting  *PictureMsg
	waitSeq  uint32
	ready    chan struct{}
}

func (g *pictureGate) signal() {
	select {
	case g.ready <- struct{}{}:
	default:
	}
}

// offer puts a frame in the waiting place, replacing the one there, within the way's bytes.
func (g *pictureGate) offer(seq uint32, m PictureMsg, bytes *pictureBytes) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	old := 0
	if g.waiting != nil {
		old = len(g.waiting.Data)
	}
	bytes.sub(old)
	if !bytes.add(len(m.Data)) {
		g.waiting = nil
		return false
	}
	g.waiting, g.waitSeq = &m, seq
	if !g.inflight {
		g.signal()
	}
	return true
}

// ack is the panel acknowledging a frame: the waiting one may go.
func (g *pictureGate) ack(seq uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight && seq == g.seq {
		g.inflight = false
		if g.waiting != nil {
			g.signal()
		}
	}
}

// next takes the waiting frame when none is in flight.
func (g *pictureGate) next(bytes *pictureBytes) (PictureMsg, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight || g.waiting == nil {
		return PictureMsg{}, false
	}
	m := *g.waiting
	g.waiting, g.inflight, g.seq = nil, true, g.waitSeq
	bytes.sub(len(m.Data))
	return m, true
}

// PictureSocketEnd is a stream WebSocket as a picture's end: messages of at most MaxPictureMessage bytes, its close
// saying why the picture ended. Its first ReadMsg starts reading ahead for the connection's lifetime, not the read's:
// a read cancelled in progress drops a WebSocket without the close that says why. Whoever makes one defers Stop.
type PictureSocketEnd struct {
	Conn  *websocket.Conn
	once  sync.Once
	msgs  chan PictureMsg
	errc  chan error
	gone  chan struct{}
	stops sync.Once
}

// NewPictureSocketEnd sets the socket's read limit to one message's, and answers it as an end.
func NewPictureSocketEnd(conn *websocket.Conn) *PictureSocketEnd {
	conn.SetReadLimit(MaxPictureMessage)
	return &PictureSocketEnd{Conn: conn, msgs: make(chan PictureMsg), errc: make(chan error, 1), gone: make(chan struct{})}
}

func (e *PictureSocketEnd) ReadMsg(ctx context.Context) (PictureMsg, error) {
	e.once.Do(func() { go e.readAhead(context.WithoutCancel(ctx)) })
	select {
	case m := <-e.msgs:
		return m, nil
	case err := <-e.errc:
		e.errc <- err
		return PictureMsg{}, err
	case <-ctx.Done():
		return PictureMsg{}, ctx.Err()
	}
}

// readAhead reads until the socket closes, each message once ReadMsg takes the one before.
func (e *PictureSocketEnd) readAhead(ctx context.Context) {
	for {
		typ, msg, err := e.Conn.Read(ctx)
		if err != nil {
			e.errc <- PictureSocketErr(err)
			return
		}
		select {
		case e.msgs <- PictureMsg{Text: typ == websocket.MessageText, Data: msg}:
		case <-e.gone:
			return
		}
	}
}

// Stop lets the read ahead end once nothing reads the socket any more; it ends by itself when the socket closes.
func (e *PictureSocketEnd) Stop() { e.stops.Do(func() { close(e.gone) }) }

func (e *PictureSocketEnd) WriteMsg(ctx context.Context, m PictureMsg) error {
	typ := websocket.MessageBinary
	if m.Text {
		typ = websocket.MessageText
	}
	return e.Conn.Write(ctx, typ, m.Data)
}

// PictureSocketErr is why a picture's socket ended, from its close.
func PictureSocketErr(err error) error {
	ce, ok := errors.AsType[websocket.CloseError](err)
	switch {
	case !ok && errors.Is(err, io.EOF):
		return io.ErrUnexpectedEOF
	case !ok:
		return err
	case ce.Code == websocket.StatusNormalClosure:
		return ErrPictureLeft
	case ce.Code == PreviewCloseOverflow:
		return ErrTerminalOverflow
	case ce.Code == PictureCloseCode && (ValidPictureClose(ce.Reason) || ValidPictureFailure(ce.Reason)):
		return &PictureEndError{Reason: ce.Reason}
	}
	return err
}

// ClosePictureSocket closes a picture's socket saying why its picture ended: codes only.
func ClosePictureSocket(conn *websocket.Conn, why error) {
	end, isEnd := errors.AsType[*PictureEndError](why)
	switch {
	case why == nil || errors.Is(why, ErrPictureLeft) || errors.Is(why, context.Canceled):
		_ = conn.Close(websocket.StatusNormalClosure, "")
	case isEnd:
		_ = conn.Close(PictureCloseCode, end.Reason)
	case errors.Is(why, ErrTerminalOverflow):
		_ = conn.Close(PictureCloseCode, PictureSlow)
	default:
		_ = conn.Close(websocket.StatusInternalError, "failed")
	}
}
