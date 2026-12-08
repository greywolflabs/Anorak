// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// MCPConnectNeed is a node that failed because the person it ran as hasn't connected a server signing in with each
// person's own connection, or their connection can't serve it. Home lists it under "Needs your connection" until a
// connection that serves it is made, the person dismisses it, or they can't read the pipeline repo any more.
type MCPConnectNeed struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(need) NOT NULL"`
	URLHash     string             `xorm:"UNIQUE(need) VARCHAR(64) NOT NULL"`
	CIRepoID    int64              `xorm:"UNIQUE(need) NOT NULL"`
	File        string             `xorm:"UNIQUE(need) VARCHAR(255) NOT NULL"`
	Node        string             `xorm:"UNIQUE(need) VARCHAR(255) NOT NULL"`
	URL         string             `xorm:"TEXT NOT NULL"` // canonical
	Server      string             `xorm:"VARCHAR(255) NOT NULL"`
	ClientID    string             `xorm:"TEXT"` // the app the server file names, "" for any
	Scopes      string             `xorm:"TEXT"` // the scopes it needs, space-separated
	CodeRepoID  int64              `xorm:"NOT NULL DEFAULT 0"`
	RunID       int64              `xorm:"NOT NULL DEFAULT 0"` // the newest failed Actions run
	JobID       int64              `xorm:"NOT NULL DEFAULT 0"`
	Reason      string             `xorm:"TEXT"`
	UpdatedUnix timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
}

func (*MCPConnectNeed) TableName() string { return "anorak_mcp_connect_need" }

func init() {
	db.RegisterModel(new(MCPConnectNeed))
}

// AddMCPConnectNeed records n, or moves the node's existing need to n's run.
func AddMCPConnectNeed(ctx context.Context, n *MCPConnectNeed) error {
	n.URLHash, n.UpdatedUnix = MCPURLHash(n.URL), timeutil.TimeStampNow()
	key := builder.Eq{"user_id": n.UserID, "url_hash": n.URLHash, "ci_repo_id": n.CIRepoID, "file": n.File, "node": n.Node}
	return db.WithTx(ctx, func(ctx context.Context) error {
		old, has, err := db.Get[MCPConnectNeed](ctx, key)
		if err != nil {
			return err
		}
		if !has {
			return db.Insert(ctx, n)
		}
		n.ID = old.ID
		_, err = db.GetEngine(ctx).ID(old.ID).Cols("url", "server", "client_id", "scopes", "code_repo_id", "run_id", "job_id", "reason", "updated_unix").Update(n)
		return err
	})
}

// ListMCPConnectNeeds lists the person's needs, newest first.
func ListMCPConnectNeeds(ctx context.Context, userID int64) ([]*MCPConnectNeed, error) {
	ns := make([]*MCPConnectNeed, 0, 4)
	return ns, db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}).OrderBy("updated_unix DESC, id DESC").Limit(200).Find(&ns)
}

// ListMCPConnectNeedsFor lists the person's needs of one canonical url.
func ListMCPConnectNeedsFor(ctx context.Context, userID int64, url string) ([]*MCPConnectNeed, error) {
	ns := make([]*MCPConnectNeed, 0, 4)
	return ns, db.GetEngine(ctx).Where(builder.Eq{"user_id": userID, "url_hash": MCPURLHash(url)}).Find(&ns)
}

// DeleteMCPConnectNeed deletes one of the person's needs; false when they have none of that id.
func DeleteMCPConnectNeed(ctx context.Context, userID, id int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "user_id": userID}).Delete(new(MCPConnectNeed))
	return n == 1, err
}

// DeleteMCPConnectNeedsOf deletes all of a person's needs.
func DeleteMCPConnectNeedsOf(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}).Delete(new(MCPConnectNeed))
	return err
}
