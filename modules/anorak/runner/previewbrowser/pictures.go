// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// Why a picture closed, as the host tells the server (step 3) and logs it.
const (
	CloseServer      = "closed"          // the server's word
	CloseUnwatched   = "unwatched"       // nobody looked for Unwatched
	CloseEnded       = "ended"           // its app run ended
	CloseNoApp       = "no_app"          // its port left the run's scan
	CloseCrashed     = "browser_crashed" // its preview browser stopped by itself
	CloseHostStopped = "host_stopped"
)

var (
	ErrBusy    = errors.New("too many pictures are open on this host")
	ErrMine    = errors.New("you have too many pictures open on this host")
	ErrStopped = errors.New("the host's pictures are stopping")
	ErrOpen    = errors.New("that picture is open already")
)

// Rules are one picture's: its app's ports by the host's last scan, how to dial and prove one, and whether its app
// still runs on its port (empty) or why not (CloseEnded, CloseNoApp).
type Rules struct {
	AppPorts func() []int
	DialApp  func(ctx context.Context, port int) (net.Conn, error)
	Alive    func() string
}

// Opening is a picture to open: in Account's box, http://localhost:Port + Path, at View. Key names its app and port:
// a picture open already under Pic is found again only with the same Key.
type Opening struct {
	Pic     string
	Key     string
	Person  string
	Account string
	Port    int
	Path    string
	View    agent.PictureView
	Rules   Rules
}

// Picture is one open picture: its own box, its tabs in it, the shown one last, and what its app made besides.
type Picture struct {
	Pic, Person, Account string
	Port                 int

	key     string
	box     *box
	rules   Rules
	viewers int // these three guarded by the manager's
	gen     int
	cancel  func() bool
	viewing atomic.Pointer[Viewing] // while there is one
	done    chan struct{}           // closed once the picture closed, why in why
	why     string

	switching sync.Mutex // one change of the shown tab or its size at a time
	mu        sync.Mutex
	tabs      []Tab
	view      agent.PictureView // as its tabs are sized
	held      []*heldWindow
	loading   map[string]string // download GUID → its name, while it downloads
	downloads []*download
	chooser   *chooser
	uploads   []*upload
	lastClip  string
}

// CDP is the picture's DevTools.
func (p *Picture) CDP() *CDP { return p.box.b.CDP }

// box is one preview browser, unbound while it is a spare: its gate reads the picture holding it through pic, and
// refuses every connection, before anything is dialed, while pic is empty.
type box struct {
	b     *Browser
	ctx   context.Context // ends when the box stops
	pic   atomic.Pointer[Picture]
	conns atomic.Int64
	stop  context.CancelFunc
}

// boxStart is a box starting, which an opener or the account's spare waits on.
type boxStart struct {
	done  chan struct{}
	box   *box
	err   error
	stale bool // the account's spare isn't wanted any more: stop it once it has started
}

type account struct {
	spare  *boxStart
	open   int
	gen    int
	cancel func() bool
}

// Pictures are a host's open pictures (docs/anorak/agents.md, "The preview browser"): one preview browser in a box
// of its own for each, so a page that breaks out of Chrome reaches only its own picture's gate, and one spare box per
// account, started beside its first picture and stopped Idle after its last one closed, so the next opens at once.
type Pictures struct {
	Max       int
	Unwatched time.Duration
	Idle      time.Duration
	// Start starts a box as account, its DevTools events to events.
	Start func(ctx context.Context, account string, events func(Event)) (*Browser, error)
	// Events gets each open picture's DevTools events, for its stream.
	Events func(pic string, e Event)
	// The gate's hooks every picture shares: names, dials of the host's network, the host's and the server's own
	// addresses, and the host's connection cap.
	Resolve     func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial        func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	Own         func() []netip.Addr
	Server      func() []netip.AddrPort
	HostAcquire func() (func(), bool)
	Refused     func(code string)
	// Closed is told each picture that closed, with why.
	Closed func(pic, code string)
	// AfterFunc is the clock, time.AfterFunc's.
	AfterFunc func(time.Duration, func()) func() bool

	ctx      context.Context
	mu       sync.Mutex
	accounts map[string]*account
	pictures map[string]*Picture
	opening  map[string]string // pic → person, while it opens
	stopped  bool
}

