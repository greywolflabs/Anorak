// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPictureMessages(t *testing.T) {
	id1, id2 := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for _, ok := range []string{
		`{"t":"ack","seq":3}`, `{"t":"view","width":1280,"height":800,"ratio":2}`,
		`{"t":"pointer","a":"down","x":10.5,"y":20,"button":"left","buttons":1,"clicks":1}`,
		`{"t":"pointer","a":"wheel","x":1,"y":1,"dy":-120}`, `{"t":"key","a":"down","key":"é","code":"KeyE","text":"é"}`,
		`{"t":"text","text":"hello"}`, `{"t":"touch","a":"start","points":[{"x":1,"y":2,"id":0}]}`,
		`{"t":"go","path":"/next?a=1"}`, `{"t":"reload"}`, `{"t":"capture","nonce":7}`,
		`{"t":"paste","text":"` + strings.Repeat("p", 100*1024) + `"}`, `{"t":"chooser","id":"ID1","files":["ID1","ID2"]}`,
		`{"t":"chooser","id":"ID1"}`, `{"t":"show_window","id":"ID2"}`,
	} {
		ok = strings.NewReplacer("ID1", id1, "ID2", id2).Replace(ok)
		_, err := ParsePictureMessage([]byte(ok), true)
		require.NoError(t, err, ok)
	}
	for _, bad := range []string{
		`{"t":"at","path":"/"}`, `{"t":"view","width":3000,"height":800,"ratio":1}`, `{"t":"view","width":10,"height":10}`,
		`{"t":"pointer","a":"down","x":-1,"y":0}`, `{"t":"pointer","a":"tap","x":1,"y":1}`,
		`{"t":"pointer","a":"down","x":1,"y":1,"button":"thumb"}`, `{"t":"key","a":"down","code":"Key\u0001"}`,
		`{"t":"text","text":""}`, `{"t":"text","text":"` + strings.Repeat("a", MaxPictureTyped+1) + `"}`,
		`{"t":"touch","a":"start","points":[{"x":1,"y":1,"id":0},{"x":1,"y":1,"id":1},{"x":1,"y":1,"id":2},{"x":1,"y":1,"id":3},{"x":1,"y":1,"id":4},{"x":1,"y":1,"id":5}]}`,
		`{"t":"go","path":"//evil.example/"}`, `{"t":"go","path":"/__anorak/x"}`, `{"t":"go","path":"/a\nb"}`, `{"t":"go"}`,
		`{"t":"nope"}`, `not json`, `{"t":"ack","x":"` + strings.Repeat("a", MaxPictureText) + `"}`,
		`{"t":"paste","text":"` + strings.Repeat("p", MaxPictureClip) + `"}`, `{"t":"paste"}`, `{"t":"copied","text":"x"}`,
		`{"t":"chooser","id":"` + id1 + `","files":["` + id2 + `","` + id2 + `"]}`, `{"t":"chooser","id":"short"}`,
		`{"t":"chooser","id":"` + id1 + `","files":["` + strings.ToUpper(id2) + `"]}`, `{"t":"show_window"}`,
		`{"t":"chooser","id":"` + id1 + `","files":[` + strings.Repeat(`"`+id2+`",`, MaxPictureUploads) + `"` + id1 + `"]}`,
	} {
		_, err := ParsePictureMessage([]byte(bad), true)
		assert.ErrorIs(t, err, ErrPictureMessage, bad)
	}
	for _, ok := range []string{
		`{"t":"at","path":"/next","title":"Next","back":true}`, `{"t":"at","url":"https://example.com/"}`,
		`{"t":"cursor","cursor":"pointer"}`, `{"t":"loading","on":true}`, `{"t":"copied","text":"hello"}`,
		`{"t":"download","id":"` + id1 + `","name":"users.csv","size":12000}`, `{"t":"download","id":"` + id1 + `","name":"é.txt"}`,
		`{"t":"chooser","id":"` + id1 + `","multiple":true,"accept":".csv,text/plain"}`,
		`{"t":"window","id":"` + id1 + `","path":"/help"}`, `{"t":"window","id":"` + id1 + `","url":"https://example.com/x"}`,
	} {
		_, err := ParsePictureMessage([]byte(ok), false)
		require.NoError(t, err, ok)
	}
	for _, bad := range []string{
		`{"t":"at","path":"/","url":"https://example.com/"}`, `{"t":"at"}`, `{"t":"cursor","cursor":"url(x)"}`,
		`{"t":"at","path":"/","title":"` + strings.Repeat("a", 1025) + `"}`, `{"t":"pointer","a":"down","x":1,"y":1}`,
		`{"t":"download","id":"` + id1 + `","name":"../x"}`, `{"t":"download","id":"` + id1 + `","name":"a\u0000b"}`,
		`{"t":"download","id":"` + id1 + `","name":"x","size":` + strconv.Itoa(MaxPictureFile+1) + `}`, `{"t":"download","id":"` + id1 + `"}`,
		`{"t":"chooser","id":"` + id1 + `","accept":"a\nb"}`, `{"t":"window","id":"` + id1 + `"}`,
		`{"t":"window","id":"` + id1 + `","path":"//evil"}`, `{"t":"paste","text":"x"}`, `{"t":"show_window","id":"` + id1 + `"}`,
	} {
		_, err := ParsePictureMessage([]byte(bad), false)
		assert.ErrorIs(t, err, ErrPictureMessage, bad)
	}
	m, err := ParsePictureMessage([]byte(`{"t":"at","path":"/","extra":"<script>"}`), false)
	require.NoError(t, err)
	b, err := recheck([]byte(`{"t":"at","path":"/","extra":"<script>"}`), false)
	require.NoError(t, err)
	assert.JSONEq(t, `{"t":"at","path":"/"}`, string(b), "only known fields go on")
	assert.Equal(t, "/", m.Path)
}

