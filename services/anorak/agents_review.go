// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// reviewerOf is the agent a review turn runs as, as its identity froze it; a turn from before agents ran a model.
func reviewerOf(turn *anorak_model.AgentTurn) agent.Copy {
	if c := turn.Identity.Agent; c != nil {
		return *c
	}
	return legacyCopy(agent.AIModel{Engine: turn.Identity.Engine, Model: turn.Identity.ModelRequested, Effort: turn.Identity.EffortRequested})
}

// turnOutcome is what a finished turn said about the loop, from its batch and the journal before it.
type turnOutcome struct {
	answer   *agent.ReviewCompleted // a review turn's answer
	disputed bool                   // a fix turn disputed a finding
	outputs  bool                   // a node turn answered
	replied  bool                   // a reply turn answered in this batch
}

// eventsAfterTurn are what follows, in the same write, a turn.completed that left the task idle
// (docs/anorak/agents.md, "Review turns"): after a build turn that moved the task's branch, a round of review turns,
// the task's reviewers one after another; once a round's last reviewer is done, a fix turn on the task's coding model
// with what every review that wants changes found, until MaxReviewRounds, then the loop stopping for the person; after
// a fix turn, its re-check unless it disputed a finding or changed nothing. The branch's tip is the head, not its last
// checkpoint, which misses a push the host couldn't record.
func eventsAfterTurn(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, out turnOutcome) ([]agent.Envelope, error) {
	if task.PullID != 0 { // a pull request's round moves on in the write path, whatever ended the turn; it never fixes
		return nil, nil
	}
	l, err := newLoop(ctx, repo, task)
	if err != nil {
		return nil, err
	}

	switch {
	case turn.Mode == agent.PhaseReview:
		if out.answer == nil {
			l.skip(reviewerOf(turn).Named(), agent.ReviewNoVerdict)
		}
		if turn.Review == nil {
			return l.events, nil
		}
		next := *turn.Review
		next.Index++
		if started, err := l.review(ctx, next); err != nil || started {
			return l.events, err
		}
		return l.events, l.fix(ctx, turn, out.answer)
	case turn.Mode != agent.PhaseBuild || task.Branch == "":
		return nil, nil
	}
	var first anorak_model.AgentAttempt // where the turn started, also when a lost lease made it start again
	if has, err := db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", task.ID, turn.TurnID).OrderBy("seq").Get(&first); err != nil || !has {
		return nil, err
	}
	head, err := taskBranchHead(ctx, repo, task.Branch)
	if err != nil {
		return nil, err
	}
	round := 0
	if turn.Fix != nil {
		switch {
		case out.disputed:
			l.stall(agent.StalledDisputed)
			return l.events, nil
		case head == "" || head == task.ReviewedHead: // also after a resume, whose attempt starts at what the fix pushed
			l.stall(agent.StalledNoChange)
			return l.events, nil
		}
		round = turn.Fix.Round
	}
	if !task.Reviews || head == "" || head == first.BaseSHA || head == task.ReviewedHead {
		return nil, nil
	}
	_, err = l.review(ctx, agent.ReviewRange{BaseSHA: cmp.Or(task.ReviewedHead, first.BaseSHA), HeadSHA: head, Round: round})
	return l.events, err
}

// loop gathers the events that move a task's review loop on.
type loop struct {
	repo   *repo_model.Repository
	task   *anorak_model.AgentTask
	host   *anorak_model.AgentRunner // where the loop's turns run: the driver's host, nil for none
	pull   *pullRound                // a pull request's round
	events []agent.Envelope
}

