// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/user"
	"slices"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// engineSigns reports whether engine-login runs the action for the engine, from the engine list alone: the server names
// just the engine and the action.
func engineSigns(engine, action string) bool {
	e, _ := agent.EngineByName(engine)
	return e.Signs(action)
}

// EngineLoginsAvailable reports whether the admin's config names a program for an engine the sandbox signs in to, or
// the runner installs one when someone connects it.
func (u *UnixUser) EngineLoginsAvailable() bool {
	for _, name := range slices.Concat(slices.Collect(maps.Keys(u.cfg.Engines)), u.PinnedEngines()) {
		if engineSigns(name, agent.EngineLogin) {
			return true
		}
	}
	return false
}

// OpenEngineLogin runs the engine's own sign-in, or sign-out, for the person on a terminal of rows by cols, as the OS
// user the admin's config maps them to, and carries it as an attachment, which closing ends with the program.
func (u *UnixUser) OpenEngineLogin(ctx context.Context, req runner.EngineLoginOpen) (runner.Terminal, error) {
	c, err := LoadAdminConfig(u.configPath)
	if err != nil {
		return nil, err
	}
	osUser, err := c.OSUser(req.Person)
	if err == nil {
		_, err = user.Lookup(osUser)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrTerminalUnmapped, err)
	}
	acp := u.acpFlags(req.Engine)
	if c.Engines[req.Engine] == "" && acp == nil || !engineSigns(req.Engine, req.Action) {
		return nil, fmt.Errorf("the sandbox has no %s for engine %q", req.Action, req.Engine)
	}
	attachCtx, cancel := context.WithCancel(ctx)
	flags := append([]string{"--runner-pid", strconv.Itoa(os.Getpid()), "--rows", strconv.Itoa(req.Rows), "--cols", strconv.Itoa(req.Cols)}, acp...)
	cmd := u.command(attachCtx, osUser, req.Person, "engine-login", append(flags, "--", req.Engine, req.Action)...)
	a, err := startAttachment("engine-login", cmd, cancel, func(*TerminalAttachment) {})
	if err != nil {
		return nil, err
	}
	return a, nil
}
