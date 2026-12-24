// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// subAgentTools are the CLI's tools that start a sub-agent: Agent, and Task in older versions.
var subAgentTools = map[string]bool{"Agent": true, "Task": true}

// localAgent is the task_type of a sub-agent's task_started; a background command's is local_bash.
const localAgent = "local_agent"

// subAgent is a sub-agent call of the session's (docs/anorak/agents.md, "Engines"). The loop's alone.
type subAgent struct {
	parent     string          // the CLI's ID of the sub-agent call it was made under, empty for the main agent's
	call       *agent.ToolCall // held until its launch says whether it runs in the background; nil once released
	sent       bool            // its call went out, so what names it may follow
	launched   bool            // its task_started came
	launch     *AgentToolResult
	usage      *TaskUsage // from its notification
	ended      bool       // its notification came
	endStatus  string
	summary    string
	answered   bool // its result went out, or never will
	background bool
	lastText   string // its latest message, the answer of one in the background
}

// heldEvent is an event made under a sub-agent call that hasn't gone out: sent after it, or without its parent at the
// turn's end.
type heldEvent struct {
	parent string
	id     string // the CLI's ID of the call it is, if it is one
	kind   agent.Kind
	data   any
}

// subAgents are the session's sub-agents, by the CLI's ID of their calls.
type subAgents struct {
	byCall  map[string]*subAgent
	order   []string          // their calls in the order they came
	byAgent map[string]string // a running sub-agent's agent ID → its call's ID
	tasks   map[string]bool   // local_agent tasks started and not yet ended, by task ID
	waiting []heldEvent       // in the order they came
}

func (s *session) subs() *subAgents {
	if s.sub == nil {
		s.sub = &subAgents{byCall: map[string]*subAgent{}, byAgent: map[string]string{}, tasks: map[string]bool{}}
	}
	return s.sub
}

// subAgentCall is what a sub-agent call says about the sub-agent, cut and cleaned to the server's bounds so it never
// refuses the batch, and the call's input, which always holds prompt.
func subAgentCall(input json.Value) (*agent.SubAgentCall, json.Value) {
	var in struct {
		Description  string  `json:"description"`
		Prompt       *string `json:"prompt"`
		SubagentType string  `json:"subagent_type"`
		Model        string  `json:"model"`
		Effort       string  `json:"effort"`
		Background   bool    `json:"run_in_background"`
	}
	_ = json.Unmarshal(input, &in)
	sa := &agent.SubAgentCall{Name: in.Description, Type: in.SubagentType, Model: in.Model, Effort: in.Effort, Background: in.Background}
	prompt := ""
	if in.Prompt != nil {
		prompt = *in.Prompt
	}
	sa.Fit(prompt)
	if in.Prompt == nil {
		var fields map[string]json.Value
		if json.Unmarshal(input, &fields) == nil {
			if fields == nil {
				fields = map[string]json.Value{}
			}
			fields["prompt"] = json.Value(`""`)
			if raw, err := json.MarshalDeterministic(fields); err == nil {
				input = raw
			}
		}
	}
	return sa, input
}

// subAgentResult is the engine's report on a sub-agent's end, in the server's bounds.
func subAgentResult(model string, tokens, durationMS, steps int64) *agent.SubAgentResult {
	r := &agent.SubAgentResult{Model: model, Tokens: tokens, DurationMS: durationMS, Steps: steps}
	r.Fit()
	return r
}

// holdCall keeps a sub-agent's call back until its launch says whether it runs in the background; one that must go out
// first goes as its input asked.
func (s *session) holdCall(parent, id string, call agent.ToolCall) {
	subs := s.subs()
	if subs.byCall[id] != nil { // an ID the CLI used again: an ordinary call
		call.SubAgent = nil
		s.emitUnder(parent, "", agent.KindToolCall, call)
		return
	}
	subs.byCall[id] = &subAgent{parent: parent, call: &call, background: call.SubAgent.Background}
	subs.order = append(subs.order, id)
}

// release sends a held sub-agent call, after the one it was made under.
func (s *session) release(id string) {
	sa := s.subs().byCall[id]
	if sa == nil || sa.call == nil {
		return
	}
	call := *sa.call
	call.SubAgent.Background = sa.background
	sa.call = nil
	s.emitUnder(sa.parent, id, agent.KindToolCall, call)
}

// emitUnder sends an event made under the sub-agent call parent (the CLI's ID, empty for the main agent's) once that
// call is out: a held call goes out first, and an event under one that hasn't come waits for it. id is the CLI's ID of
// the call the event is, when it is a sub-agent's call.
func (s *session) emitUnder(parent, id string, kind agent.Kind, data any) {
	if parent != "" {
		s.release(parent)
		if sa := s.subs().byCall[parent]; sa == nil || !sa.sent {
			s.sub.waiting = append(s.sub.waiting, heldEvent{parent, id, kind, data})
			return
		}
	}
	s.emit(kind, data)
	if sa := s.subs().byCall[id]; id != "" && sa != nil && sa.call == nil && !sa.sent {
		sa.sent = true
		waiting := s.sub.waiting
		s.sub.waiting = nil
		for _, h := range waiting {
			if h.parent == id {
				s.emitUnder(h.parent, h.id, h.kind, h.data)
			} else {
				s.sub.waiting = append(s.sub.waiting, h)
			}
		}
	}
}

