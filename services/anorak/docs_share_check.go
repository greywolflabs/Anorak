// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"
)

// The background check of Drives on shares: every
// [anorak.docs] SHARE_CHECK_INTERVAL each Drive's share is walked folder by folder, reconciling each folder as a listing
// does, so search, history and triggers follow what changed there without anyone opening it. A walk saves where it is
// after each folder and goes on from there after a restart; a share that doesn't answer is asked again after 1, 5, 15
// and then every 60 minutes.

const (
	shareChecksAtOnce = 4
	shareCheckNowGap  = time.Minute // Check now starts a walk only when the last check is older
)

var shareBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

var registerShareChecksTask = func() error {
	return cron.RegisterTask("anorak_drive_shares", &cron.BaseConfig{Enabled: true, Schedule: "@every 1m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return CheckDriveShares(ctx) })
}

// CheckDriveShares walks the shares whose check is due, at most shareChecksAtOnce at once, and queues again every
// copy of a Drive onto its share or back that has work left.
func CheckDriveShares(ctx context.Context) error {
	resumeDriveCopies(ctx)
	rows, err := anorak_model.ListDriveStoragesDue(ctx, timeutil.TimeStampNow(), 100)
	if err != nil {
		return err
	}
	slots := make(chan struct{}, shareChecksAtOnce)
	var wg sync.WaitGroup
	for _, row := range rows {
		release, ok := claimShareWalk(ctx, row.ID)
		if !ok {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			defer release()
			if err := walkShare(ctx, row); err != nil && ctx.Err() == nil {
				log.Error("%s drive storage %d: check the share: %v", logPrefix, row.ID, err)
			}
		})
	}
	wg.Wait()
	return nil
}

// claimShareWalk takes a share's walk for this caller, across every Anorak process, unless one runs already.
func claimShareWalk(ctx context.Context, id int64) (func(), bool) {
	ok, release, err := globallock.TryLock(ctx, fmt.Sprintf("anorak_drive_share_walk:%d", id))
	return release, ok && err == nil // the Redis locker answers a taken lock with an error too
}

// shareWalk is one walk of a share, depth first with folders by name, from resume on when it carries one on.
type shareWalk struct {
	d      Drive
	row    *anorak_model.DriveStorage
	resume string // the folder an earlier walk stopped at, "" from the top
	left   int    // files the walk may still compare
	capped bool
	empty  int64 // empty folders seen
}

// walkShare walks one share and records how it went: when it ends, the next walk is SHARE_CHECK_INTERVAL away; when
// the share doesn't answer, the walk stops where it is and the next one is the backoff's.
func walkShare(ctx context.Context, row *anorak_model.DriveStorage) error {
	d, err := shareDriveOf(ctx, row)
	if repo_model.IsErrRepoNotExist(err) || user_model.IsErrUserNotExist(err) {
		return nil // its row goes with them
	} else if err != nil {
		return err
	}
	shareDown.Delete(row.ID)
	w := &shareWalk{d: d, row: row, resume: row.WalkNext, left: setting.AnorakDocs.ShareMaxFiles - int(row.WalkFiles), empty: row.WalkEmpty}
	if w.resume == "" {
		w.left, w.empty = setting.AnorakDocs.ShareMaxFiles, 0
	}
	err = w.visit(ctx, "")
	now := timeutil.TimeStampNow()
	row.LastCheckUnix = now
	if _, isShareErr := errors.AsType[*ShareError](err); isShareErr {
		row.CheckFailures++
		row.NextCheckUnix = now.AddDuration(shareBackoff[min(row.CheckFailures, len(shareBackoff))-1])
		_, uerr := anorak_model.UpdateDriveStorageCols(ctx, row, "last_check_unix", "check_failures", "next_check_unix")
		return uerr
	} else if err != nil && !errors.Is(err, errWalkCapped) {
		return err
	}
	if row.TriggerPaused != "" && d.Person == nil {
		if ok, _, err := shareConnectorWrites(ctx, d.Repo, row.ConnectedByID); err != nil {
			return err
		} else if ok { // write access is back
			if err := anorak_model.SetDriveStorageTriggerPaused(ctx, row.Scope(), ""); err != nil {
				return err
			}
		}
	}
	row.WalkNext, row.WalkFiles, row.CheckFailures, row.LastOKUnix = "", 0, 0, now
	row.WalkEmpty, row.EmptyFolders = 0, w.empty
	row.Capped = 0
	if w.capped {
		row.Capped = int64(setting.AnorakDocs.ShareMaxFiles)
	}
	row.NextCheckUnix = now.AddDuration(setting.AnorakDocs.ShareCheckInterval)
	_, err = anorak_model.UpdateDriveStorageCols(ctx, row, "walk_next", "walk_files", "walk_empty", "empty_folders", "check_failures", "capped", "last_ok_unix", "last_check_unix", "next_check_unix")
	return err
}

var errWalkCapped = errors.New("the walk reached SHARE_MAX_FILES")

// visit reconciles a folder and then its folders, skipping what an earlier walk already did: everything before
// resume in the walk's order, apart from the folders on the way to it, which are listed again to find what follows.
func (w *shareWalk) visit(ctx context.Context, folder string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.resume != "" && folder != "" && !strings.HasPrefix(w.resume, folder+"/") {
		w.resume = "" // at where the last walk stopped, or past it when that folder went
	}
	if w.resume == "" {
		w.row.WalkNext, w.row.WalkFiles, w.row.WalkEmpty = folder, int64(setting.AnorakDocs.ShareMaxFiles-w.left), w.empty
		if _, err := anorak_model.UpdateDriveStorageCols(ctx, w.row, "walk_next", "walk_files", "walk_empty"); err != nil {
			return err
		}
	}
	limit := w.left
	if w.resume != "" {
		limit = -1 // a folder on the way to where the last walk stopped, whose files it counted
	}
	listing, err := reconcileShareFolderAt(ctx, w.d, folder, true, limit) // the walk's folders are as their parents' listings spell them
	if errors.Is(err, ErrDocNotExist) && folder != "" {
		return nil // gone since its folder was listed
	} else if err != nil {
		return err
	}
	if w.resume == "" {
		w.left -= listing.files
		if folder != "" && listing.files == 0 && len(listing.folders) == 0 && len(listing.skipped) == 0 {
			w.empty++
		}
	}
	if !listing.complete { // a file past SHARE_MAX_FILES, not just the budget spent
		w.capped = true
		return errWalkCapped
	}
	for _, name := range listing.folders {
		sub := name
		if listing.folder != "" {
			sub = listing.folder + "/" + name
		}
		if w.resume != "" && !walkReaches(sub, w.resume) {
			continue
		}
		if err := w.visit(ctx, sub); err != nil {
			return err
		}
	}
	return nil
}

// walkReaches reports whether the walk, at folder, still has resume ahead of it: at it, under it, or after it in the
// walk's order (by segments, each by bytes).
func walkReaches(folder, resume string) bool {
	if folder == resume || strings.HasPrefix(resume, folder+"/") {
		return true
	}
	a, b := strings.Split(folder, "/"), strings.Split(resume, "/")
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) > len(b)
}

