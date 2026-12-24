// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
)

// ACPSandbox is a sandbox whose owner may let it run agents from the ACP list, which the runner installs.
type ACPSandbox interface {
	// ACPAgents reports whether the host's owner lets it run them, and whether they run as other accounts than the
	// runner's, which must then reach the folder they are installed in.
	ACPAgents() (allowed, shared bool)
	// UseACPAgents tells it where an agent from the list is installed, ok false while it isn't, and whom to tell when a
	// launcher finds its installed files changed.
	UseACPAgents(installed func(engine string) (ACPInstall, bool), changed func(engine string))
	// StartACPCheck starts an agent installed apart, for an admin's check of it, as the person, as StartReview starts
	// an engine; ErrCheckUnmapped when the person has no OS user on the host.
	StartACPCheck(ctx context.Context, person int64, stderr io.Writer, engine string, in ACPInstall, args ...string) (*Process, error)
	// PinnedEngines are the engines with an agent.EnginePin it runs from their install when its config names no
	// program for them, and CPUReady refuses one the host's processor can't run.
	PinnedEngines() []string
	CPUReady(engine string) error
}

// ACPInstall is where an agent from the ACP list is installed, and the sha256 of its record there.
type ACPInstall struct{ Root, Digest string }

// ErrAgentChanged is an agent from the ACP list whose installed files a launcher found changed, so it ran nothing.
var ErrAgentChanged = acpinstall.ErrChanged

// ACPHello is what an agent from the ACP list says when a check starts it: its version, the arguments of its program
// that sign a person in on a terminal, when it names them, and its session modes, when it opens a session unasked.
type ACPHello struct {
	Version string
	SignIn  []string
	Modes   []string
}

// ACPHelloer is an engine that can say hello for an admin's check.
type ACPHelloer interface {
	Hello(ctx context.Context, start ProbeStart) (ACPHello, error)
}

var (
	ErrNotACP        = errors.New("the agent didn't answer in ACP")
	ErrCheckUnmapped = errors.New("the person has no OS user on this host")
)

// SessionChecker is an engine that tells whether a person is signed in by having its program open a session, for one
// without a status command.
type SessionChecker interface {
	ChecksBySession() bool
	CheckSession(ctx context.Context, start ProbeStart) (Connection, error)
}

var (
	acpRetry        = 10 * time.Minute // after a download that failed
	acpSessionEvery = 10 * time.Minute // a connection check that opens a session
)

// acpAgents are the agents from the ACP list a host was sent and the state of their installs. Nothing is trusted from an
// earlier run: a restarted host holds no pins until the server sends them again, then reuses an install of the same pin.
type acpAgents struct {
	root, platform string
	shared         bool
	newEngine      func(agent.Engine) Engine
	client         *http.Client
	lim            acpinstall.Limits

	mu     sync.Mutex
	digest string // of the pins the server sent since the runner started
	states map[string]*acpState
	gone   map[string]bool // removed, their folders still to sweep
	// pinned are the engines installed from their agent.EnginePin under pinRoot, which the server's pins never change
	pinned  map[string]*acpState
	pinRoot string
	wake    chan struct{}
	checks  chan struct{} // held by the check that runs
}

type acpState struct {
	pin       agent.ACPAgent
	problem   string // agent.EngineInstalling and the others, empty once installed
	install   ACPInstall
	failed    time.Time
	purge     bool // its install was found changed: removed before installing again
	probe     bool // a pinned engine whose install a restarted host may reuse
	checked   time.Time
	sessionAt map[int64]time.Time
}

// WithACPAgents makes the runner run agents from the ACP list, which the server sends it, when its sandbox's owner lets
// it; newEngine makes each one's engine.
func (r *Runner) WithACPAgents(newEngine func(agent.Engine) Engine) *Runner {
	sb, ok := r.sandbox.(ACPSandbox)
	if !ok {
		return r
	}
	allowed, shared := sb.ACPAgents()
	if !allowed {
		return r
	}
	r.acp = &acpAgents{
		root: cmp.Or(r.cfg.ACPAgentsDir, filepath.Join(filepath.Dir(r.cfg.SpoolDir), "acp-agents")), platform: acpinstall.Platform(), shared: shared, newEngine: newEngine,
		client: acpinstall.Client(), lim: acpinstall.DefaultLimits, states: map[string]*acpState{}, gone: map[string]bool{}, wake: make(chan struct{}, 1), checks: make(chan struct{}, agent.MaxACPChecks), pinned: map[string]*acpState{},
	}
	r.acp.usePinnedEngines(sb)
	sb.UseACPAgents(r.acp.installed, r.acpChanged)
	return r
}

