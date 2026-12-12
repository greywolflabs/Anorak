// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The driver's next agent: an agent on a model server that
// can't run moves its turn to the next of the driver's Coding agents that can.

// nextAgent is the first of the driver's Coding agents after from, or from the top for one that isn't in the list,
// that the repo's host runs for them now, isn't on from's model server and isn't among tried.
func nextAgent(ctx context.Context, repo *repo_model.Repository, driverID int64, from agent.Copy, tried []int64) (agent.Copy, bool, error) {
	coding, _, err := ListedAgents(ctx, driverID)
	if err != nil {
		return agent.Copy{}, false, err
	}
	engines, err := repoAgentEngines(ctx, repo, driverID)
	if err != nil {
		return agent.Copy{}, false, err
	}
	start := 0
	if from.ID != 0 {
		start = slices.IndexFunc(coding, func(c *anorak_model.AgentProfile) bool { return c.ID == from.ID }) + 1
	}
	for _, p := range coding[start:] {
		c := copyOf(p)
		if c.ID == from.ID || slices.Contains(tried, c.ID) || c.SameServer(from.AIModel) || !RunsOn(engines, c.AIModel) {
			continue
		}
		return c, true, nil
	}
	return agent.Copy{}, false, nil
}

// serverSkipReason says why the driver's turn on m can't run on its model server now: it isn't set up on the repo's
// host, or didn't answer its last check; empty for a model on a sign-in, a server that answers, or a repo with no host.
func serverSkipReason(ctx context.Context, repo *repo_model.Repository, driverID int64, m agent.AIModel) (string, error) {
	if m.Server == "" {
		return "", nil
	}
	host, err := hostFor(ctx, repo, driverID)
	if err != nil || host == nil {
		return "", err
	}
	s, err := resolveServer(ctx, host, driverID, m)
	switch {
	case err != nil:
		return "", err
	case s == nil:
		return agent.FallbackServerMissing, nil
	case s.Status != anorak_model.ModelServerAnswers:
		return agent.FallbackServerUnreachable, nil
	}
	return "", nil
}

// queueSkip is the driver's next agent a turn queued now takes instead of from, and how it came to, when from's model
// server can't run it: none when it can, or when no other agent can either, so the turn stays on from and waits.
func queueSkip(ctx context.Context, repo *repo_model.Repository, driverID int64, from agent.Copy) (agent.Copy, *agent.TurnFallback, error) {
	reason, err := serverSkipReason(ctx, repo, driverID, from.AIModel)
	if err != nil || reason == "" {
		return from, nil, err
	}
	next, ok, err := nextAgent(ctx, repo, driverID, from, nil)
	if err != nil || !ok {
		return from, nil, err
	}
	return next, &agent.TurnFallback{From: from.Named(), Server: from.Server, ServerSource: from.ServerSource, Reason: reason, Tried: []int64{from.ID}}, nil
}

// failedOnServer reports whether e is a turn.failed because the turn's model server didn't answer.
func failedOnServer(e agent.Envelope) bool {
	var d agent.TurnFailed
	return e.Kind == agent.KindTurnFailed && json.Unmarshal(e.Data, &d) == nil && d.Reason == agent.FailModelServerUnreachable
}

// eventsAfterFailure are what follows, in the same write, the task's own plan or build turn failing because its model
// server stopped answering: the turn resumed on the driver's next agent, as a person would resume it after picking
// that agent, its card voided if one is still open. None when no agent is left, so the turn stays failed.
func eventsAfterFailure(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, pending string) ([]agent.Envelope, error) {
	from := turn.Identity.Agent
	if from == nil || turn.Identity.Login != agent.LoginModelServer || turn.Mode != agent.PhasePlan && turn.Mode != agent.PhaseBuild || turn.Fix != nil {
		return nil, nil
	}
	var tried []int64
	if f := turn.Identity.Fallback; f != nil {
		tried = slices.Clone(f.Tried)
	}
	if tried = append(tried, from.ID); len(tried) > agent.MaxAgentList {
		return nil, nil
	}
	next, ok, err := nextAgent(ctx, repo, task.DriverID, *from, tried)
	if err != nil || !ok {
		return nil, err
	}
	login, err := driverLogin(ctx, repo, task.DriverID, next.AIModel)
	if err != nil {
		return nil, err
	}
	system := agent.Actor{Type: agent.ActorSystem}
	ev := func(kind agent.Kind, data any) agent.Envelope {
		b, _ := json.Marshal(data)
		return agent.Envelope{Kind: kind, Actor: system, Data: b}
	}
	id := turnIdentity(repo, next, turn.Identity.RequesterID, task.DriverID, login)
	id.Fallback = &agent.TurnFallback{FromTurn: turn.TurnID, From: from.Named(), Server: from.Server, ServerSource: from.ServerSource, Reason: agent.FallbackServerUnreachable, Tried: tried}
	started := ev(agent.KindTurnStarted, agent.TurnStarted{Mode: turn.Mode, Identity: id})
	started.Turn = newAgentID()
	resumed := startsTurn(ev(agent.KindTaskResumed, struct{}{}), started)
	var events []agent.Envelope
	if pending != "" {
		events = append(events, ev(agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: pending, Reason: "failed"}))
	}
	settings := ev(agent.KindTaskSettings, agent.TaskSettings{Engine: next.Engine, Model: next.Model, Effort: next.Effort, Agent: &next})
	return append(events, resumed[0], settings, resumed[1]), nil
}

// checkAttemptServer queues a list check of the model server the attempt ran on, so its status shows it stopped
// answering before the cron's next pass.
func checkAttemptServer(ctx context.Context, attemptID string) error {
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return err
	}
	conn, has, err := db.GetByID[anorak_model.AgentConnection](ctx, attempt.ConnectionID)
	if err != nil || !has || conn.ModelServerID == 0 {
		return err
	}
	s, has, err := db.GetByID[anorak_model.ModelServer](ctx, conn.ModelServerID)
	if err != nil || !has {
		return err
	}
	return queueServerCheck(ctx, s)
}
