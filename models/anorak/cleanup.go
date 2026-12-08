// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"

	"gitea.dev/modelmigration/base"
	"gitea.dev/models/db"
)

// DropPublishedPipelines removes the tag-published pipeline tables and the trigger columns that pointed at them, and the
// pending trigger table "Start it from" kept.
// Table sync cannot drop anything, so this runs on every start and does nothing once they are gone.
func DropPublishedPipelines(ctx context.Context) error {
	sess, ok := db.GetEngine(ctx).(db.Session)
	if !ok {
		return errors.New("DropPublishedPipelines must not run in a transaction")
	}
	tables, err := sess.Engine().DBMetas()
	if err != nil {
		return err
	}
	for _, table := range tables {
		switch table.Name {
		case "branci_trigger":
			old := slices.DeleteFunc([]string{"pipeline_id", "pipeline_version_id"}, func(c string) bool { return table.GetColumn(c) == nil })
			if len(old) == 0 {
				continue
			}
			if _, err := sess.Exec("DELETE FROM branci_trigger"); err != nil { // they point at pipelines that no longer exist
				return err
			}
			if err := base.DropTableColumns(sess, "branci_trigger", old...); err != nil {
				return err
			}
			if err := sess.Engine().Sync(new(Trigger)); err != nil { // SQLite drops a column by rebuilding the table, without its indexes
				return err
			}
		case "branci_pipeline", "branci_pipeline_version", "anorak_pending_trigger":
			if err := sess.Engine().DropTables(table.Name); err != nil {
				return err
			}
		}
	}
	return nil
}
