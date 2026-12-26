// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// A picture (docs/anorak/agents.md, "The picture's stream") is asked for on the host's control socket as a preview's
// connection is: the server sends PictureOpenRequest with a fresh viewing ID in Conn, the host dials
// PictureStreamPath+Conn once its tab is open, or answers AppOpenFailed. The stream's binary messages are pictures
// toward the panel, its text messages PictureMessage both ways; the same on both hops.

const (
	// PictureOpenRequest asks the host for a viewing of a picture of a task's app: Pic, opened at Path in View when it
	// isn't open yet.
	PictureOpenRequest = "picture_open"
	// PictureCloseRequest asks the host to close a picture's tab.
	PictureCloseRequest = "picture_close"
	// PreviewNoBrowser is a host that can't show the picture: its preview browser isn't ready.
	PreviewNoBrowser = "no_browser"
	// PictureStreamPath + the viewing is the host's stream of one viewing, under RunnerAPIPrefix.
	PictureStreamPath = "/previews/picture/"
	// PictureDownloadRequest asks the host for a file a picture's app downloaded, File, which it answers on the read's
	// stream (PreviewOutputPath + Req) as an app's output is read.
	PictureDownloadRequest = "picture_download"
	// PictureUploadRequest gives a picture's open chooser File a file, Name of Size bytes, which the server writes on
	// the read's stream; the host answers the upload's ID on it once it has every byte.
	PictureUploadRequest = "picture_upload"
)

// How a file crosses a picture's read stream: a download starts with its size as 8 bytes and its name's length as 2,
// big-endian, and its name; an upload is answered with its ID, or why not. Either way it takes at most PictureFileWithin, and a pause of PictureFileIdle ends
// it.
const (
	PictureUploadNoChooser = "no_chooser" // the app's file picker closed
	PictureUploadFull      = "full"       // the picture holds as many uploads as it takes
	PictureFileWithin      = 10 * time.Minute
	PictureFileIdle        = 30 * time.Second
)

// Why a picture's stream or the panel's socket closed, the reason of its close.
const (
	PictureClosed      = "closed"          // the server's word
	PictureUnwatched   = "unwatched"       // nobody looked for a minute
	PictureEnded       = "ended"           // its app run ended
	PictureNoApp       = "no_app"          // its port left the run, or the app isn't running on it
	PictureCrashed     = "browser_crashed" // its preview browser stopped by itself
	PictureHostStopped = "host_stopped"
	PictureSlow        = "slow" // a side fell behind
)

const (
	// MaxPictureMessage bounds a stream message: a capture of at most MaxPictureCapture with its header.
	MaxPictureMessage = MaxPictureCapture + pictureHeader
	// MaxPictureCapture bounds a capture's PNG.
	MaxPictureCapture = 5 * 1000 * 1000
	// MaxPictureQueue bounds what waits each way on each hop; a side past it is cut.
	MaxPictureQueue = 8 * 1024 * 1024
	// MaxPictureText bounds a text message, and MaxPictureTyped the text one carries.
	MaxPictureText  = 16 * 1024
	MaxPictureTyped = 4 * 1024
	// maxPictureTouches bounds a touch's points.
	maxPictureTouches = 5
)

// The kinds of a binary stream message.
const (
	PictureKindFrame   byte = 1 // a JPEG frame of the screencast
	PictureKindCapture byte = 2 // a PNG capture, answering a capture
)

const pictureHeader = 9 // kind, sequence (or the capture's nonce), width, height

// PictureImage is a binary stream message: a frame or a capture, its size in device pixels.
type PictureImage struct {
	Kind          byte
	Seq           uint32
	Width, Height int
	Data          []byte
}

var (
	jpegMagic = []byte{0xff, 0xd8, 0xff}
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
)

// ErrPictureMessage is a stream message the protocol has no place for.
var ErrPictureMessage = errors.New("not a picture stream message")