// CheckDriveStorage asks the Drive's share again now, for anyone who can read the Drive: its top folder at once, so the
// answer says whether it can be reached, and the rest of the walk in the background, unless one runs already.
func CheckDriveStorage(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageView, error) {
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil {
		return nil, err
	} else if row == nil {
		return nil, ErrDocNotExist
	}
	if !shareStateKept(row) {
		return GetDriveStorage(ctx, doer, d)
	}
	shareDown.Delete(row.ID)
	_, err = reconcileShareFolder(ctx, d, "", setting.AnorakDocs.ShareMaxFiles)
	if _, ok := errors.AsType[*ShareError](err); err != nil && !ok && !errors.Is(err, ErrDocNotExist) {
		return nil, err
	}
	if err == nil && time.Since(row.LastCheckUnix.AsTime()) >= shareCheckNowGap { // repeated clicks share one walk
		if release, ok := claimShareWalk(ctx, row.ID); ok {
			go func() {
				defer release()
				ctx := graceful.GetManager().ShutdownContext()
				if row, err := anorak_model.GetDriveStorage(ctx, d.Scope()); err == nil && row != nil {
					row.WalkNext, row.WalkFiles = "", 0 // a fresh walk from the top
					if err := walkShare(ctx, row); err != nil && ctx.Err() == nil {
						log.Error("%s drive storage %d: check the share: %v", logPrefix, row.ID, err)
					}
				}
			}()
		}
	}
	return GetDriveStorage(ctx, doer, d)
}
