// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
)

// Memory is each person's alone (docs/anorak/agents.md, "Memory"), also where a task's chat shows a memory call, its
// answer or a background review's change: anyone else reading the task sees which note was touched and how, never what
// it holds. The journal, which every code reader can fetch, keeps such events hidden the same way; what they held is
// kept apart for the memory's person, the turn's credential owner (anorak_agent_private_event), and put back only for
// them.

// memoryGauge starts a memory answer's usage, which tells a memory tool's result from any other tool's.
var (
	memoryGauge = regexp.MustCompile(`^(USER|MEMORY|REPO MEMORY|REPO|YOURS) [0-9]+% — `)
	memoryLike  = regexp.MustCompile(`(USER|MEMORY|REPO MEMORY|REPO|YOURS) [0-9]+% (—|\\u2014)`) // also escaped, as in JSON in a string
)

// MemoryHider shows a task's events as the reader may see them: what the journal left out of the reader's own memory
// events, and of what their account loaded or their own Drive read, put back, everyone else's left hidden.
type MemoryHider struct {
	legacy bool // hide memory a journal written before #307 still holds, which was the instance owner's
	repoID int64
	userID int64
	// failures puts back why the agent host refused to start a turn's engine, for a person reading the task, never for
	// a turn's conversation: the turn's person sees their own, and a site admin (admin) everyone's.
	failures bool
	admin    bool
}

// NewMemoryHider is the hider for the doer reading the repo's tasks.
func NewMemoryHider(ctx context.Context, repoID int64, doer *user_model.User) (MemoryHider, error) {
	owner, err := instanceOwner(ctx, doer)
	if err != nil {
		return MemoryHider{legacy: true}, err
	}
	h := MemoryHider{legacy: !owner, repoID: repoID}
	if doer != nil {
		h.userID = doer.ID
	}
	return h, nil
}

// NewReaderHider is NewMemoryHider for a person reading the task, who may also see why its turns didn't start.
func NewReaderHider(ctx context.Context, repoID int64, doer *user_model.User) (MemoryHider, error) {
	h, err := NewMemoryHider(ctx, repoID, doer)
	h.failures, h.admin = true, doer != nil && doer.IsAdmin
	return h, err
}

// Events are the events as the reader may see them, changed in place.
func (h MemoryHider) Events(ctx context.Context, events []agent.Envelope) error {
	if h.legacy {
		for i := range events {
			hideMemory(&events[i])
		}
	}
	if h.userID == 0 {
		return nil
	}
	ids := map[int64][]string{}    // by task index
	failed := map[int64][]string{} // turn.failed events whose detail was kept apart, by task index
	for i := range events {
		switch e := &events[i]; {
		case e.Kind == agent.KindContextLoaded && accountContextLeftOut(e) || memoryLeftOut(e) || driveMineLeftOut(e):
			ids[e.Task] = append(ids[e.Task], e.ID)
		case h.failures && failureLeftOut(e):
			ids[e.Task] = append(ids[e.Task], e.ID)
			failed[e.Task] = append(failed[e.Task], e.ID)
		}
	}
	for index, taskIDs := range ids {
		task, has, err := anorak_model.GetAgentTask(ctx, h.repoID, index)
		if err != nil {
			return err
		} else if !has {
			continue
		}
		data, err := anorak_model.AgentPrivateEventData(ctx, task.ID, h.userID, taskIDs)
		if err != nil {
			return err
		}
		if h.admin && len(failed[index]) > 0 {
			others, err := anorak_model.AgentPrivateEventDataOfAnyone(ctx, task.ID, failed[index]) // only failures: an admin reads no one's memory
			if err != nil {
				return err
			}
			for id, d := range others {
				if _, own := data[id]; !own {
					data[id] = d
				}
			}
		}
		for i := range events {
			if d, ok := data[events[i].ID]; ok && events[i].Task == index {
				events[i].Data = json.Value(d)
			}
		}
	}
	return nil
}

// Payload is a live payload as the reader may see it: an envelope changed as Events would, or the payload as it came.
func (h MemoryHider) Payload(ctx context.Context, payload []byte) []byte {
	var head struct {
		Kind agent.Kind `json:"kind"`
	}
	if json.Unmarshal(payload, &head) != nil || head.Kind != agent.KindToolCall && head.Kind != agent.KindToolResult && head.Kind != agent.KindMemoryReviewed && head.Kind != agent.KindContextLoaded && head.Kind != agent.KindTurnFailed {
		return payload // deltas and the rest hold nothing private
	}
	var e agent.Envelope
	if json.Unmarshal(payload, &e) != nil {
		return payload
	}
	events := []agent.Envelope{e}
	if err := h.Events(ctx, events); err != nil {
		log.Error("%s agents show memory to its owner: %v", logPrefix, err) // they see it hidden, as anyone else
		return payload
	}
	if bytes.Equal(events[0].Data, e.Data) {
		return payload
	}
	b, err := json.Marshal(events[0])
	if err != nil {
		return payload
	}
	return b
}

