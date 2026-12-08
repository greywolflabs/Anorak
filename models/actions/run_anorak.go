// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"

	"gitea.dev/models/db"
)

// GetRunsByIDs returns the runs with the IDs, in one query; missing ones are left out.
func GetRunsByIDs(ctx context.Context, ids []int64) ([]*ActionRun, error) {
	var runs []*ActionRun
	if len(ids) == 0 {
		return runs, nil
	}
	return runs, db.GetEngine(ctx).In("id", ids).Find(&runs)
}
