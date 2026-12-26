// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_terminal_test && linux

package terminalhost

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/json"
)

// pictureHost is the sandbox with a preview browser the end-to-end tests can run anywhere: no Chrome, a tab is one
// colour per path, and its title says everything the panel sent it, so the Preview's picture test reads it from the
// canvas's name. A new tab's first frame waits a moment, which the test sees as Opening the app. Going to /copy,
// /download, /upload or /window has the app copy text, download users.csv, open a file picker or open /help in a new
// window.
type pictureHost struct {
	*sandbox.UnixUser
	mu      sync.Mutex
	tabs    map[string]*fakeTab
	uploads map[string]string // upload ID → its name
}

// The fake app's file picker and window, what it copies, and its downloads by ID: a page and a picture with scripts
// in them too, which have to be saved, never run.
var (
	fakeChooser = strings.Repeat("c", 32)
	fakeWindow  = strings.Repeat("a", 32)
	fakeFiles   = map[string][2]string{
		strings.Repeat("d", 32): {"users.csv", "id,name\n1,wolf\n"},
		strings.Repeat("e", 32): {"page.html", `<!doctype html><script>document.title = "ran"</script>`},
		strings.Repeat("f", 32): {"image.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>document.title = "ran"</script></svg>`},
	}
)

const fakeCopied = "copied from the app"

// firstFrameAfter keeps a new picture opening long enough to be seen.
const firstFrameAfter = 1500 * time.Millisecond

func newPictureHost(u *sandbox.UnixUser) *pictureHost {
	return &pictureHost{UnixUser: u, tabs: map[string]*fakeTab{}, uploads: map[string]string{}}
}

func (*pictureHost) PreviewBrowserReport() *agent.PreviewBrowserReport {
	return &agent.PreviewBrowserReport{State: agent.PreviewBrowserReady, Version: "e2e"}
}
func (*pictureHost) CheckPreviewBrowsers(context.Context)                     {}
func (*pictureHost) StartPictures(context.Context, string, func(_, _ string)) {}
func (*pictureHost) StopPictures()                                            {}

func (h *pictureHost) OpenPicture(_ context.Context, o runner.PictureOpen) (runner.PictureViewing, error) {
	h.mu.Lock()
	tab := h.tabs[o.Pic]
	fresh := tab == nil
	if fresh {
		tab = &fakeTab{port: o.App.Port, history: []string{o.Path}, done: make(chan struct{})}
		h.tabs[o.Pic] = tab
	}
	h.mu.Unlock()
	if tab.port != o.App.Port {
		return nil, runner.ErrNotTheApp
	}
	tab.mu.Lock()
	tab.view = o.View.Fit()
	tab.mu.Unlock()
	v := &fakeViewing{host: h, tab: tab, out: make(chan agent.PictureMsg, 64), closed: make(chan struct{})}
	go func() {
		if fresh {
			select {
			case <-time.After(firstFrameAfter):
			case <-v.closed:
				return
			}
		}
		v.shown.Store(true)
		v.show()
	}()
	return v, nil
}

func (h *pictureHost) PictureDownload(pic string, _ int64, file string) (io.ReadCloser, string, int64, error) {
	h.mu.Lock()
	open := h.tabs[pic] != nil
	h.mu.Unlock()
	f, ok := fakeFiles[file]
	if !open || !ok {
		return nil, "", 0, runner.ErrPictureNoFile
	}
	return io.NopCloser(strings.NewReader(f[1])), f[0], int64(len(f[1])), nil
}

func (h *pictureHost) PictureUpload(pic string, _ int64, chooser, name string, size int64, r io.Reader) (string, error) {
	h.mu.Lock()
	open := h.tabs[pic] != nil
	h.mu.Unlock()
	if !open || chooser != fakeChooser {
		return "", runner.ErrPictureNoChooser
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(r, size)); err != nil || n != size {
		return "", io.ErrUnexpectedEOF
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	h.mu.Lock()
	h.uploads[id] = name
	h.mu.Unlock()
	return id, nil
}

func (h *pictureHost) ClosePicture(pic, code string) {
	h.mu.Lock()
	tab := h.tabs[pic]
	delete(h.tabs, pic)
	h.mu.Unlock()
	if tab != nil {
		tab.closeOnce.Do(func() {
			tab.why = code
			close(tab.done)
		})
	}
}

type fakeTab struct {
	port      int
	mu        sync.Mutex
	view      agent.PictureView
	history   []string
	at        int
	seq       uint32
	typed     string
	escapes   int
	tabs      int
	reloads   int
	clicked   string
	touched   bool
	pasted    string
	chose     string
	done      chan struct{}
	closeOnce sync.Once
	why       string
}

func (t *fakeTab) path() string { return t.history[t.at] }

// title says what reached the tab, for the test to read from the canvas's name.
func (t *fakeTab) title() string {
	parts := []string{map[string]string{"/": "Home", "/settings": "Settings"}[t.path()]}
	if parts[0] == "" {
		parts[0] = "Page"
	}
	add := func(ok bool, format string, args ...any) {
		if ok {
			parts = append(parts, fmt.Sprintf(format, args...))
		}
	}
	add(t.typed != "", "typed %s", t.typed)
	add(t.escapes > 0, "esc %d", t.escapes)
	add(t.tabs > 0, "tab %d", t.tabs)
	add(t.clicked != "", "clicked %s", t.clicked)
	add(t.touched, "touch")
	add(t.pasted != "", "pasted %s", t.pasted)
	add(t.chose != "", "chose %s", t.chose)
	add(t.reloads > 0, "reloads %d", t.reloads)
	add(t.view.Phone, "phone")
	return strings.Join(parts, " · ")
}

// pageColour is the tab's whole picture: one colour per path, /settings and / fixed for the test.
func pageColour(path string) color.RGBA {
	switch path {
	case "/settings":
		return color.RGBA{R: 40, G: 120, B: 200, A: 255}
	case "/":
		return color.RGBA{R: 200, G: 80, B: 40, A: 255}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(path))
	n := h.Sum32()
	return color.RGBA{R: uint8(n), G: uint8(n >> 8), B: uint8(n >> 16), A: 255}
}

func (t *fakeTab) image() *image.RGBA {
	w, h := int(float64(t.view.Width)*t.view.Ratio), int(float64(t.view.Height)*t.view.Ratio)
	img := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: pageColour(t.path())}, image.Point{}, draw.Src)
	return img
}

