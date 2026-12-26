// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// What a picture holds besides its tab (docs/anorak/agents.md, "Files, copied text and new windows"): the windows its
// app opened, which show only when the driver asks; the files the app downloaded and the person uploaded, in the box's
// own folders, within decision 3's caps; the file picker the app opened; and the box's copied text. Events about them
// come on DevTools' reading goroutine, so nothing here waits on a call there.

const (
	pictureWorld   = "anorak-picture" // the host's own script world in the picture's pages
	copyBinding    = "anorakCopied"
	maxHeldWindows = 8
)

// copyScript runs in the host's own world of every page: a copy or a cut tells the host, which then reads the box's
// clipboard. The page's own world sees neither the script nor the binding.
const copyScript = `(() => { for (const t of ["copy", "cut"]) addEventListener(t, () => setTimeout(() => globalThis.` + copyBinding + `?.(""), 0), true); })()`

var acceptRe = regexp.MustCompile(`[^\x20-\x7e]`)

var (
	ErrNoChooser   = errors.New("the app has no file picker open")
	ErrFileTooBig  = errors.New("the file is larger than a picture takes")
	ErrUploadsFull = errors.New("the picture holds as many uploads as it takes")
	ErrNoDownload  = errors.New("the picture has no such download")
	ErrNoWindow    = errors.New("the picture holds no such window")
)

// Tab is one of a picture's tabs: its DevTools target and session.
type Tab struct{ Target, Session string }

type heldWindow struct{ id, target, url string }

type download struct {
	id, guid, name string
	size           int64
	fetched        bool
}

type chooser struct {
	id, session string
	node        int64
	multiple    bool
	accept      string
}

type upload struct {
	id, chooser, name string
	size              int64
	done              bool
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Tab is the tab the picture shows, none while it opens.
func (p *Picture) Tab() Tab {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.tabs) == 0 {
		return Tab{}
	}
	return p.tabs[len(p.tabs)-1]
}

// say tells the picture's viewing, if there is one.
func (p *Picture) say(m *agent.PictureMessage) {
	if v := p.viewing.Load(); v != nil {
		v.notify(m)
	}
}

// waiting is what a new viewing is told first: the newest download not saved yet, the open file picker, and the newest
// window held.
func (p *Picture) waiting() []*agent.PictureMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*agent.PictureMessage
	for _, d := range slices.Backward(p.downloads) {
		if !d.fetched {
			out = append(out, d.message())
			break
		}
	}
	if p.chooser != nil {
		out = append(out, p.chooser.message())
	}
	if n := len(p.held); n > 0 {
		out = append(out, p.windowMessage(p.held[n-1]))
	}
	return out
}

func (d *download) message() *agent.PictureMessage {
	return &agent.PictureMessage{T: agent.PictureMsgDownload, ID: d.id, Name: d.name, Size: d.size}
}

func (c *chooser) message() *agent.PictureMessage {
	return &agent.PictureMessage{T: agent.PictureMsgChooser, ID: c.id, Multiple: c.multiple, Accept: c.accept}
}

// windowMessage names a held window by its path on the app's own address, else its address. Called with p.mu held.
func (p *Picture) windowMessage(w *heldWindow) *agent.PictureMessage {
	m := &agent.PictureMessage{T: agent.PictureMsgWindow, ID: w.id}
	m.Path, m.URL = appPath(w.url, p.Port)
	return m
}

// appPath is an address as a picture names it: its path when it is on the app's own address, else the address.
func appPath(address string, port int) (path, other string) {
	if u, err := url.Parse(address); err == nil && u.Scheme == "http" && u.Host == "localhost:"+strconv.Itoa(port) {
		path = u.EscapedPath()
		if u.RawQuery != "" {
			path += "?" + u.RawQuery
		}
		if u.Fragment != "" {
			path += "#" + u.EscapedFragment()
		}
		if agent.ValidPagePath(path) {
			return path, ""
		}
	}
	other = clip(address, 2*1024) // the panel shows it, never loads it
	if other == "" {
		other = "about:blank"
	}
	return "", other
}

// setUpBrowser readies a box's browser for its picture: new windows reported, the clipboard the host's to read and
// write, downloads into the box's own folder.
func setUpBrowser(ctx context.Context, b *Browser) error {
	c := b.CDP
	if err := c.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		return err
	}
	if err := c.Call(ctx, "", "Browser.grantPermissions", map[string]any{"permissions": []string{"clipboardReadWrite", "clipboardSanitizedWrite"}}, nil); err != nil {
		return err
	}
	if b.Files == nil {
		return nil
	}
	return c.Call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "allowAndName", "downloadPath": b.Files.DownloadDir(), "eventsEnabled": true}, nil)
}

