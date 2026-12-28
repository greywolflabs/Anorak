// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// How a viewing takes frames (docs/anorak/agents.md, "Never queued"): JPEG at quality 70, 50 while the page scrolls,
// at most 30 a second.
const (
	frameQuality  = 70
	motionQuality = 50
	motionSettle  = 500 * time.Millisecond
	framePace     = time.Second / 30
	cursorEvery   = 100 * time.Millisecond
	viewCall      = 10 * time.Second // a DevTools call a viewing makes outside the panel's input
	followEvery   = time.Second
	clipAfter     = 150 * time.Millisecond // a click or a shortcut that may have copied, until the box's clipboard is read
)

// DevTools' modifier bits.
const (
	modCtrl  = 2
	modMeta  = 4
	modShift = 8
)

// ErrNotOpen is a picture that closed before its viewing started.
var ErrNotOpen = errors.New("the picture isn't open")

// Viewing is one viewing of a picture's tab, as the tab's end of the picture's stream (agent.PumpPicture): its reads
// are the tab's frames, captures and notes, its writes the panel's input, each one DevTools call on that tab. It
// counts as the picture's viewer until Close. Nothing it carries is logged.
type Viewing struct {
	m   *Pictures
	p   *Picture
	cdp *CDP

	ctx    context.Context
	cancel context.CancelFunc

	castMu  sync.Mutex // one screencast restart at a time; never v.mu across a call, which DevTools' reader takes
	mu      sync.Mutex
	frame   string        // the shown tab's main frame
	ready   chan struct{} // something to read
	slots   viewSlots
	seq     uint32
	quality int
	motion  *time.Timer

	navigated chan struct{}
	cursorAt  atomic.Int64
	cursoring atomic.Bool
	world     atomic.Int64 // the host's own script world in the shown tab, 0 until made
	clipping  atomic.Bool
	clipAgain atomic.Bool
	closeOnce sync.Once
}

// viewSlots hold the latest of each thing to send: a newer one replaces one not sent yet.
type viewSlots struct {
	capture, at, loading, cursor, copied, chooser, download, window, frame *agent.PictureMsg
	lastAt, lastCursor                                                     string
}

// View starts a viewing of an open picture at the panel's view, which resizes the tab when it differs.
func (m *Pictures) View(ctx context.Context, p *Picture, view agent.PictureView) (*Viewing, error) {
	if !m.Attach(p.Pic) {
		return nil, ErrNotOpen
	}
	v := &Viewing{m: m, p: p, cdp: p.CDP(), ready: make(chan struct{}, 1), navigated: make(chan struct{}, 1), quality: frameQuality}
	v.ctx, v.cancel = context.WithCancel(context.WithoutCancel(ctx))
	p.viewing.Store(v)
	if err := v.start(ctx, view.Fit()); err != nil {
		v.Close()
		return nil, err
	}
	for _, m := range p.waiting() {
		v.notify(m)
	}
	go v.follow()
	return v, nil
}

func (v *Viewing) start(ctx context.Context, view agent.PictureView) error {
	v.p.switching.Lock()
	defer v.p.switching.Unlock()
	if err := v.findFrame(ctx); err != nil {
		return err
	}
	v.p.mu.Lock()
	sized := v.p.view == view
	v.p.mu.Unlock()
	if !sized {
		if err := v.resizeTab(ctx, view); err != nil {
			return err
		}
	}
	return v.screencast(ctx)
}

// findFrame finds the shown tab's main frame.
func (v *Viewing) findFrame(ctx context.Context) error {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := v.cdp.Call(ctx, v.p.Tab().Session, "Page.getFrameTree", nil, &tree); err != nil {
		return err
	}
	v.mu.Lock()
	v.frame = tree.FrameTree.Frame.ID
	v.mu.Unlock()
	return nil
}

