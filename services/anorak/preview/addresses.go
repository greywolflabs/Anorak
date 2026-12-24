// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// served is an address this process serves: with its listener when it holds a port's claim, with the claim alone
// for a label it made, or without either for a label another process holds.
type served struct {
	addr      *address
	own       bool
	srv       *http.Server
	proxy     http.Handler
	transport *http.Transport
}

var serving = struct {
	sync.Mutex
	byKey   map[string]*served // by run and port
	byLabel map[string]*served
	loop    sync.Once
}{byKey: map[string]*served{}, byLabel: map[string]*served{}}

func now() timeutil.TimeStamp { return timeutil.TimeStampNow() }

func expiry() timeutil.TimeStamp { return timeutil.TimeStamp(time.Now().Add(ClaimLife).Unix()) }

// claimHolds reports whether the address's row still names its run and port under a live claim, held by this
// process for a port it serves.
func (a *address) claimHolds(ctx context.Context) bool {
	row, has, err := db.GetByID[anorak_model.AgentPreviewAddress](ctx, a.id)
	if err != nil {
		log.Warn("preview: reading an address failed: %v", err)
		return false
	}
	return has && row.AppID == a.appID && row.AppPort == a.appPort && row.ClaimExpiresUnix > now() && (a.label != "" || row.ClaimProcess == processID)
}

// newAddress makes the address of a row, for its run.
func newAddress(ctx context.Context, row *anorak_model.AgentPreviewAddress, app *anorak_model.AgentApp) (*address, error) {
	a := &address{id: row.ID, port: row.Port, label: row.Label, appID: row.AppID, appPort: row.AppPort, repoID: app.RepoID, hostID: app.HostID, personID: app.DriverID}
	task, has, err := anorak_model.GetAgentTaskByID(ctx, app.TaskID)
	if err != nil || !has {
		return nil, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, app.RepoID)
	if err != nil {
		return nil, err
	}
	a.taskID, a.taskIndex, a.taskLink = task.ID, task.Index, repo.Link()+"/agents/"+strconv.FormatInt(task.Index, 10)
	a.kind, a.window = taskKind(task), app.Window
	return a, nil
}

var errBusy = errors.New("no preview address is free")

// claim returns the address serving the run's port, claiming one when none does: a free port of PREVIEW_PORTS this
// process binds, the person's last one first, or a fresh label under PREVIEW_DOMAIN.
func claim(ctx context.Context, app *anorak_model.AgentApp, port int) (*address, error) {
	serving.Lock()
	defer serving.Unlock()
	startLoop()
	if s := serving.byKey[app.ID+":"+strconv.Itoa(port)]; s != nil && s.own {
		return s.addr, nil
	}
	row, err := anorak_model.AgentPreviewAddressOf(ctx, app.ID, port, now())
	if err != nil {
		return nil, err
	}
	if row != nil { // another process serves it
		return newAddress(ctx, row, app)
	}
	if DomainMode() {
		row, err = anorak_model.InsertLabelAddress(ctx, randomLabel(), app.ID, port, app.DriverID, processID, expiry())
		if err != nil {
			return nil, err
		}
		a, err := newAddress(ctx, row, app)
		if err != nil {
			return nil, err
		}
		keep(&served{addr: a, own: true})
		return a, nil
	}
	first, last := setting.AnorakAgents.PreviewPortFirst, setting.AnorakAgents.PreviewPortLast
	if err := anorak_model.EnsurePortAddresses(ctx, first, last); err != nil {
		return nil, err
	}
	free, err := anorak_model.PortAddressCandidates(ctx, app.DriverID, now())
	if err != nil {
		return nil, err
	}
	for _, row := range free {
		if row.Port < first || row.Port > last {
			continue // a range since narrowed
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(setting.HTTPAddr, strconv.Itoa(row.Port)))
		if err != nil {
			continue // something else holds it
		}
		won, err := anorak_model.ClaimAgentPreviewAddress(ctx, row.ID, app.ID, port, app.DriverID, processID, now(), expiry())
		if err != nil || !won {
			_ = ln.Close()
			if err != nil {
				return nil, err
			}
			continue
		}
		row.AppID, row.AppPort = app.ID, port
		a, err := newAddress(ctx, row, app)
		if err != nil {
			_ = ln.Close()
			_ = anorak_model.ReleaseAgentPreviewAddress(ctx, row, processID)
			return nil, err
		}
		s := &served{addr: a, own: true}
		s.srv = &http.Server{
			Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(w, r, s) }),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    maxHeader,
		}
		if TLSConfig != nil {
			ln = tls.NewListener(ln, TLSConfig.Clone())
		}
		keep(s) // before serving: a request reads its proxy
		go func() {
			if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Warn("preview: serving port %d ended: %v", a.port, err)
			}
		}()
		return a, nil
	}
	return nil, errBusy
}

// keep notes an address this process serves; the caller holds serving's lock.
func keep(s *served) {
	s.transport = newTransport(s.addr)
	s.proxy = newProxy(s)
	serving.byKey[s.addr.key()] = s
	if s.addr.label != "" {
		serving.byLabel[s.addr.label] = s
	}
}