type fakeViewing struct {
	host      *pictureHost
	tab       *fakeTab
	out       chan agent.PictureMsg
	closed    chan struct{}
	closeOnce sync.Once
	shown     atomic.Bool // its first frame went, after which every change sends one
}

// show sends a new frame of the tab and where it is.
func (v *fakeViewing) show() {
	t := v.tab
	t.mu.Lock()
	t.seq++
	img := t.image()
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 90})
	frame := agent.PictureImage{Kind: agent.PictureKindFrame, Seq: t.seq, Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Data: b.Bytes()}
	at, _ := json.Marshal(agent.PictureMessage{T: agent.PictureMsgAt, Path: t.path(), Title: t.title(), Back: t.at > 0, Forward: t.at < len(t.history)-1})
	t.mu.Unlock()
	v.put(agent.PictureMsg{Data: frame.Encode()})
	v.put(agent.PictureMsg{Text: true, Data: at})
}

func (v *fakeViewing) put(m agent.PictureMsg) {
	select {
	case v.out <- m:
	case <-v.closed:
	}
}

func (v *fakeViewing) ReadMsg(ctx context.Context) (agent.PictureMsg, error) {
	select {
	case m := <-v.out:
		return m, nil
	case <-v.tab.done:
		return agent.PictureMsg{}, &agent.PictureEndError{Reason: v.tab.why}
	case <-v.closed:
		return agent.PictureMsg{}, agent.ErrPictureLeft
	case <-ctx.Done():
		return agent.PictureMsg{}, ctx.Err()
	}
}

