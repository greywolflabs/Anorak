// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// StartError is a box that didn't start, with the reason its host reports.
type StartError struct {
	State  agent.PreviewBrowserState
	Detail string
}

func (e *StartError) Error() string { return "the preview browser didn't start: " + string(e.State) }

// Browser is one running preview browser in its box, as the host holds it: DevTools, and the box's listeners, each
// one picture's way out.
type Browser struct {
	CDP       *CDP
	Listeners []net.Listener
	Files     *BoxFiles
	Version   string

	cmd    *exec.Cmd
	stdin  io.Closer
	ended  chan struct{}
	mu     sync.Mutex
	result BoxResult
	events func(Event)
}

// Launch starts the person's launcher for a box; Start writes the request on its standard input and reads its word on
// its standard output.
type Launch func(ctx context.Context) *exec.Cmd

// Start starts a box with slots listeners through launch, as the account uid, waits until it is handed over, and
// checks Chrome's version is want. events gets every DevTools event.
func Start(ctx context.Context, launch Launch, uid, slots int, want string, events func(Event)) (*Browser, error) {
	h, err := NewHandover(os.TempDir(), uid)
	if err != nil {
		return nil, err
	}
	cmd := launch(context.WithoutCancel(ctx))
	in, err := cmd.StdinPipe()
	if err != nil {
		h.Close()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		h.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		h.Close()
		return nil, &StartError{State: agent.PreviewBrowserFailed}
	}
	b := &Browser{cmd: cmd, stdin: in, ended: make(chan struct{}), events: events}
	req, _ := json.Marshal(BoxRequest{Handover: h.Path, Token: h.Token, Slots: slots})
	_, _ = in.Write(append(req, '\n'))
	handed := make(chan BoxResult, 2)
	go b.watch(out, handed)
	took := make(chan *Delivery, 1)
	go func() {
		d, _ := h.Take(slots)
		took <- d
	}()
	var d *Delivery
	select {
	case d = <-took:
	case r := <-handed:
		if !r.Handed { // the box ended before it was handed over
			h.Close()
			b.Stop()
			return nil, &StartError{State: r.State, Detail: r.Detail}
		}
		d = <-took
	case <-ctx.Done():
		h.Close()
		b.Stop()
		return nil, ctx.Err()
	}
	if d == nil {
		b.Stop()
		r := b.Result()
		return nil, &StartError{State: cmpState(r.State), Detail: r.Detail}
	}
	b.Listeners, b.Files = d.Listeners, d.Files
	b.CDP = NewCDP(d.FromChrome, d.ToChrome, b.event)
	var v struct {
		Product string `json:"product"`
	}
	vctx, cancel := context.WithTimeout(ctx, handoverWithin)
	err = b.CDP.Call(vctx, "", "Browser.getVersion", nil, &v)
	cancel()
	if err != nil {
		b.Stop()
		r := b.Result()
		return nil, &StartError{State: cmpState(r.State), Detail: r.Detail}
	}
	_, b.Version, _ = strings.Cut(v.Product, "/")
	if b.Version != want {
		b.Stop()
		return nil, &StartError{State: agent.PreviewBrowserOld, Detail: b.Version}
	}
	return b, nil
}

func cmpState(s agent.PreviewBrowserState) agent.PreviewBrowserState {
	if s == "" {
		return agent.PreviewBrowserFailed
	}
	return s
}

func (b *Browser) event(e Event) {
	if b.events != nil {
		b.events(e)
	}
}

// watch reads the launcher's word until it ends, then marks the browser ended.
func (b *Browser) watch(out io.Reader, handed chan<- BoxResult) {
	sc := bufio.NewScanner(io.LimitReader(out, 64*1024))
	for sc.Scan() {
		var r BoxResult
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.Ended {
			b.mu.Lock()
			b.result = r
			b.mu.Unlock()
		}
		select {
		case handed <- r:
		default:
		}
	}
	_ = b.cmd.Wait()
	close(b.ended)
}

// Done is closed once the box has ended.
func (b *Browser) Done() <-chan struct{} { return b.ended }

// Result is the launcher's last word on why the box ended.
func (b *Browser) Result() BoxResult {
	<-b.ended
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.result
}

// Stop ends the box: the launcher sees its input close and ends it with everything in it.
func (b *Browser) Stop() {
	if b.CDP != nil {
		_ = b.CDP.Close()
	}
	for _, l := range b.Listeners {
		_ = l.Close()
	}
	if b.Files != nil {
		b.Files.Close()
	}
	_ = b.stdin.Close()
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		if b.cmd.Cancel != nil {
			_ = b.cmd.Cancel()
		}
		<-b.ended
	}
}

// ErrNoFrame is a self-check whose tab sent no picture.
var ErrNoFrame = errors.New("the preview browser sent no picture")
