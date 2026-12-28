// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// PullReviewPage is what the pull request page draws of the reviewer (docs/anorak/agents.md, "The pull request page
// and the settings section"): the markers of the comments shown, the reviews that get the foot, and whether the
// viewer may ask for a review.
type PullReviewPage struct {
	Made   map[int64]*anorak_model.AgentMadeComment // by comment ID
	Feet   container.Set[int64]                     // the first review each reviewer posted, by comment ID
	MayAsk bool
	Row    *PullReviewRow // the state row, nil for none

	Suggestions map[int64]*SuggestionBox // by comment ID
	MayApply    bool                     // the viewer may apply a suggested change not applied yet
	MayFix      bool                     // the viewer may hand a suggested change to a coding agent
	HeadBranch  string
}

// PullReviewRow is the row where the next review will appear (docs/anorak/agents.md, "The review's tables"), as
// the page draws it: its state, the person it names, the reviewer's engine and when it started, the reason words, and
// the viewer's buttons.
type PullReviewRow struct {
	State        anorak_model.PullReviewState
	Person       *user_model.User
	Engine       string             // due and running: the reviewer's
	Since        timeutil.TimeStamp // due: when it was asked; running: when the round started
	Reviewer     string             // failed: the reviewer's name, empty once it is gone
	Reason       string             // dropped: agent.PullDrop* or another
	ReasonKey    string             // failed: the reason's words, a locale key
	MayYes       bool
	SettingsLink string // no_login: Settings → Agents → Host for a repo admin, the person's own engine page for the person
}