// setUpTab readies a tab the picture shows: sized to the view, the host's world with its copy watcher, the app's file
// pickers held for the panel, and the page focused so the clipboard works.
func setUpTab(ctx context.Context, c *CDP, session string, v agent.PictureView) error {
	for _, call := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Runtime.addBinding", map[string]any{"name": copyBinding, "executionContextName": pictureWorld}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": copyScript, "worldName": pictureWorld, "runImmediately": true}},
		{"Page.setInterceptFileChooserDialog", map[string]any{"enabled": true}},
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
	} {
		if err := c.Call(ctx, session, call.method, call.params, nil); err != nil {
			return err
		}
	}
	return sizeTab(ctx, c, session, v)
}

// event takes the picture's browser's events about windows, downloads and file pickers, on DevTools' reader.
func (m *Pictures) event(p *Picture, e Event) {
	switch e.Method {
	case "Browser.downloadWillBegin":
		var f struct {
			GUID              string `json:"guid"`
			SuggestedFilename string `json:"suggestedFilename"`
		}
		if json.Unmarshal(e.Params, &f) == nil && guidRe.MatchString(f.GUID) {
			p.mu.Lock()
			p.loading[f.GUID] = agent.CleanFileName(f.SuggestedFilename)
			p.mu.Unlock()
		}
	case "Browser.downloadProgress":
		var f struct {
			GUID          string  `json:"guid"`
			ReceivedBytes float64 `json:"receivedBytes"`
			State         string  `json:"state"`
		}
		if json.Unmarshal(e.Params, &f) == nil && guidRe.MatchString(f.GUID) {
			p.downloaded(f.GUID, int64(f.ReceivedBytes), f.State)
		}
	case "Target.targetCreated", "Target.targetInfoChanged":
		var f struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(e.Params, &f) == nil && f.TargetInfo.Type == "page" {
			info := f.TargetInfo
			p.window(info.TargetID, info.URL, e.Method == "Target.targetCreated")
		}
	case "Target.targetDestroyed":
		var f struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(e.Params, &f) == nil {
			p.gone(f.TargetID)
		}
	case "Page.fileChooserOpened":
		var f struct {
			Mode          string `json:"mode"`
			BackendNodeID int64  `json:"backendNodeId"`
		}
		if json.Unmarshal(e.Params, &f) == nil && e.Session == p.Tab().Session {
			go p.chooserOpened(e.Session, f.BackendNodeID, f.Mode == "selectMultiple")
		}
	}
}

// downloaded follows a download: past the file cap it is cancelled, once complete it is offered within the picture's
// caps, the oldest going first, and a cancelled or refused one is removed.
func (p *Picture) downloaded(guid string, received int64, state string) {
	files := p.box.b.Files
	if files == nil {
		return
	}
	switch state {
	case "inProgress":
		if received > agent.MaxPictureFile {
			go func() {
				ctx, cancel := context.WithTimeout(p.box.ctx, viewCall)
				defer cancel()
				_ = p.CDP().Call(ctx, "", "Browser.cancelDownload", map[string]any{"guid": guid}, nil)
			}()
		}
		return
	case "completed":
	default:
		p.mu.Lock()
		delete(p.loading, guid)
		p.mu.Unlock()
		go func() { _ = files.RemoveDownload(guid) }()
		return
	}
	p.mu.Lock()
	name, ok := p.loading[guid]
	delete(p.loading, guid)
	if !ok || received > agent.MaxPictureFile {
		p.mu.Unlock()
		go func() { _ = files.RemoveDownload(guid) }()
		return
	}
	d := &download{id: newID(), guid: guid, name: name, size: received}
	p.downloads = append(p.downloads, d)
	var gone []string
	total := int64(0)
	for _, d := range p.downloads {
		total += d.size
	}
	for len(p.downloads) > agent.MaxPictureDownloads || total > agent.MaxDownloadBytes {
		gone = append(gone, p.downloads[0].guid)
		total -= p.downloads[0].size
		p.downloads = p.downloads[1:]
	}
	offered := slices.Contains(p.downloads, d)
	p.mu.Unlock()
	go func() {
		for _, g := range gone {
			_ = files.RemoveDownload(g)
		}
	}()
	if offered {
		p.say(d.message())
	}
}

// Download opens a file the picture's app downloaded, for the picture's person, and answers its name and size.
func (m *Pictures) Download(pic, person, id string) (io.ReadCloser, string, int64, error) {
	p := m.open(pic, person)
	if p == nil || p.box.b.Files == nil {
		return nil, "", 0, ErrNotOpen
	}
	p.mu.Lock()
	i := slices.IndexFunc(p.downloads, func(d *download) bool { return d.id == id })
	var d download
	if i >= 0 {
		d = *p.downloads[i]
	}
	p.mu.Unlock()
	if i < 0 {
		return nil, "", 0, ErrNoDownload
	}
	f, err := p.box.b.Files.Read(d.guid)
	if err != nil {
		return nil, "", 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, "", 0, err
	}
	p.mu.Lock()
	if i := slices.IndexFunc(p.downloads, func(x *download) bool { return x.id == id }); i >= 0 {
		p.downloads[i].fetched = true
	}
	p.mu.Unlock()
	return f, d.name, info.Size(), nil
}

