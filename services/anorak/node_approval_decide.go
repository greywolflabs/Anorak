// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	org_model "gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"
	"gitea.dev/services/pubsub"
)

// MaxApprovalComment is the longest comment a decision keeps, in characters.
const MaxApprovalComment = 1000

// ApprovalError is a decision that can't be made, with a message for the person and the API's status for it.
type ApprovalError struct {
	Message string
	Status  int
}

func (e *ApprovalError) Error() string { return e.Message }

// approvalErr is a decision that can't be made any more: the approval ended or its node stopped waiting.
func approvalErr(format string, args ...any) error {
	return &ApprovalError{Message: fmt.Sprintf(format, args...), Status: http.StatusConflict}
}

// ApprovalView is what the approval card shows: the approval, who could approve when it started, and whether the
// viewer can decide now (else why not).
type ApprovalView struct {
	Approval  *anorak_model.NodeApproval
	Approvers []string
	CanDecide bool
	Why       string
	DraftOf   string // the person whose saved draft a draft run tries, "" for any other run
}

// ApprovalOfJob returns the approval of the job's current task, nil when it has none.
func ApprovalOfJob(ctx context.Context, job *actions_model.ActionRunJob) (*anorak_model.NodeApproval, error) {
	if job.TaskID == 0 {
		return nil, nil //nolint:nilnil // no task, no approval
	}
	return anorak_model.GetNodeApproval(ctx, job.TaskID)
}

// ViewApproval reads the card's data for viewer, who may be nil.
func ViewApproval(ctx context.Context, a *anorak_model.NodeApproval, repo *repo_model.Repository, viewer *user_model.User) (*ApprovalView, error) {
	v := &ApprovalView{Approval: a}
	if f, err := anorak_model.GetLatestRunFileByActionRun(ctx, a.RunID); err == nil {
		if run, err := anorak_model.GetRun(ctx, f.RunID); err == nil && run.Draft {
			_, u, err := user_model.GetPossibleUserByID(ctx, run.TriggerUserID)
			if err != nil {
				return nil, err
			}
			v.DraftOf = u.Name
		} else if err != nil && !errors.Is(err, util.ErrNotExist) {
			return nil, err
		}
	} else if !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	approvers, err := anorak_model.NodeApproversOf(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(approvers))
	for _, p := range approvers {
		if !slices.Contains(ids, p.UserID) {
			ids = append(ids, p.UserID)
		}
	}
	users, err := user_model.GetPossibleUserByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		v.Approvers = append(v.Approvers, u.Name)
	}
	if a.Status != anorak_model.ApprovalWaiting || viewer == nil {
		return v, nil
	}
	v.Why, err = decisionRefusal(ctx, viewer, a, repo, approvers)
	v.CanDecide = err == nil && v.Why == ""
	return v, err
}

// decisionRefusal says why doer can't decide on the waiting approval now, "" when they can: they could when it started,
// through the same entry, and still can.
func decisionRefusal(ctx context.Context, doer *user_model.User, a *anorak_model.NodeApproval, repo *repo_model.Repository, approvers []*anorak_model.NodeApprover) (string, error) {
	if slices.Contains(a.ExcludedIDs, doer.ID) { // left out of the snapshot, so say why
		return "You can't approve: " + startedTheRun, nil
	}
	named := false
	for _, p := range approvers {
		if p.UserID != doer.ID {
			continue
		}
		if p.TeamID == 0 {
			named = true
			break
		}
		team, err := org_model.GetTeamByID(ctx, p.TeamID)
		if org_model.IsErrTeamNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		if named, err = org_model.IsTeamMember(ctx, team.OrgID, team.ID, doer.ID); err != nil {
			return "", err
		} else if named {
			break
		}
	}
	if !named {
		return "You aren't one of this node's approvers", nil
	}
	why, err := approverRefusal(ctx, doer, repo, a.ExcludedIDs)
	if why != "" {
		why = "You can't approve: " + why
	}
	return why, err
}

