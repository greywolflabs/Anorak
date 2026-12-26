// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"

	"gitea.dev/modelmigration/base"
	"gitea.dev/models/db"
	"gitea.dev/modules/setting"

	"xorm.io/xorm/schemas"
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

// DropPreviewPorts removes what the preview ports left: their
// address rows and the columns only they used. Table sync cannot drop a column, so this runs on every start and does
// nothing once they are gone.
func DropPreviewPorts(ctx context.Context) error {
	sess, ok := db.GetEngine(ctx).(db.Session)
	if !ok {
		return errors.New("DropPreviewPorts must not run in a transaction")
	}
	tables, err := sess.Engine().DBMetas()
	if err != nil {
		return err
	}
	for _, table := range tables {
		var column string
		var bean any
		switch table.Name {
		case "anorak_agent_preview_address":
			column, bean = "port", new(AgentPreviewAddress)
		case "anorak_agent_preview_pass":
			column, bean = "browser_hash", new(AgentPreviewPass)
		default:
			continue
		}
		if table.GetColumn(column) == nil {
			continue
		}
		if table.Name == "anorak_agent_preview_address" {
			if _, err := sess.Exec("DELETE FROM anorak_agent_preview_address WHERE label = ''"); err != nil {
				return err
			}
		}
		if err := dropPreviewPortColumn(sess, table.Name, column); err != nil {
			if gone, _ := columnGone(sess, table.Name, column); !gone { // another server process starting beside this one may have dropped it first
				return err
			}
		}
		if !setting.Database.Type.IsSQLite3() {
			if err := sess.Engine().Sync(bean); err != nil {
				return err
			}
		}
	}
	return nil
}

func dropPreviewPortColumn(sess db.Session, table, column string) error {
	if setting.Database.Type.IsSQLite3() { // the shared helper's rebuild cuts a VARCHAR(n) column short at its ")"
		_, err := sess.Exec("ALTER TABLE `" + table + "` DROP COLUMN `" + column + "`")
		return err
	}
	return base.DropTableColumns(sess, table, column)
}

func columnGone(sess db.Session, table, column string) (bool, error) {
	tables, err := sess.Engine().DBMetas()
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(tables, func(t *schemas.Table) bool { return t.Name == table })
	return i < 0 || tables[i].GetColumn(column) == nil, nil
}
