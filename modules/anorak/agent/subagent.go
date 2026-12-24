// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

// Bounds of a sub-agent's fields on tool.call and tool.result.
const (
	MaxSubAgentName  = 200 // characters
	MaxSubAgentCount = 100_000_000
)

var (
	subAgentTypeRe  = regexp.MustCompile(`^[A-Za-z0-9_.:\-]{0,64}$`)
	subAgentTypeBad = regexp.MustCompile(`[^A-Za-z0-9_.:\-]`)
)

// SubAgentCall is on the tool.call that starts a sub-agent: what it is called, its kind in the engine's word, the model
// and effort the call asked for, and whether the engine runs it beside the main agent.
type SubAgentCall struct {
	Name       string `json:"name,omitzero"`
	Type       string `json:"type,omitzero"`
	Model      string `json:"model,omitzero"`
	Effort     string `json:"effort,omitzero"`
	Background bool   `json:"background,omitzero"`
}

// Fit cuts and cleans what an engine says to the server's bounds, so the server never refuses the batch it is in. With
// no name, the prompt's first line is one.
func (s *SubAgentCall) Fit(prompt string) {
	s.Name = CleanLine(s.Name)
	if s.Name == "" {
		line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
		s.Name = cutRunes(CleanLine(line), 80)
	}
	s.Name = cutRunes(s.Name, MaxSubAgentName)
	s.Type = subAgentTypeBad.ReplaceAllString(s.Type, "_")
	s.Type = s.Type[:min(len(s.Type), 64)]
	if !ValidModel(s.Model) {
		s.Model = ""
	}
	if !ValidEffort(s.Effort) {
		s.Effort = ""
	}
}

func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// Check cleans the name to one line, as a headline is, and refuses a field out of its bounds.
func (s *SubAgentCall) Check() error {
	if s == nil {
		return nil
	}
	s.Name = CleanLine(s.Name)
	if utf8.RuneCountInString(s.Name) > MaxSubAgentName || !subAgentTypeRe.MatchString(s.Type) || !ValidModel(s.Model) || !ValidEffort(s.Effort) {
		return errors.New("sub_agent has a name of at most 200 characters, a type of at most 64 name characters, and a model and effort of their forms")
	}
	return nil
}

// SubAgentResult is on the tool.result that ends a sub-agent: the engine's own report, claims like a turn's.
type SubAgentResult struct {
	Model      string `json:"model,omitzero"` // the one that ran it
	Tokens     int64  `json:"tokens,omitzero"`
	DurationMS int64  `json:"duration_ms,omitzero"`
	Steps      int64  `json:"steps,omitzero"`
	// LaunchedOnly: the result is its launch in the background, an end the engine gives no way to follow
	LaunchedOnly bool `json:"launched_only,omitzero"`
}

// Fit brings an engine's report into the server's bounds.
func (s *SubAgentResult) Fit() {
	for _, n := range []*int64{&s.Tokens, &s.DurationMS, &s.Steps} {
		*n = min(max(*n, 0), MaxSubAgentCount)
	}
	if !ValidModel(s.Model) {
		s.Model = ""
	}
}

func (s *SubAgentResult) Check() error {
	if s == nil {
		return nil
	}
	for _, n := range []int64{s.Tokens, s.DurationMS, s.Steps} {
		if n < 0 || n > MaxSubAgentCount {
			return errors.New("sub_agent's tokens, duration_ms and steps are 0 to 100000000")
		}
	}
	if !ValidModel(s.Model) {
		return errors.New("sub_agent's model is not a model's form")
	}
	return nil
}

// StepFilter tells, fed a task's events in seq order, which are a sub-agent's steps, by the rules the server's list of
// sub-agents follows: the main agent never saw them, so text made from events for an engine leaves them out. Its zero
// value is ready.
type StepFilter struct {
	turns    map[string]*turnSteps
	requests map[string]bool // approval requests of steps
}

type turnSteps struct {
	subs   map[string]int   // the turn's sub-agents by call_id, the first with each: their order of start
	open   map[string][]int // a call_id's steps without a result yet: the order of the sub-agent each is under
	latest map[string]bool  // whether the turn's latest call with a call_id is a step
}

func (f *StepFilter) turn(id string) *turnSteps {
	if f.turns == nil {
		f.turns, f.requests = map[string]*turnSteps{}, map[string]bool{}
	}
	t := f.turns[id]
	if t == nil {
		t = &turnSteps{subs: map[string]int{}, open: map[string][]int{}, latest: map[string]bool{}}
		f.turns[id] = t
	}
	return t
}

// Started tells the filter of a sub-agent its turn started before the events it is fed, in order of start.
func (f *StepFilter) Started(turn, callID string) {
	if t := f.turn(turn); callID != "" {
		if _, known := t.subs[callID]; !known {
			t.subs[callID] = len(t.subs)
		}
	}
}

// Step takes the task's next event and reports whether it is a sub-agent's step: a call made under a sub-agent of its
// turn (a sub-agent another started too), the result of an open step with its call_id (the one under the
// earliest-started sub-agent), and the approvals of such calls. A parent that names no sub-agent of the turn makes an
// approval follow the turn's latest call with its call_id.
func (f *StepFilter) Step(e *Envelope) bool {
	switch e.Kind {
	case KindToolCall:
		var c ToolCall
		if json.Unmarshal(e.Data, &c) != nil {
			return false
		}
		t := f.turn(e.Turn)
		under, step := t.subs[c.Parent]
		step = step && c.Parent != ""
		if step {
			t.open[c.CallID] = append(t.open[c.CallID], under)
		}
		if c.SubAgent != nil {
			f.Started(e.Turn, c.CallID)
		}
		t.latest[c.CallID] = step
		return step
	case KindToolResult:
		var r ToolResult
		if json.Unmarshal(e.Data, &r) != nil {
			return false
		}
		t := f.turn(e.Turn)
		under := t.open[r.CallID]
		if len(under) == 0 {
			return false
		}
		first := slices.Index(under, slices.Min(under))
		t.open[r.CallID] = slices.Delete(under, first, first+1)
		return true
	case KindApprovalRequested:
		var d ApprovalRequested
		if json.Unmarshal(e.Data, &d) != nil {
			return false
		}
		t := f.turn(e.Turn)
		_, step := t.subs[d.Parent]
		if d.Parent == "" || !step {
			step = t.latest[d.CallID]
		}
		if step {
			f.requests[d.RequestID] = true
		}
		return step
	case KindApprovalAnswered:
		var d ApprovalAnswered
		return json.Unmarshal(e.Data, &d) == nil && f.requests[d.RequestID]
	case KindApprovalVoided:
		var d ApprovalVoided
		return json.Unmarshal(e.Data, &d) == nil && f.requests[d.RequestID]
	}
	return false
}
