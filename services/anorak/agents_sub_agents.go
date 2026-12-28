// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// projectSubAgents moves a task's sub-agent rows and its sub_agents_running by one event. The projection applies the
// journal one event at a time in seq order, for a batch as for a rebuild, so the rows are the same whatever the
// batches were. A parent always names an earlier call, which the host's order rule makes sure of.
func projectSubAgents(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope) error {
	switch e.Kind {
	case agent.KindToolCall:
		var c agent.ToolCall
		if json.Unmarshal(e.Data, &c) != nil || c.Parent == "" && c.SubAgent == nil {
			return nil
		}
		return subAgentCall(ctx, repo, task, e, &c)
	case agent.KindToolResult:
		var r agent.ToolResult
		if json.Unmarshal(e.Data, &r) != nil {
			return nil
		}
		return subAgentResult(ctx, task, e, &r)
	}
	if trigger, changes, _ := agent.TriggerOf(e); changes && trigger.EndsLease() && task.SubAgentsRunning > 0 {
		if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentSubAgent)).Where("task_id = ? AND status = ?", task.ID, anorak_model.SubAgentRunning).
			Update(map[string]any{"status": anorak_model.SubAgentUnanswered, "ended_unix": e.Time.Unix()}); err != nil {
			return err
		}
		task.SubAgentsRunning = 0
	}
	return nil
}

func subAgentCall(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, e *agent.Envelope, c *agent.ToolCall) error {
	rows, err := anorak_model.AgentSubAgentsOfTurn(ctx, task.ID, e.Turn)
	if err != nil {
		return err
	}
	parent := subAgentByCall(rows, c.Parent)
	var changed []*anorak_model.AgentSubAgent
	if parent != nil {
		step := subAgentStep(c)
		for p := parent; p != nil; p = subAgentBySeq(rows, p.ParentSeq) {
			p.Steps++
			if step != "" {
				p.LastStep = step
			}
			changed = append(changed, p)
		}
		parent.OpenSteps = append(parent.OpenSteps, c.CallID)
	}
	if c.SubAgent != nil && subAgentByCall(rows, c.CallID) == nil { // a call_id used again is only a step
		row := &anorak_model.AgentSubAgent{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TaskID: task.ID, Seq: e.Seq, TurnID: e.Turn, AttemptID: e.Attempt, CallID: c.CallID,
			Type: c.SubAgent.Type, ModelAsked: c.SubAgent.Model, EffortAsked: c.SubAgent.Effort, Background: c.SubAgent.Background,
			Status: anorak_model.SubAgentRunning, StartedUnix: e.Time.Unix(),
		}
		if !agent.IsOmitted(c.SubAgent.Name) {
			row.Name = c.SubAgent.Name
		}
		if parent != nil {
			row.ParentSeq, row.Depth = parent.Seq, parent.Depth+1
		}
		if turn, has, err := anorak_model.GetAgentTurn(ctx, e.Turn); err != nil {
			return err
		} else if has {
			row.Engine = turn.Identity.Engine
		}
		if task.Status == agent.StatusRunning || task.Status == agent.StatusNeedsYou {
			task.SubAgentsRunning++
		} else { // its turn ended first, so no answer comes under it
			row.Status, row.EndedUnix = anorak_model.SubAgentUnanswered, row.StartedUnix
		}
		if err := db.Insert(ctx, row); err != nil {
			return err
		}
	}
	return updateSubAgents(ctx, changed)
}

