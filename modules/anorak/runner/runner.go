// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// Version is the runner's build, reported on registration and every heartbeat.
var Version = "dev"

// PollEvery is how often a runner with a free slot asks for work.
var PollEvery = 2 * time.Second

// heartbeatEvery is how often the runner reports in and takes up the admin's redaction rules.
var heartbeatEvery = agent.Heartbeat

// Runner takes leased turns and runs them on its engines, up to MaxParallel at once. Agents never run inside the
// Anorak server: this is a separate process with its own credentials.
type Runner struct {
	cfg     *Config
	client  *Client
	engines atomic.Pointer[map[string]Engine] // swapped whole, as agents from the ACP list come and go
	base    map[string]Engine                 // the adapters it was made with
	acp     *acpAgents                        // when the host runs agents from the ACP list
	log     *slog.Logger
	redact  *redactor
	spool   *spool
	sandbox Sandbox
	history HistoryRules     // when the host writes history summaries
	saves   *saveCoordinator // when the sandbox saves work for the server

	mu         sync.Mutex
	attempts   map[string]*attempt
	reportFrom int // where the next heartbeat's report of the workspaces starts
	// inventoryFrom is where the next format-3 report of the inventory starts, and terminalsFrom the next report of the
	// terminal windows.
	inventoryFrom int
	terminalsFrom int
	appsFrom      int      // where the next report of the apps starts
	appsEnded     []string // the ended runs the last report of the apps named
	ownPort       ownPort
	reserved      []int // the server's own ports, as its last answer that named them did
	appBeats      appBeats
	// protocol is the one the last heartbeat's answer confirmed, which picks the next report's format.
	protocol int
	clears   bool // the server's last answer said it takes clears
	// connectionNotes is the server's last answer saying it takes connection reports with a result
	connectionNotes bool
	planLimits      bool // the server's last answer said it takes plan limit reports
	// retiring is the host's retirement, once the server said so: it takes no new work and finishes what it holds.
	// retiringKept is whether the spool keeps it yet; until then every heartbeat tries again.
	retiring     string
	retiringKept bool
	retirement   *retirement                        // its inventory, once the sandbox keeps one; the heartbeat's goroutine only
	retired      chan struct{}                      // closed once the server deleted the host
	connections  map[connKey]agent.ConnectionReport // the people's engine sign-ins as last checked
	limits       map[connKey]*limitState            // the plan limits of the sign-ins on a plan
	models       map[string]*engineModels           // what each engine's program listed, by its name
	problems     map[string]string                  // engines' problems the last check of them found: agent.EngineMissing, agent.EngineNeedsSetup or agent.EngineBadCPU
	signingIn    map[connKey]bool                   // sign-in terminals open
	rechecks     map[connKey]bool                   // sign-ins to check again at once, as one just ended
	recheckNow   chan struct{}                      // has a value while rechecks may wait
	beatNow      chan struct{}                      // has a value while a heartbeat should go at once
	// connectionsNext is the sign-in the next heartbeat's page starts at, or after
	connectionsNext connKey
	limitsNext      connKey // the sign-in the next heartbeat's limits start at
	retiredOnce     sync.Once
	wg              sync.WaitGroup
	reviewSlot      chan struct{} // held by the one background memory review that runs
	titleSlot       chan struct{} // held by the one title job that runs
	mcpSlot         chan struct{} // held by the one MCP job that runs
	modelCheckSlots chan struct{} // one per model server check that runs
}

// New makes a runner. Its log, written to logOut, is sanitized like everything else it sends.
func New(cfg *Config, engines []Engine, logOut io.Writer) *Runner {
	r := &Runner{
		cfg: cfg, client: NewClient(cfg.URL, cfg.UUID, cfg.Token), base: map[string]Engine{}, redact: newRedactor(), connections: map[connKey]agent.ConnectionReport{}, limits: map[connKey]*limitState{}, models: map[string]*engineModels{}, problems: map[string]string{},
		signingIn: map[connKey]bool{}, rechecks: map[connKey]bool{}, recheckNow: make(chan struct{}, 1), beatNow: make(chan struct{}, 1),
		spool: &spool{dir: cfg.SpoolDir}, attempts: map[string]*attempt{}, retired: make(chan struct{}), reviewSlot: make(chan struct{}, 1), titleSlot: make(chan struct{}, 1), mcpSlot: make(chan struct{}, 1), modelCheckSlots: make(chan struct{}, agent.MaxModelChecks),
	}
	r.log = slog.New(slog.NewTextHandler(&logWriter{r: r.redact, out: logOut}, nil))
	for _, e := range engines {
		r.base[e.Info().Name] = e
	}
	r.engines.Store(&r.base)
	return r
}

// WithSandbox makes the runner run every turn in the sandbox, in a workspace of the task's own.
func (r *Runner) WithSandbox(s Sandbox) *Runner {
	r.sandbox = s
	if ss, ok := s.(saveSandbox); ok {
		r.saves = newSaveCoordinator(ss, r.client, r.redact, r.log)
	}
	return r
}

// engineMap is the engines the runner has now, never changed once answered.
func (r *Runner) engineMap() map[string]Engine { return *r.engines.Load() }