func (v *fakeViewing) WriteMsg(_ context.Context, msg agent.PictureMsg) error {
	if !msg.Text {
		return agent.ErrPictureMessage
	}
	m, err := agent.ParsePictureMessage(msg.Data, true)
	if err != nil {
		return err
	}
	t := v.tab
	t.mu.Lock()
	changed := true
	switch {
	case m.T == agent.PictureMsgAck:
		changed = false
	case m.T == agent.PictureMsgView:
		t.view = m.View().Fit()
	case m.T == agent.PictureMsgPointer && m.A == "down":
		t.clicked = fmt.Sprintf("%.0f,%.0f", m.X, m.Y)
		t.touched = false
	case m.T == agent.PictureMsgTouch && m.A == "start" && len(m.Points) > 0:
		t.clicked = fmt.Sprintf("%.0f,%.0f", m.Points[0].X, m.Points[0].Y)
		t.touched = true
	case m.T == agent.PictureMsgKey && m.A == "down":
		switch {
		case m.Key == "Escape":
			t.escapes++
		case m.Key == "Tab":
			t.tabs++
		case m.Key == "Backspace" && t.typed != "":
			_, n := utf8.DecodeLastRuneInString(t.typed)
			t.typed = t.typed[:len(t.typed)-n]
		case m.Text != "":
			t.typed += m.Text
		default:
			changed = false
		}
	case m.T == agent.PictureMsgText:
		t.typed += m.Text
	case m.T == agent.PictureMsgGo, m.T == agent.PictureMsgShowWindow && m.ID == fakeWindow:
		path := m.Path
		if m.T == agent.PictureMsgShowWindow {
			path = "/help"
		}
		t.history = append(t.history[:t.at+1], path)
		t.at++
		t.typed, t.clicked, t.escapes, t.tabs, t.reloads, t.touched, t.pasted, t.chose = "", "", 0, 0, 0, false, "", "" // a new page
		if note := fakeNote(path); note != nil {
			defer func() { v.note(note) }()
		}
	case m.T == agent.PictureMsgPaste:
		t.pasted = m.Text
	case m.T == agent.PictureMsgChooser && m.ID == fakeChooser:
		v.host.mu.Lock()
		names := make([]string, 0, len(m.Files))
		for _, f := range m.Files {
			names = append(names, v.host.uploads[f])
		}
		v.host.mu.Unlock()
		t.chose = cmp.Or(strings.Join(names, ","), "none")
	case m.T == agent.PictureMsgReload:
		t.reloads++
	case m.T == agent.PictureMsgBack && t.at > 0:
		t.at--
	case m.T == agent.PictureMsgForward && t.at < len(t.history)-1:
		t.at++
	case m.T == agent.PictureMsgCapture:
		var b bytes.Buffer
		img := t.image()
		_ = png.Encode(&b, img)
		capture := agent.PictureImage{Kind: agent.PictureKindCapture, Seq: m.Nonce, Width: img.Bounds().Dx(), Height: img.Bounds().Dy(), Data: b.Bytes()}
		t.mu.Unlock()
		v.put(agent.PictureMsg{Data: capture.Encode()})
		return nil
	default:
		changed = false
	}
	t.mu.Unlock()
	if changed && v.shown.Load() {
		v.show()
	}
	return nil
}

// fakeNote is what the fake app does on its trigger pages: /download/NAME downloads that file.
func fakeNote(path string) *agent.PictureMessage {
	switch path {
	case "/copy":
		return &agent.PictureMessage{T: agent.PictureMsgCopied, Text: fakeCopied}
	case "/upload":
		return &agent.PictureMessage{T: agent.PictureMsgChooser, ID: fakeChooser, Accept: ".txt"}
	case "/window":
		return &agent.PictureMessage{T: agent.PictureMsgWindow, ID: fakeWindow, Path: "/help"}
	}
	for id, f := range fakeFiles {
		if path == "/download/"+f[0] {
			return &agent.PictureMessage{T: agent.PictureMsgDownload, ID: id, Name: f[0], Size: int64(len(f[1]))}
		}
	}
	return nil
}

func (v *fakeViewing) note(m *agent.PictureMessage) {
	b, _ := json.Marshal(m)
	v.put(agent.PictureMsg{Text: true, Data: b})
}

func (v *fakeViewing) Close() { v.closeOnce.Do(func() { close(v.closed) }) }
