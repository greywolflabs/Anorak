// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"
)

// A deleted Drive file waits in the Drive's Deleted files for [anorak.docs] BIN_DAYS days, restorable with its history,
// then goes for good. Its row becomes kind bin with its path set
// aside, so every Drive list, path check, search and mount leaves it out; its revisions and blobs stay, and count
// toward the Drive's room.

// binDocs moves docs to Deleted files as one delete, in the caller's transaction under the Drive's lock. folder is the
// folder deleted with them, "" for a file deleted alone.
func binDocs(ctx context.Context, w DocWriter, folder string, list []*anorak_model.Doc) error {
	now := timeutil.TimeStampNow()
	for _, d := range list {
		d.Kind, d.LowerPath, d.DeletedUnix, d.DeleterID, d.DeleterTaskID = docs.KindBin, d.BinPath(), now, w.Doer.ID, w.taskID()
		d.DeleteGroup, d.DeletedFolder = list[0].ID, folder
		if _, err := db.GetEngine(ctx).ID(d.ID).NoAutoTime().
			Cols("kind", "lower_path", "deleted_unix", "deleter_id", "deleter_task_id", "delete_group", "deleted_folder").Update(d); err != nil {
			return err
		}
	}
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.ID
	}
	return anorak_model.MarkDocSearchDeleted(ctx, ids...)
}

// BinExpires is when a doc in Deleted files goes for good.
func BinExpires(doc *anorak_model.Doc) time.Time {
	return doc.DeletedUnix.AsTime().AddDate(0, 0, setting.AnorakDocs.BinDays)
}

// ListBin lists the Drive's Deleted files, newest delete first. Callers check the reader may read the Drive.
func ListBin(ctx context.Context, d Drive) ([]*anorak_model.Doc, error) {
	return anorak_model.ListBinDocs(ctx, d.Scope())
}

// GetBinDoc returns a doc in the Drive's Deleted files, or ErrDocNotExist.
func GetBinDoc(ctx context.Context, d Drive, id int64) (*anorak_model.Doc, error) {
	doc, err := anorak_model.GetDoc(ctx, d.Scope(), id)
	if err == nil && (doc == nil || doc.Kind != docs.KindBin) {
		err = ErrDocNotExist
	}
	return doc, err
}

// RestoreFromBin puts a doc in Deleted files back, or with group every doc of its delete still there. to is where: ""
// for where they were, else the doc's new path, or for a group the new path of the folder deleted with them. A path a
// doc has, or that clashes with a folder, refuses it all (ErrDocExists, ErrDocFolderClash): nothing is replaced.
func RestoreFromBin(ctx context.Context, d Drive, w DocWriter, id int64, to string, group bool) ([]*anorak_model.Doc, error) {
	if s, err := driveWriteTarget(ctx, d); err != nil {
		return nil, err
	} else if s != nil {
		defer s.Close()
		return restoreShareBin(ctx, d, w, s, id, to, group)
	}
	var restored []*anorak_model.Doc
	scope, signaled := d.Scope(), false
	err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			saved, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			doc, err := GetBinDoc(ctx, saved, id)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, saved, w, docs.KindDoc, nil, false); err != nil {
				return err
			}
			if err := checkDriveOnServer(ctx, scope); err != nil {
				return err
			}
			var paths []docs.Path
			if restored, paths, err = binRestoreTargets(ctx, scope, doc, to, group); err != nil {
				return err
			}
			changes, err := restoreBinRows(ctx, restored, paths, nil)
			if err != nil {
				return err
			}
			if signaled, err = recordDriveChanges(ctx, saved, w, changes...); err != nil {
				return err
			}
			return bumpDocSearch(ctx, restored...)
		})
	})
	if err != nil {
		return nil, err
	}
	pushDocSearch(restored...)
	if signaled {
		noteDriveChange(d.Repo.ID)
	}
	return restored, nil
}

// binRestoreTargets is the docs a restore puts back, doc alone or with group every doc of its delete still there, and
// the path each goes to. A path a doc has, or that clashes with a folder, refuses it all.
func binRestoreTargets(ctx context.Context, scope anorak_model.DocScope, doc *anorak_model.Doc, to string, group bool) ([]*anorak_model.Doc, []docs.Path, error) {
	restored := []*anorak_model.Doc{doc}
	if group {
		var err error
		if restored, err = anorak_model.ListBinGroup(ctx, scope, doc.DeleteGroup); err != nil {
			return nil, nil, err
		}
	}
	from := doc.DeletedFolder
	if !group {
		from = ""
	}
	targets := make([]string, 0, len(restored))
	paths := make([]docs.Path, 0, len(restored))
	for _, r := range restored {
		p, err := binTarget(r, from, to)
		if err != nil {
			return nil, nil, err
		}
		paths, targets = append(paths, p), append(targets, p.Lower())
	}
	root := targets[0] // every target is at or under it: a doc's own path, or the folder a group goes back to
	if from != "" {
		f, err := docs.NormalizePath(cmp.Or(to, from))
		if err != nil {
			return nil, nil, err
		}
		root = f.Lower()
	}
	return restored, paths, checkDocPaths(ctx, scope, docs.KindDoc, 0, root, targets, nil)
}

