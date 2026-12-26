// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"

	"xorm.io/builder"
)

// Tasks and turns run as agents, as docs/anorak/agents.md
// ("Coding and reviewer agents") says: each turn copies its agent when it's queued, and the task keeps the latest copy.

// legacyCopy is what a task from before agents runs as: a one-off pick of its model, named after it.
func legacyCopy(m agent.AIModel) agent.Copy {
	return agent.Copy{Name: modelAgentName(m, nil, map[string]bool{}), AIModel: m}
}

// legacyCopies names the reviewers of a task from before agents, which were bare models.
func legacyCopies(list []agent.Copy) []agent.Copy {
	if !slices.ContainsFunc(list, func(c agent.Copy) bool { return c.Name == "" }) {
		return list
	}
	out := slices.Clone(list)
	for i, c := range out {
		if c.Name == "" {
			out[i] = legacyCopy(c.AIModel)
		}
	}
	return out
}

// setTaskAgent sets what the task runs as, a legacy copy of m when the event that sets it is older than agents.
func setTaskAgent(task *anorak_model.AgentTask, c *agent.Copy, m agent.AIModel) {
	if c == nil {
		task.Agent = legacyCopy(m)
	} else {
		task.Agent = *c
	}
	task.Engine, task.Model, task.Effort = task.Agent.Engine, task.Agent.Model, task.Agent.Effort
}

// copyOf is a copy of the person's agent as it is now.
func copyOf(p *anorak_model.AgentProfile) agent.Copy {
	return agent.Copy{ID: p.ID, Name: p.Name, AIModel: profileModel(p), Instructions: p.Instructions}
}

// currentCopy is the copy a turn queued now takes: the owner's agent as it is now, or held, the copy the task holds,
// for a one-off pick or an agent that was deleted.
func currentCopy(ctx context.Context, ownerID int64, held agent.Copy) (agent.Copy, error) {
	if held.ID == 0 {
		return held, nil
	}
	p, err := anorak_model.GetAgentProfile(ctx, ownerID, held.ID)
	if err != nil || p == nil {
		return held, err
	}
	return copyOf(p), nil
}

// oneOffCopy is a model picked without an agent: no instructions, the engine's default effort, named after the model
// as the person's hosts label it.
func oneOffCopy(ctx context.Context, doer *user_model.User, m agent.AIModel) (agent.Copy, error) {
	labels, err := modelLabels(ctx, doer)
	if err != nil {
		return agent.Copy{}, err
	}
	m.Effort = ""
	return agent.Copy{Name: modelAgentName(m, labels, map[string]bool{}), AIModel: m}, nil
}

// pickedCopy is what a create or settings command picks the task to run as: the doer's agent, or a one-off model,
// with ok false when it names neither.
func pickedCopy(ctx context.Context, doer *user_model.User, cmd AgentCommand) (c agent.Copy, ok bool, err error) {
	switch {
	case cmd.Agent != 0 && cmd.Engine != "":
		return c, false, agentErr(http.StatusUnprocessableEntity, "invalid", "name an agent or an engine and model, not both")
	case cmd.Agent != 0:
		p, err := anorak_model.GetAgentProfile(ctx, doer.ID, cmd.Agent)
		if err != nil {
			return c, false, err
		}
		if p == nil {
			return c, false, agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of your agents", cmd.Agent)
		}
		return copyOf(p), true, nil
	case cmd.Engine != "":
		c, err := oneOffCopy(ctx, doer, agent.AIModel{Engine: cmd.Engine, Model: cmd.Model, Server: cmd.ModelServer, ServerSource: cmd.ServerSource})
		return c, err == nil, err
	}
	return c, false, nil
}

// reviewerCopies are the reviewers a command names by agent ID: at most MaxReviewers, each once, each the doer's agent
// or already one of the task's reviewers, which keeps its copy, also one of a deleted agent.
func reviewerCopies(ctx context.Context, doerID int64, ids []int64, held []agent.Copy) ([]agent.Copy, error) {
	if len(ids) > agent.MaxReviewers {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "a task has at most %d reviewers", agent.MaxReviewers)
	}
	out := make([]agent.Copy, 0, len(ids))
	for i, id := range ids {
		if id <= 0 || slices.Contains(ids[:i], id) {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "reviewers are agent IDs, each once")
		}
		p, err := anorak_model.GetAgentProfile(ctx, doerID, id)
		if err != nil {
			return nil, err
		}
		already := slices.ContainsFunc(held, func(c agent.Copy) bool { return c.ID == id })
		if p != nil && !agent.Reviews(p.Engine) && !already { // one already a reviewer stays until taken out; the review loop skips it
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s can't review in Anorak yet", p.Name)
		}
		if p != nil {
			out = append(out, copyOf(p))
		} else if j := slices.IndexFunc(held, func(c agent.Copy) bool { return c.ID == id }); j >= 0 {
			out = append(out, held[j])
		} else {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "agent %d is not one of your agents", id)
		}
	}
	return out, nil
}