// flushSubAgents sends, at the turn's end, the sub-agent calls still held and what waited for a call that never came,
// without its parent. Held results don't go: those sub-agents stay unanswered.
func (s *session) flushSubAgents() {
	if s.sub == nil {
		return
	}
	for _, id := range s.sub.order {
		s.release(id)
	}
	for _, h := range s.sub.waiting {
		if c, ok := h.data.(agent.ToolCall); ok && s.sub.byCall[h.parent] == nil { // its parent never came
			c.Parent = ""
			h.data = c
		}
		s.emit(h.kind, h.data)
	}
	s.sub.waiting = nil
}

// taskStarted takes a sub-agent's launch: whether it runs in the background, and that the turn waits for it.
func (s *session) taskStarted(t *TaskStarted) {
	if t.TaskType != localAgent {
		return
	}
	subs := s.subs()
	subs.tasks[t.TaskID] = true
	subs.byAgent[t.TaskID] = t.ToolUseID
	if sa := subs.byCall[t.ToolUseID]; sa != nil {
		sa.launched, sa.background = true, t.IsBackgrounded
		s.release(t.ToolUseID)
	}
}

// taskEnded takes a sub-agent's end; a background one's result goes out with it.
func (s *session) taskEnded(n *TaskNotification) {
	subs := s.subs()
	delete(subs.tasks, n.TaskID)
	sa := subs.byCall[n.ToolUseID]
	if sa == nil {
		return
	}
	sa.ended, sa.usage, sa.endStatus, sa.summary = true, &n.Usage, n.Status, n.Summary
	if sa.launch != nil && !sa.answered {
		s.backgroundEnd(n.ToolUseID, sa)
	}
}

// backgroundEnd sends the result of a sub-agent in the background, once it ended: its last message is its answer.
func (s *session) backgroundEnd(id string, sa *subAgent) {
	sa.answered = true
	s.mu.Lock()
	interrupted := s.interrupted
	s.mu.Unlock()
	if interrupted { // Stop ended it: it stays unanswered
		return
	}
	status := agent.ToolOK
	if sa.endStatus != "completed" {
		status = agent.ToolError
	}
	s.emitUnder(sa.parent, "", agent.KindToolResult, agent.ToolResult{
		CallID: safeName(id), Status: status, Output: cmpText(sa.lastText, sa.summary),
		SubAgent: subAgentResult(sa.launch.ResolvedModel, sa.usage.TotalTokens, sa.usage.DurationMS, sa.usage.ToolUses),
	})
}

// subAgentEnd takes the result of a sub-agent's call, and reports false when it isn't one.
func (s *session) subAgentEnd(parent string, b *ContentBlock, status agent.ToolStatus, use *AgentToolResult) bool {
	sa := s.subs().byCall[b.ToolUseID]
	if sa == nil || sa.answered {
		return false
	}
	if use != nil && use.IsAsync { // launched in the background: its end is the notification
		sa.background = true
		s.release(b.ToolUseID)
		if sa.launched {
			sa.launch = use
			if sa.ended { // its end came first
				s.backgroundEnd(b.ToolUseID, sa)
			}
			return true
		}
		// no way to follow it: the launch is its result
	} else {
		s.release(b.ToolUseID)
	}
	sa.answered = true
	s.mu.Lock()
	interrupted := s.interrupted
	s.mu.Unlock()
	if interrupted && status != agent.ToolOK { // cut off by Stop: it stays unanswered
		return true
	}
	r := agent.ToolResult{CallID: safeName(b.ToolUseID), Status: status, Output: resultText(b.Content)}
	switch {
	case use != nil && !use.IsAsync && use.Status == "completed":
		if answer := resultText(use.Content); answer != "" {
			r.Output = answer // the result's own text starts with a note the CLI adds
		}
		r.SubAgent = subAgentResult(use.ResolvedModel, use.TotalTokens, use.TotalDurationMS, use.TotalToolUseCount)
	case use != nil && use.IsAsync:
		r.SubAgent = subAgentResult(use.ResolvedModel, 0, 0, 0)
		r.SubAgent.LaunchedOnly = status == agent.ToolOK
	case sa.usage != nil:
		r.SubAgent = subAgentResult("", sa.usage.TotalTokens, sa.usage.DurationMS, sa.usage.ToolUses)
	}
	s.emitUnder(parent, "", agent.KindToolResult, r)
	return true
}

// agentResult is a user message's tool_use_result when it is a sub-agent's, nil otherwise.
func agentResult(raw json.Value) *AgentToolResult {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var r AgentToolResult
	if json.Unmarshal(raw, &r) != nil || r.AgentID == "" {
		return nil
	}
	return &r
}

func cmpText(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// runningSubAgents is how many of the session's sub-agents run.
func (s *session) runningSubAgents() int {
	if s.sub == nil {
		return 0
	}
	return len(s.sub.tasks)
}

// parentOf is the journal's parent of a call a sub-agent's agent ID made, after its sub-agent's call went out; empty
// when the session doesn't know the agent.
func (s *session) parentOf(agentID string) string {
	if agentID == "" || s.sub == nil {
		return ""
	}
	id := s.sub.byAgent[agentID]
	if id == "" {
		return ""
	}
	s.release(id)
	if sa := s.sub.byCall[id]; sa == nil || !sa.sent {
		return ""
	}
	return safeName(id)
}
