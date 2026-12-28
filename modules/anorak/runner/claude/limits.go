// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

const statusRejected = "rejected"

// limits are the windows a rate_limit_event reports, nil for one that reports none Anorak can show.
func limits(m *Message) *runner.Limits {
	ev, err := m.RateLimit()
	if err != nil {
		return nil
	}
	info := ev.Info
	windows := info.UnifiedWindows
	if len(windows) == 0 && info.RateLimitType != "" && (info.Utilization != nil || info.Status == statusRejected) {
		windows = map[string]RateLimitWindow{info.RateLimitType: {Utilization: info.Utilization, ResetsAt: info.ResetsAt, Status: info.Status}}
	}
	l := &runner.Limits{}
	for key, w := range windows {
		name := agent.LimitName(key, "")
		if name == "" || w.ResetsAt <= 0 || w.Utilization == nil && w.Status != statusRejected {
			continue
		}
		used := 100
		if w.Utilization != nil {
			used = int(math.Round(min(max(*w.Utilization, 0), 10) * 100))
		}
		l.Windows = append(l.Windows, agent.LimitWindow{
			Name: name, Label: windowLabel(key), UsedPercent: used, Minutes: windowMinutes(key), Resets: w.ResetsAt, Limited: w.Status == statusRejected,
		})
	}
	if len(l.Windows) == 0 {
		return nil
	}
	limited := info.Status == statusRejected && windowLabel(info.RateLimitType) == "" // one model's limit leaves the others running
	l.Limited = &limited
	return l
}

// windowMinutes is a window's length by its name, which Claude Code gives instead of a length; 0 for a name it
// doesn't tell.
func windowMinutes(key string) int {
	switch {
	case key == "five_hour":
		return 5 * 60
	case key == "seven_day" || strings.HasPrefix(key, "seven_day_"):
		return 7 * 24 * 60
	}
	return 0
}

// windowLabel is the model a window is of by its name, "" for one of every model. Claude Code calls
// seven_day_overage_included "your included Fable usage for this week" in its own messages.
func windowLabel(key string) string {
	if key == "seven_day_overage_included" {
		return "Fable"
	}
	model, weekly := strings.CutPrefix(key, "seven_day_")
	if weekly && (model == "opus" || model == "sonnet") {
		return strings.ToUpper(model[:1]) + model[1:]
	}
	return ""
}

// usageArgs print the CLI's /usage, which it answers itself without a model call: none of its tools, the account's MCP
// servers or settings files, nothing kept on disk.
var usageArgs = []string{
	"-p", "--output-format", "json", "--tools", "", "--strict-mcp-config", "--setting-sources", "",
	"--settings", `{"disableAllHooks":true}`, "--no-session-persistence", "/usage",
}

// usageLimit is the most of /usage's answer read, many times its size.
const usageLimit = 256 * 1024

// ReadLimits reads the plan's limits from the CLI's /usage, run as the person start runs it for, as a turn on another
// model never reports a model's own window, such as Fable's.
func (e *Engine) ReadLimits(ctx context.Context, start runner.ProbeStart) (*runner.Limits, error) {
	proc, err := start(ctx, usageArgs...)
	if err != nil {
		return nil, err
	}
	cancel := context.AfterFunc(ctx, func() {
		_ = proc.Stop()
		_ = proc.Stdout.Close()
	})
	defer cancel()
	_ = proc.Stdin.Close()
	out, readErr := io.ReadAll(io.LimitReader(proc.Stdout, usageLimit+1))
	long := readErr == nil && len(out) > usageLimit
	if readErr != nil || long {
		_ = proc.Stop()
	}
	waitErr := proc.Wait()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case long: // stopped for it
		return nil, fmt.Errorf("claude's /usage is over %d bytes", usageLimit)
	case readErr != nil:
		return nil, fmt.Errorf("read claude's /usage: %w", readErr)
	case waitErr != nil:
		return nil, fmt.Errorf("claude's /usage failed: %w", waitErr)
	}
	var res struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("claude's /usage: %w", err)
	}
	return usageLimits(res.Result, time.Now()), nil
}