// memoryLeftOut reports whether the event may be the journal's hidden form of a memory event.
func memoryLeftOut(e *agent.Envelope) bool {
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		return json.Unmarshal(e.Data, &c) == nil && isMemoryTool(c.Tool)
	case agent.KindToolResult:
		var r agent.ToolResult
		var answer map[string]json.Value
		if json.Unmarshal(e.Data, &r) != nil || json.Unmarshal([]byte(r.Output), &answer) != nil || len(answer) != 2 {
			return false
		}
		_, changed := answer["changed"]
		_, gauge := answer["gauge"]
		return changed && gauge
	case agent.KindMemoryReviewed:
		return true
	}
	return false
}

// failureLeftOut reports whether the event may be a turn that didn't start whose detail the journal left out.
func failureLeftOut(e *agent.Envelope) bool {
	var d agent.TurnFailed
	return e.Kind == agent.KindTurnFailed && json.Unmarshal(e.Data, &d) == nil && d.Reason == "engine_failed" && d.Detail == ""
}

func isMemoryTool(tool string) bool {
	return tool == agent.MemoryTool || tool == agent.MCPMemoryTool
}

// hideMemory removes what a memory event holds, keeping its note and action.
func hideMemory(e *agent.Envelope) {
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		if json.Unmarshal(e.Data, &c) != nil || !isMemoryTool(c.Tool) {
			return
		}
		var in struct {
			Action string `json:"action,omitzero"`
			Note   string `json:"note,omitzero"`
		}
		_ = json.Unmarshal(c.Input, &in)
		c.Input, _ = json.Marshal(in)
		c.Title = c.Tool
		remarshal(e, c)
	case agent.KindToolResult:
		var r agent.ToolResult
		if json.Unmarshal(e.Data, &r) == nil && (memoryAnswer(r.Output) || memoryLike.MatchString(r.Output)) {
			remarshal(e, hiddenMemoryResult(r))
		}
	case agent.KindMemoryReviewed:
		var d agent.MemoryReviewed
		if json.Unmarshal(e.Data, &d) == nil {
			d.Entry, d.Match, d.Commit = "", "", ""
			remarshal(e, d)
		}
	}
}

// memoryAnswer reports whether a tool's output is a memory answer as the memory tool gives it.
func memoryAnswer(output string) bool {
	var answer struct {
		Gauge string `json:"gauge"`
	}
	return json.Unmarshal([]byte(output), &answer) == nil && memoryGauge.MatchString(answer.Gauge)
}

// hiddenMemoryResult is a memory tool's result with only whether it changed the note and its usage; an answer an
// engine wrapped is blank rather than shown.
func hiddenMemoryResult(r agent.ToolResult) agent.ToolResult {
	answer := struct {
		Changed bool   `json:"changed"`
		Gauge   string `json:"gauge"`
	}{}
	if json.Unmarshal([]byte(r.Output), &answer) != nil || !memoryGauge.MatchString(answer.Gauge) {
		answer.Changed, answer.Gauge = false, ""
	}
	out, _ := json.Marshal(answer)
	r.Output, r.OmittedBytes = string(out), 0
	return r
}

func remarshal(e *agent.Envelope, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		b = json.Value(`{}`)
	}
	e.Data = b
}

// memorySplit takes memory out of an attempt's events before they reach the journal: a call of the memory tool and its
// result, told by the call's ID, which the journal keeps hidden as hideMemory hides them, while their data is kept
// apart for the turn's credential owner, whose memory it is. A docs tool's call with scope mine and its result, which read the own Drive of
// the turn's credential owner, are kept apart the same way, for
// that person.
type memorySplit struct {
	taskID    int64
	attemptID string
	account   int64           // the turn's credential owner, whose memory it used, whose engine loaded what the account holds and whose Drive it read
	calls     map[string]bool // the attempt's private calls of earlier batches, once a result needed them
	rows      []*anorak_model.AgentPrivateEvent
}

