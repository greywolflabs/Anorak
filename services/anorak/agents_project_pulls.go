// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

type pullKind struct {
	data  func() interface{ Check() error }
	actor agent.ActorType
}

// pullKinds are the kinds of a pull request's reviews (docs/anorak/agents.md, "Pull request review journal kinds"), by
// the form of their data and who writes them.
var pullKinds = map[agent.Kind]pullKind{
	agent.KindPullReviewPosted:   {func() interface{ Check() error } { return new(agent.PullReviewPosted) }, agent.ActorSystem},
	agent.KindPullReviewDropped:  {func() interface{ Check() error } { return new(agent.PullReviewDropped) }, agent.ActorSystem},
	agent.KindPullReplyRequested: {func() interface{ Check() error } { return new(agent.PullReplyRequested) }, agent.ActorSystem},
	agent.KindPullReplied:        {func() interface{ Check() error } { return new(agent.PullReplied) }, agent.ActorAgent},
	agent.KindPullReplyPosted:    {func() interface{ Check() error } { return new(agent.PullReplyPosted) }, agent.ActorSystem},
}

// checkPullEvent checks what a pull request's reviews add to the journal against the task's state before the event:
// their kinds and fields only on a pull request's task, and of their form, as applyEventState does for every kind.
func checkPullEvent(task *anorak_model.AgentTask, e *agent.Envelope) error {
	damaged := func(what string) error { return fmt.Errorf("%w: seq %d: %s %s", agent.ErrDamaged, e.Seq, e.Kind, what) }
	decode := func(v any) error {
		if err := json.Unmarshal(e.Data, v); err != nil {
			return fmt.Errorf("%w: %s: %w", agent.ErrDamaged, e.Kind, err)
		}
		return nil
	}
	pull := task.PullID != 0
	switch e.Kind {
	case agent.KindTaskCreated:
		var d agent.TaskCreated
		if err := decode(&d); err != nil {
			return err
		}
		if d.Origin != nil && d.Origin.Check() != nil {
			return damaged("comes from a pipeline run or a pull request, never both")
		}
	case agent.KindReviewRequested:
		var d agent.ReviewRequested
		if err := decode(&d); err != nil {
			return err
		}
		if pull != (d.Pull != nil) || d.Pull != nil && (d.Round != 0 || d.Pull.Reply != nil || d.Pull.Check() != nil) ||
			pull && len(d.RequestIDs) == 0 || !pull && d.RequestIDs != nil || agent.CheckRequestIDs(d.RequestIDs) != nil {
			return damaged("names the pull request, round 0 and its requests exactly on a pull request's task")
		}
	case agent.KindReviewSkipped:
		var d agent.ReviewSkipped
		if err := decode(&d); err != nil {
			return err
		}
		if !pull && d.RequestIDs != nil || agent.CheckRequestIDs(d.RequestIDs) != nil {
			return damaged("names its round's requests only on a pull request's task")
		}
	case agent.KindTurnStarted:
		var d agent.TurnStarted
		if err := decode(&d); err != nil {
			return err
		}
		if d.Review != nil && d.Review.Pull != nil && (!pull || d.Review.Pull.Check() != nil) {
			return damaged("reads a pull request only on its task")
		}
	}
	k, ok := pullKinds[e.Kind]
	if !ok {
		return nil
	}
	d := k.data()
	if err := decode(d); err != nil {
		return err
	}
	if !pull || e.Actor.Type != k.actor {
		return damaged("is written on a pull request's task, by the " + string(k.actor))
	}
	if err := d.Check(); err != nil {
		return damaged(err.Error())
	}
	return nil
}
