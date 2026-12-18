// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package putlive says who puts changes live in a pipeline repository: whether only its admins do, people's own
// branches there, and the hidden pipeline stores of older versions still waiting to be converted, which are locked. In
// SQL by table name, for the model packages below models/anorak.
package putlive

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

// Pending reports whether repoID is a hidden pipeline store of an older version not converted yet (Init converts them
// before anything starts, and retries one that failed at the next start). Until then only its owners and site admins
// reach it, as its own collaborators and teams never counted. The fleet repo, which a store may have become, is none.
func Pending(ctx context.Context, repoID int64) (bool, error) {
	if !inUse {
		return false, nil
	}
	var id int64
	return db.GetEngine(ctx).SQL(pendingIDs().And(builder.Eq{"repo_id": repoID})).Get(&id)
}

// pendingIDs selects every store not converted yet, as Pending.
func pendingIDs() *builder.Builder {
	return builder.Select("repo_id").From("branci_pipeline_repo").Where(builder.Neq{"created_for_repo_id": 0}.
		And(builder.NotIn("repo_id", builder.Select("repo_id").From("anorak_fleet"))).
		And(builder.NotIn("repo_id", builder.Select("moving_repo_id").From("anorak_fleet"))))
}

// In is `idStr IN rows` leaving out the stores not converted yet, whose own collaboration, access and team rows count
// for nothing.
func In(idStr string, rows *builder.Builder) builder.Cond {
	if !inUse {
		return builder.In(idStr, rows)
	}
	return builder.In(idStr, rows).And(builder.NotIn(idStr, pendingIDs()))
}

// AdminsPutLive reports whether repoID is a pipeline repository where only admins put changes live, and people who can
// change its code only save their own branches and ask.
func AdminsPutLive(ctx context.Context, repoID int64) (bool, error) {
	if !inUse {
		return false, nil
	}
	return db.GetEngine(ctx).Table("branci_pipeline_repo").
		Where(builder.Eq{"repo_id": repoID, "created_for_repo_id": 0}).And("admins_put_live = ?", true).Exist()
}

// DraftBranch is a person's own draft branch in a pipeline repository, named by their ID so a new owner of a name never
// takes someone's draft.
func DraftBranch(userID int64) string {
	return "drafts/" + strconv.FormatInt(userID, 10)
}

// RestoreBranch is the branch a person's Restore of an older version goes live from.
func RestoreBranch(userID int64) string {
	return "restores/" + strconv.FormatInt(userID, 10)
}

// AskBranch is the branch a person's Save and ask of their unsaved changes to file stem goes out on; freeBranch numbers
// a second one.
func AskBranch(userID int64, stem string) string {
	return "asks/" + strconv.FormatInt(userID, 10) + "/" + stem
}

// AskOwnerID is the person whose Save and ask branch is, 0 for any other branch.
func AskOwnerID(branch string) int64 {
	rest, ok := strings.CutPrefix(branch, "asks/")
	id, _, found := strings.Cut(rest, "/")
	if !ok || !found {
		return 0
	}
	return ownerOf("asks/"+id, "asks/")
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

// IsOwnBranch reports whether branch of pipeline repository storeID is the person's own: their draft, restore or Save and ask branch,
// or the branch of an agent task they drive.
func IsOwnBranch(ctx context.Context, storeID, userID int64, branch string) (bool, error) {
	if branch == DraftBranch(userID) || branch == RestoreBranch(userID) || AskOwnerID(branch) == userID {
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
