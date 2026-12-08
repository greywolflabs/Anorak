// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package ownstore tells which repositories are a code repository's own pipeline store, whose access follows that
// code repository, in SQL by table name for the model packages below models/anorak.
package ownstore

import (
	"context"
	"strconv"
	"strings"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// inUse is set by models/anorak, which registers the tables read here; a binary without them has no stores.
var inUse bool

func Use() { inUse = true }

// ids selects every store's ID: a pipeline repository made for a code repository with the same owner.
func ids() *builder.Builder {
	return builder.Select("bpr.repo_id").From("branci_pipeline_repo", "bpr").
		Join("INNER", "`repository` AS st", "st.id = bpr.repo_id").
		Join("INNER", "`repository` AS cr", "cr.id = bpr.created_for_repo_id").
		Where(builder.Neq{"bpr.created_for_repo_id": 0}.And(builder.Expr("st.owner_id = cr.owner_id")))
}

// Follow is `idStr IN rows` for repositories that aren't stores, and for stores `their code repository IN codeRows`:
// rows are a person's collaboration, access or team rows, codeRows the same rows asked for the code unit, which every
// unit of a store follows. A store's own rows count for nothing.
func Follow(idStr string, rows, codeRows *builder.Builder) builder.Cond {
	if !inUse {
		return builder.In(idStr, rows)
	}
	return builder.Or(
		builder.And(builder.In(idStr, rows), builder.NotIn(idStr, ids())),
		builder.In(idStr, ids().And(builder.In("bpr.created_for_repo_id", codeRows))),
	)
}

// Of answers the code repository whose store repoID is, 0 when it is none, and whether that code repository lets
// everyone who can change its code promote.
func Of(ctx context.Context, repoID int64) (codeID int64, writersPromote bool, err error) {
	if codeID, err = CodeRepoID(ctx, repoID); err != nil || codeID == 0 {
		return 0, false, err
	}
	_, err = db.GetEngine(ctx).Table("anorak_pipeline_setting").Where("repo_id = ?", codeID).Cols("writers_promote").Get(&writersPromote)
	return codeID, writersPromote, err
}

// CodeRepoID is the code repository whose store repoID is, 0 when it is none.
func CodeRepoID(ctx context.Context, repoID int64) (int64, error) {
	if !inUse {
		return 0, nil
	}
	var codeID int64
	_, err := db.GetEngine(ctx).SQL(ids().And(builder.Eq{"bpr.repo_id": repoID}).Select("bpr.created_for_repo_id")).Get(&codeID)
	return codeID, err
}

// DraftBranch is a person's own draft branch in a store, named by their ID so a new owner of a name never takes
// someone's draft.
func DraftBranch(userID int64) string {
	return "drafts/" + strconv.FormatInt(userID, 10)
}

// RestoreBranch is the branch a person's Restore of an older version goes live from.
func RestoreBranch(userID int64) string {
	return "restores/" + strconv.FormatInt(userID, 10)
}

// DraftOwnerID is the person whose draft branch is, 0 for any other branch.
func DraftOwnerID(branch string) int64 {
	return ownerOf(branch, "drafts/")
}

// RestoreOwnerID is the person whose restore branch is, 0 for any other branch.
func RestoreOwnerID(branch string) int64 {
	return ownerOf(branch, "restores/")
}

func ownerOf(branch, prefix string) int64 {
	s, ok := strings.CutPrefix(branch, prefix)
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != s {
		return 0
	}
	return id
}

// IsOwnBranch reports whether branch of store storeID is the person's own: their draft or restore branch, or the branch of an
// agent task they drive.
func IsOwnBranch(ctx context.Context, storeID, userID int64, branch string) (bool, error) {
	if branch == DraftBranch(userID) || branch == RestoreBranch(userID) {
		return true, nil
	}
	if !inUse {
		return false, nil
	}
	return db.GetEngine(ctx).Table("anorak_agent_ci_branch").
		Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_ci_branch.task_id").
		Where("anorak_agent_ci_branch.ci_repo_id = ? AND anorak_agent_ci_branch.branch = ?", storeID, branch).
		And("anorak_agent_task.driver_id = ?", userID).
		Exist()
}
