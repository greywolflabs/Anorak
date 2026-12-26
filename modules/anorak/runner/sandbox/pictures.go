// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/anorak/runner/previewbrowser"
)

const (
	pictureUnwatched = time.Minute
	spareIdle        = 10 * time.Minute
	serverEvery      = time.Minute // how long the server's addresses are taken as resolved
)

// maxPictures is how many pictures the host shows at once.
func (c *AdminConfig) maxPictures() int { return cmp.Or(c.PreviewMaxPictures, agent.DefaultPictures) }

// ErrNoPictures is a picture asked of a host whose preview browser isn't ready, or while pictures are stopped.
var ErrNoPictures = runner.ErrNoPictures

// StartPictures lets pictures open until ctx ends or StopPictures. server is the Anorak server's host name, whose
// addresses' ports no picture reaches; closed is told each picture that closed, with why.
func (u *UnixUser) StartPictures(ctx context.Context, server string, closed func(pic, code string)) {
	u.pictures.mu.Lock()
	defer u.pictures.mu.Unlock()
	if u.pictures.open != nil {
		return
	}
	var conns atomic.Int64
	addrs := &serverAddrs{host: server}
	m := &previewbrowser.Pictures{
		Max: u.cfg.maxPictures(), Unwatched: pictureUnwatched, Idle: spareIdle,
		Start: u.startBox,
		Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		Dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", a.String())
		},
		Own: ownAddrs,
		Server: func() []netip.AddrPort {
			var out []netip.AddrPort
			for _, a := range addrs.get() {
				for _, p := range u.reservedPorts() {
					out = append(out, netip.AddrPortFrom(a, uint16(p))) //nolint:gosec // ports the host listens on
				}
			}
			return out
		},
		HostAcquire: func() (func(), bool) {
			if conns.Add(1) > agent.MaxPreviewConnsPerHost {
				conns.Add(-1)
				return nil, false
			}
			return func() { conns.Add(-1) }, true
		},
		Closed: closed,
	}
	ctx, cancel := context.WithCancel(ctx)
	m.Begin(ctx)
	u.pictures.open, u.pictures.cancel = m, cancel
}

// StopPictures closes every picture and spare box, as the host stops.
func (u *UnixUser) StopPictures() {
	u.pictures.mu.Lock()
	m, cancel := u.pictures.open, u.pictures.cancel
	u.pictures.open, u.pictures.cancel = nil, nil
	u.pictures.mu.Unlock()
	if m != nil {
		m.Stop()
		cancel()
	}
}

func (u *UnixUser) openPictures() *previewbrowser.Pictures {
	u.pictures.mu.Lock()
	defer u.pictures.mu.Unlock()
	if u.pictures.report == nil || u.pictures.report.State != agent.PreviewBrowserReady {
		return nil
	}
	return u.pictures.open
}

// OpenPicture opens a picture of a task's app in a box of its own, as the person's OS account, its gate reaching only
// that app's ports on the host, or finds the one open under o.Pic for the same app and port; and answers a viewing of
// it.
func (u *UnixUser) OpenPicture(ctx context.Context, o runner.PictureOpen) (runner.PictureViewing, error) {
	m := u.openPictures()
	if m == nil || !u.PreviewsAvailable() {
		return nil, ErrNoPictures
	}
	osUser, err := u.osUser(o.App.Person)
	if err != nil {
		return nil, err
	}
	if _, err := u.appProofs(o.App); err != nil {
		return nil, err
	}
	app := o.App
	key := fmt.Sprintf("%d/%d/%s/%d/%s/%s/%d", app.Person, app.Repo, app.Kind, app.Task, app.Run, app.Window, app.Port)
	p, err := m.Open(ctx, previewbrowser.Opening{
		Pic: o.Pic, Key: key, Person: strconv.FormatInt(app.Person, 10), Account: osUser, Port: app.Port, Path: o.Path, View: o.View,
		Rules: previewbrowser.Rules{
			AppPorts: func() []int {
				ports, _, err := u.findApp(app)
				if err != nil {
					return nil
				}
				return slices.DeleteFunc(ports, func(p int) bool { return slices.Contains(u.reservedPorts(), p) })
			},
			DialApp: func(ctx context.Context, port int) (net.Conn, error) {
				d := app
				d.Port = port
				return u.DialApp(ctx, d)
			},
			Alive: func() string {
				ports, _, err := u.findApp(app)
				switch {
				case err != nil:
					return previewbrowser.CloseEnded
				case !slices.Contains(ports, app.Port):
					return previewbrowser.CloseNoApp
				}
				return ""
			},
		},
	})
	switch {
	case errors.Is(err, previewbrowser.ErrBusy), errors.Is(err, previewbrowser.ErrMine):
		return nil, runner.ErrPicturesBusy
	case errors.Is(err, previewbrowser.ErrOpen):
		return nil, runner.ErrNotTheApp // another app's or port's picture, or one still opening
	case errors.Is(err, previewbrowser.ErrStopped):
		return nil, ErrNoPictures
	case err != nil:
		return nil, err
	}
	return m.View(ctx, p, o.View)
}