func capabilities(maxParallel int, engines []Engine) agent.Capabilities {
	c := agent.Capabilities{
		Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser,
		MaxParallel: max(maxParallel, 1), Engines: []agent.EngineInfo{}, Extensions: []string{},
	}
	for _, e := range engines {
		c.Engines = append(c.Engines, e.Info())
	}
	return c
}

func (r *Runner) capabilities() agent.Capabilities {
	all := r.engineMap()
	engines := make([]Engine, 0, len(all))
	for _, name := range slices.Sorted(maps.Keys(all)) { // in the same order every time, so the server sees no change
		engines = append(engines, all[name])
	}
	c := capabilities(r.cfg.MaxParallel, engines)
	r.withModels(c.Engines)
	r.mu.Lock()
	for i := range c.Engines {
		if p := r.problems[c.Engines[i].Name]; p != "" {
			c.Engines[i].Problem = p
		}
	}
	r.mu.Unlock()
	if r.acp != nil {
		c.Extensions, c.Platform = append(c.Extensions, agent.ExtensionACPAgents), r.acp.platform
		for i := range c.Engines {
			p, checked := r.acpProblem(c.Engines[i].Name)
			c.Engines[i].Problem = cmp.Or(p, c.Engines[i].Problem)
			if !checked.IsZero() {
				c.Engines[i].Checked = checked.Unix()
			}
		}
	}
	if r.saves != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionSaveIntake)
	}
	if _, ok := r.sandbox.(RetirementSandbox); ok {
		c.Extensions = append(c.Extensions, agent.ExtensionRetirementInventory)
	}
	if r.terminals() != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionTerminals)
	}
	if r.apps() != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionPreviews)
		if pb := r.previewBrowser(); pb != nil {
			if c.PreviewBrowser = pb.PreviewBrowserReport(); c.PreviewBrowser != nil && c.PreviewBrowser.State == agent.PreviewBrowserReady {
				c.Extensions = append(c.Extensions, agent.ExtensionPreviewBrowser)
			}
		}
	}
	if r.engineLogins() != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionEngineLogin)
	}
	if r.reviews() {
		c.Extensions = append(c.Extensions, agent.ExtensionMemoryReview, agent.ExtensionPromptNodes)
	}
	if r.titles() {
		c.Extensions = append(c.Extensions, agent.ExtensionTaskTitles)
	}
	if r.historySummaries() {
		c.Extensions = append(c.Extensions, agent.ExtensionHistorySummary)
	}
	if r.mcpJobs() {
		c.Extensions = append(c.Extensions, agent.ExtensionMCPPrograms, agent.ExtensionNodeMCPPrograms)
	}
	if r.modelChecks() {
		c.Extensions = append(c.Extensions, agent.ExtensionModelServers)
	}
	c.Extensions = append(c.Extensions, agent.ExtensionReviewTurns, agent.ExtensionReviewFixes, agent.ExtensionFirstTurnAttachments, agent.ExtensionNodeTurns, agent.ExtensionNodeMCPTools, agent.ExtensionNodeToolSet, agent.ExtensionAgentInstructions, agent.ExtensionSharedMemory, agent.ExtensionPublishAnswer)
	if r.sandbox != nil { // the added repos' folders are the sandbox's, and it keeps the sessions
		c.Extensions = append(c.Extensions, agent.ExtensionAddedRepos, agent.ExtensionKeepSessions)
	}
	c.KeepSessions = r.cfg.KeepSessions
	if _, ok := r.sandbox.(TurnSaver); ok {
		c.Extensions = append(c.Extensions, agent.ExtensionSameFiles)
	}
	if sb, ok := r.sandbox.(PullReviewSandbox); ok && sb.PullReviews() {
		c.Extensions = append(c.Extensions, agent.ExtensionPullReviews)
	}
	return c
}

// connectionCheckEvery is how often the host asks its engines whether its people are signed in,
// connectionCheckTimeout how long one check may take, and connectionChecksAtOnce how many run at once.
var (
	connectionCheckEvery   = 2 * time.Minute
	connectionCheckTimeout = time.Minute
)

const connectionChecksAtOnce = 4

// connKey names a person's sign-in to an engine.
type connKey struct {
	person int64
	engine string
}

func cmpConnKey(a, b connKey) int {
	return cmp.Or(cmp.Compare(a.person, b.person), strings.Compare(a.engine, b.engine))
}

// checkConnectionsEvery checks the people's sign-ins at once and then every connectionCheckEvery, in the background,
// so a slow engine holds up no heartbeat.
func (r *Runner) checkConnectionsEvery(ctx context.Context) {
	tick := time.NewTicker(connectionCheckEvery)
	defer tick.Stop()
	var lists sync.WaitGroup
	defer lists.Wait()
	listing, asking := make(chan struct{}, 1), make(chan struct{}, 1)
	listModels := func(fullRound bool) { // apart from the checks, which a slow program would hold up, and one at a time
		select {
		case listing <- struct{}{}:
		default:
			return
		}
		lists.Go(func() {
			defer func() { <-listing }()
			if r.listModels(ctx, fullRound) {
				r.beat()
			}
		})
	}
	askLimits := func() { // as listModels, apart from the checks and one round at a time
		select {
		case asking <- struct{}{}:
		default:
			return
		}
		lists.Go(func() {
			defer func() { <-asking }()
			r.askLimits(ctx)
		})
	}
	r.checkConnections(ctx)
	listModels(true)
	askLimits()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.checkConnections(ctx)
			listModels(true)
			askLimits()
		case <-r.recheckNow:
			r.recheckConnections(ctx)
			listModels(false)
			askLimits()
		}
	}
}