// GetPullReviewPage reads the page's part for the comments ids, and with row its state row, nil while pull request
// reviews are off.
func GetPullReviewPage(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pr *issues_model.PullRequest, ids []int64, row bool) (*PullReviewPage, error) {
	if !setting.AnorakAgents.PullReviews || !AgentsEligible(ctx, repo) {
		return nil, nil //nolint:nilnil // nothing to draw
	}
	page := &PullReviewPage{Feet: container.Set[int64]{}}
	var err error
	if page.Made, err = anorak_model.AgentMadeCommentsByID(ctx, ids); err != nil {
		return nil, err
	}
	if page.Feet, err = pullReviewFeet(ctx, pr.IssueID); err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if page.Suggestions, err = pullSuggestionBoxes(ctx, repo, page.Made, CanReadAgents(ctx, perm)); err != nil {
		return nil, err
	}
	pr.BaseRepo, page.HeadBranch = repo, pr.HeadBranch
	for _, box := range page.Suggestions {
		if box.AppliedSHA == "" && !box.Fixing {
			if page.MayApply, err = mayApplySuggestion(ctx, pr, doer); err != nil {
				return nil, err
			}
			if page.MayApply && fixesOn() {
				if page.MayFix, err = mayFixOnPage(ctx, perm, repo, pr, doer); err != nil {
					return nil, err
				}
			}
			break
		}
	}
	if pr.Issue.IsClosed {
		return page, nil
	}
	r, _, err := anorak_model.GetPullReview(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	if doer != nil {
		if page.MayAsk, err = pullMayAsk(ctx, repo, pr, r, doer); err != nil {
			return nil, err
		}
	}
	if row {
		if page.Row, err = pullReviewRow(ctx, repo, r); err != nil {
			return nil, err
		}
	}
	if page.Row != nil && doer != nil {
		page.Row.MayYes = perm.CanWrite(unit_model.TypeCode)
		if page.Row.State == anorak_model.PullReviewNoLogin {
			if perm.IsAdmin() {
				page.Row.SettingsLink = repo.Link() + "/settings/agents"
			} else if doer.ID == page.Row.Person.ID {
				page.Row.SettingsLink = setting.AppSubURL + "/user/settings/agents"
			}
		}
	}
	return page, nil
}

// pullReviewRow is the state row of the pull request's row, nil for none: no row, idle, closed and off.
func pullReviewRow(ctx context.Context, repo *repo_model.Repository, r *anorak_model.PullReview) (*PullReviewRow, error) {
	switch r.State {
	case "", anorak_model.PullReviewIdle, anorak_model.PullReviewClosed, anorak_model.PullReviewOff:
		return nil, nil //nolint:nilnil // no row
	}
	row := &PullReviewRow{State: r.State}
	person := r.RunAsID
	detail := cmpDetail(r.StateDetail)
	switch r.State {
	case anorak_model.PullReviewNoLogin, anorak_model.PullReviewStopped, anorak_model.PullReviewDropped:
		if detail.UserID != 0 {
			person = detail.UserID
		}
		row.Reason = detail.Reason
	case anorak_model.PullReviewFailed:
		task, err := pullRowTask(ctx, repo, r)
		if err != nil {
			return nil, err
		}
		if task != nil {
			p, err := anorak_model.GetAgentProfile(ctx, task.DriverID, detail.Reviewer)
			if err != nil {
				return nil, err
			}
			if p != nil {
				row.Reviewer = p.Name
			}
		}
		row.ReasonKey = pullReviewReasonKey(detail.Reason)
	case anorak_model.PullReviewDue, anorak_model.PullReviewRunning:
		if err := pullRowStarted(ctx, repo, r, row); err != nil {
			return nil, err
		}
	}
	var err error
	if _, row.Person, err = user_model.GetPossibleUserByID(ctx, person); err != nil {
		return nil, err
	}
	return row, nil
}

// pullRowStarted gives a due or running row when it started and the engine of the reviewer it waits on: the running
// turn's, else the first ticked reviewer's.
func pullRowStarted(ctx context.Context, repo *repo_model.Repository, r *anorak_model.PullReview, row *PullReviewRow) error {
	if r.State == anorak_model.PullReviewDue && r.Request != nil {
		row.Since = r.Request.Unix
	} else if n := len(r.Rounds); n > 0 {
		row.Since = r.Rounds[n-1].Unix
	}
	if r.State == anorak_model.PullReviewRunning {
		task, err := pullRowTask(ctx, repo, r)
		if err != nil {
			return err
		}
		if task != nil && task.PullRound != nil && task.PullRound.Reviewer != 0 {
			p, err := anorak_model.GetAgentProfile(ctx, task.DriverID, task.PullRound.Reviewer)
			if err != nil {
				return err
			}
			if p != nil {
				row.Engine = p.Engine
				return nil
			}
		}
	}
	ticked, err := pullTicked(ctx, repo)
	if err != nil || len(ticked) == 0 {
		return err
	}
	row.Engine = ticked[0].Engine
	return nil
}

// pullReviewReasonKey is the words of a failed reviewer's reason, as a locale key.
func pullReviewReasonKey(reason string) string {
	switch reason {
	case agent.ReviewNotConnected, agent.ReviewHostUnsupported, agent.ReviewNoReviews, agent.ReviewNoVerdict, "turns_spent":
		return "agents.pull_review.reason." + reason
	}
	return "agents.pull_review.reason.other"
}

// pullReviewFeet are the first review each reviewer agent posted on the pull request, by the agent its turn ran,
// or by its engine once the turn is gone.
func pullReviewFeet(ctx context.Context, issueID int64) (container.Set[int64], error) {
	reviews, err := anorak_model.AgentMadeReviewsOfIssue(ctx, issueID)
	if err != nil || len(reviews) == 0 {
		return container.Set[int64]{}, err
	}
	turnIDs := make([]string, len(reviews))
	for i, r := range reviews {
		turnIDs[i] = r.TurnID
	}
	var turns []*anorak_model.AgentTurn
	if err := db.GetEngine(ctx).In("turn_id", turnIDs).Find(&turns); err != nil {
		return nil, err
	}
	agents := make(map[string]int64, len(turns))
	for _, t := range turns {
		agents[t.TurnID] = reviewerOf(t).ID
	}
	seen, feet := container.Set[string]{}, container.Set[int64]{}
	for _, r := range reviews {
		key := "engine:" + r.Engine
		if id, ok := agents[r.TurnID]; ok && id != 0 {
			key = "agent:" + strconv.FormatInt(id, 10)
		}
		if seen.Add(key) {
			feet.Add(r.CommentID)
		}
	}
	return feet, nil
}
