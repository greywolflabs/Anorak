// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/jsonrpc"
)

var helloSessionTimeout = 30 * time.Second // of a check's time, for a session it may open without a sign-in

// Hello starts the agent as start runs it and asks it in ACP for its version and how a terminal signs a person in, then
// tries to open a session for its modes, which an agent waiting for a sign-in doesn't answer: what an admin's check of
// an agent from the ACP list shows before it is allowed.
func (e *Engine) Hello(ctx context.Context, start runner.ProbeStart) (runner.ACPHello, error) {
	var out runner.ACPHello
	proc, err := start(ctx, e.Spec.ACP.Args...)
	if err != nil {
		return out, err
	}
	conn := jsonrpc.NewConn(proc.Stdin, proc.Stdout, nil, jsonrpc.Options{Name: e.Spec.Name})
	defer func() {
		_ = conn.Close()
		_ = proc.Stop()
		_ = proc.Wait()
	}()
	go func() {
		for range conn.Notifications() {
		}
	}()
	var init InitializeResult
	if err := conn.Call(ctx, MethodInitialize, &InitializeParams{
		ProtocolVersion: ProtocolVersion, ClientInfo: Implementation{Name: "Anorak", Title: "Anorak", Version: e.ClientVersion},
	}, &init); err != nil {
		return out, fmt.Errorf("%w: %w", runner.ErrNotACP, err)
	}
	if init.ProtocolVersion != ProtocolVersion {
		return out, fmt.Errorf("%w: %s speaks ACP version %d, not %d", runner.ErrNotACP, e.Spec.Display, init.ProtocolVersion, ProtocolVersion)
	}
	if init.AgentInfo != nil {
		out.Version = init.AgentInfo.Version
	}
	for i := range init.AuthMethods {
		if args, ok := init.AuthMethods[i].TerminalArgs(); ok {
			out.SignIn = args
			break
		}
	}
	if !filepath.IsAbs(proc.Dir) {
		return out, nil
	}
	sctx, cancel := context.WithTimeout(ctx, helloSessionTimeout)
	defer cancel()
	var res SessionResult
	if conn.Call(sctx, MethodSessionNew, &SessionParams{Cwd: proc.Dir, MCPServers: []any{}}, &res) != nil || res.SessionID == "" {
		return out, nil // most agents wait for a sign-in first
	}
	defer forget(conn, &init, res.SessionID)
	if o := optionIn(res.ConfigOptions, CategoryMode, "mode"); o != nil {
		out.Modes = o.Values()
	} else if res.Modes != nil {
		for _, m := range res.Modes.AvailableModes {
			out.Modes = append(out.Modes, m.ID)
		}
	}
	return out, nil
}