func TestClipMessage(t *testing.T) {
	small := ClipMessage(PictureMsgCopied, "hi")
	assert.JSONEq(t, `{"t":"copied","text":"hi"}`, string(small))
	for _, text := range []string{strings.Repeat("é", MaxPictureClip), strings.Repeat("\u0001", MaxPictureClip/2)} {
		b := ClipMessage(PictureMsgPaste, text)
		assert.LessOrEqual(t, len(b), MaxPictureClip)
		m, err := ParsePictureMessage(b, true)
		require.NoError(t, err)
		assert.Greater(t, len(m.Text), MaxPictureClip/10, "most of it stays")
	}
}

func TestFileNames(t *testing.T) {
	for name, want := range map[string]string{
		"users.csv": "users.csv", "../x": ".._x", "a\x00b": "a_b", "": "file", "..": "file", "a\\b": "a_b",
		strings.Repeat("é", 200): strings.Repeat("é", 127),
	} {
		got := CleanFileName(name)
		assert.Equal(t, want, got, name)
		assert.True(t, ValidFileName(got), got)
	}
	assert.False(t, ValidFileName("a/b"))
}

func TestCheckPictureFile(t *testing.T) {
	m := TerminalControlMessage{Type: PictureUploadRequest, Req: strings.Repeat("ab", 32), Person: 2, Pic: strings.Repeat("cd", 32), File: strings.Repeat("e", 32), Name: "a.txt", Size: 3}
	require.NoError(t, m.CheckPictureFile())
	down := TerminalControlMessage{Type: PictureDownloadRequest, Req: m.Req, Person: 2, Pic: m.Pic, File: m.File}
	require.NoError(t, down.CheckPictureFile())
	for name, change := range map[string]func(*TerminalControlMessage){
		"a folder":         func(m *TerminalControlMessage) { m.Name = "a/b" },
		"too big":          func(m *TerminalControlMessage) { m.Size = MaxPictureFile + 1 },
		"no person":        func(m *TerminalControlMessage) { m.Person = 0 },
		"a bad file":       func(m *TerminalControlMessage) { m.File = "x" },
		"a port":           func(m *TerminalControlMessage) { m.Port = 80 },
		"a download named": func(m *TerminalControlMessage) { m.Type = PictureDownloadRequest },
		"an app_open":      func(m *TerminalControlMessage) { m.Type = AppOpenRequest },
	} {
		bad := m
		change(&bad)
		assert.ErrorIs(t, bad.CheckPictureFile(), ErrTerminalControl, name)
	}
}

