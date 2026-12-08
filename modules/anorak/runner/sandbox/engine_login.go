// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// engineLoginArgs are the engines' own sign-in and sign-out commands, the only ones engine-login runs: the server names
// just the engine and the action.
var engineLoginArgs = map[string]map[string][]string{
	"claude": {agent.EngineLogin: {"auth", "login"}, agent.EngineLogout: {"auth", "logout"}},
	"codex":  {agent.EngineLogin: {"login", "--device-auth"}, agent.EngineLogout: {"logout"}},
}

// EngineLoginsAvailable reports whether the admin's config names a program for an engine the sandbox signs in to.
func (u *UnixUser) EngineLoginsAvailable() bool {
	for name := range u.cfg.Engines {
		if engineLoginArgs[name] != nil {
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
	if c.Engines[req.Engine] == "" || engineLoginArgs[req.Engine][req.Action] == nil {
		return nil, fmt.Errorf("the sandbox has no %s for engine %q", req.Action, req.Engine)
	}
	attachCtx, cancel := context.WithCancel(ctx)
	cmd := u.command(attachCtx, osUser, req.Person, "engine-login", "--runner-pid", strconv.Itoa(os.Getpid()),
		"--rows", strconv.Itoa(req.Rows), "--cols", strconv.Itoa(req.Cols), "--", req.Engine, req.Action)
	a, err := startAttachment("engine-login", cmd, cancel, func(*TerminalAttachment) {})
	if err != nil {
		return nil, err
	}
	return a, nil
}
