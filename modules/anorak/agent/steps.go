// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// The steps of a job big enough to be an epic (docs/anorak/agents.md, "Epics"), from the agent's set_steps.

// Limits of set_steps.
const (
	MinSteps     = 2 // a one-step job is a single issue
	MaxSteps     = 20
	MaxStepTitle = 120 // characters
	MaxStepText  = 4 * 1024
)

// Step is one step of an epic: its issue's title and what it does.
type Step struct {
	Title string `json:"title"`
	Text  string `json:"text,omitzero"`
}

// ValidSteps says what is wrong with steps as set_steps or Edit plan gives them, nil when nothing is: 2 to 20 of them,
// each titled on one line.
func ValidSteps(steps []Step) error {
	if len(steps) < MinSteps || len(steps) > MaxSteps {
		return fmt.Errorf("give %d to %d steps", MinSteps, MaxSteps)
	}
	for i, s := range steps {
		if n := utf8.RuneCountInString(s.Title); CleanLine(s.Title) != s.Title || n == 0 || n > MaxStepTitle {
			return fmt.Errorf("step %d: title must be 1 to %d characters on one line", i+1, MaxStepTitle)
		}
		if len(s.Text) > MaxStepText || !utf8.ValidString(s.Text) {
			return fmt.Errorf("step %d: text must be at most %d KiB", i+1, MaxStepText/1024)
		}
	}
	return nil
}

// CleanSteps is steps with each title made one line, as set_steps takes them before checking.
func CleanSteps(steps []Step) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		out[i] = Step{Title: CleanLine(s.Title), Text: strings.TrimSpace(s.Text)}
	}
	return out
}
