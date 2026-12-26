// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBox is a Browser with no process: its DevTools answers every command, and it ends when stopped or crashed.
type fakeBox struct {
	b     *Browser
	gate  string
	ended chan struct{}
	once  sync.Once
}

func (f *fakeBox) Close() error { f.end(); return nil }
func (f *fakeBox) end()         { f.once.Do(func() { close(f.ended) }) }

func newFakeBox(t *testing.T) *fakeBox {
	t.Helper()
	toR, toW, err := os.Pipe()
	require.NoError(t, err)
	fromR, fromW, err := os.Pipe()
	require.NoError(t, err)
	go func() {
		defer fromW.Close()
		br := bufio.NewReader(toR)
		for {
			msg, err := br.ReadBytes(0)
			if err != nil {
				return
			}
			var cmd struct {
				ID int64 `json:"id"`
			}
			if json.Unmarshal(msg[:len(msg)-1], &cmd) != nil {
				return
			}
			if _, err := fmt.Fprintf(fromW, `{"id":%d,"result":{"targetId":"t","sessionId":"s"}}`+"\x00", cmd.ID); err != nil {
				return
			}
		}
	}()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	f := &fakeBox{gate: l.Addr().String(), ended: make(chan struct{})}
	f.b = &Browser{CDP: NewCDP(fromR, toW, nil), Listeners: []net.Listener{l}, stdin: f, ended: f.ended}
	return f
}

type timer struct {
	f       func()
	stopped bool
}

// picturesFixture is a host's Pictures with fake boxes, a fake clock and one app per run.
type picturesFixture struct {
	m       *Pictures
	mu      sync.Mutex
	boxes   []*fakeBox
	starts  chan struct{} // a start may go on
	timers  []*timer
	closed  []string
	app     string
	appHits []int
}

func newPicturesFixture(t *testing.T, held bool) *picturesFixture {
	t.Helper()
	f := &picturesFixture{starts: make(chan struct{}, 64), app: echoServer(t)}
	if !held {
		for range 64 {
			f.starts <- struct{}{}
		}
	}
	f.m = &Pictures{
		Max: 8, Unwatched: time.Minute, Idle: 10 * time.Minute,
		Start: func(ctx context.Context, _ string, _ func(Event)) (*Browser, error) {
			select {
			case <-f.starts:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			fb := newFakeBox(t)
			f.mu.Lock()
			f.boxes = append(f.boxes, fb)
			f.mu.Unlock()
			return fb.b, nil
		},
		Resolve:     func(context.Context, string) ([]netip.Addr, error) { return nil, ErrRefused },
		Dial:        func(context.Context, netip.AddrPort) (net.Conn, error) { return nil, ErrRefused },
		Own:         func() []netip.Addr { return nil },
		Server:      func() []netip.AddrPort { return nil },
		HostAcquire: func() (func(), bool) { return func() {}, true },
		Closed: func(pic, code string) {
			f.mu.Lock()
			f.closed = append(f.closed, pic+":"+code)
			f.mu.Unlock()
		},
		AfterFunc: func(_ time.Duration, fn func()) func() bool {
			tm := &timer{f: fn}
			f.mu.Lock()
			f.timers = append(f.timers, tm)
			f.mu.Unlock()
			return func() bool { f.mu.Lock(); defer f.mu.Unlock(); tm.stopped = true; return true }
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.m.Begin(ctx)
	t.Cleanup(func() { f.m.Stop(); cancel() })
	return f
}

// fireLast runs the last timer armed, as the clock would once it is due, even if it was stopped since.
func (f *picturesFixture) fireLast() {
	f.mu.Lock()
	tm := f.timers[len(f.timers)-1]
	f.mu.Unlock()
	tm.f()
}

func (f *picturesFixture) started() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.boxes)
}

func (f *picturesFixture) box(i int) *fakeBox {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.boxes[i]
}

func (f *picturesFixture) closedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}

// opening is a picture of an app on port, run by person as account.
func (f *picturesFixture) opening(pic, person, account string, port int, alive *string) Opening {
	return Opening{
		Pic: pic, Person: person, Account: account, Port: port, Path: "/", View: agent.PictureView{Width: 800, Height: 600, Ratio: 1},
		Rules: Rules{
			AppPorts: func() []int { return []int{port} },
			DialApp: func(ctx context.Context, p int) (net.Conn, error) {
				f.mu.Lock()
				f.appHits = append(f.appHits, p)
				f.mu.Unlock()
				return (&net.Dialer{}).DialContext(ctx, "tcp", f.app)
			},
			Alive: func() string {
				if alive == nil {
					return ""
				}
				return *alive
			},
		},
	}
}

// through asks a box's gate for a tunnel to localhost:port and answers its status line.
func through(t *testing.T, gate string, port int) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", gate, time.Second)
	require.NoError(t, err)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, err = fmt.Fprintf(c, "CONNECT localhost:%d HTTP/1.1\r\nHost: localhost:%d\r\n\r\n", port, port)
	require.NoError(t, err)
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, 5*time.Second, 5*time.Millisecond)
}