// drop stops serving an address: its listener, its connections, and its claim when this process holds it.
func drop(ctx context.Context, s *served) {
	serving.Lock()
	if serving.byKey[s.addr.key()] == s {
		delete(serving.byKey, s.addr.key())
	}
	if serving.byLabel[s.addr.label] == s {
		delete(serving.byLabel, s.addr.label)
	}
	serving.Unlock()
	if s.srv != nil {
		_ = s.srv.Close()
	}
	open.cancel(func(c *openConn) bool { return c.addr == s.addr.key() })
	s.transport.CloseIdleConnections()
	if s.own {
		row := &anorak_model.AgentPreviewAddress{ID: s.addr.id, Label: s.addr.label, AppID: s.addr.appID, AppPort: s.addr.appPort}
		if err := anorak_model.ReleaseAgentPreviewAddress(ctx, row, processID); err != nil {
			log.Warn("preview: freeing an address failed: %v", err)
		}
	}
}

// labelServed returns the address a label names, nil when it names none live.
func labelServed(ctx context.Context, label string) (*served, error) {
	serving.Lock()
	s := serving.byLabel[label]
	serving.Unlock()
	if s != nil {
		return s, nil
	}
	row, err := anorak_model.GetAgentPreviewAddressByLabel(ctx, label)
	if err != nil || row == nil || row.ClaimExpiresUnix <= now() {
		return nil, err
	}
	app, err := anorak_model.GetAgentApp(ctx, row.AppID)
	if err != nil || app == nil || !app.Live() {
		return nil, err
	}
	a, err := newAddress(ctx, row, app)
	if err != nil || a == nil {
		return nil, err
	}
	serving.Lock()
	defer serving.Unlock()
	startLoop()
	if s := serving.byLabel[label]; s != nil {
		return s, nil
	}
	s = &served{addr: a}
	keep(s)
	return s, nil
}

// startLoop starts renewing this process's claims and checking open connections again; the caller holds serving's
// lock.
func startLoop() {
	serving.loop.Do(func() {
		go loop(graceful.GetManager().ShutdownContext())
	})
}

func loop(ctx context.Context) {
	var renewed, rechecked time.Time
	for {
		select {
		case <-ctx.Done():
			serving.Lock()
			all := make([]*served, 0, len(serving.byKey))
			for _, s := range serving.byKey {
				all = append(all, s)
			}
			serving.Unlock()
			for _, s := range all {
				drop(context.WithoutCancel(ctx), s)
			}
			return
		case <-time.After(min(time.Second, ClaimRenew, RecheckOpen)):
		}
		if time.Since(renewed) >= ClaimRenew {
			renewed = time.Now()
			renewAll(ctx)
		}
		if time.Since(rechecked) >= RecheckOpen {
			rechecked = time.Now()
			recheckOpen(ctx)
			sweepChecked()
		}
	}
}

// renewAll keeps the claims of runs still serving their port and stops serving every other address.
func renewAll(ctx context.Context) {
	serving.Lock()
	all := make([]*served, 0, len(serving.byKey))
	for _, s := range serving.byKey {
		all = append(all, s)
	}
	serving.Unlock()
	for _, s := range all {
		a := s.addr
		app, err := anorak_model.GetAgentApp(ctx, a.appID)
		keepIt := err == nil && app != nil && app.Serves(a.appPort)
		if keepIt && s.own {
			keepIt, err = anorak_model.RenewAgentPreviewAddress(ctx, a.id, a.appID, a.appPort, processID, now(), expiry())
		} else if keepIt {
			keepIt = a.claimHolds(ctx)
		}
		if err != nil {
			log.Warn("preview: renewing the address of run %s port %d failed: %v", a.appID, a.appPort, err)
		}
		if !keepIt {
			drop(ctx, s)
			if app == nil || !app.Live() {
				forgetRun(a.appID)
			}
		}
	}
}

// ServeDomain sends a request whose host is a name under PREVIEW_DOMAIN to its preview, and every other to next.
func ServeDomain(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		domain := setting.AnorakAgents.PreviewDomain
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.TrimSuffix(host, ".")
		if domain == "" || !setting.InstallLock || !strings.HasSuffix(host, "."+domain) {
			next.ServeHTTP(w, r)
			return
		}
		label := strings.TrimSuffix(host, "."+domain)
		if len(label) != labelLength || strings.Trim(label, labelAlphabet) != "" {
			http.NotFound(w, r)
			return
		}
		s, err := labelServed(r.Context(), label)
		if err != nil {
			log.Warn("preview: finding a label failed: %v", err)
		}
		if s == nil {
			if on, _ := anorak_model.GetAgentInstance(r.Context()); on == nil || !on.PreviewsOn() {
				http.NotFound(w, r)
				return
			}
			refuse(w, CodeEnded, "")
			return
		}
		serve(w, r, s)
	})
}
