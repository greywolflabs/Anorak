// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	unit_model "gitea.dev/models/unit"

	"xorm.io/builder"
)

// HiddenTasksCond selects the tasks hidden from someone with perm, nil when none is: pipeline nodes' without Actions
// read, pull requests' without pull request read.
func HiddenTasksCond(perm access_model.Permission) builder.Cond {
	var conds []builder.Cond
	if !perm.CanRead(unit_model.TypeActions) {
		conds = append(conds, builder.Neq{"node_run_id": 0})
	}
	if !perm.CanRead(unit_model.TypePullRequests) {
		conds = append(conds, builder.Neq{"pull_id": 0})
	}
	if len(conds) == 0 {
		return nil
	}
	return builder.Or(conds...)
}

// HiddenTaskIndexes gives the indexes of the repo's tasks hidden from someone with perm.
func HiddenTaskIndexes(ctx context.Context, repoID int64, perm access_model.Permission) ([]int64, error) {
	hidden := HiddenTasksCond(perm)
	if hidden == nil {
		return nil, nil
	}
	var indexes []int64
	return indexes, db.GetEngine(ctx).Table(new(AgentTask)).Where(builder.Eq{"repo_id": repoID}.And(hidden)).Cols("`index`").Find(&indexes)
}
