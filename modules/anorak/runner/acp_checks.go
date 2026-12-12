// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
)

// acpCheckRoom is 1 when the host runs agents from the ACP list and no check of one runs.
func (r *Runner) acpCheckRoom() int {
	if r.acp == nil || len(r.acp.checks) == cap(r.acp.checks) {
		return 0
	}
	return 1
}

// startACPChecks runs the checks the server handed out, each in the background, and gives back those it has no room for.
func (r *Runner) startACPChecks(ctx context.Context, checks ...agent.ACPCheck) {
	for _, c := range checks {
		if r.acp == nil {
			r.sendACPCheckResult(ctx, c.ID, &agent.ACPCheckResult{ClaimGen: c.ClaimGen, Busy: true})
			continue
		}
		select {
		case r.acp.checks <- struct{}{}:
		default:
			r.sendACPCheckResult(ctx, c.ID, &agent.ACPCheckResult{ClaimGen: c.ClaimGen, Busy: true})
			continue
		}
		r.wg.Go(func() {
			defer func() { <-r.acp.checks }()
			res := r.runACPCheck(ctx, c)
			res.ClaimGen = c.ClaimGen
			r.sendACPCheckResult(ctx, c.ID, &res)
		})
	}
}

// runACPCheck installs the candidate apart from the pinned agents, starts it as the admin who asked and says hello to
// it in ACP, then removes it.
func (r *Runner) runACPCheck(ctx context.Context, c agent.ACPCheck) agent.ACPCheckResult {
	m := r.acp
	ctx, cancel := context.WithDeadline(ctx, c.ExpiresAt)
	defer cancel()
	res := agent.ACPCheckResult{Platform: m.platform}
	sb, ok := r.sandbox.(ACPSandbox)
	if !ok {
		res.Problem = agent.ACPCheckFailed
		return res
	}
	root := filepath.Join(m.root, ".checks", strconv.FormatInt(c.ID, 10)) // no agent's id starts with a dot
	defer os.RemoveAll(root)
	err := os.MkdirAll(root, 0o755)
	for _, dir := range []string{m.root, filepath.Dir(root), root} {
		if err == nil {
			err = os.Chmod(dir, 0o755)
		}
	}
	if err == nil && m.shared {
		err = reachable(root)
	}
	if err != nil {
		r.log.Warn("check an agent from the ACP list", "agent", c.Pin.ID, "err", err)
		res.Problem = agent.ACPCheckFailed
		return res
	}
	if c.Pin.Package != nil { // its whole package set, pinned now, which Allow writes down
		pkg := *c.Pin.Package
		pkg.Lock, pkg.Bin, res.Others, err = acpinstall.Resolve(ctx, m.client, root, c.Pin, m.platform, m.lim)
		c.Pin.Package, res.Lock, res.Bin = &pkg, pkg.Lock, pkg.Bin
	}
	var digest string
	if err == nil {
		digest, err = acpinstall.Install(ctx, m.client, root, c.Pin, m.platform, m.lim)
	}
	if err == nil {
		var hello ACPHello
		if hello, err = r.acpHello(ctx, sb, c, ACPInstall{Root: root, Digest: digest}); err == nil {
			res.Version, res.SignIn, res.Modes = hello.Version, hello.SignIn, hello.Modes
			return res
		}
	}
	res.Lock, res.Bin, res.Others = "", "", 0 // a check that failed pins nothing
	switch {
	case errors.Is(err, acpinstall.ErrMismatch):
		res.Problem = agent.ACPCheckMismatch
	case errors.Is(err, acpinstall.ErrNoDownload):
		res.Problem = agent.ACPCheckNoDownload
	case errors.Is(err, acpinstall.ErrNoProgram):
		res.Problem = agent.ACPCheckNoProgram
	case errors.Is(err, acpinstall.ErrInstallScript):
		res.Problem = agent.ACPCheckInstallScript
	case errors.Is(err, acpinstall.ErrUnpinnable):
		res.Problem = agent.ACPCheckUnpinnable
	case errors.Is(err, ErrNotACP):
		res.Problem = agent.ACPCheckNotACP
	case errors.Is(err, ErrCheckUnmapped):
		res.Problem = agent.ACPCheckUnmapped
	default:
		res.Problem = agent.ACPCheckFailed
	}
	r.log.Warn("check an agent from the ACP list", "agent", c.Pin.ID, "version", c.Pin.Version, "err", err)
	return res
}

func (r *Runner) acpHello(ctx context.Context, sb ACPSandbox, c agent.ACPCheck, in ACPInstall) (ACPHello, error) {
	helloer, ok := r.acp.newEngine(c.Pin.Engine(r.acp.platform)).(ACPHelloer)
	if !ok {
		return ACPHello{}, ErrNotACP
	}
	return helloer.Hello(ctx, func(ctx context.Context, args ...string) (*Process, error) {
		return sb.StartACPCheck(ctx, c.Person, io.Discard, c.Pin.ID, in, args...)
	})
}

func (r *Runner) sendACPCheckResult(ctx context.Context, id int64, res *agent.ACPCheckResult) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := r.client.ACPCheckResult(ctx, id, res); err != nil {
		r.log.Warn("send an ACP check's result", "check", id, "err", err)
	}
}
