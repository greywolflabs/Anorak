// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// proofs asks a launcher holding an app's processes to prove connections, a line each on its standard input, and takes
// its answers from its output. Closed with the launcher, it proves nothing.
type proofs struct {
	mu      sync.Mutex
	w       osPipe
	next    int64
	waiting map[int64]chan bool
	closed  bool
}

// osPipe is the write end of a launcher's standard input, which takes a deadline.
type osPipe interface {
	io.WriteCloser
	SetWriteDeadline(time.Time) error
}

func newProofs(w osPipe) *proofs {
	return &proofs{w: w, waiting: map[int64]chan bool{}}
}

// prove reports whether the launcher proved, within proofWithin, the connection whose app side is App and whose other
// side is Peer.
func (p *proofs) prove(ctx context.Context, req proofRequest) bool {
	until := time.Now().Add(proofWithin)
	req.Until = until.UnixMilli()
	ch := make(chan bool, 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false
	}
	p.next++
	req.ID = p.next
	b, err := json.Marshal(req)
	if err == nil {
		_ = p.w.SetWriteDeadline(time.Now().Add(time.Second)) // a launcher that reads nothing holds nobody up
		_, err = p.w.Write(append(b, '\n'))                   // one value a line: the module's encoder ends none
	}
	if err == nil {
		p.waiting[req.ID] = ch
	}
	p.mu.Unlock()
	if err != nil {
		return false
	}
	timer := time.NewTimer(time.Until(until) + proofMargin)
	defer timer.Stop()
	select {
	case ok := <-ch:
		return ok
	case <-ctx.Done():
	case <-timer.C:
	}
	p.mu.Lock()
	delete(p.waiting, req.ID)
	p.mu.Unlock()
	return false
}

// answer takes the launcher's answer to a proof request; one nobody waits for any more is dropped.
func (p *proofs) answer(a proofAnswer) {
	p.mu.Lock()
	ch := p.waiting[a.ID]
	delete(p.waiting, a.ID)
	p.mu.Unlock()
	if ch != nil {
		ch <- a.OK
	}
}

// close fails every proof waiting and to come, once the launcher ended.
func (p *proofs) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	_ = p.w.Close()
	for id, ch := range p.waiting {
		ch <- false
		delete(p.waiting, id)
	}
}

// DialApp connects to a port of the app the request names (docs/anorak/agents.md, "Which ports are the app's"): one of
// the ports its processes listen on, never one of Anorak's own, and only once the launcher holding its processes
// proved that one of them accepted this very connection. Nothing goes either way before; a connection it can't prove
// is closed.
func (u *UnixUser) DialApp(ctx context.Context, d runner.AppDial) (*net.TCPConn, error) {
	if !u.PreviewsAvailable() {
		return nil, runner.ErrAppNotFound
	}
	pr, err := u.appProofs(d)
	if err != nil {
		return nil, err
	}
	conn, err := dialLoopback(ctx, d.Port)
	if err != nil {
		return nil, err
	}
	app, peer := tcpAddrPort(conn.RemoteAddr()), tcpAddrPort(conn.LocalAddr())
	if !pr.prove(ctx, proofRequest{App: app.String(), Peer: peer.String(), Window: d.Window}) {
		_ = conn.Close()
		return nil, runner.ErrNotTheApp
	}
	return conn, nil
}

// appProofs finds the app the request names, listening on its port, and answers who proves its connections: an agent's
// app's launcher, or the person's terminal server for one started in a terminal window.
func (u *UnixUser) appProofs(d runner.AppDial) (*proofs, error) {
	if slices.Contains(u.reservedPorts(), d.Port) {
		return nil, runner.ErrNotTheApp
	}
	ports, pr, err := u.findApp(d)
	switch {
	case err != nil:
		return nil, err
	case !slices.Contains(ports, d.Port) || pr == nil:
		return nil, runner.ErrAppNotFound
	}
	return pr, nil
}

func (u *UnixUser) reservedPorts() []int {
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	return u.apps.reserved
}

// findApp is the running app the request names, whatever its port: the ports it listens on and who proves them.
func (u *UnixUser) findApp(d runner.AppDial) ([]int, *proofs, error) {
	osUser := ""
	if d.Window != "" {
		var err error
		if osUser, err = u.osUser(d.Person); err != nil {
			return nil, nil, runner.ErrAppNotFound
		}
	}
	u.apps.mu.Lock()
	defer u.apps.mu.Unlock()
	if d.Run != "" {
		for k, p := range u.apps.running {
			if p.run != d.Run {
				continue
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if k.Person != d.Person || k.Repo != d.Repo || k.Kind != d.Kind || p.task != d.Task || p.state != agent.AppRunning {
				break
			}
			return slices.Clone(p.ports), p.proofs, nil
		}
		return nil, nil, runner.ErrAppNotFound
	}
	window, err := terminalWindowName(Key{Kind: d.Kind, Task: d.Task})
	t := u.apps.terminals[osUser]
	if err != nil || t == nil {
		return nil, nil, runner.ErrAppNotFound
	}
	i := slices.IndexFunc(t.windows, func(w TerminalPorts) bool {
		return w.Repo == d.Repo && w.Window == window && w.Exec == d.Window
	})
	if i < 0 {
		return nil, nil, runner.ErrAppNotFound
	}
	return slices.Clone(t.windows[i].Ports), t.proofs, nil
}

// dialLoopback connects to the port on 127.0.0.1, else on ::1.
func dialLoopback(ctx context.Context, port int) (*net.TCPConn, error) {
	var d net.Dialer
	conn, err := d.DialTCP(ctx, "tcp4", netip.AddrPort{}, (&net.TCPAddr{IP: net.IP{127, 0, 0, 1}, Port: port}).AddrPort())
	if errors.Is(err, syscall.ECONNREFUSED) {
		conn, err = d.DialTCP(ctx, "tcp6", netip.AddrPort{}, (&net.TCPAddr{IP: net.IPv6loopback, Port: port}).AddrPort())
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EADDRNOTAVAIL) { // EADDRNOTAVAIL: no ::1 here
		return nil, runner.ErrAppRefused
	}
	return conn, err
}

func tcpAddrPort(a net.Addr) netip.AddrPort {
	t, ok := a.(*net.TCPAddr)
	if !ok {
		return netip.AddrPort{}
	}
	ap := t.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
