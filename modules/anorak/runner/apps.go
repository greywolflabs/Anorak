// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// AppSandbox is a sandbox that runs tasks' apps between turns, for the driver's Preview
//: started for a task by the host, reported in the heartbeat,
// stopped when the server says so.
type AppSandbox interface {
	// PreviewsAvailable reports whether the admin's config lets the host run apps.
	PreviewsAvailable() bool
	// StartApps lets apps start, lasting until ctx ends or StopApps.
	StartApps(ctx context.Context)
	// StopApps ends every app and waits until each is confirmed gone.
	StopApps()
	// AppReports are the host's app runs and the ports of its terminal windows' processes.
	AppReports(ctx context.Context) ([]agent.AppReport, error)
	// StopAppRuns stops the runs the server named, without waiting, and confirms those among them the heartbeat it
	// answered reported ended (ended).
	StopAppRuns(ctx context.Context, stops []agent.AppStop, ended []string) error
	// SetAppsChanged names whom to tell when an app's state or ports change.
	SetAppsChanged(func())
	// SetReservedPorts are ports never reported as an app's.
	SetReservedPorts([]int)
	// DialApp connects to a port of the app the request names, once it proved the connection is the app's (decision
	// B), refusing with ErrAppNotFound, ErrNotTheApp or ErrAppRefused. Nothing is sent on it before.
	DialApp(ctx context.Context, d AppDial) (*net.TCPConn, error)
	// AppOutput is what the host kept of an agent's app run's output, as the program wrote it, or ErrAppNotFound.
	AppOutput(ctx context.Context, run string) ([]byte, error)
}

// AppDial is a connection the server asked for to a port of a task's app, for the person it runs as: an agent's app
// by its run, one started in the Terminal by its window's execution.
type AppDial struct {
	Person, Repo int64
	Kind         agent.WorkspaceKind
	Task         int64
	Run, Window  string
	Port         int
}

var (
	// ErrAppNotFound is no running app of that person and task, or a port that isn't one of its ports.
	ErrAppNotFound = errors.New("no such app listens on that port")
	// ErrNotTheApp is one of Anorak's own ports, or a connection the host couldn't prove is the app's.
	ErrNotTheApp = errors.New("the connection isn't the app's")
	// ErrAppRefused is a port nothing listens on.
	ErrAppRefused = errors.New("nothing listens on the app's port")
	// ErrAppRunning is a start refused because the folder's app runs already.
	ErrAppRunning = errors.New("an app runs in this folder already")
	// ErrAppLimit is a start refused because the host runs as many apps as its admin allows.
	ErrAppLimit = errors.New("the agent host runs as many apps as its admin allows")
)

// appsBeatEvery is how often, at most, a change to the apps has the heartbeat go at once.
var appsBeatEvery = 2 * time.Second

func (r *Runner) apps() AppSandbox {
	if a, ok := r.sandbox.(AppSandbox); ok && a.PreviewsAvailable() {
		return a
	}
	return nil
}

// PreviewBrowserSandbox is an AppSandbox with preview browsers, which show a Preview as a picture
// (docs/anorak/agents.md, "The preview browser").
type PreviewBrowserSandbox interface {
	// PreviewBrowserReport is its last self-check's, nil before the first one ends.
	PreviewBrowserReport() *agent.PreviewBrowserReport
	// CheckPreviewBrowsers runs the self-check, as each account the host maps, one at a time.
	CheckPreviewBrowsers(ctx context.Context)
	// StartPictures lets pictures open until ctx ends or StopPictures. server is the Anorak server's host name,
	// whose ports no picture reaches; closed is told each picture that closed, with why.
	StartPictures(ctx context.Context, server string, closed func(pic, code string))
	// StopPictures closes every picture as the host stops.
	StopPictures()
	// OpenPicture opens a picture of a task's app, reaching only that app's ports on the host, or finds the one o.Pic
	// names open already when it shows the same app and port, and answers a viewing of it at o.View: the tab's end of
	// the picture's stream, which counts as its viewer until closed. It refuses with ErrNoPictures, ErrPicturesBusy,
	// ErrAppNotFound or ErrNotTheApp.
	OpenPicture(ctx context.Context, o PictureOpen) (PictureViewing, error)
	// ClosePicture closes a picture with why.
	ClosePicture(pic, code string)
	// PictureDownload opens a file a picture's app downloaded, file by its ID, for the picture's person, and answers
	// its name and size; ErrPictureNoFile when there is no such picture or file.
	PictureDownload(pic string, person int64, file string) (io.ReadCloser, string, int64, error)
	// PictureUpload puts a file of size bytes from r in a picture's box for the app's open file picker, chooser by its
	// ID, and answers the upload's ID once it has every byte; ErrPictureNoFile, ErrPictureNoChooser or ErrPictureFull
	// when it can't.
	PictureUpload(pic string, person int64, chooser, name string, size int64, r io.Reader) (string, error)
}