// restoreBinRows puts docs back at their paths, in the caller's transaction; on a share at the paths as the share
// spells them, with the version each has there now. It answers the Drive events.
func restoreBinRows(ctx context.Context, restored []*anorak_model.Doc, paths []docs.Path, tokens []string) ([]*anorak_model.DriveChange, error) {
	changes := make([]*anorak_model.DriveChange, 0, len(restored))
	for i, r := range restored {
		r.Kind, r.Folder, r.Name, r.LowerPath = docs.KindDoc, paths[i].Folder, paths[i].Name, paths[i].Lower()
		r.DeletedUnix, r.DeleterID, r.DeleterTaskID, r.DeleteGroup, r.DeletedFolder = 0, 0, 0, 0, ""
		cols := []string{"kind", "folder", "name", "lower_path", "deleted_unix", "deleter_id", "deleter_task_id", "delete_group", "deleted_folder"}
		if tokens != nil {
			if err := setDocSharePath(r, paths[i].String()); err != nil {
				return nil, err
			}
			r.ShareToken, r.Outside, r.DeletedOnShare = tokens[i], anorak_model.DocOutsideNone, false
			cols = append(cols, "share_token", "outside", "deleted_on_share", "share_spelled")
		}
		if _, err := db.GetEngine(ctx).ID(r.ID).NoAutoTime().Cols(cols...).Update(r); err != nil {
			return nil, err
		}
		changes = append(changes, driveChange(r, "uploaded"))
	}
	return changes, nil
}

// binTarget is where a doc in Deleted files goes back to: its own path when to is "", else to, or with from (the folder
// deleted with it) set, to in place of that folder.
func binTarget(doc *anorak_model.Doc, from, to string) (docs.Path, error) {
	switch {
	case to == "":
		return docs.NormalizePath(doc.Path().String())
	case from == "":
		return docs.NormalizePath(to)
	}
	// by segments, as lowercasing can change a path's length in bytes
	rest := strings.Split(doc.Path().String(), "/")[strings.Count(from, "/")+1:]
	return docs.NormalizePath(to + "/" + strings.Join(rest, "/"))
}

// PurgeFromBin deletes a doc in Deleted files for good, with its revisions and blobs.
func PurgeFromBin(ctx context.Context, d Drive, w DocWriter, id int64) error {
	_, err := purgeBin(ctx, d, w, func(ctx context.Context) ([]*anorak_model.Doc, error) {
		doc, err := GetBinDoc(ctx, d, id)
		return []*anorak_model.Doc{doc}, err
	})
	return err
}

// EmptyBin deletes everything in the Drive's Deleted files for good, answering how many docs went.
func EmptyBin(ctx context.Context, d Drive, w DocWriter) (int, error) {
	return purgeBin(ctx, d, w, func(ctx context.Context) ([]*anorak_model.Doc, error) {
		return anorak_model.ListBinDocs(ctx, d.Scope())
	})
}

func purgeBin(ctx context.Context, d Drive, w DocWriter, pick func(context.Context) ([]*anorak_model.Doc, error)) (int, error) {
	var paths []string
	var gone []*anorak_model.Doc
	scope := d.Scope()
	err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			saved, w, err := reloadDocWriter(ctx, d, w)
			if err != nil {
				return err
			}
			if err := checkDocWriter(ctx, saved, w, docs.KindDoc, nil, true); err != nil {
				return err
			}
			if gone, err = pick(ctx); err != nil {
				return err
			}
			for _, doc := range gone {
				p, err := anorak_model.DeleteDocRows(ctx, doc)
				if err != nil {
					return err
				}
				paths = append(paths, p...)
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	removeDocBlobsWithNotice(ctx, paths)
	pushDocSearch(gone...)
	return len(gone), nil
}

// PurgeExpiredBins deletes for good the docs that have waited in any Drive's Deleted files for BIN_DAYS days.
func PurgeExpiredBins(ctx context.Context) error {
	before := timeutil.TimeStamp(time.Now().AddDate(0, 0, -setting.AnorakDocs.BinDays).Unix())
	for {
		list, err := anorak_model.ListExpiredBinDocs(ctx, before, 100)
		if err != nil || len(list) == 0 {
			return err
		}
		for _, doc := range list {
			if err := purgeExpiredBinDoc(ctx, doc, before); err != nil {
				return err
			}
		}
		if len(list) < 100 {
			return nil
		}
	}
}

// purgeExpiredBinDoc deletes one expired doc under its Drive's lock, unless it was restored or purged meanwhile.
func purgeExpiredBinDoc(ctx context.Context, doc *anorak_model.Doc, before timeutil.TimeStamp) error {
	var paths []string
	err := globallock.LockAndDo(ctx, doc.Scope().LockKey(), func(ctx context.Context) error {
		return db.WithTx(ctx, func(ctx context.Context) error {
			now, err := anorak_model.GetDoc(ctx, doc.Scope(), doc.ID)
			if err != nil || now == nil || now.Kind != docs.KindBin || now.DeletedUnix >= before {
				return err
			}
			paths, err = anorak_model.DeleteDocRows(ctx, now)
			return err
		})
	})
	if err != nil {
		return err
	}
	removeDocBlobsWithNotice(ctx, paths)
	pushDocSearch(doc)
	return nil
}

var registerPurgeBinsTask = func() error {
	return cron.RegisterTask("anorak_drive_bin", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 1h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return PurgeExpiredBins(ctx) })
}

// BinPathTaken reports whether a doc in Deleted files can't go back where it was: a doc has its path now, or the path
// clashes with a folder.
func BinPathTaken(ctx context.Context, d Drive, doc *anorak_model.Doc) (bool, error) {
	p, err := docs.NormalizePath(doc.Path().String())
	if err != nil {
		return true, nil //nolint:nilerr // a path that no longer reads as one needs a new one
	}
	err = checkDocPaths(ctx, d.Scope(), docs.KindDoc, 0, p.Lower(), []string{p.Lower()}, nil)
	if errors.Is(err, ErrDocExists) || errors.Is(err, ErrDocFolderClash) {
		return true, nil
	}
	return false, err
}