// ListedAgents are the person's Coding agents and Reviewers, in order, which the task page offers.
func ListedAgents(ctx context.Context, userID int64) (coding, reviewers []*anorak_model.AgentProfile, err error) {
	profiles, err := anorak_model.ListAgentProfiles(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	lists, err := agentListsOf(ctx, userID, profiles)
	if err != nil {
		return nil, nil, err
	}
	of := func(ids []int64) []*anorak_model.AgentProfile {
		out := make([]*anorak_model.AgentProfile, 0, len(ids))
		for _, id := range ids {
			if i := slices.IndexFunc(profiles, func(p *anorak_model.AgentProfile) bool { return p.ID == id }); i >= 0 {
				out = append(out, profiles[i])
			}
		}
		return out
	}
	return of(lists.Coding), of(lists.Reviewers), nil
}

// firstReviewerCopies are the first MaxReviewers of the person's Reviewers, which a new task takes.
func firstReviewerCopies(ctx context.Context, userID int64) ([]agent.Copy, error) {
	_, reviewers, err := ListedAgents(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]agent.Copy, 0, min(len(reviewers), agent.MaxReviewers))
	for _, p := range reviewers[:min(len(reviewers), agent.MaxReviewers)] {
		out = append(out, copyOf(p))
	}
	return out, nil
}

// CountOpenTasksOf counts the person's open tasks that run as their agent or have it as a reviewer.
func CountOpenTasksOf(ctx context.Context, ownerID, id int64) (int, error) {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Cols("agent", "reviewers").
		Where(builder.Eq{"driver_id": ownerID, "node_run_id": 0, "pull_id": 0}.And(builder.Neq{"status": agent.StatusDone})).Find(&tasks); err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tasks {
		if t.Agent.ID == id || slices.ContainsFunc(t.Reviewers, func(c agent.Copy) bool { return c.ID == id }) {
			n++
		}
	}
	return n, nil
}

// LiveAgents are which of the tasks' agents still exist, so a task can show a deleted one's copy as deleted.
func LiveAgents(ctx context.Context, tasks ...*anorak_model.AgentTask) (container.Set[int64], error) {
	ids := container.Set[int64]{}
	for _, t := range tasks {
		if t.Agent.ID != 0 {
			ids.Add(t.Agent.ID)
		}
		for _, r := range t.Reviewers {
			if r.ID != 0 {
				ids.Add(r.ID)
			}
		}
	}
	return liveAgentIDs(ctx, ids)
}

// liveAgentIDs are which of the agents ids names still exist.
func liveAgentIDs(ctx context.Context, ids container.Set[int64]) (container.Set[int64], error) {
	live := container.Set[int64]{}
	if len(ids) == 0 {
		return live, nil
	}
	var found []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentProfile)).In("id", ids.Values()).Cols("id").Find(&found); err != nil {
		return nil, err
	}
	live.AddMultiple(found...)
	return live, nil
}

// BackfillTaskAgents gives each task from before agents the copy its projection would give it: a one-off pick of its
// model, and its reviewers named after theirs. Run at init; only rows still without a copy change.
func BackfillTaskAgents(ctx context.Context) error {
	for {
		var tasks []*anorak_model.AgentTask
		if err := db.GetEngine(ctx).Where("agent IS NULL OR agent = '' OR agent = 'null'").Cols("id", "engine", "model", "effort", "reviewers").
			Asc("id").Limit(100).Find(&tasks); err != nil {
			return err
		}
		if len(tasks) == 0 {
			return nil
		}
		for _, t := range tasks {
			t.Agent, t.Reviewers = legacyCopy(agent.AIModel{Engine: t.Engine, Model: t.Model, Effort: t.Effort}), legacyCopies(t.Reviewers)
			if _, err := db.GetEngine(ctx).ID(t.ID).Where("agent IS NULL OR agent = '' OR agent = 'null'").NoAutoTime().Cols("agent", "reviewers").Update(t); err != nil {
				return err
			}
		}
	}
}
