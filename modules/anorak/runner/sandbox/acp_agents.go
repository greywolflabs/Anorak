// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

var _ runner.ACPSandbox = (*UnixUser)(nil)

// ACPAgents reports whether the admin's config lets the host run agents from the ACP list, and whether they run as
// accounts other than the runner's.
func (u *UnixUser) ACPAgents() (allowed, shared bool) {
	return u.cfg.ACPAgents, u.cfg.Mode != ModeAccount
}

// PinnedEngines are the engines with an agent.EnginePin the runner installs when someone connects them: those the admin's
// config names no program for, on a host that runs agents from the ACP list.
func (u *UnixUser) PinnedEngines() []string {
	if !u.cfg.ACPAgents {
		return nil
	}
	var out []string
	for _, e := range agent.Engines() {
		if _, configured := u.cfg.Engines[e.Name]; !configured && !e.FromList {
			if _, ok := agent.EnginePin(e.Name); ok {
				out = append(out, e.Name)
			}
		}
	}
	return out
}

// CPUReady refuses an engine the host's processor can't run.
func (u *UnixUser) CPUReady(engine string) error { return cpuReady(engine) }

// UseACPAgents takes where the runner installed agents from the ACP list, and whom to tell when one's files changed.
func (u *UnixUser) UseACPAgents(installed func(string) (runner.ACPInstall, bool), changed func(string)) {
	u.acpInstalled, u.acpChanged = installed, changed
}

// acpFlags are the launcher's flags that run engine from its install, for an agent from the ACP list the runner
// installed; none for another.
func (u *UnixUser) acpFlags(engine string) []string {
	if u.acpInstalled == nil {
		return nil
	}
	if _, configured := u.cfg.Engines[engine]; configured {
		return nil
	}
	in, ok := u.acpInstalled(engine)
	if !ok {
		return nil
	}
	return []string{"--acp-agent", engine, "--acp-root", in.Root, "--acp-digest", in.Digest}
}

// acpRefused tells the runner when the launcher refused an agent from the ACP list for changed files, which it wraps.
func (u *UnixUser) acpRefused(engine, stderr string, err error) error {
	if err != nil && u.acpChanged != nil && strings.Contains(stderr, runner.ErrAgentChanged.Error()) {
		u.acpChanged(engine)
		return fmt.Errorf("%w: %w", runner.ErrAgentChanged, err)
	}
	return err
}

// StartACPCheck starts an agent installed apart for an admin's check, as the person, as StartReview starts an engine.
func (u *UnixUser) StartACPCheck(ctx context.Context, person int64, stderr io.Writer, engine string, in runner.ACPInstall, args ...string) (*runner.Process, error) {
	if _, err := u.osUser(person); err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrCheckUnmapped, err)
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	acp := []string{"--acp-agent", engine, "--acp-root", in.Root, "--acp-digest", in.Digest}
	return u.startReviewWith(ctx, person, stderr, hex.EncodeToString(id), engine, acp, false, args)
}