// Encode is the image as its stream message.
func (p *PictureImage) Encode() []byte {
	b := make([]byte, pictureHeader, pictureHeader+len(p.Data))
	b[0] = p.Kind
	binary.BigEndian.PutUint32(b[1:], p.Seq)
	binary.BigEndian.PutUint16(b[5:], uint16(min(max(p.Width, 0), math.MaxUint16)))  //nolint:gosec // clamped
	binary.BigEndian.PutUint16(b[7:], uint16(min(max(p.Height, 0), math.MaxUint16))) //nolint:gosec // clamped
	return append(b, p.Data...)
}

// DecodePictureImage reads a binary stream message, checking its kind, size and image.
func DecodePictureImage(b []byte) (*PictureImage, error) {
	if len(b) <= pictureHeader || len(b) > MaxPictureMessage {
		return nil, ErrPictureMessage
	}
	p := &PictureImage{Kind: b[0], Seq: binary.BigEndian.Uint32(b[1:]), Width: int(binary.BigEndian.Uint16(b[5:])), Height: int(binary.BigEndian.Uint16(b[7:])), Data: b[pictureHeader:]}
	ok := p.Width >= 1 && p.Height >= 1 && p.Width <= MaxPictureWidth && p.Height <= MaxPictureHeight
	switch p.Kind {
	case PictureKindFrame:
		ok = ok && bytes.HasPrefix(p.Data, jpegMagic)
	case PictureKindCapture:
		ok = ok && bytes.HasPrefix(p.Data, pngMagic) && len(p.Data) <= MaxPictureCapture
	default:
		ok = false
	}
	if !ok {
		return nil, ErrPictureMessage
	}
	return p, nil
}

// The text messages' types, toward the host and toward the panel.
const (
	PictureMsgAck     = "ack"
	PictureMsgView    = "view"
	PictureMsgPointer = "pointer"
	PictureMsgKey     = "key"
	PictureMsgText    = "text"
	PictureMsgTouch   = "touch"
	PictureMsgGo      = "go"
	PictureMsgReload  = "reload"
	PictureMsgBack    = "back"
	PictureMsgForward = "forward"
	PictureMsgCapture = "capture"

	PictureMsgPaste      = "paste"
	PictureMsgChooser    = "chooser" // both ways: the app's picker opened, and the files chosen for it
	PictureMsgShowWindow = "show_window"

	PictureMsgAt       = "at"
	PictureMsgCursor   = "cursor"
	PictureMsgLoading  = "loading"
	PictureMsgCopied   = "copied"
	PictureMsgDownload = "download"
	PictureMsgWindow   = "window"
)

// PictureMessage is a text stream message, its fields by T.
type PictureMessage struct {
	T string `json:"t"`
	// ack: the frame's sequence; capture: the nonce its answer carries as its sequence
	Seq   uint32 `json:"seq,omitzero"`
	Nonce uint32 `json:"nonce,omitzero"`
	// view
	Width  int     `json:"width,omitzero"`
	Height int     `json:"height,omitzero"`
	Ratio  float64 `json:"ratio,omitzero"`
	Phone  bool    `json:"phone,omitzero"`
	// pointer, key, touch: the action; pointer's position in the picture's CSS pixels
	A       string  `json:"a,omitzero"`
	X       float64 `json:"x,omitzero"`
	Y       float64 `json:"y,omitzero"`
	Button  string  `json:"button,omitzero"`
	Buttons int     `json:"buttons,omitzero"`
	Clicks  int     `json:"clicks,omitzero"`
	DX      float64 `json:"dx,omitzero"`
	DY      float64 `json:"dy,omitzero"`
	Mods    int     `json:"mods,omitzero"` // DevTools' bits: Alt 1, Ctrl 2, Meta 4, Shift 8
	// key, text
	Key    string `json:"key,omitzero"`
	Code   string `json:"code,omitzero"`
	Text   string `json:"text,omitzero"`
	Repeat bool   `json:"repeat,omitzero"`
	// touch
	Points []PicturePoint `json:"points,omitzero"`
	// go, at: the app's path; at: the address when it isn't the app's, the title, the history
	Path    string `json:"path,omitzero"`
	URL     string `json:"url,omitzero"`
	Title   string `json:"title,omitzero"`
	Back    bool   `json:"back,omitzero"`
	Forward bool   `json:"forward,omitzero"`
	// cursor
	Cursor string `json:"cursor,omitzero"`
	// loading
	On bool `json:"on,omitzero"`
	// download, chooser, window, show_window: what it is about, 32 hex; download: the file's name and size; chooser
	// toward the panel: whether it takes several and its accept list, toward the host: the uploads chosen, none to cancel
	ID       string   `json:"id,omitzero"`
	Name     string   `json:"name,omitzero"`
	Size     int64    `json:"size,omitzero"`
	Multiple bool     `json:"multiple,omitzero"`
	Accept   string   `json:"accept,omitzero"`
	Files    []string `json:"files,omitzero"`
}