func (r *Runner) beat() {
	select {
	case r.beatNow <- struct{}{}:
	default:
	}
}

// recheckConnections checks again the sign-ins whose sign-in terminal just ended, and has the next heartbeat go at
// once, so the server shows the change without waiting for the next check.
func (r *Runner) recheckConnections(ctx context.Context) {
	r.mu.Lock()
	keys := r.rechecks
	r.rechecks = map[connKey]bool{}
	r.mu.Unlock()
	es, ok := r.sandbox.(EngineSandbox)
	if !ok {
		return
	}
	for _, k := range slices.SortedFunc(maps.Keys(keys), cmpConnKey) {
		if checker, ok := r.engineMap()[k.engine].(ConnectionChecker); ok && !r.acpPending(k.engine) && r.acpSessionDue(k, true) {
			r.checkConnection(ctx, es, checker, k)
		}
	}
	r.beat()
}

// checkConnections asks each engine that can tell, as each person the sandbox maps, whether they are signed in, a few
// at a time, and keeps each answer for the heartbeats as it comes. A check whose status command failed or answered
// something unknown is reported as failed, with the line the program said, which keeps the sign-in as the server has
// it; any other failed check drops the person's report, which says nothing, and people the sandbox no longer maps are
// dropped too.
func (r *Runner) checkConnections(ctx context.Context) {
	es, ok := r.sandbox.(EngineSandbox)
	if !ok {
		return
	}
	people, err := r.sandbox.People()
	if err != nil {
		r.log.Warn("check engine sign-ins: the sandbox's people", "err", err)
		return
	}
	keys, live := map[connKey]ConnectionChecker{}, map[connKey]bool{}
	for _, p := range people {
		for name, e := range r.engineMap() {
			k := connKey{p.ID, name}
			if checker, ok := e.(ConnectionChecker); ok && !r.acpPending(name) {
				if live[k] = true; r.acpSessionDue(k, false) {
					keys[k] = checker
				}
			}
		}
	}
	r.mu.Lock()
	maps.DeleteFunc(r.connections, func(k connKey, _ agent.ConnectionReport) bool { return !live[k] })
	r.dropLimitsLocked(func(k connKey) bool { return live[k] })
	r.mu.Unlock()
	slots := make(chan struct{}, connectionChecksAtOnce)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, k := range slices.SortedFunc(maps.Keys(keys), cmpConnKey) {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			r.checkConnection(ctx, es, keys[k], k)
		})
	}
}

func (r *Runner) checkConnection(ctx context.Context, es EngineSandbox, checker ConnectionChecker, k connKey) {
	checkCtx, cancel := context.WithTimeout(ctx, connectionCheckTimeout)
	defer cancel()
	var conn Connection
	var err error
	if sc, ok := checker.(SessionChecker); ok && sc.ChecksBySession() {
		rs, ok := r.sandbox.(ReviewSandbox)
		if !ok {
			return
		}
		conn, err = sc.CheckSession(checkCtx, func(ctx context.Context, args ...string) (*Process, error) {
			return rs.StartReview(ctx, k.person, io.Discard, k.engine, args...)
		})
	} else {
		conn, err = checker.CheckConnection(checkCtx, func(ctx context.Context, stderr bool, args ...string) ([]byte, error) {
			return es.RunEngine(ctx, k.person, k.engine, stderr, args...)
		})
	}
	report := agent.ConnectionReport{Person: k.person, Engine: k.engine, Connected: conn.Connected, Account: conn.Account}
	if conn.Connected {
		report.Login = conn.Login
	} else if conn.Unusable {
		report.Result, report.Note = agent.SignInUnusable, r.programNote(conn.Note)
	}
	if agent.ValidateConnections([]agent.ConnectionReport{report}) != nil {
		report.Account = "" // one the server can't take would refuse the whole heartbeat
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() { // a sign-out or a sign-in that isn't on a plan has no limits
		if !r.signedInLocked(k) {
			delete(r.limits, k)
		}
	}()
	switch { // the host's, whoever's check found it
	case errors.Is(err, ErrProgramMissing):
		r.problems[k.engine] = agent.EngineMissing
	case errors.Is(err, ErrNeedsSetup):
		r.problems[k.engine] = agent.EngineNeedsSetup
	case errors.Is(err, ErrUnsupportedCPU):
		r.problems[k.engine] = agent.EngineBadCPU
	default:
		delete(r.problems, k.engine)
	}
	if err == nil {
		err = agent.ValidateConnections([]agent.ConnectionReport{report})
	}
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("check an engine sign-in", "person", k.person, "engine", k.engine, "err", err)
		}
		if _, failed := errors.AsType[*CheckFailed](err); failed && checkCtx.Err() == nil {
			r.connections[k] = agent.ConnectionReport{Person: k.person, Engine: k.engine, Result: agent.CheckFailed, Note: r.programNote(ProgramLine(err))}
		} else {
			delete(r.connections, k)
		}
		return
	}
	r.connections[k] = report
}