// retarget follows the picture to the tab it shows now: old stops its screencast, the shown one starts one. Called
// with the picture's switching held.
func (v *Viewing) retarget(ctx context.Context, old Tab) {
	_ = v.cdp.Call(ctx, old.Session, "Page.stopScreencast", nil, nil)
	v.world.Store(0)
	if v.findFrame(ctx) == nil {
		_ = v.screencast(ctx)
	}
	v.moved()
}

// screencast starts the screencast again at the tab's size and the viewing's quality.
func (v *Viewing) screencast(ctx context.Context) error {
	v.castMu.Lock()
	defer v.castMu.Unlock()
	v.p.mu.Lock()
	view := v.p.view
	v.p.mu.Unlock()
	v.mu.Lock()
	quality := v.quality
	v.mu.Unlock()
	s := v.p.Tab().Session
	_ = v.cdp.Call(ctx, s, "Page.stopScreencast", nil, nil)
	return v.cdp.Call(ctx, s, "Page.startScreencast", map[string]any{
		"format": "jpeg", "quality": quality,
		"maxWidth": int(float64(view.Width) * view.Ratio), "maxHeight": int(float64(view.Height) * view.Ratio),
	}, nil)
}

// resize sizes the shown tab to the panel's view and takes its frames at that size.
func (v *Viewing) resize(ctx context.Context, view agent.PictureView) error {
	v.p.switching.Lock()
	defer v.p.switching.Unlock()
	if err := v.resizeTab(ctx, view); err != nil {
		return err
	}
	return v.screencast(ctx)
}

// resizeTab sizes the shown tab; called with the picture's switching held. A tab shown later is sized then.
func (v *Viewing) resizeTab(ctx context.Context, view agent.PictureView) error {
	if err := sizeTab(ctx, v.cdp, v.p.Tab().Session, view); err != nil {
		return err
	}
	v.p.mu.Lock()
	v.p.view = view
	v.p.mu.Unlock()
	return nil
}

// Close ends the viewing: the screencast stops and the picture counts one viewer fewer.
func (v *Viewing) Close() {
	v.closeOnce.Do(func() {
		v.cancel()
		v.p.viewing.CompareAndSwap(v, nil)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = v.cdp.Call(ctx, v.p.Tab().Session, "Page.stopScreencast", nil, nil)
		cancel()
		v.mu.Lock()
		if v.motion != nil {
			v.motion.Stop()
		}
		v.mu.Unlock()
		v.m.Detach(v.p.Pic)
	})
}

func (v *Viewing) put(set func(*viewSlots)) {
	v.mu.Lock()
	set(&v.slots)
	v.mu.Unlock()
	select {
	case v.ready <- struct{}{}:
	default:
	}
}

// notify puts a note of the picture's (copied, download, chooser, window) in its slot.
func (v *Viewing) notify(m *agent.PictureMessage) {
	if m.T == agent.PictureMsgCopied {
		v.put(func(s *viewSlots) { s.copied = &agent.PictureMsg{Text: true, Data: agent.ClipMessage(m.T, m.Text)} })
		return
	}
	v.note(m, func(s *viewSlots, msg *agent.PictureMsg) {
		switch m.T {
		case agent.PictureMsgChooser:
			s.chooser = msg
		case agent.PictureMsgDownload:
			s.download = msg
		case agent.PictureMsgWindow:
			s.window = msg
		}
	})
}

