// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestNext checks every status and trigger against the transition table in docs/anorak/agents.md.
func TestNext(t *testing.T) {
	const (
		q, r, n, p = StatusQueued, StatusRunning, StatusNeedsYou, StatusPlanReady
		i, s, f, d = StatusIdle, StatusStopped, StatusFailed, StatusDone
	)
	allowed := map[Trigger]map[Status]Status{
		TriggerCreated:           {"": q},
		TriggerAttemptStarted:    {q: r},
		TriggerApprovalRequested: {r: n},
		TriggerApprovalAnswered:  {n: r},
		TriggerApprovalWithdrawn: {n: r, r: r},
		TriggerTurnPlanReady:     {r: p},
		TriggerTurnIdle:          {r: i},
		TriggerTurnFailed:        {q: f, r: f, n: f},
		TriggerLeaseLost:         {r: q, n: q},
		TriggerLeaseLostFinal:    {r: f, n: f},
		TriggerMessage:           {p: q, i: q, s: q, f: q},
		TriggerPlanApproved:      {p: q, i: q, s: q, f: q}, // a plan stays approvable after more chat
		TriggerPlanEdited:        {p: p, i: p, s: p, f: p},
		TriggerResumed:           {s: q, f: q},
		TriggerStopped:           {q: s, r: s, n: s},
		TriggerTakeover:          {q: q, r: q, n: q, p: p, i: i, s: s, f: f},
		TriggerClosed:            {q: d, r: d, n: d, p: d, i: d, s: d, f: d},
		TriggerArchived:          {q: d, r: d, n: d, p: d, i: d, s: d, f: d, d: d},
		TriggerReopened:          {d: i},
		TriggerReviewRequested:   {i: q},
		TriggerReviewFixes:       {i: q},

		TriggerCreatedIdle:         {"": i},
		TriggerPullReviewRequested: {i: q, s: q, f: q},
		TriggerPullReplyRequested:  {i: q, s: q, f: q},
	}
	for trigger, ok := range allowed {
		for _, from := range append([]Status{""}, AllStatuses...) {
			got, err := Next(from, trigger)
			if want, has := ok[from]; has {
				assert.NoError(t, err, "%s from %q", trigger, from)
				assert.Equal(t, want, got, "%s from %q", trigger, from)
			} else {
				var te *TransitionError
				assert.ErrorAs(t, err, &te, "%s from %q", trigger, from)
				assert.Equal(t, from, got, "a refused trigger keeps the status")
			}
		}
	}
	assert.Len(t, allowed, len(allTriggers()), "every trigger is tested")
	_, err := Next("paused", TriggerTakeover)
	assert.Error(t, err, "unknown statuses are refused")
}

func TestStartsTurn(t *testing.T) {
	assert.True(t, TriggerMessage.StartsTurn(StatusIdle))
	assert.True(t, TriggerTakeover.StartsTurn(StatusRunning))
	assert.True(t, TriggerReviewRequested.StartsTurn(StatusIdle))
	assert.True(t, TriggerPullReplyRequested.StartsTurn(StatusFailed))
	assert.False(t, TriggerTakeover.StartsTurn(StatusIdle), "taking over a waiting task only changes the driver")
	assert.False(t, TriggerLeaseLost.StartsTurn(StatusRunning), "a lost lease starts a new attempt of the same turn")
}

func TestEndsLease(t *testing.T) {
	ends := []Trigger{
		TriggerTurnPlanReady, TriggerTurnIdle, TriggerTurnFailed, TriggerLeaseLost, TriggerLeaseLostFinal,
		TriggerStopped, TriggerTakeover, TriggerClosed, TriggerArchived,
	}
	voids := []Trigger{TriggerTurnFailed, TriggerLeaseLost, TriggerLeaseLostFinal, TriggerStopped, TriggerTakeover, TriggerClosed, TriggerArchived}
	for trigger := range allTriggers() {
		assert.Equal(t, slices.Contains(ends, trigger), trigger.EndsLease(), "%s ends the lease", trigger)
		assert.Equal(t, slices.Contains(voids, trigger), trigger.VoidsApproval(), "%s voids the approval", trigger)
	}
}

func allTriggers() map[Trigger]bool {
	all := map[Trigger]bool{TriggerCreated: true, TriggerTakeover: true}
	for trigger := range transitions {
		all[trigger] = true
	}
	return all
}

func TestPhaseValid(t *testing.T) {
	assert.True(t, PhasePlan.Valid())
	assert.True(t, PhaseBuild.Valid())
	assert.False(t, PhaseReview.Valid(), "only the server starts a review turn")
	assert.False(t, Phase("debug").Valid(), "unknown modes are refused")
	assert.False(t, Phase("").Valid())
}