// PicturePoint is one touch point.
type PicturePoint struct {
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	ID int     `json:"id"`
}

// PictureCursors are the cursors a picture names, CSS's.
var PictureCursors = []string{
	"default", "pointer", "text", "vertical-text", "move", "grab", "grabbing", "not-allowed", "wait", "progress", "help",
	"crosshair", "cell", "copy", "alias", "context-menu", "no-drop", "all-scroll", "col-resize", "row-resize", "zoom-in",
	"zoom-out", "e-resize", "n-resize", "ne-resize", "nw-resize", "s-resize", "se-resize", "sw-resize", "w-resize",
	"ew-resize", "ns-resize", "nesw-resize", "nwse-resize", "none",
}

var (
	pictureButtons = []string{"", "none", "left", "middle", "right", "back", "forward"}
	keyNameRe      = regexp.MustCompile(`^[\x20-\x7e]{0,64}$`)
	printableRe    = regexp.MustCompile(`^[\x20-\x7e]*$`)
)

const (
	maxPictureTitle = 1024
	maxPictureURL   = 2 * 1024
	maxPictureDelta = 100000
)

func finite(fs ...float64) bool {
	return !slices.ContainsFunc(fs, func(f float64) bool { return math.IsNaN(f) || math.IsInf(f, 0) })
}

// ParsePictureMessage reads a text stream message, as the side it goes to checks it: at most MaxPictureText, or
// MaxPictureClip for a copied or pasted text.
func ParsePictureMessage(b []byte, toHost bool) (*PictureMessage, error) {
	var m PictureMessage
	if len(b) > MaxPictureClip || json.Unmarshal(b, &m) != nil || len(b) > MaxPictureText && m.T != PictureMsgCopied && m.T != PictureMsgPaste {
		return nil, ErrPictureMessage
	}
	check := m.CheckToPanel
	if toHost {
		check = m.CheckToHost
	}
	if err := check(); err != nil {
		return nil, err
	}
	return &m, nil
}

func pictureErr(t string) error { return fmt.Errorf("%w: a %q", ErrPictureMessage, t) }