// programNote is a line a program said, redacted and cleaned to show the person it ran for.
func (r *Runner) programNote(line string) string {
	if line == "" {
		return ""
	}
	return agent.ProgramNote(r.redact.string(line))
}

// connectionPageLocked is a heartbeat's page of the people's sign-ins: all of them, or MaxConnectionReports in turns,
// each page going on from the person and engine after the last one, whatever checks changed meanwhile. The caller
// holds r.mu.
func (r *Runner) connectionPageLocked() []agent.ConnectionReport {
	keys := slices.SortedFunc(maps.Keys(r.connections), cmpConnKey)
	if !r.connectionNotes { // an older server: a result it doesn't know would read as signed out
		keys = slices.DeleteFunc(keys, func(k connKey) bool { return r.connections[k].Result != "" })
	}
	n := min(len(keys), agent.MaxConnectionReports)
	start := 0
	if len(keys) > n {
		if start, _ = slices.BinarySearchFunc(keys, r.connectionsNext, cmpConnKey); start == len(keys) {
			start = 0
		}
		r.connectionsNext = keys[(start+n)%len(keys)]
	}
	page := make([]agent.ConnectionReport, 0, n)
	for i := range n {
		page = append(page, r.connections[keys[(start+i)%len(keys)]])
	}
	return page
}

// engineLogins is the sandbox's sign-in terminals, nil when it signs nobody in.
func (r *Runner) engineLogins() EngineLoginSandbox {
	if s, ok := r.sandbox.(EngineLoginSandbox); ok && s.EngineLoginsAvailable() {
		return s
	}
	return nil
}

// terminals is the sandbox's terminals, when the admin's config lets them run.
func (r *Runner) terminals() TerminalSandbox {
	if t, ok := r.sandbox.(TerminalSandbox); ok && t.TerminalsAvailable() {
		return t
	}
	return nil
}

// RegisterRunner registers a runner with a single-use registration token and returns its config to save. Its error is
// sanitized.
func RegisterRunner(ctx context.Context, serverURL, token, name string, maxParallel int, engines []Engine, people []agent.HostUser) (*Config, error) {
	caps := capabilities(maxParallel, engines)
	users := make([]agent.HostUser, 0, len(people))
	for _, p := range people {
		users = append(users, agent.HostUser{ID: p.ID, OSUser: p.OSUser}) // registered in format 2; UIDs follow once a heartbeat confirms 3
	}
	resp, err := Register(ctx, serverURL, &agent.RegisterRequest{Token: token, Name: name, Version: Version, Capabilities: caps, Users: users})
	if err != nil {
		return nil, SanitizeError(err)
	}
	return &Config{URL: serverURL, ID: resp.ID, UUID: resp.UUID, Token: resp.Token, Name: name, MaxParallel: caps.MaxParallel}, nil
}