// event gives the data the journal keeps of a runner's event, keeping the data aside when it holds memory or a person's
// own Drive.
func (s *memorySplit) event(ctx context.Context, id string, kind agent.Kind, data json.Value) (json.Value, error) {
	e := agent.Envelope{Kind: kind, Data: data}
	var callID string
	switch kind {
	case agent.KindContextLoaded:
		journal, private, err := accountContext(data)
		if err != nil || !private {
			return journal, err
		}
		if s.account != 0 {
			s.rows = append(s.rows, &anorak_model.AgentPrivateEvent{EventID: id, AttemptID: s.attemptID, UserID: s.account, Data: string(data)})
		}
		return journal, nil
	case agent.KindTurnFailed:
		var d agent.TurnFailed
		if json.Unmarshal(data, &d) != nil || d.Detail == "" {
			return data, nil
		}
		d.Detail = ""
		remarshal(&e, d)
		if s.account != 0 {
			s.rows = append(s.rows, &anorak_model.AgentPrivateEvent{EventID: id, AttemptID: s.attemptID, UserID: s.account, Data: string(data)})
		}
		return e.Data, nil
	case agent.KindToolCall:
		var c agent.ToolCall
		if json.Unmarshal(data, &c) != nil {
			return data, nil
		}
		switch {
		case isMemoryTool(c.Tool):
			hideMemory(&e)
		case historyReposCall(c):
			hideReposCall(&e)
		case driveMineCall(c):
			hideDriveCall(&e)
		case isPersonalMCPTool(c.Tool):
			hidePersonalMCPCall(&e)
		default:
			return data, nil
		}
		callID = c.CallID
	case agent.KindToolResult:
		var r agent.ToolResult
		if json.Unmarshal(data, &r) != nil {
			return data, nil
		}
		call, private, err := s.privateCall(ctx, r.CallID)
		if err != nil {
			return nil, err
		}
		tool := call.Tool
		switch {
		case private && historyReposCall(call), strings.Contains(r.Output, historyReposMark): // by its form too, as below
			remarshal(&e, hiddenReposResult(r))
		case private && isDriveTool(tool), strings.Contains(r.Output, driveMineMark): // by its form too, so a result whose call went unseen stays hidden
			remarshal(&e, hiddenDriveResult(r))
		case private && isPersonalMCPTool(tool), strings.Contains(r.Output, personalMCPMark):
			remarshal(&e, hiddenPersonalMCPResult(r))
		case private, memoryAnswer(r.Output), memoryLike.MatchString(r.Output): // an unrecorded call's result is memory by its form, also wrapped, as hideMemory reads it
			remarshal(&e, hiddenMemoryResult(r))
		default:
			return data, nil
		}
		callID = r.CallID
	default:
		return data, nil
	}
	if s.account != 0 {
		s.rows = append(s.rows, &anorak_model.AgentPrivateEvent{EventID: id, AttemptID: s.attemptID, CallID: callID, UserID: s.account, Data: string(data)})
	}
	return e.Data, nil
}

// privateCall reports whether the call was one the split kept apart, in this batch or an earlier one of the attempt,
// and its tool when that is known.
func (s *memorySplit) privateCall(ctx context.Context, callID string) (agent.ToolCall, bool, error) {
	private := false
	for _, row := range s.rows {
		if row.CallID == callID {
			if c, ok := privateCallData(row.Data); ok {
				return c, true, nil
			}
			private = true
		}
	}
	if private {
		return agent.ToolCall{}, true, nil
	}
	if s.calls == nil {
		s.calls = map[string]bool{}
		calls, err := anorak_model.AgentPrivateCalls(ctx, s.taskID, s.attemptID)
		if err != nil {
			return agent.ToolCall{}, false, err
		}
		for _, c := range calls {
			s.calls[c] = true
		}
	}
	if !s.calls[callID] {
		return agent.ToolCall{}, false, nil
	}
	rows, err := anorak_model.AgentPrivateCallEvents(ctx, s.taskID, s.attemptID, callID)
	if err != nil {
		return agent.ToolCall{}, false, err
	}
	for _, row := range rows {
		if c, ok := privateCallData(row.Data); ok {
			return c, true, nil
		}
	}
	return agent.ToolCall{}, true, nil
}

// privateCallData is a kept call's data, false for a result's.
func privateCallData(data string) (agent.ToolCall, bool) {
	var c agent.ToolCall
	if json.Unmarshal([]byte(data), &c) != nil || c.Tool == "" {
		return agent.ToolCall{}, false
	}
	return c, true
}

// The docs tools that read or change a person's own Drive with scope mine, by name or as the engine's MCP name.
func isDriveTool(tool string) bool {
	switch strings.TrimPrefix(tool, "mcp__anorak__") {
	case "docs_list", "docs_read", "docs_search", "docs_write", "docs_move", "docs_delete", "docs_restore":
		return true
	}
	return false
}

