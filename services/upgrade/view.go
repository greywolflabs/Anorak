// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"context"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"gitea.dev/modules/updatechecker"
)

// View is a result as frame 5 shows it (templates/admin/upgrade_result.tmpl); every field is text to escape.
type View struct {
	Result
	Took      int64  // seconds
	BackupDir string // where the snapshot is
	Notes     string // the release's notes on docs.anorak.sh
	Restore   string // what to run when it may have left Anorak down, empty without a snapshot to name
}

// TookMinutes is Took in whole minutes.
func (v *View) TookMinutes() int64 { return v.Took / 60 }

// Good reports a result that left Anorak on the new version.
func (v *View) Good() bool { return v.Outcome == OutcomeUpgraded }

// Down reports a result that may have left Anorak down, which only shows when it runs anyway.
func (v *View) Down() bool {
	switch v.Outcome {
	case OutcomeRestoreFailed, OutcomeInterrupted, OutcomeUnknown:
		return true
	}
	return false
}

const changelog = "https://docs.anorak.sh/changelog/"

var (
	plainPath   = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`) // a path to put in a command as it is
	keptRelease = updatechecker.KeptRelease
)

// ViewOf makes r ready to show.
func ViewOf(ctx context.Context, r Result) *View {
	v := &View{Result: r, Notes: changelog}
	if r.Finished >= r.Started && r.Started > 0 {
		v.Took = r.Finished - r.Started
	}
	if plainPath.MatchString(r.Snapshot) {
		v.BackupDir = path.Dir(r.Snapshot)
		if v.Down() {
			v.Restore = "sudo bash " + filepath.Join(Base, "work", "install.sh") + " --restore " + r.Snapshot
		}
	}
	if rel := keptRelease(ctx); rel != nil && rel.Version == r.Version && strings.HasPrefix(rel.Notes, "https://docs.anorak.sh/") {
		v.Notes = rel.Notes
	}
	return v
}