// newLoop is the task's loop, whose turns run where the driver's do.
func newLoop(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (*loop, error) {
	host, err := hostFor(ctx, repo, task.DriverID)
	return &loop{repo: repo, task: task, host: host}, err
}

func (l *loop) hostRuns(ext string) bool {
	return l.host != nil && slices.Contains(l.host.Capabilities.Extensions, ext)
}

func (l *loop) add(kind agent.Kind, data any) {
	b, _ := json.Marshal(data)
	l.events = append(l.events, agent.Envelope{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b})
}

func (l *loop) skip(reviewer agent.Copy, reason string) {
	d := agent.ReviewSkipped{Reviewer: reviewer.Named(), Reason: reason}
	if l.pull != nil {
		d.RequestIDs = l.pull.ids
	}
	l.add(agent.KindReviewSkipped, d)
}

// reviews is whether the reviewer's engine reviews here: a pull request's only on a version checked for it, as the
// host reports it.
func (l *loop) reviews(engine string) bool {
	if l.pull == nil {
		return agent.Reviews(engine)
	}
	if !agent.ReviewsPulls(engine) || l.host == nil {
		return false
	}
	i := slices.IndexFunc(l.host.Capabilities.Engines, func(e agent.EngineInfo) bool { return e.Name == engine })
	return i >= 0 && agent.PullReviewChecked(engine, l.host.Capabilities.Engines[i].Version)
}

func (l *loop) stall(reason string) {
	l.add(agent.KindReviewStalled, agent.ReviewStalled{Reason: reason})
}

// review starts the review turn of the first reviewer from change.Index on that can run, saying why each before it
// can't, and reports whether it started one: none is left once the round is done.
func (l *loop) review(ctx context.Context, change agent.ReviewRange) (bool, error) {
	for ; change.Index < len(l.task.Reviewers); change.Index++ {
		reviewer, err := currentCopy(ctx, l.task.DriverID, l.task.Reviewers[change.Index])
		if err != nil {
			return false, err
		}
		if !l.reviews(reviewer.Engine) {
			l.skip(reviewer, agent.ReviewNoReviews)
			continue
		}
		ext := agent.ExtensionReviewTurns
		if l.pull != nil {
			ext = agent.ExtensionPullReviews
		}
		if !l.hostRuns(ext) {
			l.skip(reviewer, agent.ReviewHostUnsupported) // once: no reviewer of the round runs
			return false, nil
		}
		login, err := reviewLogin(ctx, l.repo, l.task.DriverID, reviewer.AIModel)
		if err != nil {
			return false, err
		}
		if login == "" {
			l.skip(reviewer, agent.ReviewNotConnected)
			continue
		}
		req := agent.ReviewRequested{Reviewer: reviewer.Named(), ReviewRange: change}
		if l.pull != nil {
			if change, err = l.pull.rangeOf(ctx, l.repo, l.task, reviewer.ID, change); err != nil {
				return false, err
			}
			req.ReviewRange, req.RequestIDs = change, l.pull.ids
		}
		requested, _ := json.Marshal(req)
		started, _ := json.Marshal(agent.TurnStarted{Mode: agent.PhaseReview, Identity: turnIdentity(l.repo, reviewer, l.task.DriverID, l.task.DriverID, login), Review: &change})
		system := agent.Actor{Type: agent.ActorSystem}
		l.events = append(l.events, startsTurn(
			agent.Envelope{Kind: agent.KindReviewRequested, Actor: system, Data: requested},
			agent.Envelope{Kind: agent.KindTurnStarted, Turn: newAgentID(), Actor: system, Data: started},
		)...)
		return true, nil
	}
	return false, nil
}

// fix ends a round whose last review turn is turn, answered with answer if at all: a fix turn with what every review
// of the round that wants changes found, or the loop stopping for the person.
func (l *loop) fix(ctx context.Context, turn *anorak_model.AgentTurn, answer *agent.ReviewCompleted) error {
	var reviewed anorak_model.AgentTurn // the build or fix turn the round reviews: earlier loops' rounds came before it
	if _, err := db.GetEngine(ctx).Where("task_id = ? AND mode = ? AND seq < ?", l.task.ID, agent.PhaseBuild, turn.Seq).OrderBy("seq DESC").Get(&reviewed); err != nil {
		return err
	}
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).Where("task_id = ? AND mode = ? AND seq > ? AND turn_id <> ?", l.task.ID, agent.PhaseReview, reviewed.Seq, turn.TurnID).OrderBy("seq").Find(&turns); err != nil {
		return err
	}
	var reviews []*anorak_model.AgentTurn
	for _, t := range append(turns, &anorak_model.AgentTurn{Identity: turn.Identity, Review: turn.Review, Answer: answer}) {
		if t.Answer != nil && t.Answer.Verdict == agent.VerdictChangesNeeded && t.Review != nil &&
			t.Review.Round == turn.Review.Round && t.Review.HeadSHA == turn.Review.HeadSHA {
			reviews = append(reviews, t)
		}
	}
	switch {
	case len(reviews) == 0:
		return nil
	case turn.Review.Round >= agent.MaxReviewRounds:
		l.stall(agent.StalledRounds)
		return nil
	case !l.hostRuns(agent.ExtensionReviewFixes):
		l.stall(agent.StalledHostUnsupported)
		return nil
	}
	coding, err := currentCopy(ctx, l.task.DriverID, l.task.Agent)
	if err != nil {
		return err
	}
	login, err := reviewLogin(ctx, l.repo, l.task.DriverID, coding.AIModel)
	if err != nil || login == "" {
		l.stall(agent.StalledNotConnected)
		return err
	}
	fixes := agent.ReviewFixes{Round: turn.Review.Round + 1}
	for i, r := range reviews {
		fixes.Reviews = append(fixes.Reviews, agent.ReviewSummary{Reviewer: reviewerOf(r).Named(), Verdict: r.Answer.Verdict, Summary: r.Answer.Summary})
		for _, f := range r.Answer.Findings {
			fixes.Findings = append(fixes.Findings, agent.FixFinding{ID: len(fixes.Findings) + 1, Reviewer: i, ReviewFinding: f})
		}
	}
	system := agent.Actor{Type: agent.ActorSystem}
	data, _ := json.Marshal(fixes)
	started, _ := json.Marshal(agent.TurnStarted{Mode: agent.PhaseBuild, Identity: turnIdentity(l.repo, coding, l.task.DriverID, l.task.DriverID, login), Fix: &agent.ReviewFix{Round: fixes.Round, Findings: len(fixes.Findings)}})
	l.events = append(l.events, startsTurn(
		agent.Envelope{Kind: agent.KindReviewFixes, Actor: system, Data: data},
		agent.Envelope{Kind: agent.KindTurnStarted, Turn: newAgentID(), Actor: system, Data: started},
	)...)
	return nil
}