// ClosePicture closes a picture with why, as the server asked.
func (u *UnixUser) ClosePicture(pic, code string) {
	if m := u.openPictures(); m != nil {
		m.Close(pic, code)
	}
}

// PictureDownload opens a file a picture's app downloaded, for the picture's person.
func (u *UnixUser) PictureDownload(pic string, person int64, file string) (io.ReadCloser, string, int64, error) {
	m := u.openPictures()
	if m == nil {
		return nil, "", 0, runner.ErrPictureNoFile
	}
	f, name, size, err := m.Download(pic, strconv.FormatInt(person, 10), file)
	if errors.Is(err, previewbrowser.ErrNotOpen) || errors.Is(err, previewbrowser.ErrNoDownload) {
		err = runner.ErrPictureNoFile
	}
	return f, name, size, err
}

// PictureUpload puts a file the person chose in a picture's box, for its app's open file picker.
func (u *UnixUser) PictureUpload(pic string, person int64, chooser, name string, size int64, r io.Reader) (string, error) {
	m := u.openPictures()
	if m == nil {
		return "", runner.ErrPictureNoFile
	}
	id, err := m.Upload(pic, strconv.FormatInt(person, 10), chooser, name, size, r)
	switch {
	case errors.Is(err, previewbrowser.ErrNotOpen):
		err = runner.ErrPictureNoFile
	case errors.Is(err, previewbrowser.ErrNoChooser):
		err = runner.ErrPictureNoChooser
	case errors.Is(err, previewbrowser.ErrUploadsFull), errors.Is(err, previewbrowser.ErrFileTooBig):
		err = runner.ErrPictureFull
	}
	return id, err
}

// checkPictures closes the pictures whose app ended or lost its port, after the host's apps changed.
func (u *UnixUser) checkPictures() {
	u.pictures.mu.Lock()
	m := u.pictures.open
	u.pictures.mu.Unlock()
	if m != nil {
		m.Check()
	}
}

// startBox starts a box as osUser, for the lowest person the admin's config maps to it, whom its launcher checks.
func (u *UnixUser) startBox(ctx context.Context, osUser string, events func(previewbrowser.Event)) (*previewbrowser.Browser, error) {
	person, ok := u.accountPeople()[osUser]
	if !ok {
		return nil, ErrNoPictures
	}
	account, err := lookupUser(osUser)
	if err != nil {
		return nil, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return nil, err
	}
	return previewbrowser.Start(ctx, u.previewLaunch(osUser, person), uid, 1, acpinstall.PreviewBrowser.Version, events)
}

// accountPeople is the lowest person the admin's config maps to each OS account.
func (u *UnixUser) accountPeople() map[string]int64 {
	byAccount := map[string]int64{}
	for person, osUser := range u.cfg.Users {
		id, err := strconv.ParseInt(person, 10, 64)
		if err == nil && (byAccount[osUser] == 0 || id < byAccount[osUser]) {
			byAccount[osUser] = id
		}
	}
	return byAccount
}

func ownAddrs() []netip.Addr {
	addrs, _ := net.InterfaceAddrs()
	var out []netip.Addr
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

// serverAddrs are the server's addresses, resolved again at most every serverEvery.
type serverAddrs struct {
	host  string
	mu    sync.Mutex
	addrs []netip.Addr
	at    time.Time
}

func (s *serverAddrs) get() []netip.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.host != "" && time.Since(s.at) > serverEvery {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", s.host); err == nil {
			s.addrs = slices.Clone(addrs)
			for i, a := range s.addrs {
				s.addrs[i] = a.Unmap()
			}
		}
		cancel()
		s.at = time.Now()
	}
	return s.addrs
}
