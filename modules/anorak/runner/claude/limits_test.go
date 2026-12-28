// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLimitsOfOneModel keeps Fable's weekly window, as Claude Code 2.1.345 reported it, apart from the plan's: labelled
// with the model, and at its limit without the plan being at one.
func TestLimitsOfOneModel(t *testing.T) {
	l := limits(&Message{Type: TypeRateLimit, Raw: json.Value(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected",` +
		`"resetsAt":1900000000,"rateLimitType":"seven_day_overage_included","unifiedWindows":{` +
		`"seven_day":{"utilization":0.73,"resetsAt":2000000000,"status":"allowed"},` +
		`"seven_day_overage_included":{"utilization":1,"resetsAt":1900000000,"status":"rejected"},` +
		`"seven_day_cowork":{"utilization":0.1,"resetsAt":2000000000,"status":"allowed"},` +
		`"opus":{"utilization":0.1,"resetsAt":2000000000,"status":"allowed"}}}}`)})
	require.NotNil(t, l)
	labels := map[string]string{}
	for _, w := range l.Windows {
		labels[w.Name] = w.Label
	}
	assert.Equal(t, map[string]string{"seven_day": "", "seven_day_overage_included": "Fable", "seven_day_cowork": "", "opus": ""}, labels)
	assert.False(t, *l.Limited, "Fable's limit leaves the other models running")
}

var _ runner.LimitsReader = (*Engine)(nil)

// TestUsageLimits reads the windows from /usage's text as Claude Code 2.1.345 printed it, named as a turn names them.
func TestUsageLimits(t *testing.T) {
	now := time.Date(2026, 12, 27, 16, 20, 0, 0, time.UTC)
	l := usageLimits("You are currently using your subscription to power your Claude Code usage\n\n"+
		"Current session: 12% used · resets 4:30pm (America/New_York)\n"+
		"Current week (all models): 76% used · day 7 of 7 · resets Dec 27, 11pm (America/New_York)\n"+
		"Current week (Fable): 1200% used · resets Jan 2, 9am (America/New_York)\n"+
		"Current week (Sonnet only): 3% used · resets Dec 27, 11pm (Mars/Olympus)\n\n"+
		"Last 24h · 6704 requests · 71 sessions\n  79%  Start fresh when you switch tasks · run /clear\n", now)
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	assert.Equal(t, []agent.LimitWindow{
		{Name: "five_hour", UsedPercent: 12, Minutes: 300, Resets: time.Date(2026, 12, 27, 16, 30, 0, 0, ny).Unix()},
		{Name: "seven_day", UsedPercent: 76, Minutes: 7 * 24 * 60, Resets: time.Date(2026, 12, 27, 23, 0, 0, 0, ny).Unix()},
		{Name: "seven_day_overage_included", Label: "Fable", UsedPercent: 1000, Minutes: 7 * 24 * 60, Resets: time.Date(2027, 1, 2, 9, 0, 0, 0, ny).Unix()},
	}, l.Windows, "an unknown zone leaves its line out")
	assert.Nil(t, l.Limited, "a percent never says Claude refuses work, so a turn's refusal stays")
	assert.True(t, l.NoRefusals)

	assert.Empty(t, usageLimits("Current week (all models): 76% used · resets in a while\nUsage is unavailable", now).Windows)
}

// TestReadLimits runs /usage through a fake CLI: its JSON answer gives the windows, and one too long is stopped.
func TestReadLimits(t *testing.T) {
	fake := func(answer string) runner.ProbeStart {
		return func(_ context.Context, args ...string) (*runner.Process, error) {
			assert.Equal(t, "/usage", args[len(args)-1])
			stdinR, stdinW := io.Pipe()
			outR, outW := io.Pipe()
			go func() {
				_, _ = io.WriteString(outW, answer)
				_ = outW.Close()
			}()
			stop := func() error { return outR.Close() }
			return runner.NewProcess(stdinW, outR, func() error { return stdinR.Close() }, stop), nil
		}
	}
	e := &Engine{}
	l, err := e.ReadLimits(t.Context(), fake(`{"result":"Current week (all models): 76% used · resets 11pm (UTC)"}`))
	require.NoError(t, err)
	require.Len(t, l.Windows, 1)
	assert.Equal(t, 76, l.Windows[0].UsedPercent)

	_, err = e.ReadLimits(t.Context(), fake(`{"result":"`+strings.Repeat("a", usageLimit)+`"}`))
	assert.ErrorContains(t, err, "over")
}