// event takes the shown tab's DevTools events, on DevTools' reading goroutine: it never waits on a call.
func (v *Viewing) event(e Event) {
	tab := v.p.Tab()
	if e.Session != tab.Session && e.Session != "" {
		return
	}
	switch e.Method {
	case "Page.screencastFrame":
		var f struct {
			Data      string `json:"data"`
			SessionID int    `json:"sessionId"`
		}
		if json.Unmarshal(e.Params, &f) != nil {
			return
		}
		v.ackLater(e.Session, f.SessionID)
		b, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			return
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return
		}
		v.put(func(s *viewSlots) {
			v.seq++
			img := agent.PictureImage{Kind: agent.PictureKindFrame, Seq: v.seq, Width: cfg.Width, Height: cfg.Height, Data: b}
			s.frame = &agent.PictureMsg{Data: img.Encode()}
		})
	case "Page.frameNavigated":
		var f struct {
			Frame struct {
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		if json.Unmarshal(e.Params, &f) == nil && f.Frame.ParentID == "" {
			v.world.Store(0)
			v.moved()
		}
	case "Page.navigatedWithinDocument", "Page.frameStartedLoading", "Page.frameStoppedLoading":
		var f struct {
			FrameID string `json:"frameId"`
		}
		v.mu.Lock()
		frame := v.frame
		v.mu.Unlock()
		if json.Unmarshal(e.Params, &f) != nil || f.FrameID != frame {
			return
		}
		if e.Method == "Page.navigatedWithinDocument" {
			v.moved()
			return
		}
		v.note(&agent.PictureMessage{T: agent.PictureMsgLoading, On: e.Method == "Page.frameStartedLoading"}, func(s *viewSlots, m *agent.PictureMsg) { s.loading = m })
	case "Target.targetInfoChanged":
		var f struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(e.Params, &f) == nil && f.TargetInfo.TargetID == tab.Target {
			v.moved()
		}
	case "Runtime.executionContextsCleared":
		v.world.Store(0)
	case "Runtime.bindingCalled":
		var f struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(e.Params, &f) == nil && f.Name == copyBinding {
			v.clipLater()
		}
	}
}

// ackLater acknowledges a frame to Chrome, which sends the next only then, at most 30 a second.
func (v *Viewing) ackLater(tab string, session int) {
	go func() {
		timer := time.NewTimer(framePace)
		defer timer.Stop()
		select {
		case <-v.ctx.Done():
			return
		case <-timer.C:
		}
		ctx, cancel := context.WithTimeout(v.ctx, viewCall)
		defer cancel()
		_ = v.cdp.Call(ctx, tab, "Page.screencastFrameAck", map[string]any{"sessionId": session}, nil)
	}()
}

func (v *Viewing) moved() {
	select {
	case v.navigated <- struct{}{}:
	default:
	}
}

func (v *Viewing) note(m *agent.PictureMessage, set func(*viewSlots, *agent.PictureMsg)) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	v.put(func(s *viewSlots) { set(s, &agent.PictureMsg{Text: true, Data: b}) })
}