// Run reports in, sends what a previous run left unacknowledged, and takes turns until ctx ends. Then it stops every
// engine it started and waits for them. Its error is sanitized.
func (r *Runner) Run(ctx context.Context) error {
	if err := r.spool.check(); err != nil {
		return r.redact.sanitizeError(err)
	}
	retiring, err := r.spool.retirement()
	if err != nil {
		return r.redact.sanitizeError(err)
	}
	r.mu.Lock()
	r.retiring, r.retiringKept = retiring, retiring != ""
	r.mu.Unlock()
	if retiring != "" {
		// before Reconcile can forget a record, so every record that goes leaves its tombstone
		if err := r.openRetirement(retiring); err != nil {
			return r.redact.sanitizeError(err)
		}
		if r.retirement != nil && r.retirement.state.Finalized {
			r.log.Info("the server deleted this retired host: everything it held is saved or removed, nothing is left to run", "retirement", retiring)
			return nil
		}
	}
	// before anything reports or acts on them, so a removal a restart cut short is finished first
	if r.sandbox != nil {
		saved, err := r.sandbox.Reconcile(ctx)
		if err != nil {
			r.log.Error("reconcile the workspaces", "err", err)
		}
		for _, s := range saved {
			w := s.Workspace
			r.log.Info("saved a workspace's unsaved work before removing it", "person", w.Person, "repo", w.Repo, "kind", w.Kind, "task", w.Task, "ref", s.Ref)
		}
	}
	if r.saves != nil {
		r.saves.start(ctx) // its steps wait for a heartbeat to confirm protocol 3
		defer r.saves.stop()
	}
	checksCtx, stopChecks := context.WithCancel(ctx)
	checksDone := make(chan struct{})
	go func() {
		defer close(checksDone)
		r.checkConnectionsEvery(checksCtx)
	}()
	installsDone := make(chan struct{})
	go func() {
		defer close(installsDone)
		r.installACPAgents(checksCtx)
	}()
	defer func() {
		stopChecks()
		<-checksDone
		<-installsDone
	}()
	if err := r.heartbeat(ctx); err != nil {
		return r.redact.sanitizeError(err)
	}
	r.recoverSpool(ctx)
	if a := r.apps(); a != nil {
		// stopped after the turns are, as terminals are
		a.SetAppsChanged(r.appsChanged)
		a.StartApps(ctx)
		defer a.StopApps()
		if pb := r.previewBrowser(); pb != nil {
			go func() { // the extension follows with the next heartbeat once the check ends
				pb.CheckPreviewBrowsers(ctx)
				r.beat()
			}()
			pb.StartPictures(ctx, r.serverHost(), r.pictureClosed)
			defer pb.StopPictures()
		}
	}
	if t, logins := r.terminals(), r.engineLogins(); t != nil || logins != nil || r.apps() != nil {
		// stopped after the turns are, the control socket first, then every shell; it also carries the apps' connections
		if t != nil {
			t.StartTerminals(ctx)
		}
		terminalsCtx, stopTerminals := context.WithCancel(ctx)
		controlDone := make(chan struct{})
		go func() {
			defer close(controlDone)
			r.runTerminals(terminalsCtx)
		}()
		defer func() {
			stopTerminals()
			<-controlDone
			if t != nil {
				t.StopTerminals()
			}
		}()
	}
	heartbeat := time.NewTicker(heartbeatEvery)
	defer heartbeat.Stop()
	poll := time.NewTicker(PollEvery)
	defer poll.Stop()
	r.poll(ctx)
	for {
		select {
		case <-ctx.Done():
			r.mu.Lock()
			for _, a := range r.attempts {
				a.cancel()
			}
			r.mu.Unlock()
			r.wg.Wait()
			return nil
		case <-r.retired:
			r.mu.Lock()
			for _, a := range r.attempts {
				a.cancel()
			}
			r.mu.Unlock()
			r.wg.Wait()
			return nil
		case <-heartbeat.C:
			if err := r.heartbeat(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("heartbeat", "err", err)
			}
		case <-r.beatNow:
			if err := r.heartbeat(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("heartbeat", "err", err)
			}
		case <-poll.C:
			r.poll(ctx)
		}
	}
}

