// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"

	"github.com/stretchr/testify/assert"
)

func TestDecidingActionRun(t *testing.T) {
	ar := func(id int64, status actions_model.Status) *actions_model.ActionRun {
		return &actions_model.ActionRun{ID: id, Status: status}
	}
	id := func(ars ...*actions_model.ActionRun) int64 {
		if ar := decidingActionRun(ars); ar != nil {
			return ar.ID
		}
		return 0
	}
	const ok, failed, cancelled, running, waiting = actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusRunning, actions_model.StatusWaiting

	assert.EqualValues(t, 1, id(ar(1, ok)), "one file")
	assert.EqualValues(t, 3, id(ar(1, ok), ar(2, ok), ar(3, failed)), "the failed file")
	assert.EqualValues(t, 3, id(ar(1, ok), ar(2, running), ar(3, cancelled)), "a cancelled file wins over a running sibling")
	assert.EqualValues(t, 3, id(ar(2, running), ar(3, failed)), "a failed file wins over a running sibling")
	assert.EqualValues(t, 2, id(ar(1, ok), ar(2, waiting), ar(3, running)), "the first one still going")
	assert.EqualValues(t, 2, id(ar(1, ok), ar(2, ok), nil), "the last one, skipping a deleted Actions run")
	assert.EqualValues(t, 0, id(nil), "no Actions run left")
	assert.EqualValues(t, 0, id(), "never started")
}

func TestCanControlRun(t *testing.T) {
	permission := func(mode perm.AccessMode) access_model.Permission {
		p := access_model.Permission{AccessMode: mode}
		p.SetUnitsWithDefaultAccessMode([]*repo_model.RepoUnit{{Type: unit.TypeCode}, {Type: unit.TypeActions}}, mode)
		return p
	}
	repo, archived := &repo_model.Repository{}, &repo_model.Repository{IsArchived: true}
	run, debug := &anorak_model.Run{}, &anorak_model.Run{Debug: true}

	assert.True(t, CanControlRun(permission(perm.AccessModeWrite), repo, run), "a code writer")
	assert.False(t, CanControlRun(permission(perm.AccessModeRead), repo, run), "a reader")
	assert.False(t, CanControlRun(permission(perm.AccessModeWrite), repo, debug), "a debug run needs an admin")
	assert.True(t, CanControlRun(permission(perm.AccessModeAdmin), repo, debug))
	assert.False(t, CanControlRun(permission(perm.AccessModeAdmin), archived, run), "an archived repo")

	only := func(u unit.Type) access_model.Permission {
		p := access_model.Permission{AccessMode: perm.AccessModeWrite}
		p.SetUnitsWithDefaultAccessMode([]*repo_model.RepoUnit{{Type: u}}, perm.AccessModeWrite)
		return p
	}
	assert.True(t, canControlRunOverAPI(permission(perm.AccessModeWrite), repo, run), "over REST: a code and Actions writer")
	assert.False(t, canControlRunOverAPI(only(unit.TypeCode), repo, run), "over REST: a code writer without Actions write")
	assert.False(t, canControlRunOverAPI(only(unit.TypeActions), repo, run), "over REST: an Actions writer without code write")
	assert.True(t, canApproveRunOverAPI(only(unit.TypeActions), repo), "approving needs only Actions write")
	assert.False(t, canApproveRunOverAPI(only(unit.TypeCode), repo))
	assert.False(t, canApproveRunOverAPI(permission(perm.AccessModeAdmin), archived))
}