func subAgentResult(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope, r *agent.ToolResult) error {
	rows, err := anorak_model.AgentSubAgentsOfTurn(ctx, task.ID, e.Turn)
	if err != nil || len(rows) == 0 {
		return err
	}
	var changed []*anorak_model.AgentSubAgent
	counted := false
	if own := subAgentByCall(rows, r.CallID); own != nil && own.ResultSeq == 0 { // also an unanswered one
		if own.Status == anorak_model.SubAgentRunning {
			task.SubAgentsRunning--
		}
		own.Status, own.ResultSeq, own.EndedUnix = string(r.Status), e.Seq, e.Time.Unix()
		if s := r.SubAgent; s != nil {
			own.Model, own.Tokens, own.DurationMS, own.StepsClaimed = s.Model, s.Tokens, s.DurationMS, s.Steps
			counted = s.Tokens > 0
			if s.LaunchedOnly && r.Status == agent.ToolOK {
				own.Status = anorak_model.SubAgentLaunched
			}
		}
		changed = append(changed, own)
	}
	// the result of a step, which a sub-agent's own call is too when another started it
	for _, step := range rows {
		i := slices.Index(step.OpenSteps, r.CallID)
		if i < 0 {
			continue
		}
		step.OpenSteps = slices.Delete(step.OpenSteps, i, i+1)
		changed = append(changed, step)
		if r.Status == agent.ToolError || r.Status == agent.ToolDenied {
			for p := step; p != nil; p = subAgentBySeq(rows, p.ParentSeq) {
				p.FailedSteps++
				changed = append(changed, p)
			}
		}
		break
	}
	if err := updateSubAgents(ctx, changed); err != nil || !counted {
		return err
	}
	return sumTurnSubAgents(ctx, task.ID, e.Turn) // a result after its turn ended still counts
}

// subAgentStep is a step's title as a sub-agent's latest step: one line, cut short, never a memory call's or a title
// the turn's budget left out.
func subAgentStep(c *agent.ToolCall) string {
	if isMemoryTool(c.Tool) || agent.IsOmitted(c.Title) {
		return ""
	}
	title := agent.CleanLine(c.Title)
	if r := []rune(title); len(r) > anorak_model.MaxSubAgentStep {
		title = strings.TrimSpace(string(r[:anorak_model.MaxSubAgentStep]))
	}
	return title
}

// subAgentByCall is the sub-agent the call_id names in its turn: the first one started under it.
func subAgentByCall(rows []*anorak_model.AgentSubAgent, callID string) *anorak_model.AgentSubAgent {
	if callID == "" {
		return nil
	}
	for _, row := range rows {
		if row.CallID == callID {
			return row
		}
	}
	return nil
}

func subAgentBySeq(rows []*anorak_model.AgentSubAgent, seq int64) *anorak_model.AgentSubAgent {
	if seq == 0 {
		return nil
	}
	for _, row := range rows {
		if row.Seq == seq {
			return row
		}
	}
	return nil
}

func updateSubAgents(ctx context.Context, rows []*anorak_model.AgentSubAgent) error {
	done := map[int64]bool{}
	for _, row := range rows {
		if done[row.ID] {
			continue
		}
		done[row.ID] = true
		if _, err := db.GetEngine(ctx).ID(row.ID).AllCols().Update(row); err != nil {
			return err
		}
	}
	return nil
}

// movesSubAgents tells whether events start or end one of the task's sub-agents, which the lists count: a call that
// starts one, or a result its row took as its end. Only the turns holding a result are read, by their own index.
func movesSubAgents(ctx context.Context, task *anorak_model.AgentTask, events []agent.Envelope) (bool, error) {
	results := map[string][]int64{} // the results' seqs, by turn
	for i := range events {
		e := &events[i]
		switch e.Kind {
		case agent.KindToolCall:
			var c agent.ToolCall
			if json.Unmarshal(e.Data, &c) == nil && c.SubAgent != nil {
				return true, nil
			}
		case agent.KindToolResult:
			results[e.Turn] = append(results[e.Turn], e.Seq)
		}
	}
	for turn, seqs := range results {
		rows, err := anorak_model.AgentSubAgentsOfTurn(ctx, task.ID, turn)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(rows, func(r *anorak_model.AgentSubAgent) bool { return slices.Contains(seqs, r.ResultSeq) }) {
			return true, nil
		}
	}
	return false, nil
}
