// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package hiddenrepo selects the repositories Anorak keeps out of lists and counts, with no model imports, so that
// every model package's list can use the same rule.
package hiddenrepo

import "xorm.io/builder"

// ids select them by table name: a hidden pipeline store of an older version not converted yet (created_for_repo_id is kept only on those),
// the instance's fleet repo once it is no pipeline repository (an older one holding pipelines stays listed until its
// fleet is copied out), and the hidden repo a fleet is being copied into.
func ids() []*builder.Builder {
	return []*builder.Builder{
		builder.Select("repo_id").From("branci_pipeline_repo").Where(builder.Neq{"created_for_repo_id": 0}),
		builder.Select("repo_id").From("anorak_fleet").Where(builder.Neq{"repo_id": 0}.
			And(builder.NotIn("repo_id", builder.Select("repo_id").From("branci_pipeline_repo")))),
		builder.Select("moving_repo_id").From("anorak_fleet").Where(builder.Neq{"moving_repo_id": 0}),
	}
}

// In is col (such as "`repository`.id") naming a hidden repository.
func In(col string) builder.Cond {
	cond := builder.NewCond()
	for _, b := range ids() {
		cond = cond.Or(builder.In(col, b))
	}
	return cond
}

// NotIn is col naming a repository lists show.
func NotIn(col string) builder.Cond {
	cond := builder.NewCond()
	for _, b := range ids() {
		cond = cond.And(builder.NotIn(col, b))
	}
	return cond
}
