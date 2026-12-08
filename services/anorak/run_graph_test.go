// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	actions_model "gitea.dev/models/actions"

	"github.com/stretchr/testify/assert"
)

func TestRollUp(t *testing.T) {
	for want, statuses := range map[string][]string{
		"run":  {"ok", "run", "fail"},
		"wait": {"ok", "wait", "pend"}, // a matrix leg waits for a person's approval
		"pend": {"ok", "fail", "pend"}, // a matrix with a job still to run isn't finished, whatever failed
		"fail": {"ok", "fail", "skip"},
		"ok":   {"ok", "skip"},
		"skip": {"skip", "skip"},
	} {
		assert.Equal(t, want, rollUp(statuses), statuses)
	}
}

func TestJobNodeStatus(t *testing.T) {
	running := &actions_model.ActionRunJob{ID: 7, Status: actions_model.StatusRunning}
	assert.Equal(t, "wait", jobNodeStatus(running, map[int64]bool{7: true}))
	assert.Equal(t, "run", jobNodeStatus(running, map[int64]bool{8: true}))
	assert.Equal(t, "ok", jobNodeStatus(&actions_model.ActionRunJob{ID: 7, Status: actions_model.StatusSuccess}, map[int64]bool{7: true}))
}

func TestNodeSecs(t *testing.T) {
	matrix := []*actions_model.ActionRunJob{{Started: 100, Stopped: 150}, {Started: 90, Stopped: 172}}
	assert.EqualValues(t, 82, nodeSecs("ok", matrix, 500), "first start to last stop")
	assert.EqualValues(t, 82, nodeSecs("fail", matrix, 500))
	assert.EqualValues(t, 41, nodeSecs("run", []*actions_model.ActionRunJob{{Started: 100}, {}}, 141), "running since its first job started")
	assert.Zero(t, nodeSecs("pend", []*actions_model.ActionRunJob{{}}, 141))
	assert.Zero(t, nodeSecs("run", []*actions_model.ActionRunJob{{}}, 141), "no job started yet")
}