// acpDigest is what the heartbeat says the host holds.
func (r *Runner) acpDigest() string {
	if r.acp == nil {
		return ""
	}
	r.acp.mu.Lock()
	defer r.acp.mu.Unlock()
	return r.acp.digest
}

// setACPAgents takes the pins the server sent: new and changed ones are installed, removed ones go.
func (r *Runner) setACPAgents(pins []agent.ACPAgent) {
	if r.acp == nil {
		return
	}
	if err := agent.ValidateACPAgents(pins); err != nil {
		r.log.Warn("the server sent agents from the ACP list the host can't take", "err", err)
		return
	}
	m := r.acp
	m.mu.Lock()
	m.digest = agent.ACPAgentsDigest(pins)
	next := map[string]*acpState{}
	for _, pin := range pins {
		if s := m.states[pin.ID]; s != nil && agent.ACPAgentsDigest([]agent.ACPAgent{s.pin}) == agent.ACPAgentsDigest([]agent.ACPAgent{pin}) {
			next[pin.ID] = s
			continue
		}
		next[pin.ID] = &acpState{pin: pin, problem: agent.EngineInstalling, sessionAt: map[int64]time.Time{}}
		delete(m.gone, pin.ID)
	}
	for id := range m.states {
		if next[id] == nil {
			m.gone[id] = true
		}
	}
	m.states = next
	m.mu.Unlock()
	agent.SetACPAgents(pins, m.platform)
	engines := maps.Clone(r.base)
	for _, pin := range pins {
		engines[pin.ID] = m.newEngine(pin.Engine(m.platform))
	}
	r.engines.Store(&engines)
	m.poke()
	r.beat()
}

func (m *acpAgents) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// installed is where an agent is installed, for the sandbox.
func (m *acpAgents) installed(engine string) (ACPInstall, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := cmp.Or(m.states[engine], m.pinned[engine])
	if s == nil || s.problem != "" {
		return ACPInstall{}, false
	}
	return s.install, true
}

// acpChanged blocks an agent whose installed files a launcher found changed, until a new revision of its pin.
func (r *Runner) acpChanged(engine string) {
	m := r.acp
	m.mu.Lock()
	if s := m.states[engine]; s != nil && s.problem == "" {
		s.problem, s.install, s.purge = agent.EngineBlocked, ACPInstall{}, true
		r.log.Warn("an agent from the ACP list changed its installed files: blocked until an admin tries again", "agent", engine)
	} else if s := m.pinned[engine]; s != nil && s.problem == "" {
		s.problem, s.install, s.purge = agent.EngineInstallFailed, ACPInstall{}, true
		r.log.Warn("an engine's pinned install changed its files: installed again when someone connects it", "engine", engine)
	}
	m.mu.Unlock()
	m.poke()
	r.beat()
}

// acpProblem is why the host can't run an agent from the list yet, and when it last checked its files before a start;
// both empty for an engine of Anorak's own.
func (r *Runner) acpProblem(engine string) (string, time.Time) {
	if r.acp == nil {
		return "", time.Time{}
	}
	r.acp.mu.Lock()
	defer r.acp.mu.Unlock()
	if s := cmp.Or(r.acp.states[engine], r.acp.pinned[engine]); s != nil {
		return s.problem, s.checked
	}
	return "", time.Time{}
}

// acpPending reports whether engine is an agent from the list, or a pinned engine, that isn't installed now.
func (r *Runner) acpPending(engine string) bool {
	p, _ := r.acpProblem(engine)
	return p != ""
}

// acpStarted notes that a turn's start checks the agent's files now.
func (r *Runner) acpStarted(engine string) {
	if r.acp == nil {
		return
	}
	r.acp.mu.Lock()
	defer r.acp.mu.Unlock()
	if s := cmp.Or(r.acp.states[engine], r.acp.pinned[engine]); s != nil {
		s.checked = time.Now()
	}
}

