// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Bounds of a heartbeat's plan limit reports.
const (
	MaxLimitReports = 256
	MaxLimitWindows = 16
	// MaxLimitBytes is the most a heartbeat's limit reports take, as encoded: more go in later heartbeats.
	MaxLimitBytes = 64 * 1024
	// MaxLimitAge is the oldest read a host reports, in seconds.
	MaxLimitAge     = 30 * 24 * 60 * 60
	maxLimitUsed    = 1000
	maxLimitMinutes = 366 * 24 * 60
)

// LimitReport is a person's plan limit windows on an engine, as the engine's own program said them on the host when
// run as the person: metadata only, never an account's id, name or address. Limited is the engine saying the plan
// refuses work now, whichever window it is.
type LimitReport struct {
	Person  int64         `json:"person"`
	Engine  string        `json:"engine"`
	Limited bool          `json:"limited,omitzero"`
	Windows []LimitWindow `json:"windows"`
}

// LimitWindow is one limit window. Age is how many seconds ago the host read it, so the server dates it by its own
// clock. Limited is the engine saying this window is at its limit.
type LimitWindow struct {
	Name        string `json:"name"`             // the engine's key, as LimitName makes it
	Label       string `json:"label,omitzero"`   // the engine's own name for a window of one model, as LimitLabel makes it
	UsedPercent int    `json:"used_percent"`     // can pass 100 when an engine lets usage run past its cap
	Minutes     int    `json:"minutes,omitzero"` // the window's length, 0 when the engine doesn't say
	Resets      int64  `json:"resets"`           // Unix seconds
	Limited     bool   `json:"limited,omitzero"`
	Age         int64  `json:"age"`
}

var (
	limitNameRe  = regexp.MustCompile(`^[a-z0-9_\-]{1,48}(\.(primary|secondary))?$`)
	limitLabelRe = regexp.MustCompile(`^[A-Za-z0-9 ._\-()]{1,64}$`)
	// limitIDLike is a run that could be an account's or a request's id rather than a window's name.
	limitIDLike = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-|[0-9a-f]{16}|[0-9]{6}`)
)

// LimitName is the name a window is reported under: key as the engine gives it, lower-cased, with part (primary or
// secondary) for an engine whose windows come in pairs. A key that could be an id becomes "other"; "" is a key that
// can't be a name.
func LimitName(key, part string) string {
	key = strings.ToLower(key)
	if limitIDLike.MatchString(key) {
		key = "other"
	}
	name := key
	if part != "" {
		name += "." + part
	}
	if !limitNameRe.MatchString(name) {
		return ""
	}
	return name
}

// LimitLabel is the engine's own name for a window, or "" for one that could hold more than a model's name.
func LimitLabel(s string) string {
	s = strings.TrimSpace(s)
	if !limitLabelRe.MatchString(s) || limitIDLike.MatchString(s) {
		return ""
	}
	return s
}

// ValidateLimitReport checks a limit report.
func ValidateLimitReport(r LimitReport) error {
	if r.Person <= 0 || !engineNameRe.MatchString(r.Engine) {
		return errors.New("a limit report needs a person and an engine name")
	}
	if len(r.Windows) == 0 || len(r.Windows) > MaxLimitWindows {
		return fmt.Errorf("a limit report has 1 to %d windows", MaxLimitWindows)
	}
	seen := map[string]bool{}
	for _, w := range r.Windows {
		switch {
		case !limitNameRe.MatchString(w.Name) || limitIDLike.MatchString(w.Name) || seen[w.Name]:
			return errors.New("a limit window's name is not one name of lower-case letters, digits and _-, nor an id") // not quoted: it may be one
		case w.Label != "" && LimitLabel(w.Label) != w.Label:
			return errors.New("a limit window's label is at most 64 letters, digits, spaces and ._-()")
		case w.UsedPercent < 0 || w.UsedPercent > maxLimitUsed:
			return fmt.Errorf("a limit window's used percent is 0 to %d", maxLimitUsed)
		case w.Minutes < 0 || w.Minutes > maxLimitMinutes:
			return errors.New("a limit window is at most a year long")
		case w.Resets <= 0:
			return errors.New("a limit window needs its reset time")
		case w.Age < 0 || w.Age > MaxLimitAge:
			return fmt.Errorf("a limit window was read 0 to %d seconds ago", MaxLimitAge)
		}
		seen[w.Name] = true
	}
	return nil
}
