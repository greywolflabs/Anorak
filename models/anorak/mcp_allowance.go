// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// MCPAllowance is a person's yes to a program MCP server of a pipeline repository, as its definition read when they
// gave it: the program starts in their account only while the
// definition's digest still matches.
type MCPAllowance struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(user_repo_server) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(user_repo_server) INDEX NOT NULL"` // the pipeline repository
	Server      string             `xorm:"UNIQUE(user_repo_server) VARCHAR(255) NOT NULL"`
	Digest      string             `xorm:"VARCHAR(64) NOT NULL"`
	Program     string             `xorm:"TEXT NOT NULL"` // what was allowed, encoded as the digest was taken, so a changed one can be shown
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*MCPAllowance) TableName() string { return "anorak_mcp_allowance" }

func init() {
	db.RegisterModel(new(MCPAllowance))
}

// AllowMCPProgram records the person's yes to the server's definition with this digest, replacing an earlier one.
func AllowMCPProgram(ctx context.Context, userID, repoID int64, server, digest, program string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := RemoveMCPAllowance(ctx, userID, repoID, server); err != nil {
			return err
		}
		return db.Insert(ctx, &MCPAllowance{UserID: userID, RepoID: repoID, Server: server, Digest: digest, Program: program})
	})
}

func RemoveMCPAllowance(ctx context.Context, userID, repoID int64, server string) error {
	_, err := db.GetEngine(ctx).Delete(&MCPAllowance{UserID: userID, RepoID: repoID, Server: server})
	return err
}

// GetMCPAllowance is the person's allowance of the server, nil when they gave none.
func GetMCPAllowance(ctx context.Context, userID, repoID int64, server string) (*MCPAllowance, error) {
	a := &MCPAllowance{}
	has, err := db.GetEngine(ctx).Where("user_id = ? AND repo_id = ? AND server = ?", userID, repoID, server).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// MCPProgramAllowed reports whether the person allowed the server's definition with this digest.
func MCPProgramAllowed(ctx context.Context, userID, repoID int64, server, digest string) (bool, error) {
	a, err := GetMCPAllowance(ctx, userID, repoID, server)
	return a != nil && a.Digest == digest, err
}
