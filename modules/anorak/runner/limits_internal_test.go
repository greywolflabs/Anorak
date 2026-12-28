// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func limitsRunner(keys ...connKey) *Runner {
	r := &Runner{log: slog.New(slog.NewTextHandler(io.Discard, nil)), connections: map[connKey]agent.ConnectionReport{}, limits: map[connKey]*limitState{}}
	for _, k := range keys {
		r.connections[k] = agent.ConnectionReport{Person: k.person, Engine: k.engine, Connected: true, Login: agent.LoginSubscription}
	}
	return r
}

// TestSetLimitsOrder: a window keeps the latest read whichever ends first, as an ask begun before a turn's report and
// ending after it; a read without the window leaves it as it was.
func TestSetLimitsOrder(t *testing.T) {
	k := connKey{2, "codex"}
	r := limitsRunner(k)
	t0 := time.Unix(1_900_000_000, 0)
	used := func(p int) *Limits {
		return &Limits{Limited: new(p >= 100), Windows: []agent.LimitWindow{{Name: "codex.primary", Label: "codex", UsedPercent: p, Minutes: 300}}}
	}
	r.setLimits(k, used(40), t0.Add(time.Second)) // the turn's report
	r.setLimits(k, used(100), t0)                 // the ask that began before it
	st := r.limits[k]
	assert.Equal(t, 40, st.windows["codex.primary"].UsedPercent)
	assert.False(t, st.limited)
	assert.Equal(t, t0.Add(time.Second), st.asked)

	r.setLimits(k, &Limits{Windows: []agent.LimitWindow{{Name: "codex.secondary", Label: "codex", UsedPercent: 3, Minutes: 10080}}}, t0.Add(2*time.Second))
	assert.Equal(t, 40, st.windows["codex.primary"].UsedPercent)
	assert.Equal(t, 3, st.windows["codex.secondary"].UsedPercent)

	r.setLimits(connKey{3, "codex"}, used(5), t0) // not signed in on a plan
	assert.NotContains(t, r.limits, connKey{3, "codex"})
}

// TestSetLimitsNoRefusals: a read that can't tell a refusal keeps a turn's until its window resets, the plan's with it.
func TestSetLimitsNoRefusals(t *testing.T) {
	k := connKey{2, "claude"}
	r := limitsRunner(k)
	t0 := time.Unix(1_900_000_000, 0)
	week := func(resets int64, limited bool) agent.LimitWindow {
		return agent.LimitWindow{Name: "seven_day", UsedPercent: 98, Minutes: 10080, Resets: resets, Limited: limited}
	}
	fable := agent.LimitWindow{Name: "seven_day_overage_included", Label: "Fable", UsedPercent: 90, Minutes: 10080, Resets: 1_900_100_000, Limited: true}
	r.setLimits(k, &Limits{Limited: new(true), Windows: []agent.LimitWindow{week(1_900_100_000, true), fable}}, t0) // a turn's refusal
	fable.Limited = false
	r.setLimits(k, &Limits{NoRefusals: true, Windows: []agent.LimitWindow{fable}}, t0.Add(time.Minute))
	r.setLimits(k, &Limits{NoRefusals: true, Windows: []agent.LimitWindow{week(1_900_099_980, false)}}, t0.Add(2*time.Minute)) // to the minute
	st := r.limits[k]
	assert.Equal(t, int64(1_900_100_000), st.windows["seven_day"].Resets)
	assert.True(t, st.windows["seven_day_overage_included"].Limited)
	assert.True(t, st.windows["seven_day"].Limited)
	assert.True(t, st.limited)

	after := time.Unix(1_900_100_001, 0)
	r.setLimits(k, &Limits{NoRefusals: true, Windows: []agent.LimitWindow{week(1_900_700_000, false)}}, after) // reset
	assert.False(t, st.windows["seven_day"].Limited)
	assert.False(t, st.limited)

	r.setLimits(k, &Limits{Limited: new(true)}, after.Add(time.Second)) // a refusal no window says
	r.setLimits(k, &Limits{NoRefusals: true}, after.Add(time.Minute))
	assert.True(t, st.limited, "only a turn ends a refusal no window keeps")
}

// TestLimitPage: a page holds what fits in the room it is given and the next goes on from there, so every sign-in is
// sent in turn.
func TestLimitPage(t *testing.T) {
	keys := []connKey{{2, "claude"}, {3, "claude"}, {4, "claude"}}
	r := limitsRunner(keys...)
	now := time.Unix(1_900_000_000, 0)
	for _, k := range keys {
		r.setLimits(k, &Limits{Windows: []agent.LimitWindow{{Name: "five_hour", Label: "5-hour", UsedPercent: 10, Minutes: 300, Resets: 1_900_018_000}}}, now)
	}
	all := r.limitPageLocked(now, agent.MaxLimitBytes)
	require.Len(t, all, 3)
	one, _ := json.Marshal(all[0])
	room := 2 + 2*(len(one)+1)

	var sent []int64
	for range 3 {
		page := r.limitPageLocked(now, room)
		b, _ := json.Marshal(page)
		assert.LessOrEqual(t, len(b), room)
		for _, l := range page {
			sent = append(sent, l.Person)
		}
	}
	assert.Equal(t, []int64{2, 3, 4, 2, 3, 4}, sent)
}
