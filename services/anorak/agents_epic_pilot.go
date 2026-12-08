// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/automerge"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"

	"xorm.io/builder"
)

// pilotLockKey is the epic's own lock, under which every auto pilot action reads its row afresh.
func pilotLockKey(epicID int64) string { return fmt.Sprintf("anorak_epic_pilot_%d", epicID) }

// pilotReasonWords say why auto pilot stopped, in the epic's comment.
var pilotReasonWords = map[string]string{
	anorak_model.PilotChecksFailed: "its checks failed",
	anorak_model.PilotMergeBlocked: "its pull request can't merge",
	anorak_model.PilotStepFailed:   "its task failed",
	anorak_model.PilotNeedsYou:     "its task needs you",
	anorak_model.PilotPlanReady:    "its task's plan waits for approval",
	anorak_model.PilotQuestion:     "its task ended with a question and no work to merge",
	anorak_model.PilotAccessLost:   "the pilot can no longer run it",
	anorak_model.PilotTaskDeleted:  "its task was deleted",
	anorak_model.PilotTransferred:  "the repository moved",
	anorak_model.PilotDone:         "every step is done",
	anorak_model.PilotOff:          "switched off",
}

// pilotRefusal is why user may not be auto pilot in repo, or empty: Can run agents, an engine connected on the repo's
// agent host, and the right to merge into its default branch as its protection says, with no admin bypass.
func pilotRefusal(ctx context.Context, user *user_model.User, repo *repo_model.Repository) (string, error) {
	if user == nil || !user.IsActive || user.ProhibitLogin {
		return "the pilot can't sign in", nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
	if err != nil {
		return "", err
	}
	if ok, err := CanRunAgents(ctx, user, perm, repo); err != nil || !ok {
		return "agents can't run in this repository for " + user.Name, err
	}
	coding, err := defaultCodingCopy(ctx, user, repo)
	if _, refused := errors.AsType[*AgentError](err); refused {
		return user.Name + " has no Coding agent", nil
	} else if err != nil {
		return "", err
	}
	engines, err := RepoAgentEngines(ctx, repo, user)
	if err != nil {
		return "", err
	}
	if coding.Engine == "" || !slices.ContainsFunc(engines, func(e RepoEngine) bool { return e.Name == coding.Engine && e.Connected }) {
		return user.Name + " has no engine connected on this repository's agent host", nil
	}
	if ok, err := pull_service.IsUserAllowedToMergeInRepoBranch(ctx, repo.ID, repo.DefaultBranch, perm, user); err != nil || !ok {
		return user.Name + " can't merge into " + repo.DefaultBranch, err
	}
	return "", nil
}

// pilotUser is the pilot, or the ghost once their account is deleted.
func pilotUser(ctx context.Context, id int64) (*user_model.User, error) {
	u, err := user_model.GetUserByID(ctx, id)
	if user_model.IsErrUserNotExist(err) {
		return user_model.NewGhostUser(), nil
	}
	return u, err
}

// pilotOffered reports whether auto pilot can run on the epic at all: a made epic whose issue is open, in a repo whose
// pull requests open here rather than upstream.
func pilotOffered(epic *anorak_model.AgentEpic, issue *issues_model.Issue, repo *repo_model.Repository) bool {
	_, _, upstream := upstreamOf(repo)
	return epicShown(epic) && !issue.IsClosed && !upstream
}

// MayPilotOn reports whether the Epic section offers doer the switch to turn auto pilot on, or to become its pilot.
func MayPilotOn(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, v *EpicView) (bool, error) {
	if doer == nil || v.Epic.PilotID == doer.ID || !pilotOffered(v.Epic, v.Issue, repo) {
		return false, nil
	}
	why, err := pilotRefusal(ctx, doer, repo)
	return why == "", err
}

// MayPilotOff reports whether doer may switch auto pilot off: anyone who can run agents in the repo, the pilot, or a
// repo admin.
func MayPilotOff(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, epic *anorak_model.AgentEpic) (bool, error) {
	if doer == nil || epic.PilotID == 0 {
		return false, nil
	}
	if doer.ID == epic.PilotID || perm.IsAdmin() {
		return true, nil
	}
	return CanRunAgents(ctx, doer, perm, repo)
}

// SetEpicAutopilot switches the epic's auto pilot on, with doer as its pilot, or off. Switching it as it is already
// changes nothing, so a retry under the same Idempotency-Key answers the same.
func SetEpicAutopilot(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, issue *issues_model.Issue, on bool, key string) error {
	if doer == nil {
		return agentErr(http.StatusForbidden, "forbidden", "sign in first")
	}
	if key == "" {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	epic, has, err := anorak_model.GetIssueEpic(ctx, issue.ID)
	if err != nil {
		return err
	}
	if !has || epic.RepoID != repo.ID || !epicShown(epic) && epic.PilotID == 0 {
		return errAgentsNotFound
	}
	issue.Repo = repo
	err = globallock.LockAndDo(ctx, pilotLockKey(epic.ID), func(ctx context.Context) error {
		fresh, has, err := anorak_model.GetAgentEpic(ctx, epic.ID)
		if err != nil || !has {
			return cmpErr(err, errAgentsNotFound)
		}
		if !on {
			if may, err := MayPilotOff(ctx, doer, perm, repo, fresh); err != nil {
				return err
			} else if !may && fresh.PilotID != 0 {
				return agentErr(http.StatusForbidden, "forbidden", "only those who can run agents here, the pilot or a repository admin switch auto pilot off")
			}
			if fresh.PilotID == 0 {
				return nil
			}
			return stopPilot(ctx, fresh, issue, anorak_model.PilotOff, "", doer)
		}
		if fresh.PilotID == doer.ID { // on already: a retry posts the comment a failed first try didn't
			return sayOnEpic(ctx, doer, issue, pilotOnText(doer), fresh.PilotSince)
		}
		if !pilotOffered(fresh, issue, repo) {
			return agentErr(http.StatusConflict, "not_offered", "auto pilot runs only on an open epic in a repository whose pull requests open here")
		}
		if why, err := pilotRefusal(ctx, doer, repo); err != nil {
			return err
		} else if why != "" {
			return agentErr(http.StatusForbidden, "forbidden", "%s", why)
		}
		text := pilotOnText(doer)
		if fresh.PilotID != 0 {
			old, err := pilotUser(ctx, fresh.PilotID)
			if err != nil {
				return err
			}
			if err := unschedulePilotPull(ctx, fresh, old); err != nil { // never merged as the pilot before
				return err
			}
			text = "Auto pilot on: @" + doer.Name + " is the pilot now, instead of @" + old.Name + "."
		}
		fresh.PilotID, fresh.PilotSince, fresh.PilotTask, fresh.PilotPull, fresh.PilotStop = doer.ID, timeutil.TimeStampNow(), 0, 0, ""
		if err := anorak_model.UpdateAgentEpicCols(ctx, fresh, "pilot_id", "pilot_since", "pilot_task", "pilot_pull", "pilot_stop"); err != nil {
			return err
		}
		publishEpicHints(ctx, fresh)
		return sayOnEpic(ctx, doer, issue, text, fresh.PilotSince)
	})
	return err
}

func pilotOnText(pilot *user_model.User) string {
	return "Auto pilot on: each step's pull request merges once its checks are green, as @" + pilot.Name + ", and then the next step starts."
}

// sayOnEpic comments text on the epic as poster unless they said it since auto pilot was switched on.
func sayOnEpic(ctx context.Context, poster *user_model.User, issue *issues_model.Issue, text string, since timeutil.TimeStamp) error {
	if said, err := saidOnEpic(ctx, issue.ID, poster.ID, text, since); err != nil || said {
		return err
	}
	_, err := issue_service.CreateIssueComment(ctx, poster, issue.Repo, issue, text, nil)
	return err
}

// stopPilot switches auto pilot off for reason: it takes off the merge it scheduled first, so nobody is merged as once it
// is off, then says why on the epic, as the pilot or, for off, as by.
func stopPilot(ctx context.Context, epic *anorak_model.AgentEpic, issue *issues_model.Issue, reason, detail string, by *user_model.User) error {
	pilot, err := pilotUser(ctx, epic.PilotID)
	if err != nil {
		return err
	}
	if err := unschedulePilotPull(ctx, epic, pilot); err != nil {
		return err
	}
	step, stepIssue, err := currentPilotStep(ctx, epic)
	if err != nil {
		return err
	}
	text := "Auto pilot off."
	if reason != anorak_model.PilotOff || by == nil {
		at := ""
		if step > 0 {
			at = fmt.Sprintf(" at step %d", step)
			if stepIssue != nil {
				at += fmt.Sprintf(" (#%d)", stepIssue.Index)
			}
		}
		text = "Auto pilot stopped" + at + ": " + pilotReasonWords[reason]
		if detail != "" {
			text += ": " + detail
		}
		text += "."
	}
	if by == nil {
		by = pilot
	}
	if err := sayOnEpic(ctx, by, issue, text, epic.PilotSince); err != nil { // a stop repeated after a crash says it once
		return err
	}
	if err := notePilotStopped(ctx, epic, reason, step); err != nil {
		return err
	}
	epic.PilotID, epic.PilotTask, epic.PilotPull, epic.PilotStop = 0, 0, 0, ""
	epic.StoppedReason, epic.StoppedStep, epic.StoppedUnix = reason, step, timeutil.TimeStampNow()
	if err := anorak_model.UpdateAgentEpicCols(ctx, epic, "pilot_id", "pilot_task", "pilot_pull", "pilot_stop", "stopped_reason", "stopped_step", "stopped_unix"); err != nil {
		return err
	}
	publishEpicHints(ctx, epic)
	return nil
}

// saidOnEpic reports whether poster already commented text on the epic since auto pilot was switched on.
func saidOnEpic(ctx context.Context, issueID, posterID int64, text string, since timeutil.TimeStamp) (bool, error) {
	return db.Exist[issues_model.Comment](ctx, builder.Eq{"issue_id": issueID, "type": issues_model.CommentTypeComment, "poster_id": posterID, "content": text}.
		And(builder.Gte{"created_unix": since}))
}

// removeScheduledMerge takes a scheduled merge off the pull request as doer, Gitea's own "canceled auto merging".
func removeScheduledMerge(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) error {
	return automerge.RemoveScheduledAutoMerge(ctx, doer, pr)
}

// unschedulePilotPull takes off the merge auto pilot scheduled, if it is still scheduled.
func unschedulePilotPull(ctx context.Context, epic *anorak_model.AgentEpic, pilot *user_model.User) error {
	if epic.PilotPull == 0 {
		return nil
	}
	pr, err := issues_model.GetPullRequestByID(ctx, epic.PilotPull)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return removeScheduledMerge(ctx, pilot, pr)
}

// currentPilotStep is the epic's current step: the lowest-numbered step whose issue exists and is open, 0 when none is.
func currentPilotStep(ctx context.Context, epic *anorak_model.AgentEpic) (int, *issues_model.Issue, error) {
	steps, err := anorak_model.EpicSteps(ctx, epic.ID)
	if err != nil {
		return 0, nil, err
	}
	for _, s := range steps {
		if s.IssueID == 0 {
			continue
		}
		issue, err := issues_model.GetIssueByID(ctx, s.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return 0, nil, err
		}
		if !issue.IsClosed {
			return s.Number, issue, nil
		}
	}
	return 0, nil, nil
}