// acpSessionDue reports whether a connection check that opens a session is due for the person: once every
// acpSessionEvery, and at once when asked again after a sign-in terminal ended. It counts the check as made.
func (r *Runner) acpSessionDue(k connKey, recheck bool) bool {
	if r.acp == nil {
		return true
	}
	r.acp.mu.Lock()
	defer r.acp.mu.Unlock()
	s := r.acp.states[k.engine]
	if s == nil {
		return true
	}
	if !recheck && time.Since(s.sessionAt[k.person]) < acpSessionEvery {
		return false
	}
	s.sessionAt[k.person] = time.Now()
	return true
}

// installACPAgents installs the pins as they come, one at a time, tries failed downloads again, and sweeps what's gone.
func (r *Runner) installACPAgents(ctx context.Context) {
	if r.acp == nil {
		return
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		r.acpRound(ctx)
		select {
		case <-ctx.Done():
			return
		case <-r.acp.wake:
		case <-tick.C:
		}
	}
}

func (r *Runner) acpRound(ctx context.Context) {
	r.pinnedRound(ctx)
	m := r.acp
	m.mu.Lock()
	gone := slices.Sorted(maps.Keys(m.gone))
	var todo []agent.ACPAgent
	var purge []string
	for _, id := range slices.Sorted(maps.Keys(m.states)) {
		s := m.states[id]
		if s.purge {
			purge = append(purge, id)
			s.purge = false
		}
		if s.problem == agent.EngineInstalling || s.problem == agent.EngineInstallFailed && time.Since(s.failed) >= acpRetry {
			todo = append(todo, s.pin)
		}
	}
	m.mu.Unlock()
	for _, id := range gone {
		if err := acpinstall.Sweep(m.root, id, true); err != nil {
			r.log.Warn("remove an agent from the ACP list", "agent", id, "err", err)
			continue
		}
		m.mu.Lock()
		if m.states[id] == nil {
			delete(m.gone, id)
		}
		m.mu.Unlock()
	}
	for _, id := range purge {
		_ = acpinstall.Sweep(m.root, id, true) // what's held now goes with a later sweep
	}
	for _, pin := range todo {
		if ctx.Err() != nil {
			return
		}
		digest, err := r.acpInstall(ctx, pin)
		m.mu.Lock()
		s := m.states[pin.ID]
		if s == nil || s.pin.Revision != pin.Revision || s.pin.Version != pin.Version {
			m.mu.Unlock()
			continue // changed meanwhile: the next round installs that
		}
		switch {
		case err == nil:
			s.problem, s.install = "", ACPInstall{Root: m.root, Digest: digest}
		case errors.Is(err, acpinstall.ErrMismatch):
			s.problem = agent.EngineBlocked
		case errors.Is(err, acpinstall.ErrNoDownload):
			s.problem = agent.EngineNoDownload
		default:
			s.problem, s.failed = agent.EngineInstallFailed, time.Now()
		}
		m.mu.Unlock()
		if err != nil {
			r.log.Warn("install an agent from the ACP list", "agent", pin.ID, "version", pin.Version, "err", err)
		} else {
			_ = acpinstall.Sweep(m.root, pin.ID, false)
		}
		r.beat()
	}
}

// acpInstall reuses an install of the very same pin, or installs it.
func (r *Runner) acpInstall(ctx context.Context, pin agent.ACPAgent) (string, error) {
	m := r.acp
	if err := os.MkdirAll(m.root, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(m.root, 0o755); err != nil {
		return "", err
	}
	if m.shared {
		if err := reachable(m.root); err != nil {
			return "", err
		}
	}
	if digest, ok := acpinstall.Reuse(m.root, pin, m.platform); ok {
		return digest, nil
	}
	return acpinstall.Install(ctx, m.client, m.root, pin, m.platform, m.lim)
}

// reachable checks every account can pass through each folder down to dir, as the people's agents run as theirs.
func reachable(dir string) error {
	for p := dir; ; p = filepath.Dir(p) {
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		if st.Mode().Perm()&0o001 == 0 {
			return fmt.Errorf("the people's accounts can't reach %s, where agents from the ACP list are installed: it needs o+x", p)
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}