// usageLine is one of /usage's lines of a window, as Claude Code 2.1.345 prints them: "Current week (Fable): 49% used ·
// resets Dec 27, 11pm (America/New_York)", with more parts such as "day 7 of 7" before the reset.
var usageLine = regexp.MustCompile(`^Current (session|week)(?: \(([^)]{1,64})\))?: <?(\d{1,4})% used(?: · .*)? · resets (.+?)(?: \(([^)]{1,64})\))?$`)

// usageLimits are the windows /usage's text names as a turn's report names them, so either read updates the other's;
// lines it can't read are left out, which leaves the windows to turns. Its percent doesn't say Claude refuses work, so a
// turn's refusal stays until its window resets.
func usageLimits(text string, now time.Time) *runner.Limits {
	l := &runner.Limits{NoRefusals: true}
	for line := range strings.Lines(text) {
		m := usageLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		key := usageKey(m[1], m[2])
		resets := usageResets(m[4], m[5], now)
		used, _ := strconv.Atoi(m[3])
		if key == "" || resets.IsZero() || len(l.Windows) == agent.MaxLimitWindows {
			continue
		}
		label := windowLabel(key)
		if label == "" && strings.HasPrefix(key, "seven_day_") {
			label = agent.LimitLabel(strings.TrimSuffix(m[2], " only"))
		}
		l.Windows = append(l.Windows, agent.LimitWindow{Name: key, Label: label, UsedPercent: min(used, 1000), Minutes: windowMinutes(key), Resets: resets.Unix()})
	}
	return l
}

// usageKey is the name a turn's report gives the window /usage calls Current span (scope), "" for one it can't tell.
func usageKey(span, scope string) string {
	model := strings.ToLower(strings.TrimSuffix(scope, " only"))
	switch {
	case span == "session" && scope == "":
		return "five_hour"
	case span != "week":
		return ""
	case scope == "" || model == "all models":
		return "seven_day"
	case model == "fable":
		return "seven_day_overage_included"
	}
	return agent.LimitName("seven_day_"+strings.ReplaceAll(model, " ", "_"), "")
}

var usageClock = regexp.MustCompile(`^(?:([A-Z][a-z]{2}) (\d{1,2}), )?(\d{1,2})(?::(\d{2}))?(am|pm)$`)

// usageResets is when a window resets by /usage's words for it, such as "Dec 27, 11pm" or "4:30pm" (today or the next
// day) in zone, the host's own zone when it names none; zero for words it can't read.
func usageResets(at, zone string, now time.Time) time.Time {
	m := usageClock.FindStringSubmatch(at)
	if m == nil {
		return time.Time{}
	}
	loc := time.Local
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return time.Time{}
		}
		loc = l
	}
	hour, _ := strconv.Atoi(m[3])
	minute, _ := strconv.Atoi(m[4])
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}
	}
	hour %= 12
	if m[5] == "pm" {
		hour += 12
	}
	now = now.In(loc)
	if m[1] == "" {
		t := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
		if t.Before(now.Add(-time.Hour)) {
			t = t.AddDate(0, 0, 1)
		}
		return t
	}
	month, err := time.Parse("Jan", m[1])
	day, _ := strconv.Atoi(m[2])
	if err != nil || day < 1 || day > 31 {
		return time.Time{}
	}
	for _, year := range []int{now.Year(), now.Year() + 1, now.Year() - 1} { // a reset is days away, across New Year too
		t := time.Date(year, month.Month(), day, hour, minute, 0, 0, loc)
		if d := t.Sub(now); t.Day() == day && d > -48*time.Hour && d < 32*24*time.Hour {
			return t
		}
	}
	return time.Time{}
}
