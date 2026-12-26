// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
	"gitea.dev/modules/anorak/runner/previewbrowser"
)

// PreviewBrowserReport is the last self-check's, nil before the first one ends.
func (u *UnixUser) PreviewBrowserReport() *agent.PreviewBrowserReport {
	u.pictures.mu.Lock()
	defer u.pictures.mu.Unlock()
	return u.pictures.report
}

// previewLaunch starts osUser's launcher for one box, for the Anorak user person.
func (u *UnixUser) previewLaunch(osUser string, person int64) previewbrowser.Launch {
	return func(ctx context.Context) *exec.Cmd {
		return u.command(ctx, osUser, person, "preview-browser")
	}
}

// CheckPreviewBrowsers starts a box as each account the host maps, one at a time, exactly as a picture would, and
// keeps the first failure's reason, or ready when all start.
func (u *UnixUser) CheckPreviewBrowsers(ctx context.Context) {
	report := u.checkPreviewBrowsers(ctx)
	u.pictures.mu.Lock()
	u.pictures.report = report
	u.pictures.mu.Unlock()
}

func (u *UnixUser) checkPreviewBrowsers(ctx context.Context) *agent.PreviewBrowserReport {
	if _, ok := acpinstall.PreviewBrowser.Files[acpinstall.Platform()]; !ok || runtime.GOOS != "linux" {
		return &agent.PreviewBrowserReport{State: agent.PreviewBrowserUnsupported}
	}
	if _, err := os.Stat(acpinstall.PreviewBrowserProgram(u.cfg.previewBrowserDir())); err != nil {
		return &agent.PreviewBrowserReport{State: agent.PreviewBrowserMissing}
	}
	byAccount := u.accountPeople()
	if len(byAccount) == 0 {
		return nil // nobody's to check yet
	}
	version := ""
	for _, osUser := range slices.Sorted(maps.Keys(byAccount)) {
		account, err := lookupUser(osUser)
		uid, uerr := 0, err
		if err == nil {
			uid, uerr = strconv.Atoi(account.Uid)
		}
		if uerr != nil {
			return &agent.PreviewBrowserReport{State: agent.PreviewBrowserFailed, Account: u.namedAccount(osUser)}
		}
		v, err := previewbrowser.Check(ctx, u.previewLaunch(osUser, byAccount[osUser]), uid, acpinstall.PreviewBrowser.Version)
		if err != nil {
			r := &agent.PreviewBrowserReport{State: agent.PreviewBrowserFailed, Version: v, Account: u.namedAccount(osUser)}
			if se, ok := errors.AsType[*previewbrowser.StartError](err); ok {
				r.State, r.Detail = se.State, se.Detail
				if se.State == agent.PreviewBrowserOld {
					r.Version, r.Detail = se.Detail, ""
				}
			}
			return r
		}
		version = v
	}
	return &agent.PreviewBrowserReport{State: agent.PreviewBrowserReady, Version: version}
}

// namedAccount names an account on the host's page only where the host has several.
func (u *UnixUser) namedAccount(osUser string) string {
	if u.cfg.Mode == ModeAccount {
		return ""
	}
	return osUser
}