func TestPictureImage(t *testing.T) {
	jpeg := append([]byte{0xff, 0xd8, 0xff}, "data"...)
	img := PictureImage{Kind: PictureKindFrame, Seq: 1<<31 + 5, Width: 2560, Height: 1600, Data: jpeg}
	got, err := DecodePictureImage(img.Encode())
	require.NoError(t, err)
	assert.Equal(t, img, *got)
	png := append([]byte("\x89PNG\r\n\x1a\n"), "data"...)
	_, err = DecodePictureImage((&PictureImage{Kind: PictureKindCapture, Seq: 9, Width: 10, Height: 10, Data: png}).Encode())
	require.NoError(t, err)
	for name, bad := range map[string]PictureImage{
		"a frame that isn't a JPEG": {Kind: PictureKindFrame, Width: 1, Height: 1, Data: png},
		"a capture that isn't PNG":  {Kind: PictureKindCapture, Width: 1, Height: 1, Data: jpeg},
		"another kind":              {Kind: 3, Width: 1, Height: 1, Data: jpeg},
		"too wide":                  {Kind: PictureKindFrame, Width: 2561, Height: 1, Data: jpeg},
		"no size":                   {Kind: PictureKindFrame, Data: jpeg},
		"too big":                   {Kind: PictureKindCapture, Width: 1, Height: 1, Data: append(png, make([]byte, MaxPictureCapture)...)},
	} {
		_, err := DecodePictureImage(bad.Encode())
		assert.ErrorIs(t, err, ErrPictureMessage, name)
	}
	_, err = DecodePictureImage([]byte{1, 2})
	assert.ErrorIs(t, err, ErrPictureMessage, "short")
}

func TestCheckPictureOpen(t *testing.T) {
	m := TerminalControlMessage{
		Type: PictureOpenRequest, Conn: strings.Repeat("ab", 32), Person: 2, Repo: 7, Kind: WorkspaceBuild, Task: 3,
		Run: uuid.Must(uuid.NewV7()).String(), Port: 5173, Pic: strings.Repeat("cd", 32), Path: "/",
		View: &PictureView{Width: 1280, Height: 800, Ratio: 1},
	}
	require.NoError(t, m.CheckPictureOpen())
	for name, change := range map[string]func(*TerminalControlMessage){
		"no pic":         func(m *TerminalControlMessage) { m.Pic = "" },
		"another site":   func(m *TerminalControlMessage) { m.Path = "//x" },
		"no view":        func(m *TerminalControlMessage) { m.View = nil },
		"too big a view": func(m *TerminalControlMessage) { m.View = &PictureView{Width: 9999, Height: 1, Ratio: 1} },
		"no port":        func(m *TerminalControlMessage) { m.Port = 0 },
		"an app_open":    func(m *TerminalControlMessage) { m.Type = AppOpenRequest },
	} {
		bad := m
		change(&bad)
		assert.ErrorIs(t, bad.CheckPictureOpen(), ErrTerminalControl, name)
	}
	app := m
	app.Type = AppOpenRequest
	assert.ErrorIs(t, app.CheckAppOpen(), ErrTerminalControl, "an app_open carries no picture")
	require.NoError(t, (&TerminalControlMessage{Type: PictureCloseRequest, Pic: m.Pic}).CheckPictureClose())
	assert.ErrorIs(t, (&TerminalControlMessage{Type: PictureCloseRequest, Pic: m.Pic, Conn: m.Conn}).CheckPictureClose(), ErrTerminalControl)
}

// pipeEnd is a picture's end in memory: what the test sends it to read, what it was written.
type pipeEnd struct {
	in      chan PictureMsg
	out     chan PictureMsg
	blocked chan struct{} // closed: writes block until their context ends
}

func newPipeEnd() *pipeEnd {
	return &pipeEnd{in: make(chan PictureMsg, 256), out: make(chan PictureMsg, 256), blocked: make(chan struct{})}
}

func (p *pipeEnd) ReadMsg(ctx context.Context) (PictureMsg, error) {
	select {
	case m, ok := <-p.in:
		if !ok {
			return PictureMsg{}, ErrPictureLeft
		}
		return m, nil
	case <-ctx.Done():
		return PictureMsg{}, ctx.Err()
	}
}

