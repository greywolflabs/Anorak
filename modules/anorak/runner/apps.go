// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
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