// driveMineMark is the head of every answer from a person's own Drive, as the docs tools give it.
var driveMineMark = strings.TrimSuffix(agent.DriveMineReference, "\n")

// driveMineHidden is what the journal shows of a person's own Drive's answer, and of a call's input only its scope.
const driveMineHidden = "Read from their own Drive: only the person whose turn it was sees what."

// Past tasks of the person's other repositories, searched or
// read with scope repos or a repo, are kept apart for that person as their own Drive's are: the journal keeps the tool
// and the scope, no words, repository or answer.

// historyReposMark is the head of every answer from the person's other repositories' past tasks.
var historyReposMark = strings.TrimSuffix(agent.HistoryReposReference, "\n")

// historyReposHidden is what the journal shows of such an answer.
const historyReposHidden = "Looked at past tasks of their other repositories: only the person whose turn it was sees what."

func historyReposCall(c agent.ToolCall) bool {
	var in struct {
		Scope string `json:"scope"`
		Repo  any    `json:"repo"`
	}
	return isDriveTool(c.Tool) && json.Unmarshal(c.Input, &in) == nil && (in.Scope == agent.DriveScopeRepos || in.Repo != nil)
}

func hideReposCall(e *agent.Envelope) {
	var c agent.ToolCall
	if json.Unmarshal(e.Data, &c) != nil {
		return
	}
	c.Input, c.Title = json.Value(`{"scope":"`+agent.DriveScopeRepos+`"}`), c.Tool
	remarshal(e, c)
}

func hiddenReposResult(r agent.ToolResult) agent.ToolResult {
	r.Output, r.OmittedBytes = historyReposHidden, 0
	return r
}

func driveMineCall(c agent.ToolCall) bool {
	var in struct {
		Scope string `json:"scope"`
	}
	return isDriveTool(c.Tool) && json.Unmarshal(c.Input, &in) == nil && in.Scope == agent.DriveScopeMine
}

// A chat task's call of its person's own MCP connection and its
// answer are kept apart for that person as their own Drive's are: the journal keeps which service and tool, nothing sent
// or answered.

func isPersonalMCPTool(tool string) bool {
	_, _, ok := agent.SplitPersonalMCPName(tool)
	return ok
}

// personalMCPMark is the head of every answer of a person's own MCP connection, as the runner gives it.
var personalMCPMark = strings.TrimSuffix(agent.PersonalMCPReference, "\n")

// personalMCPHidden is what the journal shows of a person's own MCP connection's answer.
const personalMCPHidden = "Used their own connected service: only the person whose turn it was sees what was sent and answered."

// personalMCPTitle is the title the journal keeps of a call of a person's own MCP connection.
func personalMCPTitle(tool string) string {
	server, name, _ := agent.SplitPersonalMCPName(tool)
	return "Used their " + server + ": " + name
}

func hidePersonalMCPCall(e *agent.Envelope) {
	var c agent.ToolCall
	if json.Unmarshal(e.Data, &c) != nil {
		return
	}
	c.Input, c.Title = json.Value(`{}`), personalMCPTitle(c.Tool)
	remarshal(e, c)
}

func hiddenPersonalMCPResult(r agent.ToolResult) agent.ToolResult {
	r.Output, r.OmittedBytes = personalMCPHidden, 0
	return r
}

// hideDriveCall keeps of a call to a person's own Drive only its tool and scope: no path, folder or search words.
func hideDriveCall(e *agent.Envelope) {
	var c agent.ToolCall
	if json.Unmarshal(e.Data, &c) != nil {
		return
	}
	c.Input, c.Title = json.Value(`{"scope":"`+agent.DriveScopeMine+`"}`), c.Tool
	remarshal(e, c)
}

func hiddenDriveResult(r agent.ToolResult) agent.ToolResult {
	r.Output, r.OmittedBytes = driveMineHidden, 0
	return r
}

// driveMineLeftOut reports whether the event may be the journal's hidden form of a call to a person's own Drive or MCP
// connection, or its answer, whose data its person gets back.
func driveMineLeftOut(e *agent.Envelope) bool {
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		return json.Unmarshal(e.Data, &c) == nil && (driveMineCall(c) || historyReposCall(c) || isPersonalMCPTool(c.Tool))
	case agent.KindToolResult:
		var r agent.ToolResult
		return json.Unmarshal(e.Data, &r) == nil && (r.Output == driveMineHidden || r.Output == historyReposHidden || r.Output == personalMCPHidden)
	}
	return false
}