// CheckToHost checks a message toward the host: its shape and sizes. The host also checks positions against its view.
func (m *PictureMessage) CheckToHost() error {
	inPicture := func(x, y float64) bool {
		return finite(x, y) && x >= 0 && y >= 0 && x <= MaxPictureWidth && y <= MaxPictureHeight
	}
	ok := false
	switch m.T {
	case PictureMsgAck, PictureMsgReload, PictureMsgBack, PictureMsgForward, PictureMsgCapture:
		ok = true
	case PictureMsgView:
		ok = m.View().Valid()
	case PictureMsgPointer:
		ok = slices.Contains([]string{"down", "up", "move", "wheel"}, m.A) && inPicture(m.X, m.Y) && finite(m.DX, m.DY) &&
			math.Abs(m.DX) <= maxPictureDelta && math.Abs(m.DY) <= maxPictureDelta && slices.Contains(pictureButtons, m.Button) &&
			m.Buttons >= 0 && m.Buttons < 32 && m.Clicks >= 0 && m.Clicks <= 3 && m.Mods >= 0 && m.Mods < 16
	case PictureMsgKey:
		ok = (m.A == "down" || m.A == "up") && keyNameRe.MatchString(m.Code) && len(m.Key) <= 64 && utf8.ValidString(m.Key) &&
			len(m.Text) <= 16 && utf8.ValidString(m.Text) && m.Mods >= 0 && m.Mods < 16
	case PictureMsgText:
		ok = m.Text != "" && len(m.Text) <= MaxPictureTyped && utf8.ValidString(m.Text)
	case PictureMsgTouch:
		ok = slices.Contains([]string{"start", "move", "end", "cancel"}, m.A) && len(m.Points) <= maxPictureTouches &&
			!slices.ContainsFunc(m.Points, func(p PicturePoint) bool { return !inPicture(p.X, p.Y) || p.ID < 0 || p.ID > 1000 }) &&
			m.Mods >= 0 && m.Mods < 16
	case PictureMsgGo:
		ok = ValidPagePath(m.Path)
	case PictureMsgPaste:
		ok = m.Text != "" && utf8.ValidString(m.Text)
	case PictureMsgChooser:
		ok = ValidPictureID(m.ID) && len(m.Files) <= MaxPictureUploads && !slices.ContainsFunc(m.Files, func(f string) bool { return !ValidPictureID(f) }) &&
			len(slices.Compact(slices.Sorted(slices.Values(m.Files)))) == len(m.Files)
	case PictureMsgShowWindow:
		ok = ValidPictureID(m.ID)
	}
	if !ok {
		return pictureErr(m.T)
	}
	return nil
}

// CheckToPanel checks a message toward the panel: the page's title, address and cursor are the app's, untrusted
// text, which only ever shows as text.
func (m *PictureMessage) CheckToPanel() error {
	ok := false
	switch m.T {
	case PictureMsgAt:
		ok = (m.Path == "") != (m.URL == "") && (m.Path == "" || ValidPagePath(m.Path)) && len(m.URL) <= maxPictureURL &&
			utf8.ValidString(m.URL) && len(m.Title) <= maxPictureTitle && utf8.ValidString(m.Title)
	case PictureMsgCursor:
		ok = slices.Contains(PictureCursors, m.Cursor)
	case PictureMsgLoading:
		ok = true
	case PictureMsgCopied:
		ok = m.Text != "" && utf8.ValidString(m.Text)
	case PictureMsgDownload:
		ok = ValidPictureID(m.ID) && ValidFileName(m.Name) && m.Size >= 0 && m.Size <= MaxPictureFile
	case PictureMsgChooser:
		ok = ValidPictureID(m.ID) && len(m.Accept) <= maxPictureAccept && printableRe.MatchString(m.Accept)
	case PictureMsgWindow:
		ok = ValidPictureID(m.ID) && (m.Path == "") != (m.URL == "") && (m.Path == "" || ValidPagePath(m.Path)) &&
			len(m.URL) <= maxPictureURL && utf8.ValidString(m.URL)
	}
	if !ok {
		return pictureErr(m.T)
	}
	return nil
}

const maxPictureAccept = 1024

// ValidPictureID reports whether id names a picture's download, chooser, upload or window: 32 lowercase hex digits.
func ValidPictureID(id string) bool {
	return len(id) == 32 && !strings.ContainsFunc(id, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') })
}

// ValidFileName reports whether name may name a file the app downloaded or the person uploads: 1 to 255 bytes of valid
// UTF-8, no control characters, no folders.
func ValidFileName(name string) bool {
	return name != "" && len(name) <= 255 && utf8.ValidString(name) && name != "." && name != ".." &&
		!strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '/' || r == '\\' })
}

// CleanFileName makes a name the app or the person gave one ValidFileName takes, "file" when nothing is left.
func CleanFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	for len(name) > 255 {
		_, n := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-n]
	}
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