// open is pic, when it is open and person's.
func (m *Pictures) open(pic, person string) *Picture {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pictures[pic]; p != nil && p.Person == person {
		return p
	}
	return nil
}

// window follows the windows the picture's app opens, every page in its box but the picture's own tabs: held, not
// shown, until the driver asks; at most maxHeldWindows, the oldest closing.
func (p *Picture) window(target, address string, created bool) {
	p.mu.Lock()
	i := slices.IndexFunc(p.held, func(w *heldWindow) bool { return w.target == target })
	if !created {
		if i < 0 || p.held[i].url == address {
			p.mu.Unlock()
			return
		}
		p.held[i].url = address
		var m *agent.PictureMessage
		if i == len(p.held)-1 {
			m = p.windowMessage(p.held[i])
		}
		p.mu.Unlock()
		if m != nil {
			p.say(m)
		}
		return
	}
	if i >= 0 || len(p.tabs) == 0 || slices.ContainsFunc(p.tabs, func(t Tab) bool { return t.Target == target }) {
		p.mu.Unlock()
		return
	}
	w := &heldWindow{id: newID(), target: target, url: address}
	p.held = append(p.held, w)
	var closing string
	if len(p.held) > maxHeldWindows {
		closing = p.held[0].target
		p.held = p.held[1:]
	}
	m := p.windowMessage(w)
	p.mu.Unlock()
	if closing != "" {
		go p.closeTarget(closing)
	}
	p.say(m)
}

func (p *Picture) closeTarget(target string) {
	ctx, cancel := context.WithTimeout(p.box.ctx, viewCall)
	defer cancel()
	_ = p.CDP().Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": target}, nil)
}

// gone is a target that closed: a held window is forgotten, and the shown window closing itself brings back the tab
// that opened it.
func (p *Picture) gone(target string) {
	p.mu.Lock()
	p.held = slices.DeleteFunc(p.held, func(w *heldWindow) bool { return w.target == target })
	i := slices.IndexFunc(p.tabs, func(t Tab) bool { return t.Target == target })
	top := i > 0 && i == len(p.tabs)-1
	if i >= 0 && !top && len(p.tabs) > 1 {
		p.tabs = slices.Delete(p.tabs, i, i+1)
	}
	p.mu.Unlock()
	if top {
		go func() {
			ctx, cancel := context.WithTimeout(p.box.ctx, viewCall)
			defer cancel()
			p.back(ctx, target)
		}()
	}
}

// ShowWindow shows a held window in the picture; the tab it leaves stays open behind it. A window that closed
// meanwhile is ErrNoWindow.
func (p *Picture) ShowWindow(ctx context.Context, id string) error {
	p.switching.Lock()
	defer p.switching.Unlock()
	p.mu.Lock()
	i := slices.IndexFunc(p.held, func(w *heldWindow) bool { return w.id == id })
	var w *heldWindow
	if i >= 0 {
		w = p.held[i]
	}
	view := p.view
	p.mu.Unlock()
	if w == nil {
		return ErrNoWindow
	}
	c := p.CDP()
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": w.target, "flatten": true}, &attached) != nil ||
		setUpTab(ctx, c, attached.SessionID, view) != nil {
		return cmpErr(ctx.Err(), ErrNoWindow)
	}
	p.mu.Lock()
	if !slices.Contains(p.held, w) { // it closed while it was set up
		p.mu.Unlock()
		return ErrNoWindow
	}
	p.held = slices.DeleteFunc(p.held, func(h *heldWindow) bool { return h == w })
	old := p.tabs[len(p.tabs)-1]
	p.tabs = append(p.tabs, Tab{Target: w.target, Session: attached.SessionID})
	p.mu.Unlock()
	p.moved(ctx, old)
	return nil
}

// back shows the tab under the shown one again, once the shown one closed.
func (p *Picture) back(ctx context.Context, target string) {
	p.switching.Lock()
	defer p.switching.Unlock()
	p.mu.Lock()
	n := len(p.tabs)
	if n < 2 || p.tabs[n-1].Target != target {
		p.mu.Unlock()
		return
	}
	old := p.tabs[n-1]
	p.tabs = p.tabs[:n-1]
	p.mu.Unlock()
	p.moved(ctx, old)
}