// Begin starts taking pictures, until ctx ends or Stop.
func (m *Pictures) Begin(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ctx, m.accounts, m.pictures, m.opening = ctx, map[string]*account{}, map[string]*Picture{}, map[string]string{}
	if m.AfterFunc == nil {
		m.AfterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
}

// startBox starts a box and serves its gate, unbound.
func (m *Pictures) startBox(account string) (*box, error) {
	bx := &box{}
	b, err := m.Start(m.ctx, account, func(e Event) {
		p := bx.pic.Load()
		if p == nil {
			return
		}
		m.event(p, e)
		if v := p.viewing.Load(); v != nil {
			v.event(e)
		}
		if m.Events != nil {
			m.Events(p.Pic, e)
		}
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(m.ctx)
	bx.b, bx.ctx, bx.stop = b, ctx, cancel
	g := &Gate{
		AppPorts: func() []int {
			if p := bx.pic.Load(); p != nil {
				return p.rules.AppPorts()
			}
			return nil
		},
		DialApp: func(ctx context.Context, port int) (net.Conn, error) {
			if p := bx.pic.Load(); p != nil {
				return p.rules.DialApp(ctx, port)
			}
			return nil, ErrRefused
		},
		Resolve: m.Resolve, Dial: m.Dial, Own: m.Own, Server: m.Server, Refused: m.Refused,
		Acquire: func() (func(), bool) {
			if bx.pic.Load() == nil {
				return nil, false
			}
			if bx.conns.Add(1) > agent.MaxPreviewConnsPerRun {
				bx.conns.Add(-1)
				return nil, false
			}
			release, ok := m.HostAcquire()
			if !ok {
				bx.conns.Add(-1)
				return nil, false
			}
			return func() { bx.conns.Add(-1); release() }, true
		},
	}
	go func() { _ = g.Serve(ctx, b.Listeners[0]) }()
	go func() {
		select {
		case <-b.Done():
			m.ended(bx)
		case <-ctx.Done():
		}
	}()
	return bx, nil
}

func (bx *box) close() {
	bx.stop()
	bx.b.Stop()
}

// startSpare starts the account's spare; called with m.mu held.
func (m *Pictures) startSpare(name string, a *account) {
	st := &boxStart{done: make(chan struct{})}
	a.spare = st
	go func() {
		bx, err := m.startBox(name)
		m.mu.Lock()
		st.box, st.err = bx, err
		stale := st.stale || m.stopped
		if err != nil && a.spare == st {
			a.spare = nil // the next picture starts one itself, and says why it can't
		}
		close(st.done)
		m.mu.Unlock()
		if stale && bx != nil {
			bx.close()
		}
	}()
}

// Open opens a picture in a box of its own: the account's spare when it has one, else a new box. The picture counts as
// open only once its box is bound to it and its tab is made.
func (m *Pictures) Open(ctx context.Context, o Opening) (*Picture, error) {
	m.mu.Lock()
	switch {
	case m.stopped || m.ctx == nil:
		m.mu.Unlock()
		return nil, ErrStopped
	case m.pictures[o.Pic] != nil && m.pictures[o.Pic].key == o.Key && o.Key != "":
		p := m.pictures[o.Pic]
		m.mu.Unlock()
		return p, nil
	case m.pictures[o.Pic] != nil || m.opening[o.Pic] != "":
		m.mu.Unlock()
		return nil, ErrOpen
	case len(m.pictures)+len(m.opening) >= m.Max:
		m.mu.Unlock()
		return nil, ErrBusy
	case m.mine(o.Person) >= agent.MaxPicturesPerPerson:
		m.mu.Unlock()
		return nil, ErrMine
	}
	m.opening[o.Pic] = o.Person
	a := m.accounts[o.Account]
	if a == nil {
		a = &account{}
		m.accounts[o.Account] = a
	}
	a.open++
	a.gen++ // no idle timer of before acts now
	if a.cancel != nil {
		a.cancel()
	}
	st := a.spare
	a.spare = nil
	m.mu.Unlock()

	var bx *box
	if st != nil {
		select {
		case <-st.done:
			bx = st.box
			if bx != nil {
				select {
				case <-bx.b.Done(): // it ended before it was the spare, so nothing noticed
					bx.close()
					bx = nil
				default:
				}
			}
		case <-ctx.Done():
			m.mu.Lock()
			st.stale = true
			m.mu.Unlock()
		}
	}
	var err error
	if bx == nil && ctx.Err() == nil {
		bx, err = m.startBox(o.Account)
	}
	if bx == nil {
		m.failed(o, a)
		return nil, cmpErr(err, ctx.Err())
	}
	p := &Picture{Pic: o.Pic, Person: o.Person, Account: o.Account, Port: o.Port, key: o.Key, box: bx, rules: o.Rules, view: o.View.Fit(), loading: map[string]string{}, done: make(chan struct{})}
	bx.pic.Store(p)
	tab, err := openTab(ctx, bx.b, o)
	if err != nil {
		bx.close()
		m.failed(o, a)
		return nil, err
	}
	p.mu.Lock()
	p.tabs = []Tab{tab}
	p.mu.Unlock()
	m.mu.Lock()
	delete(m.opening, o.Pic)
	if m.stopped {
		a.open--
		m.mu.Unlock()
		bx.close()
		return nil, ErrStopped
	}
	m.pictures[o.Pic] = p
	m.unwatched(p)
	if a.spare == nil {
		m.startSpare(o.Account, a)
	}
	m.mu.Unlock()
	return p, nil
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return ErrStopped
}

// failed undoes an open that didn't make its picture.
func (m *Pictures) failed(o Opening, a *account) {
	m.mu.Lock()
	delete(m.opening, o.Pic)
	a.open--
	m.idle(o.Account, a)
	m.mu.Unlock()
}

// mine is how many pictures person has open or opening. Called with m.mu held.
func (m *Pictures) mine(person string) int {
	n := 0
	for _, p := range m.pictures {
		if p.Person == person {
			n++
		}
	}
	for _, opener := range m.opening {
		if opener == person {
			n++
		}
	}
	return n
}

// openTab readies the box's browser and makes the picture's tab on its app.
func openTab(ctx context.Context, b *Browser, o Opening) (Tab, error) {
	c := b.CDP
	if err := setUpBrowser(ctx, b); err != nil {
		return Tab{}, err
	}
	var made struct {
		TargetID string `json:"targetId"`
	}
	if err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": "http://localhost:" + strconv.Itoa(o.Port) + o.Path}, &made); err != nil {
		return Tab{}, err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": made.TargetID, "flatten": true}, &attached); err != nil {
		return Tab{}, err
	}
	if err := setUpTab(ctx, c, attached.SessionID, o.View.Fit()); err != nil {
		return Tab{}, err
	}
	return Tab{Target: made.TargetID, Session: attached.SessionID}, nil
}

// sizeTab sizes the tab to a fitted view: its CSS pixels, its pixel ratio, and a phone's touch.
func sizeTab(ctx context.Context, c *CDP, session string, v agent.PictureView) error {
	if err := c.Call(ctx, session, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": v.Width, "height": v.Height, "deviceScaleFactor": v.Ratio, "mobile": v.Phone,
	}, nil); err != nil {
		return err
	}
	return c.Call(ctx, session, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": v.Phone}, nil)
}

// idle arms the account's timer once its last picture has gone: its spare stops after Idle unless a picture opens
// before. Called with m.mu held.
func (m *Pictures) idle(name string, a *account) {
	if a.open > 0 {
		return
	}
	a.gen++
	gen := a.gen
	a.cancel = m.AfterFunc(m.Idle, func() {
		m.mu.Lock()
		if a.gen != gen || a.open > 0 || m.accounts[name] != a {
			m.mu.Unlock()
			return
		}
		st := a.spare
		a.spare = nil
		delete(m.accounts, name)
		var bx *box
		if st != nil {
			st.stale = true
			bx = st.box
		}
		m.mu.Unlock()
		if bx != nil {
			bx.close()
		}
	})
}

// unwatched arms the picture's timer while nobody looks. Called with m.mu held.
func (m *Pictures) unwatched(p *Picture) {
	if p.viewers > 0 {
		return
	}
	p.gen++
	gen := p.gen
	p.cancel = m.AfterFunc(m.Unwatched, func() {
		m.mu.Lock()
		current := p.gen == gen && p.viewers == 0
		m.mu.Unlock()
		if current {
			m.close(p, CloseUnwatched)
		}
	})
}

// Attach and Detach count the picture's viewers; it closes Unwatched after the last one leaves.
func (m *Pictures) Attach(pic string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pictures[pic]
	if p == nil {
		return false
	}
	p.viewers++
	p.gen++
	if p.cancel != nil {
		p.cancel()
	}
	return true
}

func (m *Pictures) Detach(pic string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pictures[pic]; p != nil && p.viewers > 0 {
		p.viewers--
		m.unwatched(p)
	}
}

// Close closes a picture with why: its box stops with everything in it.
func (m *Pictures) Close(pic, code string) {
	m.mu.Lock()
	p := m.pictures[pic]
	m.mu.Unlock()
	if p != nil {
		m.close(p, code)
	}
}

// close closes p, if it is still open.
func (m *Pictures) close(p *Picture, code string) {
	m.mu.Lock()
	if m.pictures[p.Pic] != p {
		m.mu.Unlock()
		return
	}
	delete(m.pictures, p.Pic)
	p.gen++
	if p.cancel != nil {
		p.cancel()
	}
	if a := m.accounts[p.Account]; a != nil {
		a.open--
		m.idle(p.Account, a)
	}
	p.why = code
	close(p.done)
	m.mu.Unlock()
	p.box.close()
	if m.Closed != nil {
		m.Closed(p.Pic, code)
	}
}

// Check closes every picture whose app ended or lost its port, at each change of the host's apps.
func (m *Pictures) Check() {
	m.mu.Lock()
	open := slices.Collect(maps.Values(m.pictures))
	m.mu.Unlock()
	for _, p := range open {
		if code := p.rules.Alive(); code != "" {
			m.close(p, code)
		}
	}
}

// ended is a box that stopped: its picture closes as crashed, or the account loses its spare.
func (m *Pictures) ended(bx *box) {
	if p := bx.pic.Load(); p != nil {
		m.close(p, CloseCrashed)
		return
	}
	m.mu.Lock()
	for _, a := range m.accounts {
		if a.spare != nil && a.spare.box == bx {
			a.spare = nil
		}
	}
	m.mu.Unlock()
}

// Count is how many pictures are open.
func (m *Pictures) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pictures)
}

// Stop closes every picture and spare, when the host stops.
func (m *Pictures) Stop() {
	m.mu.Lock()
	m.stopped = true
	pics := slices.Collect(maps.Values(m.pictures))
	var spares []*box
	for _, a := range m.accounts {
		if a.spare != nil {
			a.spare.stale = true
			if a.spare.box != nil {
				spares = append(spares, a.spare.box)
			}
			a.spare = nil
		}
	}
	m.mu.Unlock()
	for _, p := range pics {
		m.close(p, CloseHostStopped)
	}
	for _, bx := range spares {
		bx.close()
	}
}
