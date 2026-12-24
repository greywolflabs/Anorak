// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

// approvalDecisionPath is the API route that decides an approval node.
const approvalDecisionPath = "/repos/{o}/{r}/actions/runs/{run}/jobs/{job}/approval"

var errOwnApproval = agentErr(http.StatusForbidden, "refused", "agents never decide an approval their own task's run waits on: your driver decides it")

// maxRerunChain bounds the re-runs followed back to the run an agent task started.
const maxRerunChain = 20

// agentApprovalRefusal refuses deciding an approval node of the task's own run, whatever its groups say
// (docs/anorak/agents.md, "Runner tools"). It sits with the refusals outside the groups, so it answers the direct
// call, ask_permission's check and the approved call alike. A path that names nothing is left to the handler.
func agentApprovalRefusal(ctx context.Context, task *anorak_model.AgentTask, method string, segs []string) error {
	if !strings.EqualFold(method, http.MethodPost) || !routePathMatches(approvalDecisionPath, segs, "") {
		return nil
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, segs[1], segs[2])
	if repo_model.IsErrRepoNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	runID, err := strconv.ParseInt(segs[5], 10, 64)
	if err != nil {
		return nil
	}
	run, err := actions_model.GetRunByRepoAndID(ctx, repo.ID, runID)
	if errors.Is(err, util.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	own, err := taskOwnsActionRun(ctx, task, run)
	if err != nil {
		return err
	} else if own {
		return errOwnApproval
	}
	return nil
}

// CheckAgentApprovalDecision is agentApprovalRefusal for the API's handler, which checks again before it decides: nil
// for a request without an agent's token.
func CheckAgentApprovalDecision(ctx context.Context, attemptID string, run *actions_model.ActionRun) error {
	if attemptID == "" {
		return nil
	}
	attempt, has, err := anorak_model.GetAgentAttempt(ctx, attemptID)
	if err != nil || !has {
		return cmp.Or[error](err, errPushRefused)
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, attempt.TaskID)
	if err != nil || !has {
		return cmp.Or[error](err, errPushRefused)
	}
	own, err := taskOwnsActionRun(ctx, task, run)
	if err != nil {
		return err
	} else if own {
		return errOwnApproval
	}
	return nil
}

// taskOwnsActionRun reports whether an Actions run is the agent task's own: on its branch or pull request in its repo,
// on one of its branches in a linked CI repo, or of a trigger run it started by hand, or a re-run of one.
func taskOwnsActionRun(ctx context.Context, task *anorak_model.AgentTask, run *actions_model.ActionRun) (bool, error) {
	main := ""
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			return false, err
		}
		main = repo.DefaultBranch
		if run.RepoID == task.RepoID && run.CommitSHA != "" { // a run of one of its saves, also after the main branch was renamed
			if saved, err := anorak_model.IsTaskSave(ctx, task.ID, run.Ref, run.CommitSHA); err != nil || saved {
				return saved, err
			}
		}
	}
	if run.RepoID == task.RepoID && taskRef(task, main, run.Ref) {
		return true, nil
	}
	branches, err := anorak_model.ListAgentCIBranches(ctx, task.ID)
	if err != nil {
		return false, err
	}
	for _, b := range branches {
		if b.CIRepoID == run.RepoID && run.Ref == git.RefNameFromBranch(b.Branch).String() {
			return true, nil
		}
	}
	r, ok, err := RunOfActionRun(ctx, run)
	if err != nil || !ok {
		return false, err
	}
	for range maxRerunChain {
		if r.RepoID == task.RepoID {
			if taskRef(task, main, r.Ref) {
				return true, nil
			}
			started, err := anorak_model.RunAgentTasks(ctx, r.RepoID, r.TriggerID, []int64{r.ID})
			if err != nil {
				return false, err
			} else if started[r.ID] == task.Index {
				return true, nil
			}
		}
		if r.RerunOfID == 0 {
			return false, nil
		}
		if r, err = anorak_model.GetRunByRepo(ctx, r.RepoID, r.RerunOfID); errors.Is(err, util.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
	}
	return false, nil
}

// taskRef reports whether ref is the task's branch or its pull request's, or for a same-files chat, whose saves land
// there, the project's main branch.
func taskRef(task *anorak_model.AgentTask, main, ref string) bool {
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		return ref == git.RefNameFromBranch(main).String()
	}
	return task.Branch != "" && ref == git.RefNameFromBranch(task.Branch).String() ||
		task.PRIndex != 0 && ref == git.RefNameFromPullIndex(task.PRIndex).String()
}

// approvalCardState is what an approval decision's card shows and pins: the job's current approval, which must still
// wait, so a re-run job's new approval or one decided since is never the one decided.
func approvalCardState(ctx context.Context, repoID int64, runID, jobID string) (*anorak_model.NodeApproval, []string, error) {
	notWaiting := agentErr(http.StatusConflict, "conflict", "this job has no approval waiting for a decision")
	rid, err1 := strconv.ParseInt(runID, 10, 64)
	jid, err2 := strconv.ParseInt(jobID, 10, 64)
	if err1 != nil || err2 != nil {
		return nil, nil, errAskNotFound("the job")
	}
	run, err := actions_model.GetRunByRepoAndID(ctx, repoID, rid)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil, errAskNotFound("the Actions run")
	} else if err != nil {
		return nil, nil, err
	}
	job, err := actions_model.GetRunJobByRunAndID(ctx, run.ID, jid)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil, errAskNotFound("the job")
	} else if err != nil {
		return nil, nil, err
	}
	a, err := ApprovalOfJob(ctx, job)
	if err != nil {
		return nil, nil, err
	} else if a == nil || a.RunID != run.ID || a.JobID != job.ID || a.RepoID != repoID || a.Status != anorak_model.ApprovalWaiting {
		return nil, nil, notWaiting
	}
	starter := "someone"
	if _, u, err := user_model.GetPossibleUserByID(ctx, run.TriggerUserID); err == nil && u != nil {
		starter = u.Name
	}
	ref := git.RefName(run.Ref).ShortName()
	touches := []string{
		fmt.Sprintf("Node %s of Actions run #%d %q on %s, started by %s", job.JobID, run.Index, cutWords(run.Title, 80), ref, starter),
	}
	if a.Message != "" {
		touches = append(touches, "Asks: "+strconv.Quote(cutWords(a.Message, 200)))
	}
	touches = append(touches, "Waits until "+a.DeadlineUnix.AsTime().UTC().Format(time.RFC3339))
	return a, touches, nil
}

// approvalDecisionWords say an approval decision on its card.
func approvalDecisionWords(names map[string]string, body map[string]any) string {
	verb := map[any]string{"approve": "Approve", "reject": "Reject"}[body["decision"]]
	if verb == "" {
		verb = "Decide " + bodyWord(body, "decision") + " on"
	}
	s := fmt.Sprintf("%s the approval node of job %s in Actions run %s of %s", verb, names["job"], names["run"], names["repo"])
	if c, _ := body["comment"].(string); c != "" {
		s += ", saying " + strconv.Quote(cutWords(c, 120))
	}
	return s
}
