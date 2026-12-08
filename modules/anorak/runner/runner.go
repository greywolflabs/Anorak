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
	"time"

	"gitea.dev/modules/anorak/agent"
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
	engines map[string]Engine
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
	// protocol is the one the last heartbeat's answer confirmed, which picks the next report's format.
	protocol int
	// retiring is the host's retirement, once the server said so: it takes no new work and finishes what it holds.
	// retiringKept is whether the spool keeps it yet; until then every heartbeat tries again.
	retiring     string
	retiringKept bool
	retirement   *retirement                        // its inventory, once the sandbox keeps one; the heartbeat's goroutine only
	retired      chan struct{}                      // closed once the server deleted the host
	connections  map[connKey]agent.ConnectionReport // the people's engine sign-ins as last checked
	models       map[string]*engineModels           // what each engine's program listed, by its name
	signingIn    map[connKey]bool                   // sign-in terminals open
	rechecks     map[connKey]bool                   // sign-ins to check again at once, as one just ended
	recheckNow   chan struct{}                      // has a value while rechecks may wait
	beatNow      chan struct{}                      // has a value while a heartbeat should go at once
	// connectionsNext is the sign-in the next heartbeat's page starts at, or after
	connectionsNext connKey
	retiredOnce     sync.Once
	wg              sync.WaitGroup
	reviewSlot      chan struct{} // held by the one background memory review that runs
	titleSlot       chan struct{} // held by the one title job that runs
	mcpSlot         chan struct{} // held by the one MCP job that runs
}

// New makes a runner. Its log, written to logOut, is sanitized like everything else it sends.
func New(cfg *Config, engines []Engine, logOut io.Writer) *Runner {
	r := &Runner{
		cfg: cfg, client: NewClient(cfg.URL, cfg.UUID, cfg.Token), engines: map[string]Engine{}, redact: newRedactor(), connections: map[connKey]agent.ConnectionReport{}, models: map[string]*engineModels{},
		signingIn: map[connKey]bool{}, rechecks: map[connKey]bool{}, recheckNow: make(chan struct{}, 1), beatNow: make(chan struct{}, 1),
		spool: &spool{dir: cfg.SpoolDir}, attempts: map[string]*attempt{}, retired: make(chan struct{}), reviewSlot: make(chan struct{}, 1), titleSlot: make(chan struct{}, 1), mcpSlot: make(chan struct{}, 1),
	}
	r.log = slog.New(slog.NewTextHandler(&logWriter{r: r.redact, out: logOut}, nil))
	for _, e := range engines {
		r.engines[e.Info().Name] = e
	}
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
	engines := make([]Engine, 0, len(r.engines))
	for _, name := range slices.Sorted(maps.Keys(r.engines)) { // in the same order every time, so the server sees no change
		engines = append(engines, r.engines[name])
	}
	c := capabilities(r.cfg.MaxParallel, engines)
	r.withModels(c.Engines)
	if r.saves != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionSaveIntake)
	}
	if _, ok := r.sandbox.(RetirementSandbox); ok {
		c.Extensions = append(c.Extensions, agent.ExtensionRetirementInventory)
	}
	if r.terminals() != nil {
		c.Extensions = append(c.Extensions, agent.ExtensionTerminals)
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
	c.Extensions = append(c.Extensions, agent.ExtensionReviewTurns, agent.ExtensionReviewFixes, agent.ExtensionFirstTurnAttachments, agent.ExtensionNodeTurns, agent.ExtensionNodeMCPTools, agent.ExtensionAgentInstructions)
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
	listing := make(chan struct{}, 1)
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
	r.checkConnections(ctx)
	listModels(true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.checkConnections(ctx)
			listModels(true)
		case <-r.recheckNow:
			r.recheckConnections(ctx)
			listModels(false)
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
		if checker, ok := r.engines[k.engine].(ConnectionChecker); ok {
			r.checkConnection(ctx, es, checker, k)
		}
	}
	r.beat()
}

// checkConnections asks each engine that can tell, as each person the sandbox maps, whether they are signed in, a few
// at a time, and keeps each answer for the heartbeats as it comes. A check that fails drops the person's report,
// which says nothing, and people the sandbox no longer maps are dropped too.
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
	keys := map[connKey]ConnectionChecker{}
	for _, p := range people {
		for name, e := range r.engines {
			if checker, ok := e.(ConnectionChecker); ok {
				keys[connKey{p.ID, name}] = checker
			}
		}
	}
	r.mu.Lock()
	maps.DeleteFunc(r.connections, func(k connKey, _ agent.ConnectionReport) bool { return keys[k] == nil })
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
	conn, err := checker.CheckConnection(checkCtx, func(ctx context.Context, stderr bool, args ...string) ([]byte, error) {
		return es.RunEngine(ctx, k.person, k.engine, stderr, args...)
	})
	report := agent.ConnectionReport{Person: k.person, Engine: k.engine, Connected: conn.Connected, Account: conn.Account}
	if conn.Connected {
		report.Login = conn.Login
	}
	if agent.ValidateConnections([]agent.ConnectionReport{report}) != nil {
		report.Account = "" // one the server can't take would refuse the whole heartbeat
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		err = agent.ValidateConnections([]agent.ConnectionReport{report})
	}
	if err != nil {
		delete(r.connections, k)
		if ctx.Err() == nil {
			r.log.Warn("check an engine sign-in", "person", k.person, "engine", k.engine, "err", err)
		}
		return
	}
	r.connections[k] = report
}