// PictureViewing is one viewing of a picture's tab: its reads end with an *agent.PictureEndError once the tab closed.
type PictureViewing interface {
	agent.PictureEnd
	Close()
}

var (
	// ErrNoPictures is a picture asked of a host whose preview browser isn't ready, or while pictures are stopped.
	ErrNoPictures = errors.New("this host shows no pictures")
	// ErrPicturesBusy is a host, or a person on it, with as many pictures open as it shows.
	ErrPicturesBusy = errors.New("too many pictures are open")
	// ErrPictureNoFile is no such picture of the person's open, or no such download in it.
	ErrPictureNoFile = errors.New("no such picture or file")
	// ErrPictureNoChooser is a picture whose app's file picker closed.
	ErrPictureNoChooser = errors.New("the app's file picker closed")
	// ErrPictureFull is a picture holding as many uploads as it takes.
	ErrPictureFull = errors.New("the picture holds as many uploads as it takes")
)

// PictureOpen is a picture the server asked for: of the app App names, its page at App.Port and Path, in View.
type PictureOpen struct {
	Pic  string
	App  AppDial
	Path string
	View agent.PictureView
}

// serverHost is the host name of the server's URL.
func (r *Runner) serverHost() string {
	u, err := url.Parse(r.cfg.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// pictureClosed is a picture that closed, with why.
func (r *Runner) pictureClosed(pic, code string) {
	r.log.Debug("picture closed", "pic", pic, "why", code)
}

// previewBrowser is the sandbox's preview browsers, for a host that runs apps.
func (r *Runner) previewBrowser() PreviewBrowserSandbox {
	if pb, ok := r.apps().(PreviewBrowserSandbox); ok {
		return pb
	}
	return nil
}

// appBeats has the heartbeat go soon after an app changes, at most every appsBeatEvery.
type appBeats struct {
	mu      sync.Mutex
	last    time.Time
	pending bool
}

func (r *Runner) appsChanged() {
	b := &r.appBeats
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending {
		return
	}
	b.pending = true
	time.AfterFunc(max(0, time.Until(b.last.Add(appsBeatEvery))), func() {
		b.mu.Lock()
		b.pending, b.last = false, time.Now()
		b.mu.Unlock()
		r.beat()
	})
}

// ownPort is the port of the server's address, when the server runs on this machine: an app's report never names it.
// A server elsewhere leaves this machine's apps every port.
type ownPort struct {
	once sync.Once
	port int
}

func (o *ownPort) of(serverURL string) int {
	o.once.Do(func() {
		u, err := url.Parse(serverURL)
		if err != nil || !localHost(u.Hostname()) {
			return
		}
		switch p, err := strconv.Atoi(u.Port()); {
		case err == nil:
			o.port = p
		case u.Scheme == "https":
			o.port = 443
		case u.Scheme == "http":
			o.port = 80
		}
	})
	return o.port
}

// localHost reports whether host is this machine, or may be: a name that doesn't resolve counts.
func localHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		if ips, err = net.DefaultResolver.LookupIP(ctx, "ip", host); err != nil {
			return true
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsUnspecified() || slices.ContainsFunc(addrs, func(a net.Addr) bool {
			n, ok := a.(*net.IPNet)
			return ok && n.IP.Equal(ip)
		}) {
			return true
		}
	}
	return false
}

// reservedPorts are the server's own ports, as its answer named them, and its address's when it runs here.
func (r *Runner) reservedPorts(named []int) []int {
	ports := slices.Clone(named[:min(len(named), agent.MaxReservedPorts)])
	if p := r.ownPort.of(r.cfg.URL); p > 0 {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}

// appReportLocked is a page of the host's apps, at most MaxAppReports, from where the last page ended, and whether it
// holds every app, which only a known list that fits one page does. It keeps the page's ended runs, which the
// answer's stops confirm. Call it with r.mu held.
func (r *Runner) appReportLocked(all []agent.AppReport, known bool) ([]agent.AppReport, bool) {
	page := all
	if len(all) <= agent.MaxAppReports {
		r.appsFrom = 0
	} else {
		from := r.appsFrom % len(all)
		page = make([]agent.AppReport, 0, agent.MaxAppReports)
		for i := range agent.MaxAppReports {
			page = append(page, all[(from+i)%len(all)])
		}
		r.appsFrom = (from + agent.MaxAppReports) % len(all)
	}
	r.appsEnded = nil
	for _, a := range page {
		if a.Run != "" && a.State.Ended() {
			r.appsEnded = append(r.appsEnded, a.Run)
		}
	}
	return page, known && len(all) <= agent.MaxAppReports
}

// stopApps carries out the server's stops, logging a failure, which the next heartbeat asks again.
func (r *Runner) stopApps(ctx context.Context, stops []agent.AppStop, ended []string) {
	a := r.apps()
	if a == nil || len(stops) == 0 {
		return
	}
	if err := a.StopAppRuns(ctx, stops[:min(len(stops), agent.MaxAppReports)], ended); err != nil {
		r.log.Warn("stop the apps the server said to", "err", err)
	}
}