func (r *Runner) heartbeat(ctx context.Context) error {
	caps := r.capabilities()
	var people []agent.HostUser
	var all []agent.WorkspaceReport
	var inventory, needsAdmin, clears []InventoryEntry
	var windows []agent.TerminalWindowReport
	var apps []agent.AppReport
	usersUnknown, inventoryErr := false, false
	if t := r.terminals(); t != nil {
		var err error
		if windows, err = t.TerminalWindows(); err != nil {
			r.log.Error("the sandbox's terminal windows, not reported this time", "err", err)
		}
	}
	appsKnown := false
	if a := r.apps(); a != nil {
		var err error
		if apps, err = a.AppReports(ctx); err != nil {
			r.log.Error("the sandbox's apps, not reported this time", "err", err)
		}
		appsKnown = err == nil
	}
	if r.sandbox != nil {
		var err error
		if people, err = r.sandbox.People(); err != nil {
			r.log.Error("the sandbox's people, reported as nobody (as unknown in format 3) until the config can be read", "err", err)
			people, usersUnknown = nil, true
		}
		if all, err = r.sandbox.Workspaces(); err != nil {
			r.log.Error("the sandbox's workspaces, not reported this time", "err", err)
		}
		if inventory, err = r.sandbox.Inventory(); err != nil {
			r.log.Error("the sandbox's inventory, blocked entries not counted this time", "err", err)
			inventoryErr = true
		}
		if cs, ok := r.sandbox.(ClearSandbox); ok && !inventoryErr {
			if clears, err = cs.Clears(ctx, inventory, r.clears); err != nil {
				r.log.Error("the host's admin's clear requests, carried on at the next heartbeat", "err", err)
			}
		}
		for _, e := range inventory {
			if e.NeedsAdmin() {
				needsAdmin = append(needsAdmin, e)
				b := cmp.Or(e.Blocker, &agent.Blocker{Code: agent.BlockerRecoveryRequired})
				r.log.Warn("left for the host's admin", "person", e.Person, "os_user", e.OSUser, "repo", e.Repo, "kind", e.Kind, "task", e.Task,
					"quarantine", e.Quarantine, "blocker", b.Code, "detail", b.Detail)
			}
		}
	}
	r.mu.Lock()
	connections := r.connectionPageLocked() // once, so a report sent again in format 2 carries the same page
	r.mu.Unlock()
	var limits []agent.LimitReport
	limitsPaged := !r.planLimits // an older server refuses them
	// last, in the room left; once, so a report sent again in format 2 carries the same page
	addLimits := func(req *agent.HeartbeatRequest) {
		if !limitsPaged {
			limits, limitsPaged = r.limitPageLocked(time.Now(), heartbeatRoom(req, agent.MaxLimitBytes)), true
		}
		req.Limits = limits
	}
	titleRoom, mcpRoom, checkRoom := r.titleRoom(), r.mcpRoom(), r.modelCheckRoom()
	report := func(format int) *agent.HeartbeatRequest {
		req := &agent.HeartbeatRequest{Version: Version, Capabilities: &caps, Blocked: len(needsAdmin), TitleRoom: titleRoom, MCPRoom: mcpRoom, ModelCheckRoom: checkRoom, ACPAgents: r.acpDigest(), ACPCheckRoom: r.acpCheckRoom()}
		r.mu.Lock()
		defer r.mu.Unlock()
		req.Terminals = r.terminalReportLocked(windows)
		req.Apps, req.AppsAll = r.appReportLocked(apps, appsKnown)
		req.Connections = connections
		if format == agent.ReportFormat3 {
			req.ReportFormat, req.Users, req.UsersUnknown = format, people, usersUnknown
			req.Inventory = r.inventoryLocked(inventory, heartbeatRoom(req, agent.MaxInventoryBytes)) // first: retirement waits on it
			if r.clears {                                                                             // only to a server that said it takes them
				req.Clears = r.clearsWithin(clears, heartbeatRoom(req, maxClearsBytes))
			}
			if r.sandbox != nil && !inventoryErr {
				req.Blockers = r.blockerReport(needsAdmin, heartbeatRoom(req, agent.MaxBlockerReportBytes))
			}
			addLimits(req)
			return req
		}
		for _, p := range people {
			req.Users = append(req.Users, agent.HostUser{ID: p.ID, OSUser: p.OSUser}) // format 2 names no UIDs
		}
		req.Workspaces = r.reportLocked(unbound(all, inventory, inventoryErr))
		addLimits(req)
		return req
	}
	format := agent.ReportFormat2
	if r.protocol >= agent.ReportFormat3 {
		format = agent.ReportFormat3
	}
	beat := r.saves.beginHeartbeat()
	sent := report(format)
	cfg, err := r.client.Heartbeat(ctx, sent)
	if format == agent.ReportFormat3 && refusedReport(err) {
		// a server that can't read format 3, such as one rolled back, refuses it before it can say which protocol
		r.log.Warn("the server refused a format 3 report, sent again in format 2", "err", err)
		r.protocol = agent.ReportFormat2
		r.saves.downgrade()
		sent = report(agent.ReportFormat2)
		cfg, err = r.client.Heartbeat(ctx, sent)
	}
	if err != nil {
		return err
	}
	r.protocol, r.clears, r.connectionNotes, r.planLimits = cfg.Protocol, cfg.Clears, cfg.ConnectionNotes, cfg.PlanLimits
	// the answer's word is taken as one, so no save step starts from a listing a removal it brings overlapped
	done := r.saves.fence()
	defer done()
	r.saves.heartbeatDone(beat, cfg.Protocol) // before anything that can fail, so a downgrade always closes the gate
	if err := r.redact.setAdminRules(cfg.Redact); err != nil {
		return err
	}
	// before the answer's instructions, which may remove a record the retirement must account for
	if err := r.retire(cfg.Retirement); err != nil {
		return err
	}
	r.mu.Lock()
	id := r.retiring
	r.mu.Unlock()
	if id != "" {
		if err := r.openRetirement(id); err != nil {
			return fmt.Errorf("open the host's retirement: %w", err)
		}
	}
	r.closeTerminals(ctx, cfg.CloseTerminals)
	if a := r.apps(); a != nil {
		if cfg.ReservedPorts != nil {
			r.mu.Lock()
			r.reserved = cfg.ReservedPorts
			r.mu.Unlock()
		}
		r.mu.Lock()
		named := r.reserved
		r.mu.Unlock()
		a.SetReservedPorts(r.reservedPorts(named))
		r.mu.Lock()
		ended := r.appsEnded
		r.mu.Unlock()
		r.stopApps(ctx, cfg.StopApps, ended)
	}
	if beforeIntake != nil {
		beforeIntake()
	}
	r.intake(ctx, sent, cfg)
	r.startTitles(ctx, cfg.Titles...)
	r.startMCPJobs(ctx, cfg.MCPJobs...)
	r.startModelChecks(ctx, cfg.ModelServerChecks...)
	if cfg.ACPAgents != nil {
		r.setACPAgents(*cfg.ACPAgents)
	}
	r.startACPChecks(ctx, cfg.ACPChecks...)
	if id == "" {
		return nil
	}
	finalized, err := r.advanceRetirement(ctx)
	if finalized {
		r.retiredOnce.Do(func() { close(r.retired) })
	}
	return err
}

// retire takes the server's word that the host is retiring at once, so it never polls again, and keeps it in the spool,
// trying again on every heartbeat until it is kept, so a restart doesn't poll either.
func (r *Runner) retire(id string) error {
	r.mu.Lock()
	if id != "" && r.retiring == "" {
		r.retiring = id
		r.log.Warn("the server retires this host: it takes no new work, saves or removes what it holds, and then goes", "retirement", id)
	}
	id, kept := r.retiring, r.retiringKept
	r.mu.Unlock()
	if id == "" || kept {
		return nil
	}
	if err := r.spool.saveRetirement(id); err != nil {
		return fmt.Errorf("keep the host's retirement in the spool: %w", err)
	}
	r.mu.Lock()
	r.retiringKept = true
	r.mu.Unlock()
	return nil
}

func (r *Runner) isRetiring() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.retiring != ""
}

