// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
)

// enginePinsDir holds the installs of engines' agent.EnginePin under the ACP root, a name no list agent's id can take.
const enginePinsDir = "_engines"

// usePinnedEngines takes the engines of Anorak's own the sandbox runs from their agent.EnginePin, installed only when
// someone connects one: kept apart from the list's agents, whose pins the server sends and replaces.
func (m *acpAgents) usePinnedEngines(sb ACPSandbox) {
	m.pinRoot = filepath.Join(m.root, enginePinsDir)
	for _, engine := range sb.PinnedEngines() {
		pin, ok := agent.EnginePin(engine)
		if !ok {
			continue
		}
		s := &acpState{pin: pin, problem: agent.EngineNotInstalled, probe: true}
		if _, ok := pin.Downloads[m.platform]; !ok {
			s.problem, s.probe = agent.EngineNoDownload, false
		} else if sb.CPUReady(engine) != nil {
			s.problem, s.probe = agent.EngineBadCPU, false
		}
		m.pinned[engine] = s
	}
}

// connectPinned starts the install of a pinned engine someone connects while it isn't installed, once however often
// they ask, and reports whether it is installing now.
func (r *Runner) connectPinned(engine string) bool {
	if r.acp == nil {
		return false
	}
	m := r.acp
	m.mu.Lock()
	s := m.pinned[engine]
	start := s != nil && (s.problem == agent.EngineNotInstalled || s.problem == agent.EngineInstallFailed)
	if start {
		s.problem, s.probe = agent.EngineInstalling, false
	}
	installing := s != nil && s.problem == agent.EngineInstalling
	m.mu.Unlock()
	if start {
		m.poke()
		r.beat()
	}
	return installing
}

// pinnedRound reuses the installs a restarted host finds and installs the pinned engines someone connected.
func (r *Runner) pinnedRound(ctx context.Context) {
	m := r.acp
	m.mu.Lock()
	var probe, todo, purge, sweep []string
	for _, engine := range slices.Sorted(maps.Keys(m.pinned)) {
		s := m.pinned[engine]
		if s.problem == "" {
			sweep = append(sweep, engine) // older revisions a launcher held until now
		}
		switch {
		case s.probe:
			probe = append(probe, engine)
			s.probe = false
		case s.problem == agent.EngineInstalling:
			todo = append(todo, engine)
		}
		if s.purge {
			purge = append(purge, engine)
			s.purge = false
		}
	}
	m.mu.Unlock()
	for _, engine := range purge {
		_ = acpinstall.Sweep(m.pinRoot, engine, true) // what's held now goes with a later sweep
	}
	for _, engine := range sweep {
		_ = acpinstall.Sweep(m.pinRoot, engine, false)
	}
	for _, engine := range probe {
		if digest, ok := acpinstall.ReuseEngine(m.pinRoot, engine, m.platform); ok {
			r.pinnedDone(engine, digest, nil)
		}
	}
	for _, engine := range todo {
		if ctx.Err() != nil {
			return
		}
		digest, err := r.pinnedInstall(ctx, engine)
		r.pinnedDone(engine, digest, err)
	}
}

func (r *Runner) pinnedInstall(ctx context.Context, engine string) (string, error) {
	m := r.acp
	if err := os.MkdirAll(m.pinRoot, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(m.pinRoot, 0o755); err != nil {
		return "", err
	}
	if m.shared {
		if err := reachable(m.pinRoot); err != nil {
			return "", err
		}
	}
	if digest, ok := acpinstall.ReuseEngine(m.pinRoot, engine, m.platform); ok {
		return digest, nil
	}
	return acpinstall.InstallEngine(ctx, m.client, m.pinRoot, engine, m.platform, m.lim)
}

func (r *Runner) pinnedDone(engine, digest string, err error) {
	m := r.acp
	m.mu.Lock()
	if s := m.pinned[engine]; s != nil {
		switch {
		case err == nil:
			s.problem, s.install = "", ACPInstall{Root: m.pinRoot, Digest: digest}
		case errors.Is(err, acpinstall.ErrNoDownload):
			s.problem = agent.EngineNoDownload
		default:
			s.problem = agent.EngineInstallFailed // until someone connects it again
		}
	}
	m.mu.Unlock()
	if err != nil {
		r.log.Warn("install an engine's pinned download", "engine", engine, "err", err)
	} else {
		_ = acpinstall.Sweep(m.pinRoot, engine, false)
	}
	r.recheckAll(engine)
	r.beat()
}

// recheckAll asks every person's sign-in to the engine again at once, as after its install.
func (r *Runner) recheckAll(engine string) {
	people, err := r.sandbox.People()
	if err != nil {
		return
	}
	r.mu.Lock()
	for _, p := range people {
		r.rechecks[connKey{person: p.ID, engine: engine}] = true
	}
	r.mu.Unlock()
	select {
	case r.recheckNow <- struct{}{}:
	default:
	}
}
