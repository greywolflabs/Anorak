// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
)

// renameRequiredStatuses rewrites protection rules that require the statuses of the app's earlier name, branci/<trigger name>,
// to the anorak/ ones, so they keep gating merges. It runs on every start and changes nothing once none is left.
func renameRequiredStatuses(ctx context.Context) error {
	var rules []*git_model.ProtectedBranch
	if err := db.GetEngine(ctx).Where("status_check_contexts LIKE ?", "%branci/%").Find(&rules); err != nil {
		return err
	}
	for _, rule := range rules {
		changed := false
		for i, c := range rule.StatusCheckContexts {
			if rest, ok := strings.CutPrefix(c, "branci/"); ok {
				rule.StatusCheckContexts[i], changed = "anorak/"+rest, true
			}
		}
		if !changed {
			continue
		}
		if _, err := db.GetEngine(ctx).ID(rule.ID).Cols("status_check_contexts").Update(rule); err != nil {
			return err
		}
	}
	return nil
}