// follow sends the page's address, title and history once at the start, after each move, and when they changed
// since the last look every followEvery: Chrome tells no title a page's script sets.
func (v *Viewing) follow() {
	v.moved()
	tick := time.NewTicker(followEvery)
	defer tick.Stop()
	for {
		select {
		case <-v.ctx.Done():
			return
		case <-v.navigated:
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(v.ctx, viewCall)
		at, err := v.where(ctx)
		cancel()
		if err != nil {
			continue
		}
		b, _ := json.Marshal(at)
		v.put(func(s *viewSlots) {
			if string(b) != s.lastAt {
				s.lastAt, s.at = string(b), &agent.PictureMsg{Text: true, Data: b}
			}
		})
	}
}

// where is the shown tab's address (its path on the app's own), title and history.
func (v *Viewing) where(ctx context.Context) (*agent.PictureMessage, error) {
	tab := v.p.Tab()
	var info struct {
		TargetInfo struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"targetInfo"`
	}
	if err := v.cdp.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": tab.Target}, &info); err != nil {
		return nil, err
	}
	var history struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	if err := v.cdp.Call(ctx, tab.Session, "Page.getNavigationHistory", nil, &history); err != nil {
		return nil, err
	}
	at := &agent.PictureMessage{
		T: agent.PictureMsgAt, Title: clip(info.TargetInfo.Title, 1024),
		Back: history.CurrentIndex > 0, Forward: history.CurrentIndex < len(history.Entries)-1,
	}
	at.Path, at.URL = appPath(info.TargetInfo.URL, v.p.Port)
	if at.CheckToPanel() != nil {
		return nil, agent.ErrPictureMessage
	}
	return at, nil
}

// clip cuts s to at most n bytes of whole, valid UTF-8.
func clip(s string, n int) string {
	s = string([]rune(s)) // invalid bytes become U+FFFD
	for len(s) > n {
		r := []rune(s)
		s = string(r[:len(r)-1])
	}
	return s
}

// ReadMsg answers the next thing to send: a capture, the address, loading, the cursor, the picture's notes, then the
// newest frame; once the picture closed, why.
func (v *Viewing) ReadMsg(ctx context.Context) (agent.PictureMsg, error) {
	for {
		v.mu.Lock()
		s := &v.slots
		var m *agent.PictureMsg
		for _, slot := range []**agent.PictureMsg{&s.capture, &s.at, &s.loading, &s.cursor, &s.copied, &s.chooser, &s.download, &s.window, &s.frame} {
			if *slot != nil {
				m, *slot = *slot, nil
				break
			}
		}
		v.mu.Unlock()
		if m != nil {
			return *m, nil
		}
		select {
		case <-v.ready:
		case <-v.p.done:
			return agent.PictureMsg{}, &agent.PictureEndError{Reason: v.p.why}
		case <-v.ctx.Done():
			return agent.PictureMsg{}, v.ctx.Err()
		case <-ctx.Done():
			return agent.PictureMsg{}, ctx.Err()
		}
	}
}

// WriteMsg carries one message of the panel's to the tab: checked again against the tab's view, it becomes one
// DevTools input call, a load of a path on the app's own address, or a capture. Nothing becomes script in the page.
func (v *Viewing) WriteMsg(ctx context.Context, msg agent.PictureMsg) error {
	if !msg.Text {
		return agent.ErrPictureMessage
	}
	m, err := agent.ParsePictureMessage(msg.Data, true)
	if err != nil {
		return err
	}
	v.p.mu.Lock()
	view := v.p.view
	v.p.mu.Unlock()
	// a panel resized ahead of its view message isn't refused: past the view is at its edge
	inView := func(x, y float64) (float64, float64) {
		return min(x, float64(view.Width)), min(y, float64(view.Height))
	}
	c, s := v.cdp, v.p.Tab().Session
	switch m.T {
	case agent.PictureMsgAck:
		return nil // the pump keeps frames in flight
	case agent.PictureMsgView:
		return v.resize(ctx, m.View().Fit())
	case agent.PictureMsgPointer:
		x, y := inView(m.X, m.Y)
		params := map[string]any{"x": x, "y": y, "modifiers": m.Mods}
		switch m.A {
		case "down", "up":
			if m.A == "up" {
				v.clipLater()
			}
			params["type"] = map[string]string{"down": "mousePressed", "up": "mouseReleased"}[m.A]
			params["button"], params["buttons"], params["clickCount"] = cmpButton(m.Button), m.Buttons, max(m.Clicks, 1)
		case "move":
			params["type"], params["button"], params["buttons"] = "mouseMoved", cmpButton(m.Button), m.Buttons
			v.cursorLater(x, y)
		case "wheel":
			params["type"], params["deltaX"], params["deltaY"] = "mouseWheel", m.DX, m.DY
			v.scrolled()
		}
		return c.Call(ctx, s, "Input.dispatchMouseEvent", params, nil)
	case agent.PictureMsgKey:
		params := map[string]any{
			"key": m.Key, "code": m.Code, "modifiers": m.Mods, "autoRepeat": m.Repeat,
			"windowsVirtualKeyCode": keyCode(m.Key, m.Code),
		}
		switch {
		case m.A == "up":
			params["type"] = "keyUp"
		case m.Text != "":
			params["type"], params["text"], params["unmodifiedText"] = "keyDown", m.Text, m.Text
		case m.Key == "Enter":
			params["type"], params["text"] = "keyDown", "\r"
		default:
			params["type"] = "rawKeyDown"
		}
		if m.A != "up" && m.Mods&(modCtrl|modMeta) != 0 {
			if command := keyCommand(m.Key, m.Mods); command != "" {
				params["commands"] = []string{command}
			}
			v.clipLater()
		}
		return c.Call(ctx, s, "Input.dispatchKeyEvent", params, nil)
	case agent.PictureMsgText:
		return c.Call(ctx, s, "Input.insertText", map[string]any{"text": m.Text}, nil)
	case agent.PictureMsgTouch:
		points := make([]map[string]any, 0, len(m.Points))
		for _, p := range m.Points {
			x, y := inView(p.X, p.Y)
			points = append(points, map[string]any{"x": x, "y": y, "id": p.ID})
		}
		typ := map[string]string{"start": "touchStart", "move": "touchMove", "end": "touchEnd", "cancel": "touchCancel"}[m.A]
		if m.A == "end" {
			v.clipLater()
		}
		return c.Call(ctx, s, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": points, "modifiers": m.Mods}, nil)
	case agent.PictureMsgGo:
		return c.Call(ctx, s, "Page.navigate", map[string]any{"url": "http://localhost:" + strconv.Itoa(v.p.Port) + m.Path}, nil)
	case agent.PictureMsgReload:
		return c.Call(ctx, s, "Page.reload", nil, nil)
	case agent.PictureMsgBack, agent.PictureMsgForward:
		return v.history(ctx, m.T == agent.PictureMsgBack)
	case agent.PictureMsgCapture:
		return v.capture(ctx, m.Nonce, view)
	case agent.PictureMsgPaste:
		return v.paste(ctx, s, m.Text)
	case agent.PictureMsgChooser:
		return v.p.choose(ctx, m.ID, m.Files)
	case agent.PictureMsgShowWindow:
		if err := v.p.ShowWindow(ctx, m.ID); !errors.Is(err, ErrNoWindow) {
			return err
		}
		return nil // it closed before the driver asked
	}
	return agent.ErrPictureMessage
}

// keyCommand is the editing command a shortcut runs, for the ones Chrome on Linux knows only with Ctrl: a person on
// a Mac presses Cmd.
func keyCommand(key string, mods int) string {
	if mods&^modShift != modMeta {
		return ""
	}
	switch strings.ToLower(key) {
	case "c":
		return "copy"
	case "x":
		return "cut"
	case "a":
		return "selectAll"
	case "z":
		if mods&modShift != 0 {
			return "redo"
		}
		return "undo"
	}
	return ""
}

// paste puts the person's text on the box's clipboard and pastes it, as the app's own paste handling expects; when
// the clipboard can't take it, the text is typed instead.
func (v *Viewing) paste(ctx context.Context, session, text string) error {
	v.p.mu.Lock()
	v.p.lastClip = text // the box's clipboard holds it now: not copied by the app
	v.p.mu.Unlock()
	world, err := v.isolated(ctx)
	if err == nil {
		var res struct {
			ExceptionDetails any `json:"exceptionDetails"`
		}
		err = v.cdp.Call(ctx, session, "Runtime.callFunctionOn", map[string]any{
			"functionDeclaration": "t => navigator.clipboard.writeText(t)", "arguments": []map[string]any{{"value": text}},
			"executionContextId": world, "awaitPromise": true,
		}, &res)
		if err == nil && res.ExceptionDetails != nil {
			err = agent.ErrPictureMessage
		}
	}
	if err != nil {
		return v.cdp.Call(ctx, session, "Input.insertText", map[string]any{"text": text}, nil)
	}
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		params := map[string]any{"type": typ, "key": "v", "code": "KeyV", "modifiers": modCtrl, "windowsVirtualKeyCode": 'V'}
		if typ == "rawKeyDown" {
			params["commands"] = []string{"paste"}
		}
		if err := v.cdp.Call(ctx, session, "Input.dispatchKeyEvent", params, nil); err != nil {
			return err
		}
	}
	return nil
}

// clipLater reads the box's clipboard a moment after something may have copied, one read at a time, and tells the
// panel text it hasn't been told.
func (v *Viewing) clipLater() {
	v.clipAgain.Store(true)
	if !v.clipping.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for {
			if !v.clipAgain.Swap(false) {
				v.clipping.Store(false)
				if !v.clipAgain.Load() || !v.clipping.CompareAndSwap(false, true) {
					return
				}
				continue
			}
			timer := time.NewTimer(clipAfter)
			select {
			case <-v.ctx.Done():
				timer.Stop()
				v.clipping.Store(false)
				return
			case <-timer.C:
			}
			ctx, cancel := context.WithTimeout(v.ctx, viewCall)
			text, err := v.readClip(ctx)
			cancel()
			if err != nil || text == "" {
				continue
			}
			v.p.mu.Lock()
			told := text == v.p.lastClip
			v.p.lastClip = text
			v.p.mu.Unlock()
			if !told {
				v.notify(&agent.PictureMessage{T: agent.PictureMsgCopied, Text: text})
			}
		}
	}()
}

func (v *Viewing) readClip(ctx context.Context) (string, error) {
	world, err := v.isolated(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if err := v.cdp.Call(ctx, v.p.Tab().Session, "Runtime.evaluate", map[string]any{
		"expression": "navigator.clipboard.readText()", "contextId": world, "awaitPromise": true, "returnByValue": true,
	}, &res); err != nil {
		v.world.Store(0)
		return "", err
	}
	if res.ExceptionDetails != nil {
		return "", agent.ErrPictureMessage
	}
	return res.Result.Value, nil
}

func cmpButton(b string) string {
	if b == "" {
		return "none"
	}
	return b
}

func (v *Viewing) history(ctx context.Context, back bool) error {
	var h struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID int `json:"id"`
		} `json:"entries"`
	}
	s := v.p.Tab().Session
	if err := v.cdp.Call(ctx, s, "Page.getNavigationHistory", nil, &h); err != nil {
		return err
	}
	i := h.CurrentIndex + 1
	if back {
		i = h.CurrentIndex - 1
	}
	if i < 0 || i >= len(h.Entries) {
		return nil
	}
	return v.cdp.Call(ctx, s, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil)
}

// scrolled takes frames at the motion quality until the wheel has been still for motionSettle.
func (v *Viewing) scrolled() {
	v.mu.Lock()
	if v.motion != nil {
		v.motion.Reset(motionSettle)
		v.mu.Unlock()
		return
	}
	v.quality = motionQuality
	v.motion = time.AfterFunc(motionSettle, func() {
		v.mu.Lock()
		v.motion, v.quality = nil, frameQuality
		v.mu.Unlock()
		v.recast()
	})
	v.mu.Unlock()
	go v.recast()
}

// recast restarts the screencast at the quality now asked for, by the viewing's own lifetime.
func (v *Viewing) recast() {
	if v.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(v.ctx, viewCall)
	defer cancel()
	_ = v.screencast(ctx)
}

// capture answers a capture with the tab's view as a PNG, scaled down until it fits MaxPictureCapture.
func (v *Viewing) capture(ctx context.Context, nonce uint32, view agent.PictureView) error {
	for _, scale := range []float64{1, 0.5, 0.25} {
		params := map[string]any{"format": "png"}
		if scale < 1 {
			params["clip"] = map[string]any{"x": 0, "y": 0, "width": view.Width, "height": view.Height, "scale": scale}
		}
		var shot struct {
			Data string `json:"data"`
		}
		if err := v.cdp.Call(ctx, v.p.Tab().Session, "Page.captureScreenshot", params, &shot); err != nil {
			return err
		}
		b, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil {
			return err
		}
		if len(b) > agent.MaxPictureCapture {
			continue
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return err
		}
		img := agent.PictureImage{Kind: agent.PictureKindCapture, Seq: nonce, Width: min(cfg.Width, agent.MaxPictureWidth), Height: min(cfg.Height, agent.MaxPictureHeight), Data: b}
		v.put(func(s *viewSlots) { s.capture = &agent.PictureMsg{Data: img.Encode()} })
		return nil
	}
	return nil // too large even scaled down: no answer
}

// cursorLater reads the cursor over a point, at most every cursorEvery, one at a time, in a script world of the
// host's own that the page can't see: only the point's numbers come from the panel.
func (v *Viewing) cursorLater(x, y float64) {
	now := time.Now().UnixNano()
	if now-v.cursorAt.Load() < int64(cursorEvery) || !v.cursoring.CompareAndSwap(false, true) {
		return
	}
	v.cursorAt.Store(now)
	go func() {
		defer v.cursoring.Store(false)
		ctx, cancel := context.WithTimeout(v.ctx, viewCall)
		defer cancel()
		cursor, err := v.cursor(ctx, x, y)
		if err != nil {
			return
		}
		v.mu.Lock()
		same := cursor == v.slots.lastCursor
		v.slots.lastCursor = cursor
		v.mu.Unlock()
		if !same {
			v.note(&agent.PictureMessage{T: agent.PictureMsgCursor, Cursor: cursor}, func(s *viewSlots, m *agent.PictureMsg) { s.cursor = m })
		}
	}()
}

// isolated is the host's own script world in the shown tab's main frame, which the page can't see.
func (v *Viewing) isolated(ctx context.Context) (int64, error) {
	if world := v.world.Load(); world != 0 {
		return world, nil
	}
	v.mu.Lock()
	frame := v.frame
	v.mu.Unlock()
	var made struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := v.cdp.Call(ctx, v.p.Tab().Session, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": pictureWorld}, &made); err != nil {
		return 0, err
	}
	v.world.Store(made.ExecutionContextID)
	return made.ExecutionContextID, nil
}

func (v *Viewing) cursor(ctx context.Context, x, y float64) (string, error) {
	world, err := v.isolated(ctx)
	if err != nil {
		return "", err
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	expr := fmt.Sprintf(`(() => { const e = document.elementFromPoint(%g, %g); return e ? getComputedStyle(e).cursor : "default" })()`, x, y)
	if err := v.cdp.Call(ctx, v.p.Tab().Session, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": world, "returnByValue": true}, &res); err != nil {
		v.world.Store(0)
		return "", err
	}
	if !slices.Contains(agent.PictureCursors, res.Result.Value) {
		return "default", nil
	}
	return res.Result.Value, nil
}

// keyCode is the Windows virtual key code DevTools wants for a key to act as typed (Enter submitting a form, the
// arrows moving).
func keyCode(key, code string) int {
	if c, ok := virtualKeys[key]; ok {
		return c
	}
	if len(code) == 4 && code[:3] == "Key" {
		return int(code[3])
	}
	if len(code) == 6 && code[:5] == "Digit" {
		return int(code[5])
	}
	if len(key) == 1 && key[0] >= 'a' && key[0] <= 'z' {
		return int(key[0] - 'a' + 'A')
	}
	if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
		return int(key[0])
	}
	if len(key) > 1 && key[0] == 'F' {
		if n, err := strconv.Atoi(key[1:]); err == nil && n >= 1 && n <= 24 {
			return 111 + n
		}
	}
	return 0
}

var virtualKeys = map[string]int{
	"Backspace": 8, "Tab": 9, "Enter": 13, "Shift": 16, "Control": 17, "Alt": 18, "Pause": 19, "CapsLock": 20,
	"Escape": 27, " ": 32, "PageUp": 33, "PageDown": 34, "End": 35, "Home": 36, "ArrowLeft": 37, "ArrowUp": 38,
	"ArrowRight": 39, "ArrowDown": 40, "Insert": 45, "Delete": 46, "Meta": 91, "ContextMenu": 93,
}
