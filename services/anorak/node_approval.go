// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	org_model "gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/builtin"
	"gitea.dev/services/pubsub"
)

// approvalExecutor runs a pipeline's approval nodes: it waits
// for a person to approve or reject, or for the deadline. Who can approve and the deadline are fixed when the node first
// starts waiting, so a retry or a restart waits on the same approval.
type approvalExecutor struct{}

type approvalNode struct {
	approvers  string
	entries    []pipeline.ApproverEntry
	timeout    time.Duration
	thenSkip   bool
	message    string
	starterMay bool
}

func readApprovalNode(in map[string]string) (*approvalNode, error) {
	n := &approvalNode{approvers: in["approvers"], message: strings.TrimSpace(in["message"]), timeout: 24 * time.Hour, starterMay: true}
	var bad []string
	if n.entries, bad = pipeline.ApproverEntries(n.approvers); len(bad) > 0 {
		return nil, fmt.Errorf("approvers: %q isn't a user name or org/team", bad[0])
	}
	if len(n.entries) == 0 {
		return nil, errors.New("an approval node needs approvers")
	}
	if s := strings.TrimSpace(in["timeout"]); s != "" {
		v, err := time.ParseDuration(s)
		if err != nil || v <= 0 || v > pipeline.MaxApprovalWait {
			return nil, errors.New("timeout must be a duration like 24h, at most 720h")
		}
		n.timeout = v
	}
	switch strings.TrimSpace(in["then"]) {
	case "", "fail":
	case "skip":
		n.thenSkip = true
	default:
		return nil, errors.New("then must be fail or skip")
	}
	switch strings.TrimSpace(in["starter-may-approve"]) {
	case "", "true":
	case "false":
		n.starterMay = false
	default:
		return nil, errors.New("starter-may-approve must be true or false")
	}
	return n, nil
}

// ApprovalTopic is where a decision on the approval is published.
func ApprovalTopic(id int64) string {
	return fmt.Sprintf("anorak-approval-%d", id)
}

func (approvalExecutor) Run(stop context.Context, job *builtin.Job) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	a, err := anorak_model.GetNodeApproval(ctx, job.Task.ID)
	if err != nil {
		return builtin.Result{}, err
	}
	if a == nil {
		n, err := readApprovalNode(job.Inputs)
		if err != nil {
			return nodeFailed(job, "%v", err)
		}
		if a, err = reserveApproval(ctx, job, n); err != nil {
			return builtin.Result{}, err
		}
		if a.Status == anorak_model.ApprovalWaiting {
			job.Log("Waiting for approval until %s", a.DeadlineUnix.AsTime().UTC().Format(time.RFC3339))
		}
	}
	return waitApproval(stop, job, a)
}

// reserveApproval works out who can approve and stores the approval with them, or as unapprovable when no one can.
func reserveApproval(ctx context.Context, job *builtin.Job, n *approvalNode) (*anorak_model.NodeApproval, error) {
	run := job.Run
	repo := run.Repo
	if repo == nil {
		var err error
		if repo, err = repo_model.GetRepositoryByID(ctx, run.RepoID); err != nil {
			return nil, err
		}
	}
	var excluded []int64
	if !n.starterMay {
		for _, id := range []int64{run.TriggerUserID, run.ApprovedBy} {
			if id > 0 && !slices.Contains(excluded, id) {
				excluded = append(excluded, id)
			}
		}
	}
	approvers, notes, err := resolveApprovers(ctx, repo, n.entries, excluded)
	if err != nil {
		return nil, err
	}
	for _, note := range notes {
		job.Log("approvers: %s", note)
	}
	a := &anorak_model.NodeApproval{
		ActionsTaskID: job.Task.ID, RunID: run.ID, JobID: job.Task.JobID, RepoID: repo.ID, Approvers: n.approvers, ExcludedIDs: excluded,
		ThenSkip: n.thenSkip, Message: job.Mask(n.message), DeadlineUnix: timeutil.TimeStamp(time.Now().Add(n.timeout).Unix()), Status: anorak_model.ApprovalWaiting,
	}
	if len(approvers) == 0 {
		a.Status, a.Reason = anorak_model.ApprovalUnapprovable, "no one can approve this node: "+strings.Join(notes, "; ")
	}
	return anorak_model.ReserveNodeApproval(ctx, a, approvers)
}