func (p *pipeEnd) WriteMsg(ctx context.Context, m PictureMsg) error {
	select {
	case <-p.blocked:
		<-ctx.Done()
		return ctx.Err()
	default:
	}
	select {
	case p.out <- m:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func frame(seq uint32) PictureMsg {
	return PictureMsg{Data: (&PictureImage{Kind: PictureKindFrame, Seq: seq, Width: 4, Height: 4, Data: []byte{0xff, 0xd8, 0xff, 0xe0}}).Encode()}
}

func text(s string) PictureMsg { return PictureMsg{Text: true, Data: []byte(s)} }

func receive(t *testing.T, ch chan PictureMsg) PictureMsg {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came")
		return PictureMsg{}
	}
}

func quiet(t *testing.T, ch chan PictureMsg) {
	t.Helper()
	select {
	case m := <-ch:
		t.Fatalf("unexpected %v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func seqOf(t *testing.T, m PictureMsg) uint32 {
	t.Helper()
	img, err := DecodePictureImage(m.Data)
	require.NoError(t, err)
	return img.Seq
}

func TestPumpPicture(t *testing.T) {
	tab, panel := newPipeEnd(), newPipeEnd()
	done := make(chan error, 1)
	go func() { done <- PumpPicture(t.Context(), tab, panel) }()

	tab.in <- frame(1)
	assert.Equal(t, uint32(1), seqOf(t, receive(t, panel.out)))
	tab.in <- frame(2)
	tab.in <- frame(3) // replaces 2 while 1 is in flight
	tab.in <- text(`{"t":"at","path":"/next","bogus":1}`)
	assert.JSONEq(t, `{"t":"at","path":"/next"}`, string(receive(t, panel.out).Data), "notes pass beside frames")
	quiet(t, panel.out)
	panel.in <- text(`{"t":"ack","seq":2}`) // not the one in flight
	assert.JSONEq(t, `{"t":"ack","seq":2}`, string(receive(t, tab.out).Data))
	quiet(t, panel.out)
	panel.in <- text(`{"t":"ack","seq":1}`)
	receive(t, tab.out)
	assert.Equal(t, uint32(3), seqOf(t, receive(t, panel.out)), "the newest waiting frame, never the replaced one")
	panel.in <- text(`{"t":"pointer","a":"down","x":1,"y":1,"button":"left","buttons":1,"clicks":1}`)
	assert.Contains(t, string(receive(t, tab.out).Data), `"pointer"`)

	panel.in <- PictureMsg{Data: []byte{1, 2, 3}}
	require.ErrorIs(t, <-done, ErrPictureMessage, "a panel sends no binary")
}

func TestPumpPictureRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		tab, panel PictureMsg
	}{
		"a malformed panel message": {panel: text(`{"t":"go","path":"//evil"}`)},
		"a note toward the panel":   {panel: text(`{"t":"at","path":"/"}`)},
		"input from the tab":        {tab: text(`{"t":"pointer","a":"down","x":1,"y":1}`)},
		"a broken frame":            {tab: PictureMsg{Data: []byte{1, 0, 0, 0, 1, 0, 1, 0, 1, 0}}},
	} {
		tab, panel := newPipeEnd(), newPipeEnd()
		if c.tab.Data != nil {
			tab.in <- c.tab
		}
		if c.panel.Data != nil {
			panel.in <- c.panel
		}
		assert.ErrorIs(t, PumpPicture(t.Context(), tab, panel), ErrPictureMessage, name)
	}
}

func TestPumpPictureSlowPanel(t *testing.T) {
	old := TerminalWriteTimeout
	TerminalWriteTimeout = 200 * time.Millisecond
	t.Cleanup(func() { TerminalWriteTimeout = old })
	tab, panel := newPipeEnd(), newPipeEnd()
	close(panel.blocked)
	done := make(chan error, 1)
	go func() { done <- PumpPicture(t.Context(), tab, panel) }()
	for i := range 100 { // a stalled panel holds one frame and one waiting, nothing more
		tab.in <- frame(uint32(i + 1))
	}
	select {
	case err := <-done:
		assert.ErrorIs(t, err, ErrTerminalOverflow, "a panel that takes no more is cut")
	case <-time.After(5 * time.Second):
		t.Fatal("the stalled panel wasn't cut")
	}

	tab, panel = newPipeEnd(), newPipeEnd()
	go func() { done <- PumpPicture(t.Context(), tab, panel) }()
	tab.in <- frame(1)
	receive(t, panel.out)
	for range 100 { // unacknowledged frames only ever replace the waiting one
		tab.in <- frame(2)
	}
	quiet(t, panel.out)
	close(tab.in)
	assert.ErrorIs(t, <-done, ErrPictureLeft)
}