// reviewLogin is the login the driver's review turns on m run with, as driverLogin picks it, or empty when they have
// none connected on the repo's host, or m's model server isn't set up there, since a review never waits for one.
func reviewLogin(ctx context.Context, repo *repo_model.Repository, driverID int64, m agent.AIModel) (agent.Login, error) {
	if m.Server != "" {
		host, err := hostFor(ctx, repo, driverID)
		if err != nil || host == nil {
			return "", err
		}
		if s, err := resolveServer(ctx, host, driverID, m); err != nil || s == nil {
			return "", err
		}
		return agent.LoginModelServer, nil
	}
	logins, err := eligibleLogins(ctx, repo, driverID, m.Engine)
	if err != nil || len(logins) == 0 {
		return "", err
	}
	if slices.Contains(logins, agent.LoginSubscription) {
		return agent.LoginSubscription, nil
	}
	return logins[0], nil
}

// resumeReview is the turn.started that runs a stopped or failed review turn again, on its own reviewer and change.
func resumeReview(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, requesterID int64) (agent.Envelope, error) {
	if turn.Review == nil || turn.Answer != nil {
		return agent.Envelope{}, agentErr(http.StatusConflict, "reviewed", "this change was reviewed already: send a message instead")
	}
	reviewer, err := currentCopy(ctx, task.DriverID, reviewerOf(turn))
	if err != nil {
		return agent.Envelope{}, err
	}
	login, err := reviewLogin(ctx, repo, task.DriverID, reviewer.AIModel)
	if err != nil {
		return agent.Envelope{}, err
	}
	if login == "" {
		return agent.Envelope{}, agentErr(http.StatusConflict, "not_connected", "connect %s on the repository's agent host to resume its review", reviewer.Engine)
	}
	b, _ := json.Marshal(agent.TurnStarted{Mode: agent.PhaseReview, Identity: turnIdentity(repo, reviewer, requesterID, task.DriverID, login), Review: turn.Review})
	return agent.Envelope{Kind: agent.KindTurnStarted, Turn: newAgentID(), Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}, nil
}

// resumeFix is the turn.started that runs a stopped or failed fix turn again, on the task's coding model now, keeping
// its place in the loop.
func resumeFix(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, requesterID int64) (agent.Envelope, error) {
	coding, err := currentCopy(ctx, task.DriverID, task.Agent)
	if err != nil {
		return agent.Envelope{}, err
	}
	login, err := reviewLogin(ctx, repo, task.DriverID, coding.AIModel)
	if err != nil {
		return agent.Envelope{}, err
	}
	if login == "" {
		return agent.Envelope{}, agentErr(http.StatusConflict, "not_connected", "connect %s on the repository's agent host to resume the fix", coding.Engine)
	}
	b, _ := json.Marshal(agent.TurnStarted{Mode: agent.PhaseBuild, Identity: turnIdentity(repo, coding, requesterID, task.DriverID, login), Fix: turn.Fix})
	return agent.Envelope{Kind: agent.KindTurnStarted, Turn: newAgentID(), Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}, nil
}