// moved tells the viewing the picture shows another tab now. Called with p.switching held.
func (p *Picture) moved(ctx context.Context, old Tab) {
	if v := p.viewing.Load(); v != nil {
		v.retarget(ctx, old)
	}
}

// chooserOpened takes a file picker the shown tab's app opened: the panel opens the person's own.
func (p *Picture) chooserOpened(session string, node int64, multiple bool) {
	if p.box.b.Files == nil {
		return
	}
	ctx, cancel := context.WithTimeout(p.box.ctx, viewCall)
	defer cancel()
	var described struct {
		Node struct {
			Attributes []string `json:"attributes"`
		} `json:"node"`
	}
	accept := ""
	if p.CDP().Call(ctx, session, "DOM.describeNode", map[string]any{"backendNodeId": node}, &described) == nil {
		for i := 0; i+1 < len(described.Node.Attributes); i += 2 {
			if described.Node.Attributes[i] == "accept" {
				accept = described.Node.Attributes[i+1]
			}
		}
	}
	accept = clip(acceptRe.ReplaceAllString(accept, ""), 1024)
	c := &chooser{id: newID(), session: session, node: node, multiple: multiple, accept: accept}
	p.mu.Lock()
	p.chooser = c
	p.mu.Unlock()
	p.say(c.message())
}

// Upload puts a file the person chose for the picture's open file picker into the box: at most MaxPictureFile, and
// within the uploads the picture holds at once, the oldest of earlier pickers going first to make room. It answers the
// upload's ID once every byte of size came; a short or failed copy leaves nothing.
func (m *Pictures) Upload(pic, person, chooserID, name string, size int64, r io.Reader) (string, error) {
	p := m.open(pic, person)
	switch {
	case p == nil || p.box.b.Files == nil:
		return "", ErrNotOpen
	case size < 0 || size > agent.MaxPictureFile:
		return "", ErrFileTooBig
	}
	u := &upload{id: newID(), chooser: chooserID, name: agent.CleanFileName(name), size: size}
	p.mu.Lock()
	if p.chooser == nil || p.chooser.id != chooserID {
		p.mu.Unlock()
		return "", ErrNoChooser
	}
	held := func() (int, int64) {
		var n int64
		for _, held := range p.uploads {
			n += held.size
		}
		return len(p.uploads), n
	}
	var evicted []string
	for count, bytes := held(); count+1 > agent.MaxPictureUploads || bytes+size > agent.MaxUploadBytes; count, bytes = held() {
		i := slices.IndexFunc(p.uploads, func(u *upload) bool { return u.chooser != chooserID && u.done })
		if i < 0 {
			p.mu.Unlock()
			return "", ErrUploadsFull
		}
		evicted = append(evicted, p.uploads[i].id)
		p.uploads = slices.Delete(p.uploads, i, i+1)
	}
	p.uploads = append(p.uploads, u)
	p.mu.Unlock()
	files := p.box.b.Files
	for _, id := range evicted {
		_ = files.RemoveUploads(id)
	}
	err := func() error {
		f, err := files.Create(u.id, u.name)
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, r, size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}()
	p.mu.Lock()
	if err == nil && slices.Contains(p.uploads, u) {
		u.done = true
	} else {
		p.uploads = slices.DeleteFunc(p.uploads, func(x *upload) bool { return x == u })
	}
	p.mu.Unlock()
	if !u.done {
		_ = files.RemoveUploads(u.id)
		return "", cmpErr(err, ErrNotOpen)
	}
	return u.id, nil
}

// choose sets the uploads the person chose on the app's file input, none when they cancelled, and closes the picker.
func (p *Picture) choose(ctx context.Context, id string, chosen []string) error {
	p.mu.Lock()
	c := p.chooser
	if c == nil || c.id != id {
		p.mu.Unlock()
		return nil // an older picker's answer: the app moved on
	}
	var paths []string
	for _, f := range chosen {
		i := slices.IndexFunc(p.uploads, func(u *upload) bool { return u.id == f && u.chooser == id && u.done })
		if i < 0 {
			p.mu.Unlock()
			return agent.ErrPictureMessage
		}
		paths = append(paths, p.box.b.Files.UploadPath(f, p.uploads[i].name))
	}
	p.chooser = nil
	p.mu.Unlock()
	if len(paths) == 0 {
		return nil
	}
	if !c.multiple {
		paths = paths[:1]
	}
	err := p.CDP().Call(ctx, c.session, "DOM.setFileInputFiles", map[string]any{"files": paths, "backendNodeId": c.node}, nil)
	if err != nil {
		p.mu.Lock()
		if p.chooser == nil {
			p.chooser = c // a failed set leaves the picker open, so the panel can choose again or cancel
		}
		p.mu.Unlock()
	}
	return err
}