// ClipMessage is a copied or pasted text's message, its text cut until the whole message fits MaxPictureClip.
func ClipMessage(t, text string) []byte {
	text = strings.ToValidUTF8(text, "\uFFFD")
	for {
		b, _ := json.Marshal(PictureMessage{T: t, Text: text})
		if len(b) <= MaxPictureClip {
			return b
		}
		cut := len(text) * MaxPictureClip / len(b) * 9 / 10
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
}

// View is a view message's view.
func (m *PictureMessage) View() PictureView {
	return PictureView{Width: m.Width, Height: m.Height, Ratio: m.Ratio, Phone: m.Phone}
}

// Valid reports whether a view is one a panel sends: within the frame cap in CSS pixels, a finite pixel ratio.
func (v PictureView) Valid() bool {
	return v.Width >= 1 && v.Height >= 1 && v.Width <= MaxPictureWidth && v.Height <= MaxPictureHeight &&
		finite(v.Ratio) && v.Ratio > 0 && v.Ratio <= 8
}

// ValidPagePath reports whether a path may open a preview's page: the app's own, never another site's, nor what the
// preview's address keeps for Anorak.
func ValidPagePath(p string) bool {
	return len(p) <= maxPagePath && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, `/\`) &&
		!strings.HasPrefix(p, AppReservedPrefix) && !strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

const maxPagePath = 2 * 1024

// AppReservedPrefix is the path the preview's own address keeps for Anorak.
const AppReservedPrefix = "/__anorak/"

// CheckPictureOpen checks a picture_open: a fresh viewing ID, the picture, the app as an app_open names it, the path
// and the view.
func (m *TerminalControlMessage) CheckPictureOpen() error {
	app := *m
	app.Type, app.Pic, app.Path, app.View = AppOpenRequest, "", "", nil
	if m.Type != PictureOpenRequest || app.CheckAppOpen() != nil || !ValidTerminalAttachment(m.Pic) || !ValidPagePath(m.Path) ||
		m.View == nil || !m.View.Valid() {
		return fmt.Errorf("%w: a picture_open", ErrTerminalControl)
	}
	return nil
}

// CheckPictureClose checks a picture_close.
func (m *TerminalControlMessage) CheckPictureClose() error {
	if want := (TerminalControlMessage{Type: PictureCloseRequest, Pic: m.Pic}); *m != want || !ValidTerminalAttachment(m.Pic) {
		return fmt.Errorf("%w: a picture_close", ErrTerminalControl)
	}
	return nil
}

// CheckPictureFile checks a picture_download or a picture_upload: a fresh read ID, the person, the picture, the file
// or chooser, and for an upload the file's name and size.
func (m *TerminalControlMessage) CheckPictureFile() error {
	want := TerminalControlMessage{Type: m.Type, Req: m.Req, Person: m.Person, Pic: m.Pic, File: m.File, Name: m.Name, Size: m.Size}
	ok := *m == want && ValidTerminalAttachment(m.Req) && m.Person > 0 && ValidTerminalAttachment(m.Pic) && ValidPictureID(m.File)
	switch m.Type {
	case PictureDownloadRequest:
		ok = ok && m.Name == "" && m.Size == 0
	case PictureUploadRequest:
		ok = ok && ValidFileName(m.Name) && m.Size >= 0 && m.Size <= MaxPictureFile
	default:
		ok = false
	}
	if !ok {
		return fmt.Errorf("%w: a %s", ErrTerminalControl, m.Type)
	}
	return nil
}

// ValidPictureFailure reports whether code is one a host answers a picture_open with.
func ValidPictureFailure(code string) bool {
	return code == PreviewNoBrowser || ValidPreviewFailure(code)
}

// ValidPictureClose reports whether reason is one a picture's stream closes with.
func ValidPictureClose(reason string) bool {
	switch reason {
	case PictureClosed, PictureUnwatched, PictureEnded, PictureNoApp, PictureCrashed, PictureHostStopped, PictureSlow:
		return true
	}
	return false
}
