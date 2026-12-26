// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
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

// roundEvent is the round a review.requested or review.skipped of a pull request's task belongs to, nil for another
// event.
func roundEvent(e *agent.Envelope) (ids []string, requested *agent.ReviewRequested, skipped *agent.ReviewSkipped) {
	switch e.Kind {
	case agent.KindReviewRequested:
		requested = new(agent.ReviewRequested)
		_ = json.Unmarshal(e.Data, requested)
		ids = requested.RequestIDs
	case agent.KindReviewSkipped:
		skipped = new(agent.ReviewSkipped)
		_ = json.Unmarshal(e.Data, skipped)
		ids = skipped.RequestIDs
	}
	return ids, requested, skipped
}

// applyPullRound moves a pull request task's latest round by one event (docs/anorak/agents.md, "The round"): a new
// round with its first event, the reviewer whose turn runs, the first that gave no answer, and who stopped it. before is
// the task's status before the event.
func applyPullRound(task *anorak_model.AgentTask, e *agent.Envelope, before agent.Status) {
	var r anorak_model.PullRound
	if task.PullRound != nil {
		r = *task.PullRound
	}
	ids, requested, skipped := roundEvent(e)
	switch {
	case len(ids) > 0:
		if len(r.IDs) == 0 || r.IDs[0] != ids[0] {
			r = anorak_model.PullRound{IDs: ids, Seq: e.Seq}
		}
		if requested != nil {
			r.Head, r.Reviewer, r.Turn = requested.HeadSHA, requested.Reviewer.ID, ""
			if requested.Pull != nil {
				r.BaseSeq, r.Full = requested.Pull.BaseSeq, requested.Pull.Full
			}
		} else if r.Miss == nil {
			r.Miss = &anorak_model.PullReviewDetail{Reviewer: skipped.Reviewer.ID, Reason: skipped.Reason}
		}
	case e.Kind == agent.KindTurnStarted && len(r.IDs) > 0 && r.Turn == "":
		var d agent.TurnStarted
		if json.Unmarshal(e.Data, &d) == nil && d.Review != nil && d.Review.Pull != nil && d.Review.Pull.Reply == nil {
			r.Turn = e.Turn
		}
	case e.Kind == agent.KindTaskStopped && r.Turn != "" && r.Turn == task.TurnID && before.IsActive() && e.Actor.Type == agent.ActorUser:
		r.StoppedBy = e.Actor.UserID
	default:
		if r.Turn == "" || r.Turn != task.TurnID || r.Miss != nil || before == agent.StatusFailed || task.Status != agent.StatusFailed {
			return
		}
		r.Miss = &anorak_model.PullReviewDetail{Reviewer: r.Reviewer, Reason: task.FailReason}
	}
	task.PullRound = &r
}

// projectPullRows keeps what a pull request task's events change on its pull request's rows: the round's request IDs,
// the round for the limit, the answers and replies still to post, and the head of each reviewer's posted answer.
func projectPullRows(ctx context.Context, task *anorak_model.AgentTask, e *agent.Envelope) error {
	if ids, _, _ := roundEvent(e); len(ids) > 0 {
		if err := anorak_model.AddPullRequestIDs(ctx, task, ids); err != nil {
			return err
		}
		if err := anorak_model.ProjectPullRound(ctx, task, anorak_model.PullReviewRound{ID: ids[0], Unix: timeutil.TimeStamp(e.Time.Unix())}); err != nil {
			return err
		}
		return anorak_model.ProjectPullStatus(ctx, task)
	}
	switch e.Kind {
	case agent.KindTurnCompleted, agent.KindTurnFailed, agent.KindTaskStopped:
		return anorak_model.ProjectPullStatus(ctx, task)
	case agent.KindReviewCompleted:
		return anorak_model.ProjectPullAnswered(ctx, task, e.Turn, anorak_model.AgentTurn{})
	case agent.KindPullReplied:
		var d agent.PullReplied
		_ = json.Unmarshal(e.Data, &d)
		return anorak_model.ProjectPullAnswered(ctx, task, e.Turn, anorak_model.AgentTurn{ReplyText: d.Text}, "reply_text")
	case agent.KindPullReplyPosted:
		var d agent.PullReplyPosted
		_ = json.Unmarshal(e.Data, &d)
		post := anorak_model.PullPosted
		if d.CommentID == 0 {
			post = anorak_model.PullDropped
		}
		return anorak_model.ProjectPullAnswered(ctx, task, d.Turn, anorak_model.AgentTurn{PullPost: post, ReplyComment: d.CommentID}, "reply_comment")
	case agent.KindPullReviewDropped:
		var d agent.PullReviewDropped
		_ = json.Unmarshal(e.Data, &d)
		return anorak_model.ProjectPullAnswered(ctx, task, d.Turn, anorak_model.AgentTurn{PullPost: anorak_model.PullDropped})
	case agent.KindPullReviewPosted:
		var d agent.PullReviewPosted
		_ = json.Unmarshal(e.Data, &d)
		if err := anorak_model.ProjectPullAnswered(ctx, task, d.Turn, anorak_model.AgentTurn{PullPost: anorak_model.PullPosted}); err != nil {
			return err
		}
		return anorak_model.ProjectPullReviewer(ctx, task, anorak_model.PullReviewer{ID: d.Reviewer, Head: d.Head, BaseSeq: d.BaseSeq, Turn: d.Turn})
	}
	return nil
}
