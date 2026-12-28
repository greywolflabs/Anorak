// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLimitNames(t *testing.T) {
	assert.Equal(t, "seven_day_opus", LimitName("seven_day_opus", ""))
	assert.Equal(t, "codex.primary", LimitName("codex", "primary"))
	assert.Equal(t, "gpt-6-luna.secondary", LimitName("GPT-6-Luna", "secondary"))
	assert.Equal(t, "other.primary", LimitName("8ed7bdf0-49d2-4a2d-9c3c-61ff6f2dd232", "primary"), "an id is never a name")
	assert.Equal(t, "other.primary", LimitName("acct1234567", "primary"))
	assert.Empty(t, LimitName("a name@example.com", ""))
	assert.Empty(t, LimitName(strings.Repeat("z", 49), ""), "too long")

	assert.Equal(t, "GPT-6 Luna (mini)", LimitLabel(" GPT-6 Luna (mini) "))
	for _, s := range []string{"tj@example.com", "Team 8ed7bdf049d24a2d9c3c", "Acct 1234567", strings.Repeat("a", 65), "a\nb"} {
		assert.Empty(t, LimitLabel(s), s)
	}
}

func TestValidateLimitReport(t *testing.T) {
	w := LimitWindow{Name: "five_hour", UsedPercent: 12, Minutes: 300, Resets: 1798354567, Age: 30}
	assert.NoError(t, ValidateLimitReport(LimitReport{Person: 2, Engine: EngineClaude, Windows: []LimitWindow{w, {Name: "codex.primary", Label: "GPT-6", UsedPercent: 120, Resets: 1}}}))
	many := make([]LimitWindow, MaxLimitWindows+1)
	for i := range many {
		many[i] = w
		many[i].Name = fmt.Sprint("w", i)
	}
	for name, change := range map[string]func(*LimitReport){
		"no person":      func(r *LimitReport) { r.Person = 0 },
		"bad engine":     func(r *LimitReport) { r.Engine = "Claude Code" },
		"no windows":     func(r *LimitReport) { r.Windows = nil },
		"too many":       func(r *LimitReport) { r.Windows = many },
		"twice":          func(r *LimitReport) { r.Windows = append(r.Windows, w) },
		"bad name":       func(r *LimitReport) { r.Windows[0].Name = "Five Hour" },
		"an id":          func(r *LimitReport) { r.Windows[0].Name = "8ed7bdf049d24a2d9c3c.primary" },
		"bad label":      func(r *LimitReport) { r.Windows[0].Label = "tj@example.com" },
		"negative":       func(r *LimitReport) { r.Windows[0].UsedPercent = -1 },
		"past 1000":      func(r *LimitReport) { r.Windows[0].UsedPercent = 1001 },
		"too long":       func(r *LimitReport) { r.Windows[0].Minutes = 400 * 24 * 60 },
		"no reset":       func(r *LimitReport) { r.Windows[0].Resets = 0 },
		"read in future": func(r *LimitReport) { r.Windows[0].Age = -1 },
		"too old":        func(r *LimitReport) { r.Windows[0].Age = MaxLimitAge + 1 },
	} {
		r := LimitReport{Person: 2, Engine: EngineClaude, Windows: []LimitWindow{w}}
		change(&r)
		err := ValidateLimitReport(r)
		if assert.Error(t, err, name) {
			assert.NotContains(t, err.Error(), "8ed7bdf049d24a2d9c3c", "an id isn't logged")
		}
	}
}