// DecideApproval records doer's decision on a waiting approval of repo, after checking again that they may make it.
// An agent's token reaches it only through the API route, after its task's groups and CheckAgentApprovalDecision.
func DecideApproval(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, a *anorak_model.NodeApproval, approve bool, comment string) error {
	if a.RepoID != repo.ID {
		return approvalErr("This approval isn't in %s", repo.FullName())
	}
	comment = strings.TrimSpace(comment)
	if utf8.RuneCountInString(comment) > MaxApprovalComment {
		return &ApprovalError{Message: fmt.Sprintf("The comment can be at most %d characters", MaxApprovalComment), Status: http.StatusUnprocessableEntity}
	}
	if a.Status != anorak_model.ApprovalWaiting {
		return approvalEnded(a)
	}
	task, err := actions_model.GetTaskByID(ctx, a.ActionsTaskID)
	if err != nil {
		return err
	}
	if task.Status != actions_model.StatusRunning {
		return approvalErr("This node isn't waiting any more")
	}
	approvers, err := anorak_model.NodeApproversOf(ctx, a.ID)
	if err != nil {
		return err
	}
	if why, err := decisionRefusal(ctx, doer, a, repo, approvers); err != nil {
		return err
	} else if why != "" {
		return &ApprovalError{Message: why, Status: http.StatusForbidden}
	}
	status := anorak_model.ApprovalRejected
	if approve {
		status = anorak_model.ApprovalApproved
	}
	ok, err := anorak_model.DecideNodeApproval(ctx, a.ID, a.ActionsTaskID, status, doer.ID, doer.Name, comment)
	if err != nil {
		return err
	}
	if !ok {
		cur, err := anorak_model.GetNodeApprovalByID(ctx, a.ID)
		if err != nil {
			return err
		}
		if cur.Status == anorak_model.ApprovalWaiting { // its deadline passed or its task stopped, and the node hasn't noticed yet
			if !cur.DeadlineUnix.AsTime().After(time.Now()) {
				return approvalErr("This approval ran out of time")
			}
			return approvalErr("This node isn't waiting any more")
		}
		return approvalEnded(cur)
	}
	pubsub.DefaultBroker.Publish(ApprovalTopic(a.ID), []byte(status))
	return nil
}

func approvalEnded(a *anorak_model.NodeApproval) error {
	switch a.Status {
	case anorak_model.ApprovalApproved:
		return approvalErr("%s approved this already", a.DecidedByName)
	case anorak_model.ApprovalRejected:
		return approvalErr("%s rejected this already", a.DecidedByName)
	case anorak_model.ApprovalTimedOut:
		return approvalErr("This approval ran out of time")
	}
	return approvalErr("This node isn't waiting any more")
}

// AsApprovalError reports whether err is a decision refused with a message for the person.
func AsApprovalError(err error) (*ApprovalError, bool) {
	var e *ApprovalError
	ok := errors.As(err, &e)
	return e, ok
}

// NodeApprovalOf returns the approval of a pipeline node's job in the Actions run, a waiting one first, with its job;
// nil when the node has none.
func NodeApprovalOf(ctx context.Context, actionRun *actions_model.ActionRun, nodeID string) (*anorak_model.NodeApproval, *actions_model.ActionRunJob, error) {
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
	if err != nil {
		return nil, nil, err
	}
	parent := int64(0)
	for _, j := range jobs {
		if j.ParentJobID == 0 && j.IsReusableCaller && j.JobID == pipelineCallerJob {
			parent = j.ID
		}
	}
	var found *anorak_model.NodeApproval
	var foundJob *actions_model.ActionRunJob
	for _, j := range jobs {
		if j.ParentJobID != parent || j.JobID != nodeID {
			continue
		}
		a, err := ApprovalOfJob(ctx, j)
		if err != nil {
			return nil, nil, err
		}
		if a != nil && (found == nil || a.Status == anorak_model.ApprovalWaiting && found.Status != anorak_model.ApprovalWaiting) {
			found, foundJob = a, j
		}
	}
	return found, foundJob, nil
}
