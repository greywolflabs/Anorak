// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"fmt"
	"io"
	"strings"

	"gitea.dev/modules/anorak/runner"
)

// OneShot makes a one-shot call in one print-mode call of the CLI: none of its tools, skills or the account's MCP
// servers, no settings file (so no hooks or plugins; --bare would also drop the subscription sign-in), nothing kept on
// disk, the message on standard input.
func (e *Engine) OneShot(ctx context.Context, ws runner.Workspace, call *runner.OneShot) (string, error) {
	args := []string{
		"-p", "--output-format", "text", "--system-prompt", call.System,
		"--tools", "", "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands",
		"--no-session-persistence", "--permission-mode", "manual",
		"--model=" + call.Model, // one argument, so a value can never read as a flag
	}
	if call.Effort != "" {
		args = append(args, "--effort="+call.Effort)
	}
	proc, err := ws.Start(ctx, io.Discard, Name, args...)
	if err != nil {
		return "", err
	}
	cancel := context.AfterFunc(ctx, func() { // a child that keeps the output open can't hold the read past the call
		_ = proc.Stop()
		_ = proc.Stdout.Close()
	})
	defer cancel()
	go func() {
		_, _ = io.WriteString(proc.Stdin, call.Text+"\n")
		_ = proc.Stdin.Close()
	}()
	out, readErr := io.ReadAll(io.LimitReader(proc.Stdout, int64(call.Limit)))
	long := readErr == nil && len(out) == call.Limit
	if readErr != nil || long {
		_ = proc.Stop()
	}
	waitErr := proc.Wait()
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case long: // stopped for it
		return "", runner.ErrAnswerLong
	case readErr != nil:
		return "", fmt.Errorf("read the CLI's answer: %w", readErr)
	case waitErr != nil:
		return "", fmt.Errorf("the CLI failed: %w", waitErr) // its exit status, never its output
	}
	return strings.TrimSpace(string(out)), nil
}