// resolveApprovers is everyone the entries name who can approve now, each with the entry that named them, and notes on
// those left out.
func resolveApprovers(ctx context.Context, repo *repo_model.Repository, entries []pipeline.ApproverEntry, excluded []int64) ([]*anorak_model.NodeApprover, []string, error) {
	var out []*anorak_model.NodeApprover
	var notes []string
	add := func(u *user_model.User, teamID int64) error {
		why, err := approverRefusal(ctx, u, repo, excluded)
		if err != nil {
			return err
		}
		if why != "" {
			notes = append(notes, u.Name+": "+why)
			return nil
		}
		out = append(out, &anorak_model.NodeApprover{UserID: u.ID, TeamID: teamID})
		return nil
	}
	for _, e := range entries {
		if e.User != "" {
			u, err := user_model.GetUserByName(ctx, e.User)
			if user_model.IsErrUserNotExist(err) || (err == nil && u.IsOrganization()) {
				notes = append(notes, "no user "+e.User)
				continue
			} else if err != nil {
				return nil, nil, err
			}
			if err := add(u, 0); err != nil {
				return nil, nil, err
			}
			continue
		}
		org, err := org_model.GetOrgByName(ctx, e.Org)
		if org_model.IsErrOrgNotExist(err) {
			notes = append(notes, "no organization "+e.Org)
			continue
		} else if err != nil {
			return nil, nil, err
		}
		team, err := org_model.GetTeam(ctx, org.ID, e.Team)
		if org_model.IsErrTeamNotExist(err) {
			notes = append(notes, "no team "+e.Org+"/"+e.Team)
			continue
		} else if err != nil {
			return nil, nil, err
		}
		members, err := org_model.GetTeamMembers(ctx, &org_model.SearchMembersOptions{TeamID: team.ID})
		if err != nil {
			return nil, nil, err
		}
		if len(members) == 0 {
			notes = append(notes, "team "+e.Org+"/"+e.Team+" has no members")
		}
		for _, u := range members {
			if err := add(u, team.ID); err != nil {
				return nil, nil, err
			}
		}
	}
	return out, notes, nil
}

const startedTheRun = "started the run, and someone else must approve"

// approverRefusal says why u can't approve in repo now, "" when they can: an active person, not excluded, with code
// and Actions write in an unarchived repo, the rights the run page's Approve needs.
func approverRefusal(ctx context.Context, u *user_model.User, repo *repo_model.Repository, excluded []int64) (string, error) {
	switch {
	case u.ID <= 0 || u.IsTypeBot() || u.IsOrganization():
		return "not a person", nil
	case !u.IsActive || u.ProhibitLogin:
		return "not able to sign in", nil
	case slices.Contains(excluded, u.ID):
		return startedTheRun, nil
	case repo.IsArchived:
		return "the repository is archived", nil
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, u)
	if err != nil {
		return "", err
	}
	if !perm.CanWrite(unit_model.TypeCode) || !perm.CanWrite(unit_model.TypeActions) {
		return "no code and Actions write in " + repo.FullName(), nil
	}
	return "", nil
}