// connectionPageLocked is a heartbeat's page of the people's sign-ins: all of them, or MaxConnectionReports in turns,
// each page going on from the person and engine after the last one, whatever checks changed meanwhile. The caller
// holds r.mu.
func (r *Runner) connectionPageLocked() []agent.ConnectionReport {
	keys := slices.SortedFunc(maps.Keys(r.connections), cmpConnKey)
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
	defer func() {
		stopChecks()
		<-checksDone
	}()
	if err := r.heartbeat(ctx); err != nil {
		return r.redact.sanitizeError(err)
	}
	r.recoverSpool(ctx)
	if t, logins := r.terminals(), r.engineLogins(); t != nil || logins != nil {
		// stopped after the turns are, the control socket first, then every shell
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
	var inventory []InventoryEntry
	var blocked int
	var windows []agent.TerminalWindowReport
	usersUnknown, inventoryErr := false, false
	if t := r.terminals(); t != nil {
		var err error
		if windows, err = t.TerminalWindows(); err != nil {
			r.log.Error("the sandbox's terminal windows, not reported this time", "err", err)
		}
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
		for _, e := range inventory {
			if e.NeedsAdmin() {
				if e.Kind != agent.WorkspaceMirror { // the count is of folders the host couldn't safely recover
					blocked++
				}
				b := cmp.Or(e.Blocker, &agent.Blocker{Code: agent.BlockerRecoveryRequired})
				r.log.Warn("left for the host's admin", "person", e.Person, "os_user", e.OSUser, "repo", e.Repo, "kind", e.Kind, "task", e.Task,
					"quarantine", e.Quarantine, "blocker", b.Code, "detail", b.Detail)
			}
		}
	}
	r.mu.Lock()
	connections := r.connectionPageLocked() // once, so a report sent again in format 2 carries the same page
	r.mu.Unlock()
	titleRoom, mcpRoom := r.titleRoom(), r.mcpRoom()
	report := func(format int) *agent.HeartbeatRequest {
		req := &agent.HeartbeatRequest{Version: Version, Capabilities: &caps, Blocked: blocked, TitleRoom: titleRoom, MCPRoom: mcpRoom}
		r.mu.Lock()
		defer r.mu.Unlock()
		req.Terminals = r.terminalReportLocked(windows)
		req.Connections = connections
		if format == agent.ReportFormat3 {
			req.ReportFormat, req.Users, req.UsersUnknown = format, people, usersUnknown
			req.Inventory = r.inventoryLocked(inventory)
			return req
		}
		for _, p := range people {
			req.Users = append(req.Users, agent.HostUser{ID: p.ID, OSUser: p.OSUser}) // format 2 names no UIDs
		}
		req.Workspaces = r.reportLocked(unbound(all, inventory, inventoryErr))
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
	r.protocol = cfg.Protocol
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
	if beforeIntake != nil {
		beforeIntake()
	}
	r.intake(ctx, sent, cfg)
	r.startTitles(ctx, cfg.Titles...)
	r.startMCPJobs(ctx, cfg.MCPJobs...)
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

// inventoryLocked is the inventory to report next, in turns when it is more than one heartbeat takes, by entries or
// by size, so each entry is reported in time. An entry the server would refuse is left out, logged, rather than have
// it refuse the whole report; a long blocker detail is cut on a character boundary.
func (r *Runner) inventoryLocked(all []InventoryEntry) []InventoryEntry {
	if len(all) == 0 {
		return nil
	}
	from := r.inventoryFrom % len(all)
	var entries []InventoryEntry
	size, taken := 0, 0
	for i := range all {
		e := all[(from+i)%len(all)]
		if b := e.Blocker; b != nil && len(b.Detail) > agent.MaxBlockerDetail {
			e.Blocker = &agent.Blocker{Code: b.Code, Detail: strings.ToValidUTF8(b.Detail[:agent.MaxBlockerDetail], ""), Since: b.Since}
		}
		if agent.ValidateInventory([]InventoryEntry{e}) != nil {
			r.log.Warn("an inventory entry the server wouldn't take, not reported", "person", e.Person, "repo", e.Repo, "kind", e.Kind, "task", e.Task, "quarantine", e.Quarantine)
			taken++
			continue
		}
		n := agent.InventorySize([]InventoryEntry{e})
		if len(entries) == agent.MaxWorkspaces || size+n > agent.MaxInventoryBytes {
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
		lease, err := r.client.Poll(ctx, &agent.PollRequest{TitleRoom: r.titleRoom(), MCPRoom: r.mcpRoom()})
		if err != nil && ctx.Err() == nil {
			r.log.Warn("poll", "err", err)
		}
		if lease == nil {
			return
		}
		if lease.MCPJob != nil {
			r.startMCPJobs(ctx, *lease.MCPJob)
		}
		if lease.Attempt == "" { // an MCP job alone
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
			engine := r.engines[lease.Engine]
			switch {
			case engine == nil:
				return nil, errors.New("this runner has no " + lease.Engine + " engine")
			case resumed && !a.noWorkspace(): // a turn with no workspace kept no session to resume
				return engine.Resume(ctx, turn)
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
