// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/util"
)

// BuiltinRunnerUUID marks Anorak's own in-process runner, which takes only `runs-on: anorak` jobs.
const BuiltinRunnerUUID = "00000000-0000-4000-8000-0000a0a0a0a0"

// ErrBuiltinRunner refuses changes to Anorak's own runner, which Anorak keeps itself.
var ErrBuiltinRunner = util.NewPermissionDeniedErrorf("Anorak's built-in runner can't be changed")

func (r *ActionRunner) IsBuiltin() bool { return r.UUID == BuiltinRunnerUUID }

func matchesBuiltin(jobRunsOn []string) bool {
	return len(jobRunsOn) == 1 && strings.EqualFold(strings.TrimSpace(jobRunsOn[0]), pipeline.AnorakLabel)
}

// EnsureBuiltinRunner creates or restores Anorak's own runner. Its token is new on every start and never kept, so no one can authenticate as it.
func EnsureBuiltinRunner(ctx context.Context) (*ActionRunner, error) {
	r := &ActionRunner{UUID: BuiltinRunnerUUID, Name: "Anorak", AgentLabels: []string{pipeline.AnorakLabel}, HasCancellingSupport: true}
	r.GenerateAndFillToken()
	r.Token = ""
	cols := []string{"name", "owner_id", "repo_id", "agent_labels", "token_hash", "token_salt", "ephemeral", "is_disabled", "has_cancelling_support", "deleted"}
	update := func(id int64) (*ActionRunner, error) {
		r.ID = id
		if _, err := db.GetEngine(ctx).ID(id).Unscoped().Cols(cols...).Update(r); err != nil {
			return nil, err
		}
		return r, nil
	}
	existing := &ActionRunner{}
	if has, err := db.GetEngine(ctx).Where("uuid = ?", BuiltinRunnerUUID).Unscoped().Get(existing); err != nil {
		return nil, err
	} else if has {
		return update(existing.ID)
	}
	if err := CreateRunner(ctx, r); err != nil {
		if has, getErr := db.GetEngine(ctx).Where("uuid = ?", BuiltinRunnerUUID).Unscoped().Get(existing); getErr == nil && has {
			return update(existing.ID) // another start inserted it first
		}
		return nil, err
	}
	return r, nil
}
