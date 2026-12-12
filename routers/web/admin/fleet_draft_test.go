// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"testing"

	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/contexttest"

	"github.com/stretchr/testify/assert"
)

func TestPromoteFlash(t *testing.T) {
	ctx, _ := contexttest.MockContext(t, "/-/admin/actions/fleet/promote")
	applied := func(state, msg string) *anorak_service.FleetPromoted {
		return &anorak_service.FleetPromoted{Version: 4, RunsHere: true, Apply: &anorak_service.FleetApplyState{State: state, Message: msg}}
	}
	for _, c := range []struct {
		out  *anorak_service.FleetPromoted
		ok   bool
		want string
	}{
		{&anorak_service.FleetPromoted{Promoted: anorak_service.Promoted{Number: 5, URL: "/u/fleet-1/pulls/5", Waiting: true}}, true, `actions.fleet.promoted_waiting_review:<a href="/u/fleet-1/pulls/5">#5</a>`},
		{&anorak_service.FleetPromoted{Version: 4, NotHere: "no runner containers start on this machine"}, true, "actions.fleet.promoted_not_here:4,no runner containers start on this machine"},
		{applied("applied", ""), true, "actions.fleet.promoted_applied:4"},
		{applied("building", ""), true, "actions.fleet.promoted_building:4"},
		{applied("waiting", "the machine is full"), false, "actions.fleet.promoted_waits:4,the machine is full"},
		{applied("skipped", "a push landed"), false, "actions.fleet.promoted_not_applied:4,a push landed"},
	} {
		ok, msg := promoteFlash(ctx, c.out)
		assert.Equal(t, c.ok, ok, c.want)
		assert.Equal(t, c.want, string(msg))
	}
	waiting := &anorak_service.FleetPromoted{Promoted: anorak_service.Promoted{Waiting: true}}
	assert.Equal(t, "/-/admin/actions/fleet/edit", promoteLanding(waiting, ""))
	assert.Equal(t, "/-/admin/actions/fleet/edit?draft=anorak%2Ffleet-task", promoteLanding(waiting, "anorak/fleet-task"))
	assert.Equal(t, "/-/admin/actions/fleet", promoteLanding(applied("applied", ""), "anorak/fleet-task"))
}