// beforeIntake lets a test act between the gate opening and the answer being taken.
var beforeIntake func()

// refusedReport reports whether the server refused a heartbeat for what it reported: too large, or not readable.
func refusedReport(err error) bool {
	e, ok := errors.AsType[*APIError](err)
	return ok && (e.Status == http.StatusRequestEntityTooLarge || e.Status == http.StatusUnprocessableEntity && e.Code == "invalid")
}

// heartbeatMargin is room a heartbeat keeps below the server's limit, for what measuring entries one by one misses.
const heartbeatMargin = 16 * 1024

// heartbeatRoom is how many bytes, up to limit, the heartbeat can still take, within what any server accepts.
func heartbeatRoom(req *agent.HeartbeatRequest, limit int) int {
	b, _ := json.Marshal(req)
	return max(0, min(limit, agent.MaxHeartbeatBytes-len(b)-heartbeatMargin))
}

// reportable is an entry as a report may carry it, its long blocker detail cut on a character boundary, or false for
// one the server would refuse, logged.
func (r *Runner) reportable(e InventoryEntry) (InventoryEntry, bool) {
	if b := e.Blocker; b != nil && len(b.Detail) > agent.MaxBlockerDetail {
		e.Blocker = &agent.Blocker{Code: b.Code, Detail: strings.ToValidUTF8(b.Detail[:agent.MaxBlockerDetail], ""), Since: b.Since}
	}
	if agent.ValidateInventory([]InventoryEntry{e}) != nil {
		r.log.Warn("an inventory entry the server wouldn't take, not reported", "person", e.Person, "repo", e.Repo, "kind", e.Kind, "task", e.Task, "quarantine", e.Quarantine)
		return e, false
	}
	return e, true
}

// maxClearsBytes bounds a heartbeat's clears, as encoded: MaxClears entries fit with room to spare.
const maxClearsBytes = 32 * 1024

// clearsWithin is the first clears that room bytes and the protocol's bound take; the rest wait for a heartbeat after.
func (r *Runner) clearsWithin(clears []InventoryEntry, room int) []InventoryEntry {
	var out []InventoryEntry
	for _, e := range clears {
		if len(out) == agent.MaxClears {
			break
		}
		if e, ok := r.reportable(e); ok {
			out = append(out, e)
			if b, _ := json.Marshal(out); len(b) > room {
				return out[:len(out)-1]
			}
		}
	}
	return out
}

// blockerReport is the first entries needing the host's admin that room bytes and the report's bounds take, and how
// many there are.
func (r *Runner) blockerReport(needsAdmin []InventoryEntry, room int) *agent.BlockerReport {
	report := &agent.BlockerReport{Entries: []InventoryEntry{}, Total: len(needsAdmin)}
	for _, e := range needsAdmin {
		if len(report.Entries) == agent.MaxBlockerEntries {
			break
		}
		if e, ok := r.reportable(e); ok {
			report.Entries = append(report.Entries, e)
			if b, _ := json.Marshal(report); len(b) > room {
				report.Entries = report.Entries[:len(report.Entries)-1]
				break
			}
		}
	}
	return report
}

// inventoryLocked is the inventory to report next, within room bytes, in turns when it is more than one heartbeat
// takes, by entries or by size, so each entry is reported in time. An entry the server would refuse is left out,
// logged, rather than have it refuse the whole report.
func (r *Runner) inventoryLocked(all []InventoryEntry, room int) []InventoryEntry {
	if len(all) == 0 {
		return nil
	}
	from := r.inventoryFrom % len(all)
	var entries []InventoryEntry
	size, taken := 0, 0
	for i := range all {
		e, ok := r.reportable(all[(from+i)%len(all)])
		if !ok {
			taken++
			continue
		}
		n := agent.InventorySize([]InventoryEntry{e})
		if len(entries) == agent.MaxWorkspaces || size+n > room {
			break
		}
		entries, size, taken = append(entries, e), size+n, taken+1
	}
	r.inventoryFrom = (from + taken) % len(all)
	return entries
}

// reportLocked is the workspaces to report next, in turns when there are more than one heartbeat takes, so each is
// asked about in time.
func (r *Runner) reportLocked(all []agent.WorkspaceReport) []agent.WorkspaceReport {
	if len(all) <= agent.MaxWorkspaces {
		return all
	}
	from := r.reportFrom % len(all)
	r.reportFrom = (from + agent.MaxWorkspaces) % len(all)
	return slices.Concat(all[from:], all[:from])[:agent.MaxWorkspaces]
}

// removeWorkspaces removes the workspaces the server says to, unless a turn that may use them runs here.
func (r *Runner) removeWorkspaces(ctx context.Context, remove []agent.WorkspaceRemoval) {
	for _, rm := range remove {
		r.mu.Lock()
		running := r.usingLocked(rm.WorkspaceReport)
		r.mu.Unlock()
		if running {
			continue
		}
		done := r.saves.fence() // it may keep a deleted repo's word on a bound folder
		saved, err := r.sandbox.Cleanup(ctx, rm)
		done()
		if err != nil {
			r.log.Warn("remove a workspace", "repo", rm.Repo, "kind", rm.Kind, "task", rm.Task, "reason", rm.Reason, "err", err)
			continue
		}
		if saved != "" {
			r.log.Info("saved a workspace's unsaved work before removing it", "person", rm.Person, "repo", rm.Repo, "kind", rm.Kind, "task", rm.Task, "reason", rm.Reason, "ref", saved)
		}
		r.saves.poke() // a mirror's save may have waited for this folder
	}
}