func TestPicturesSpare(t *testing.T) {
	f := newPicturesFixture(t, false)
	ctx := t.Context()

	first, err := f.m.Open(ctx, f.opening("p1", "1", "anna", 5173, nil))
	require.NoError(t, err)
	waitFor(t, func() bool { return f.started() == 2 }) // its box, and the account's spare
	spare := f.box(1)
	assert.Equal(t, "HTTP/1.1 200 Connection established", through(t, f.box(0).gate, 5173))
	assert.Equal(t, "HTTP/1.1 403 Forbidden", through(t, spare.gate, 5173), "an unbound spare refuses everything")

	f.m.Close(first.Pic, CloseServer)
	assert.Equal(t, []string{"p1:" + CloseServer}, f.closedList())
	<-f.box(0).ended

	// A second run's picture takes the spare: it reaches its own run's port, never the first run's.
	second, err := f.m.Open(ctx, f.opening("p2", "1", "anna", 5174, nil))
	require.NoError(t, err)
	assert.Same(t, spare.b, second.box.b)
	assert.Equal(t, "HTTP/1.1 200 Connection established", through(t, spare.gate, 5174))
	assert.Equal(t, "HTTP/1.1 403 Forbidden", through(t, spare.gate, 5173))
	waitFor(t, func() bool { return f.started() == 3 })

	f.m.Close(second.Pic, CloseServer)
	idle := len(f.timers)
	_, err = f.m.Open(ctx, f.opening("p3", "1", "anna", 5175, nil))
	require.NoError(t, err)
	waitFor(t, func() bool { return f.started() == 4 })
	f.mu.Lock()
	stale := f.timers[idle-1]
	f.mu.Unlock()
	stale.f() // the idle timer of before p3 opened does nothing
	select {
	case <-f.box(3).ended:
		t.Fatal("a stale idle timer stopped the spare")
	default:
	}

	f.m.Close("p3", CloseServer)
	f.fireLast() // ten minutes after the account's last picture closed
	<-f.box(3).ended
	assert.Zero(t, f.m.Count())
}

func TestPicturesClaimStartingSpare(t *testing.T) {
	f := newPicturesFixture(t, true)
	ctx := t.Context()
	f.starts <- struct{}{}
	_, err := f.m.Open(ctx, f.opening("p1", "1", "anna", 5173, nil))
	require.NoError(t, err)

	// The spare is still starting when the next picture opens: it waits for that spare rather than start its own.
	opened := make(chan error, 1)
	go func() {
		_, err := f.m.Open(ctx, f.opening("p2", "1", "anna", 5174, nil))
		opened <- err
	}()
	time.Sleep(20 * time.Millisecond)
	f.starts <- struct{}{} // the spare
	require.NoError(t, <-opened)
	waitFor(t, func() bool { return f.started() == 2 })

	assert.Equal(t, 2, f.m.Count())

	// The account's last picture closes while its next spare still starts: that spare stops once it has started.
	f.m.Close("p1", CloseServer)
	f.m.Close("p2", CloseServer)
	f.fireLast()
	f.starts <- struct{}{}
	waitFor(t, func() bool { return f.started() == 3 })
	<-f.box(2).ended
}

func TestPicturesCaps(t *testing.T) {
	f := newPicturesFixture(t, false)
	ctx := t.Context()
	f.m.Max = 5
	for i := range agent.MaxPicturesPerPerson {
		_, err := f.m.Open(ctx, f.opening(fmt.Sprint("a", i), "1", "anna", 5173, nil))
		require.NoError(t, err)
	}
	_, err := f.m.Open(ctx, f.opening("a9", "1", "anna", 5173, nil))
	require.ErrorIs(t, err, ErrMine)
	_, err = f.m.Open(ctx, f.opening("a0", "2", "bob", 5173, nil))
	require.ErrorIs(t, err, ErrOpen)
	_, err = f.m.Open(ctx, f.opening("b0", "2", "bob", 5173, nil))
	require.NoError(t, err)
	_, err = f.m.Open(ctx, f.opening("b1", "2", "bob", 5173, nil))
	require.ErrorIs(t, err, ErrBusy)

	v := agent.PictureView{Width: 4000, Height: 4000, Ratio: 3}.Fit()
	assert.Equal(t, agent.PictureView{Width: 1280, Height: 800, Ratio: 2}, v)
}

func TestPicturesCloses(t *testing.T) {
	f := newPicturesFixture(t, false)
	ctx := t.Context()
	alive := ""
	_, err := f.m.Open(ctx, f.opening("watched", "1", "anna", 5173, nil))
	require.NoError(t, err)
	_, err = f.m.Open(ctx, f.opening("run", "1", "anna", 5174, &alive))
	require.NoError(t, err)
	crash, err := f.m.Open(ctx, f.opening("crash", "1", "anna", 5175, nil))
	require.NoError(t, err)

	require.True(t, f.m.Attach("watched"))
	f.m.Detach("watched")
	f.fireLast() // a minute after its last viewer left
	assert.Equal(t, []string{"watched:" + CloseUnwatched}, f.closedList())

	f.m.Check()
	alive = CloseEnded
	f.m.Check()
	assert.Equal(t, []string{"watched:" + CloseUnwatched, "run:" + CloseEnded}, f.closedList())

	for i := range f.started() {
		if b := f.box(i); b.b == crash.box.b {
			b.end()
		}
	}
	waitFor(t, func() bool { return len(f.closedList()) == 3 })
	assert.Equal(t, "crash:"+CloseCrashed, f.closedList()[2])
	assert.Zero(t, f.m.Count())
}
