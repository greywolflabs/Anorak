// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// PreviewConn is a connection to a task's app through its host: what is written reaches the app, and what the app
// sends is read. CloseWrite finishes sending, as a TCP half-close does, and Close ends it both ways. A read after the
// app finished answers io.EOF, and io.ErrUnexpectedEOF once the connection broke; Cause says why.
type PreviewConn struct {
	end    *previewPipeEnd
	rd, wd pipeDeadline
	closed atomic.Bool

	rmu  sync.Mutex
	left []byte
	wmu  sync.Mutex
}

func newPreviewConn(end *previewPipeEnd) *PreviewConn {
	return &PreviewConn{end: end, rd: makePipeDeadline(), wd: makePipeDeadline()}
}

// Cause is why the connection ended: agent.ErrPreviewEnded for a clean end, agent.ErrTerminalOverflow for a side that
// fell behind; nil while it is open.
func (c *PreviewConn) Cause() error {
	select {
	case <-c.end.p.done:
		return c.end.p.cause
	default:
		return nil
	}
}

func (c *PreviewConn) Read(b []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if len(c.left) == 0 {
		f, err := c.end.read(c.rd.wait())
		if err != nil {
			return 0, c.connErr(err)
		}
		c.left = f
	}
	n := copy(b, c.left)
	c.left = c.left[n:]
	return n, nil
}

// Write writes in messages of at most agent.MaxPreviewData bytes.
func (c *PreviewConn) Write(b []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	n := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), agent.MaxPreviewData)]
		if err := c.end.write(bytes.Clone(chunk), c.wd.wait()); err != nil { // queued as it is, past this call
			return n, c.connErr(err)
		}
		n += len(chunk)
		b = b[len(chunk):]
	}
	return n, nil
}

// CloseWrite finishes sending, after any write in progress: the app reads its end, and what it sends still comes.
func (c *PreviewConn) CloseWrite() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed.Load() {
		return net.ErrClosed
	}
	return c.end.write(nil, nil)
}

func (c *PreviewConn) Close() error {
	c.closed.Store(true)
	c.end.p.end(agent.ErrPreviewEnded)
	return nil
}

func (c *PreviewConn) connErr(err error) error {
	switch {
	case c.closed.Load():
		return net.ErrClosed
	case errors.Is(err, errPipeStopped):
		return os.ErrDeadlineExceeded
	case errors.Is(err, errPipeFinished):
		return err
	case errors.Is(err, io.EOF), errors.Is(err, agent.ErrPreviewEnded):
		return io.EOF
	}
	return io.ErrUnexpectedEOF
}

func (*PreviewConn) LocalAddr() net.Addr  { return previewAddr{} }
func (*PreviewConn) RemoteAddr() net.Addr { return previewAddr{} }

func (c *PreviewConn) SetDeadline(t time.Time) error {
	c.rd.set(t)
	c.wd.set(t)
	return nil
}

func (c *PreviewConn) SetReadDeadline(t time.Time) error {
	c.rd.set(t)
	return nil
}

func (c *PreviewConn) SetWriteDeadline(t time.Time) error {
	c.wd.set(t)
	return nil
}

type previewAddr struct{}

func (previewAddr) Network() string { return "preview" }
func (previewAddr) String() string  { return "preview" }

var (
	errPipeStopped  = errors.New("stopped")
	errPipeFinished = errors.New("the connection's sending was finished")
)

// previewPipe joins a requester's connection to what carries it to the host as frames, so each side's finish and
// close cross it as they are. It ends once, why in cause.
type previewPipe struct {
	done  chan struct{}
	once  sync.Once
	cause error
}

func (p *previewPipe) end(cause error) {
	p.once.Do(func() {
		p.cause = cause
		close(p.done)
	})
}

// previewPipeEnd is one side of a previewPipe; the carrying side's is an agent.PreviewEnd.
type previewPipeEnd struct {
	p         *previewPipe
	in, out   chan []byte
	inFinish  chan struct{} // the other side finished
	outFinish chan struct{} // this side finished
	finish    sync.Once
}

func newPreviewPipe() (*previewPipeEnd, *previewPipeEnd) {
	p := &previewPipe{done: make(chan struct{})}
	ab, ba := make(chan []byte), make(chan []byte)
	aFinish, bFinish := make(chan struct{}), make(chan struct{})
	return &previewPipeEnd{p: p, in: ba, out: ab, inFinish: bFinish, outFinish: aFinish},
		&previewPipeEnd{p: p, in: ab, out: ba, inFinish: aFinish, outFinish: bFinish}
}

func (e *previewPipeEnd) read(stop <-chan struct{}) ([]byte, error) {
	select {
	case f := <-e.in: // a frame is taken only once read, so none is left behind a finish or an end
		return f, nil
	case <-e.inFinish:
		return nil, io.EOF
	case <-e.p.done:
		return nil, e.p.cause
	case <-stop:
		return nil, errPipeStopped
	}
}

// write sends a frame, or finishes this side for nil.
func (e *previewPipeEnd) write(f []byte, stop <-chan struct{}) error {
	if f == nil {
		e.finish.Do(func() { close(e.outFinish) })
		return nil
	}
	select {
	case <-e.outFinish:
		return errPipeFinished
	default:
	}
	select {
	case e.out <- f:
		return nil
	case <-e.p.done:
		return e.p.cause
	case <-stop:
		return errPipeStopped
	}
}

func (e *previewPipeEnd) ReadFrame(ctx context.Context) ([]byte, error) {
	f, err := e.read(ctx.Done())
	if errors.Is(err, errPipeStopped) {
		return nil, ctx.Err()
	}
	return f, err
}

func (e *previewPipeEnd) WriteFrame(ctx context.Context, f []byte) error {
	err := e.write(f, ctx.Done())
	if errors.Is(err, errPipeStopped) {
		return ctx.Err()
	}
	return err
}

// pipeDeadline is a read's or a write's deadline, as net.Pipe keeps it: its channel closes once the deadline passed.
type pipeDeadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func makePipeDeadline() pipeDeadline { return pipeDeadline{cancel: make(chan struct{})} }

func (d *pipeDeadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		<-d.cancel // the timer's closing it
	}
	d.timer = nil
	closed := false
	select {
	case <-d.cancel:
		closed = true
	default:
	}
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	if dur := time.Until(t); dur > 0 {
		if closed {
			d.cancel = make(chan struct{})
		}
		cancel := d.cancel
		d.timer = time.AfterFunc(dur, func() { close(cancel) })
		return
	}
	if !closed {
		close(d.cancel)
	}
}

func (d *pipeDeadline) wait() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}
