// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"

	"github.com/coder/websocket"
)

const (
	// pictureOpenTimeout bounds opening a picture, its box's start included, within the server's wait for its stream.
	pictureOpenTimeout = 25 * time.Second
	// pictureReplaceTimeout bounds waiting for a picture's earlier viewing to end before the next one starts.
	pictureReplaceTimeout = 5 * time.Second
)

// pictureSession is the pictures one control socket's session asked for (docs/anorak/agents.md, "One owner"): one
// viewing of each at a time, and every picture it opened closes with it, as the server process owning them stopped.
type pictureSession struct {
	mu     sync.Mutex
	views  map[string]*pictureView // by picture
	opened map[string]bool
}

type pictureView struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newPictureSession() *pictureSession {
	return &pictureSession{views: map[string]*pictureView{}, opened: map[string]bool{}}
}

// pictureOpen takes the server's ask for a viewing of a picture: it opens the tab, or finds it open, and carries the
// viewing on a stream of its own; a later viewing of the same picture ends this one first.
func (r *Runner) pictureOpen(session context.Context, control *websocket.Conn, open *sync.WaitGroup, s *pictureSession, m *agent.TerminalControlMessage) {
	pb := r.previewBrowser()
	if pb == nil {
		r.appFailed(session, control, m, agent.PreviewNoBrowser)
		return
	}
	s.mu.Lock()
	if len(s.views) >= agent.MaxPicturesOnHost && s.views[m.Pic] == nil {
		s.mu.Unlock()
		r.appFailed(session, control, m, agent.PreviewBusy)
		return
	}
	ctx, cancel := context.WithCancel(session)
	mine := &pictureView{cancel: cancel, done: make(chan struct{})}
	earlier := s.views[m.Pic]
	s.views[m.Pic] = mine
	s.mu.Unlock()
	open.Go(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			if s.views[m.Pic] == mine {
				delete(s.views, m.Pic)
			}
			s.mu.Unlock()
			close(mine.done)
		}()
		if earlier != nil {
			earlier.cancel()
			select {
			case <-earlier.done:
			case <-time.After(pictureReplaceTimeout):
			}
		}
		r.carryPicture(ctx, session, control, pb, s, m)
	})
}

// carryPicture opens the viewing and carries it on its stream until either ends it. Its logs name the app, the port
// and a code, never what the picture shows or what the panel sends.
func (r *Runner) carryPicture(ctx, session context.Context, control *websocket.Conn, pb PreviewBrowserSandbox, s *pictureSession, m *agent.TerminalControlMessage) {
	openCtx, cancel := context.WithTimeout(ctx, pictureOpenTimeout)
	view, err := pb.OpenPicture(openCtx, PictureOpen{
		Pic: m.Pic, App: AppDial{Person: m.Person, Repo: m.Repo, Kind: m.Kind, Task: m.Task, Run: m.Run, Window: m.Window, Port: m.Port},
		Path: m.Path, View: *m.View,
	})
	cancel()
	if err != nil {
		code := agent.PreviewError
		switch {
		case errors.Is(err, ErrNoPictures):
			code = agent.PreviewNoBrowser
		case errors.Is(err, ErrPicturesBusy):
			code = agent.PreviewBusy
		case errors.Is(err, ErrAppNotFound):
			code = agent.PreviewNoApp
		case errors.Is(err, ErrNotTheApp):
			code = agent.PreviewNotTheApp
		case errors.Is(err, ErrAppRefused):
			code = agent.PreviewRefused
		}
		r.log.Info("a picture refused", "run", m.Run, "window", m.Window, "port", m.Port, "code", code)
		r.appFailed(session, control, m, code)
		return
	}
	defer view.Close()
	s.mu.Lock()
	s.opened[m.Pic] = true
	s.mu.Unlock()
	dialCtx, cancel := context.WithTimeout(ctx, terminalHelloTimeout)
	stream, err := r.client.DialPictureStream(dialCtx, m.Conn)
	cancel()
	if err != nil {
		r.log.Warn("dial a picture's stream", "run", m.Run, "window", m.Window, "port", m.Port, "code", agent.PreviewError)
		r.appFailed(session, control, m, agent.PreviewError)
		return
	}
	defer stream.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPictureSocketEnd(stream)
	defer end.Stop()
	why := agent.PumpPicture(ctx, view, end)
	if session.Err() != nil { // the control socket ended: the server words it as the host gone, not a viewer leaving
		why = &agent.PictureEndError{Reason: agent.PictureHostStopped}
	}
	if end, ok := errors.AsType[*agent.PictureEndError](why); ok && end.Reason != agent.PictureClosed {
		r.log.Info("a picture closed", "run", m.Run, "window", m.Window, "port", m.Port, "code", end.Reason)
	}
	agent.ClosePictureSocket(stream, why) // a later viewing taking over cancels this one: a normal close
}

// pictureClose closes a picture's tab, as the server asked.
func (r *Runner) pictureClose(m *agent.TerminalControlMessage) {
	if pb := r.previewBrowser(); pb != nil {
		pb.ClosePicture(m.Pic, agent.PictureClosed)
	}
}

// closeAll closes every picture the session opened, as it ends.
func (s *pictureSession) closeAll(r *Runner) {
	pb := r.previewBrowser()
	s.mu.Lock()
	opened := s.opened
	s.opened = map[string]bool{}
	s.mu.Unlock()
	if pb == nil {
		return
	}
	for pic := range opened {
		pb.ClosePicture(pic, agent.PictureClosed)
	}
}