// waitApproval waits for a decision or the deadline. When Anorak shuts down it leaves the approval waiting, for the
// next start to resume.
func waitApproval(stop context.Context, job *builtin.Job, a *anorak_model.NodeApproval) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	updates, unsubscribe := pubsub.DefaultBroker.Subscribe(ApprovalTopic(a.ID))
	defer unsubscribe()
	poll := time.NewTicker(NodePollInterval)
	defer poll.Stop()
	timeout := time.NewTimer(time.Until(a.DeadlineUnix.AsTime()))
	defer timeout.Stop()
	mailed, mailTried := false, time.Time{}
	for {
		cur, err := anorak_model.GetNodeApprovalByID(ctx, a.ID)
		if err != nil {
			return builtin.Result{}, err
		}
		if cur.Status != anorak_model.ApprovalWaiting {
			return approvalResult(job, cur)
		}
		if !time.Now().Before(cur.DeadlineUnix.AsTime()) {
			if _, err := anorak_model.TimeOutNodeApproval(ctx, a.ID, timeutil.TimeStampNow()); err != nil {
				return builtin.Result{}, err
			}
			continue // read what won: the timeout or a decision just before it
		}
		if !mailed && time.Since(mailTried) >= mailRetryInterval {
			mailed, mailTried = mailApprovers(ctx, job, cur), time.Now()
		}
		select {
		case <-stop.Done():
			if !builtin.Cancelled(stop) {
				return builtin.Result{}, stop.Err()
			}
			if _, err := anorak_model.CancelNodeApproval(ctx, a.ID); err != nil {
				return builtin.Result{}, err
			}
			return builtin.Result{Status: actions_model.StatusCancelled}, nil
		case <-timeout.C:
		case <-poll.C:
		case <-updates:
		}
	}
}

// approvalResult is the node's result for an approval that no longer waits.
func approvalResult(job *builtin.Job, a *anorak_model.NodeApproval) (builtin.Result, error) {
	outputs := map[string]string{"decision": "", "approved_by": a.DecidedByName, "comment": a.Comment}
	switch a.Status {
	case anorak_model.ApprovalApproved:
		outputs["decision"] = "approved"
		job.Log("Approved by %s%s", builtin.Plain(a.DecidedByName), commentSuffix(a.Comment))
		return builtin.Result{Status: actions_model.StatusSuccess, Outputs: outputs}, nil
	case anorak_model.ApprovalRejected:
		outputs["decision"] = "rejected"
		job.Log("Rejected by %s%s", builtin.Plain(a.DecidedByName), commentSuffix(a.Comment))
		return builtin.Result{Status: actions_model.StatusFailure, Outputs: outputs}, nil
	case anorak_model.ApprovalTimedOut:
		outputs["decision"] = "timeout"
		if a.ThenSkip { // a skipped job passes no outputs in Actions, so later jobs read needs.<id>.result
			job.Log("No one approved in time; the nodes that need this one are skipped")
			return builtin.Result{Status: actions_model.StatusSkipped}, nil
		}
		job.Log("No one approved in time")
		return builtin.Result{Status: actions_model.StatusFailure, Outputs: outputs}, nil
	case anorak_model.ApprovalCancelled:
		return builtin.Result{Status: actions_model.StatusCancelled}, nil
	case anorak_model.ApprovalUnapprovable:
		return nodeFailed(job, "%s", a.Reason)
	}
	log.Error("Anorak approval %d has the unknown status %q", a.ID, a.Status)
	return nodeFailed(job, "this approval ended in an unknown state")
}

func commentSuffix(comment string) string {
	if comment == "" {
		return ""
	}
	return ": " + comment
}

// Resumes reports whether the Actions task has an approval to wait on again.
func (approvalExecutor) Resumes(ctx context.Context, task *actions_model.ActionTask) (bool, error) {
	a, err := anorak_model.GetNodeApproval(ctx, task.ID)
	return a != nil, err
}

// Sweep ends the approvals still waiting whose Actions task ended while no one waited on them, as when a cleaner ended
// it while Anorak was down, so they leave the run page and Home.
func (approvalExecutor) Sweep(ctx context.Context, owned func(actionsTaskID int64) bool) {
	waiting, err := anorak_model.WaitingNodeApprovals(ctx)
	if err != nil {
		log.Error("Anorak approval nodes: sweep: %v", err)
		return
	}
	for _, a := range waiting {
		if owned(a.ActionsTaskID) {
			continue
		}
		task, err := actions_model.GetTaskByID(ctx, a.ActionsTaskID)
		if err != nil && !errors.Is(err, util.ErrNotExist) {
			log.Error("Anorak approval nodes: read Actions task %d: %v", a.ActionsTaskID, err)
			continue
		}
		if err == nil && !task.Status.IsDone() {
			continue // the reconcile resumes it
		}
		if _, err := anorak_model.CancelNodeApproval(ctx, a.ID); err != nil {
			log.Error("Anorak approval nodes: close approval %d: %v", a.ID, err)
		}
	}
}
