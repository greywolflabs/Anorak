// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestHeartbeatLimits keeps the plan limits a host reports for the people it maps who are signed in on a plan there,
// each window by its own read, and leaves out a report it can't take without refusing the heartbeat. A heartbeat that
// leaves a window out keeps it; a sign-out or the host no longer mapping the person removes them, a failed check doesn't.
func TestHeartbeatLimits(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	signedIn := agent.ConnectionReport{Person: 2, Engine: "claude", Connected: true, Login: agent.LoginSubscription}
	window := func(name string, used int, age int64) agent.LimitWindow {
		return agent.LimitWindow{Name: name, UsedPercent: used, Minutes: 300, Resets: 2000000000, Age: age}
	}
	beat := func(users []agent.HostUser, conns []agent.ConnectionReport, limits ...agent.LimitReport) {
		t.Helper()
		cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: users, Connections: conns, Limits: limits})
		require.NoError(t, err)
		assert.True(t, cfg.PlanLimits)
	}
	kept := func(owner int64) map[string]*anorak_model.AgentPlanLimit {
		var rows []*anorak_model.AgentPlanLimit
		require.NoError(t, db.GetEngine(f.ctx).Where(builder.Eq{"owner_id": owner, "runner_id": runner.ID}).Find(&rows))
		out := map[string]*anorak_model.AgentPlanLimit{}
		for _, r := range rows {
			out[r.Engine+"/"+r.Name] = r
		}
		return out
	}
	beat(hostUsers(2, 4), []agent.ConnectionReport{signedIn, {Person: 4, Engine: "claude"}},
		agent.LimitReport{Person: 2, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 12, 0), window("seven_day", 40, 60)}},
		agent.LimitReport{Person: 2, Engine: "claude", Windows: []agent.LimitWindow{window("Five Hour", 12, 0)}},
		agent.LimitReport{Person: 2, Engine: "codex", Windows: []agent.LimitWindow{window("codex.primary", 1, 0)}},
		agent.LimitReport{Person: 4, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 1, 0)}},
		agent.LimitReport{Person: 5, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 1, 0)}},
	)
	got := kept(2)
	require.Len(t, got, 2, "the bad report and the engine the host doesn't run left out, the heartbeat taken")
	assert.Equal(t, 12, got["claude/five_hour"].UsedPercent)
	assert.InDelta(t, int64(timeutil.TimeStampNow())-60, int64(got["claude/seven_day"].CheckedUnix), 2, "dated by its age, on the server's clock")
	assert.Empty(t, kept(4), "a person not signed in there")
	assert.Empty(t, kept(5), "a person the host doesn't map")

	beat(hostUsers(2, 4), []agent.ConnectionReport{signedIn}, agent.LimitReport{Person: 2, Engine: "claude", Limited: true, Windows: []agent.LimitWindow{window("five_hour", 100, 0)}})
	got = kept(2)
	assert.Equal(t, 100, got["claude/five_hour"].UsedPercent)
	assert.True(t, got["claude/five_hour"].PlanLimited)
	assert.Equal(t, 40, got["claude/seven_day"].UsedPercent, "a window left out stays")
	beat(hostUsers(2, 4), []agent.ConnectionReport{signedIn}, agent.LimitReport{Person: 2, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 5, 3600)}})
	assert.Equal(t, 100, kept(2)["claude/five_hour"].UsedPercent, "an older read changes nothing")

	beat(hostUsers(2, 4), []agent.ConnectionReport{{Person: 2, Engine: "claude", Result: agent.CheckFailed, Note: "busy"}})
	assert.Len(t, kept(2), 2, "a failed check keeps them")
	beat(hostUsers(2, 4), []agent.ConnectionReport{{Person: 2, Engine: "claude"}})
	assert.Empty(t, kept(2), "signed out")

	beat(hostUsers(2, 4), []agent.ConnectionReport{signedIn}, agent.LimitReport{Person: 2, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 12, 0)}})
	require.Len(t, kept(2), 1)
	beat(hostUsers(4), nil)
	assert.Empty(t, kept(2), "no longer mapped")

	beat(hostUsers(2, 4), []agent.ConnectionReport{signedIn}, agent.LimitReport{Person: 2, Engine: "claude", Windows: []agent.LimitWindow{window("five_hour", 12, 0)}})
	require.Len(t, kept(2), 1)
	require.NoError(t, anorak_model.DeleteAgentHosts(f.ctx, builder.Eq{"id": runner.ID}))
	assert.Empty(t, kept(2), "the host removed")
}

// TestLimitCards groups hosts whose windows all match, each window as its latest check said it, and reads a window
// past its reset since the check as reset, with no percentages, and the pace as the share of the window gone by.
func TestLimitCards(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	hour := int64(time.Hour / time.Second)
	host := func(id int64, used int, resets, checked int64) *hostLimits {
		return &hostLimits{host: &anorak_model.AgentRunner{ID: id, Name: fmt.Sprint("h", id)}, windows: map[string]*anorak_model.AgentPlanLimit{
			"five_hour": {Name: "five_hour", UsedPercent: used, Minutes: 300, ResetsUnix: timeutil.TimeStamp(resets), CheckedUnix: timeutil.TimeStamp(checked)},
		}}
	}
	at := now.Unix()
	groups := groupLimits([]*hostLimits{host(1, 40, at+hour, at-60), host(2, 42, at+hour+30, at-10), host(3, 38, at+hour, at-30), host(4, 40, at+2*hour, at)})
	require.Len(t, groups, 3)
	assert.Len(t, groups[0], 2, "1 and 2 match")
	assert.Equal(t, int64(3), groups[1][0].host.ID, "3 is within 2 of 1 but not of 2: every host must match")
	assert.Equal(t, int64(4), groups[2][0].host.ID, "another reset time")

	card := limitCard("claude", groups[0], now)
	require.Len(t, card.Windows, 1)
	w := card.Windows[0]
	assert.Equal(t, 42, *w.UsedPercent, "the latest check's")
	assert.Equal(t, 58, *w.LeftPercent)
	assert.Equal(t, at-10, w.Checked.Unix())
	assert.Equal(t, 80, *w.PacePercent, "4 of 5 hours gone")
	assert.Equal(t, "under_pace", w.Pace)

	for used, pace := range map[int]string{76: "on_pace", 85: "on_pace", 86: "ahead_of_pace", 74: "under_pace"} {
		assert.Equal(t, pace, limitWindow(host(1, used, at+hour, at).windows["five_hour"], now).Pace, used)
	}
	over := limitWindow(host(1, 130, at+hour, at).windows["five_hour"], now)
	assert.Equal(t, 0, *over.LeftPercent, "never below nothing")

	reset := host(1, 100, at-1, at-hour)
	reset.windows["five_hour"].Limited, reset.windows["five_hour"].PlanLimited = true, true
	card = limitCard("claude", []*hostLimits{reset}, now)
	w = card.Windows[0]
	assert.True(t, w.ResetSinceCheck)
	assert.Nil(t, w.UsedPercent, "never back to full from an old report")
	assert.Nil(t, w.LeftPercent)
	assert.Empty(t, w.Pace)
	assert.False(t, w.Limited)
	assert.False(t, card.Limited, "every window it was limited by reset since")
}
