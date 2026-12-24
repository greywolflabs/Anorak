// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"context"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
)

// ToAPIAgentsUsed is who worked on a task, as its state and the API give it.
func ToAPIAgentsUsed(u *anorak_service.AgentsUsed) *api.AgentTaskAgents {
	out := &api.AgentTaskAgents{Agents: make([]*api.AgentTaskUsedAgent, 0, len(u.Agents)), SubAgents: &api.AgentSubAgents{
		Running: toAPISubAgents(u.Running, u.Live), Previous: toAPISubAgents(u.Previous, u.Live), PreviousTotal: u.PreviousTotal, Total: u.Total,
	}}
	for _, a := range u.Agents {
		used := &api.AgentTaskUsedAgent{
			AgentTaskAgent: *ToAPITaskAgent(a.Copy, u.Live), Roles: a.Roles, Turns: a.Turns, WorkedSeconds: a.Worked,
			LastActive: time.Unix(a.LastActive, 0).UTC(), Running: a.Running, Reviews: a.Reviews,
		}
		if a.Answer != nil {
			used.Verdict, used.Findings = string(a.Answer.Verdict), new(len(a.Answer.Findings))
		}
		out.Agents = append(out.Agents, used)
	}
	return out
}

func toAPISubAgents(nodes []*anorak_service.SubAgentNode, live container.Set[int64]) []*api.AgentSubAgent {
	out := make([]*api.AgentSubAgent, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, toAPISubAgent(n, live))
	}
	return out
}

func toAPISubAgent(n *anorak_service.SubAgentNode, live container.Set[int64]) *api.AgentSubAgent {
	r := n.Row
	s := &api.AgentSubAgent{
		Seq: r.Seq, ParentSeq: r.ParentSeq, Depth: r.Depth, Turn: n.Turn, TurnMode: string(n.TurnMode), TurnAgent: ToAPITaskAgent(n.TurnAgent, live),
		Name: r.Name, Type: r.Type, Engine: r.Engine, Model: r.ModelAsked, Effort: r.EffortAsked, Background: r.Background,
		Status: r.Status, Started: time.Unix(r.StartedUnix, 0).UTC(), Steps: r.Steps, FailedSteps: r.FailedSteps,
		DurationMS: r.DurationMS, StepsClaimed: r.StepsClaimed, Tokens: r.Tokens, LastStep: r.LastStep, Children: toAPISubAgents(n.Children, live),
	}
	switch {
	case r.Model != "":
		s.Model, s.ModelSource = r.Model, "ran"
	case r.ModelAsked != "":
		s.ModelSource = "asked"
	}
	if r.Status != "running" {
		s.Ended = new(time.Unix(r.EndedUnix, 0).UTC())
	}
	return s
}

// SubAgentAnswer is one sub-agent as the API and the page give it: api.AgentSubAgentDetail, its events passed through
// raw as the events route passes them.
type SubAgentAnswer struct {
	SubAgent *api.AgentSubAgent         `json:"sub_agent"`
	Asked    *api.AgentSubAgentAsked    `json:"asked"`
	Answered *api.AgentSubAgentAnswered `json:"answered"`
	Events   []json.Value               `json:"events"`
	Next     int64                      `json:"next"`
}

// AgentSubAgent reads the repo's task's sub-agent started at seq, with its events after after, as doer may see them:
// through the same hiding as the task's events. It also gives the page's events.
func AgentSubAgent(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, index, seq, after int64) (*SubAgentAnswer, []agent.Envelope, error) {
	view, err := anorak_service.SubAgentOf(ctx, repo, index, seq, after)
	if err != nil {
		return nil, nil, err
	}
	hidden := append([]agent.Envelope{*view.Call}, view.Events...)
	if view.Result != nil {
		hidden = append(hidden, *view.Result)
	}
	hider, err := anorak_service.NewReaderHider(ctx, repo.ID, doer)
	if err == nil {
		err = hider.Events(ctx, hidden)
	}
	if err != nil {
		return nil, nil, err
	}
	call, events := hidden[0], hidden[1:1+len(view.Events)]
	answer := &SubAgentAnswer{SubAgent: toAPISubAgent(view.Node, view.Live), Asked: subAgentAsked(call), Events: make([]json.Value, 0, len(events)), Next: view.Next}
	if view.Result != nil && view.Node.Row.Status != anorak_model.SubAgentLaunched { // its launch is no answer
		var r agent.ToolResult
		if err := json.Unmarshal(hidden[len(hidden)-1].Data, &r); err == nil {
			answer.Answered = &api.AgentSubAgentAnswered{Status: string(r.Status), Output: r.Output, OmittedBytes: r.OmittedBytes}
		}
	}
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			return nil, nil, err
		}
		answer.Events = append(answer.Events, b)
	}
	return answer, events, nil
}

// subAgentAsked is the prompt of a sub-agent's call: not given when its input has none, as Codex from 0.153.0 sends,
// omitted when the turn's size limit left it out.
func subAgentAsked(call agent.Envelope) *api.AgentSubAgentAsked {
	var c agent.ToolCall
	var in map[string]json.Value
	var prompt string
	if json.Unmarshal(call.Data, &c) != nil || json.Unmarshal(c.Input, &in) != nil || in["prompt"] == nil || json.Unmarshal(in["prompt"], &prompt) != nil {
		return &api.AgentSubAgentAsked{State: "not_given"}
	}
	if agent.IsOmitted(prompt) {
		return &api.AgentSubAgentAsked{State: "omitted"}
	}
	return &api.AgentSubAgentAsked{Prompt: prompt, State: "given"}
}