// usingLocked reports whether a turn running here may use the workspace: one of its task's, or any of the person's
// in the repo for a project folder.
func (r *Runner) usingLocked(w agent.WorkspaceReport) bool {
	for _, a := range r.attempts {
		if a.lease.Repo.ID == w.Repo && (a.lease.Task == w.Task || w.Kind == agent.WorkspaceProjectFolder && a.lease.CredentialOwner == w.Person) {
			return true
		}
	}
	return false
}

func (r *Runner) poll(ctx context.Context) {
	for {
		r.mu.Lock()
		full := len(r.attempts) >= max(r.cfg.MaxParallel, 1) || r.retiring != ""
		r.mu.Unlock()
		if full || ctx.Err() != nil {
			return
		}
		sent := time.Now() // the lease's time runs from the request, which a slow answer can't stretch
		lease, err := r.client.Poll(ctx, &agent.PollRequest{TitleRoom: r.titleRoom(), MCPRoom: r.mcpRoom(), ModelCheckRoom: r.modelCheckRoom()})
		if err != nil && ctx.Err() == nil {
			r.log.Warn("poll", "err", err)
		}
		if lease == nil {
			return
		}
		if lease.MCPJob != nil {
			r.startMCPJobs(ctx, *lease.MCPJob)
		}
		r.startModelChecks(ctx, lease.ModelServerChecks...)
		if lease.Attempt == "" { // jobs alone
			continue
		}
		if lease.Title != nil {
			r.startTitles(ctx, *lease.Title)
		}
		r.start(ctx, lease, sent, nil)
	}
}

// start runs a leased attempt. A recovered one, which a previous run left, sends its pending events first, and its
// engine resumes its own session instead of starting one.
func (r *Runner) start(ctx context.Context, lease *agent.Lease, sentAt time.Time, recovered *spoolFile) {
	resumed := recovered != nil
	lease.Repo.CloneURL = agent.RepoCloneURL(r.cfg.URL, lease.Repo.Owner, lease.Repo.Name) // the server's is its public URL, which this host may not reach
	for i := range lease.Repos {
		lease.Repos[i].CloneURL = agent.RepoCloneURL(r.cfg.URL, lease.Repos[i].Owner, lease.Repos[i].Name)
	}
	a, err := newAttempt(ctx, r, lease, sentAt, recovered)
	if err != nil {
		r.log.Error("start an attempt", "err", err)
		return
	}
	r.mu.Lock()
	r.attempts[lease.Attempt] = a
	r.mu.Unlock()
	r.wg.Go(func() {
		defer func() {
			r.mu.Lock()
			delete(r.attempts, lease.Attempt)
			r.mu.Unlock()
			r.saves.poke() // a save may have waited for the turn's programs to end
		}()
		a.log.Info("running a turn", "mode", lease.Mode, "engine", lease.Engine, "resumed", resumed)
		a.run(func(ctx context.Context, turn *Turn) (Session, error) {
			engine := r.engineMap()[lease.Engine]
			r.acpStarted(lease.Engine)
			continuer, continues := engine.(Continuer)
			switch {
			case engine == nil:
				return nil, errors.New("this runner has no " + lease.Engine + " engine")
			case resumed && !a.noWorkspace(): // a turn with no workspace kept no session to resume
				return engine.Resume(ctx, turn)
			case turn.Kept != nil && continues:
				return continuer.Continue(ctx, turn)
			case turn.Kept != nil:
				return nil, ErrNoContinue
			}
			return engine.Start(ctx, turn)
		})
		if grant := a.reviewGrant(); grant != nil {
			r.startReview(ctx, lease, grant)
		}
	})
}

// recoverSpool picks up the attempts a previous run of the runner left, renewing first: a fenced one's unacknowledged
// events are dropped, and one that still holds its lease sends them and resumes its engine's session.
func (r *Runner) recoverSpool(ctx context.Context) {
	files, err := r.spool.load()
	if err != nil {
		r.log.Error("read the spool", "err", err)
		return
	}
	for _, f := range files {
		lease := f.Lease
		sent := time.Now()
		_, err := r.client.Renew(ctx, lease.Attempt, &agent.RenewRequest{Gen: lease.Gen, Ack: f.Ack})
		if IsFenced(err) && f.Held != nil && f.Save != nil && f.Save.Built != nil { // a save ends the lease: the server may have taken it
			r.finishSave(ctx, f)
			continue
		}
		if IsFenced(err) {
			r.spool.remove(lease.Attempt)
			continue
		}
		if err != nil {
			r.log.Warn("recover an attempt", "attempt", lease.Attempt, "err", err)
			continue // the spool stays for the next start
		}
		if r.isRetiring() {
			continue // a retiring host resumes no engine; the server stops the turn
		}
		r.start(ctx, &lease, sent, f)
	}
}
