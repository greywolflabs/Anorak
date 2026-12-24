// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
)

// The rows of the server's own pushes to a project, Adds and saves (docs/anorak/agents.md, "Same files: what a save may
// do"): the fence the push hooks move them through, and settling the ones a push left behind.

// projectOpWait is how long a row past the fence is waited for before the main branch without its commit drops it.
const projectOpWait = time.Minute

// LandProjectOp is the pre-receive hook's fence for a push that carries a row: the push is exactly the row's, its driver
// may still run the project's agents, and nothing dropped it. The refusal is empty for a push that may go on.
func LandProjectOp(ctx context.Context, pusher *user_model.User, perm access_model.Permission, repo *repo_model.Repository, opID string, refs []git.RefName, oldIDs, newIDs []string) (refusal string, err error) {
	op, err := anorak_model.GetProjectOp(ctx, opID)
	if err != nil {
		return "", err
	}
	if op != nil && op.Kind == anorak_model.ProjectOpSave {
		defer func() { // a save's push refused here is fenced, never taken for branch protection
			if refusal != "" && err == nil && op.State == anorak_model.ProjectOpReserved {
				_, err = dropProjectOp(ctx, op, anorak_model.ProjectOpInterrupted, nil, "")
			}
		}()
	}
	if op == nil || op.RepoID != repo.ID || op.DriverID != pusher.ID || len(refs) != 1 || refs[0].String() != op.Ref || oldIDs[0] != op.Parent || newIDs[0] != op.Commit {
		return "this push isn't the one the server prepared", nil
	}
	if op.Ref != git.BranchPrefix+repo.DefaultBranch {
		return "the project's main branch is another one now", nil
	}
	if ok, err := CanRunAgents(ctx, pusher, perm, repo); err != nil {
		return "", err
	} else if !ok {
		return "you can't run agents in this project any more", nil
	}
	if op.Kind == anorak_model.ProjectOpSave {
		return landSave(ctx, op)
	}
	if op.State == anorak_model.ProjectOpReserved {
		if ok, err := op.Move(ctx, anorak_model.ProjectOpLanding, nil); err != nil || ok {
			return "", err
		}
	}
	return "the chat changed while this was added", nil
}

// ProjectOpLanded is the post-receive hook's word that the main branch took a row's commit.
func ProjectOpLanded(ctx context.Context, repo *repo_model.Repository, opID string, newIDs []string) error {
	op, err := anorak_model.GetProjectOp(ctx, opID)
	if err != nil || op == nil || op.RepoID != repo.ID || op.State != anorak_model.ProjectOpLanding || !slices.Equal(newIDs, []string{op.Commit}) {
		return err
	}
	_, err = op.Move(ctx, anorak_model.ProjectOpLanded, nil)
	return err
}

// settleProjectOp settles the task's live row unless own names it, which every durable write for the task does first: a
// push that didn't pass the fence never lands, and one that landed gets its event. It reports whether it wrote that event,
// so the write reads the journal again. The caller holds the repo's agent lock, though nothing here rests on it.
func settleProjectOp(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, own string) (wrote bool, err error) {
	for range maxAppendTries {
		op, err := anorak_model.LiveProjectOp(ctx, task.ID)
		if err != nil || op == nil || op.OpID == own {
			return false, err
		}
		switch op.State {
		case anorak_model.ProjectOpReserved:
			if ok, err := dropProjectOp(ctx, op, anorak_model.ProjectOpInterrupted, nil, ""); err != nil || ok {
				return false, err
			}
		case anorak_model.ProjectOpLanding:
			landed, err := projectHolds(ctx, repo, op)
			if err != nil {
				return false, err
			}
			if landed {
				if _, err := op.Move(ctx, anorak_model.ProjectOpLanded, nil); err != nil {
					return false, err
				}
				continue
			}
			if time.Since(time.UnixMilli(op.UpdatedAt)) < projectOpWait {
				return false, errAgentsBusy
			}
			if ok, err := dropProjectOp(ctx, op, anorak_model.ProjectOpInterrupted, nil, ""); err != nil || ok {
				return false, err
			}
		case anorak_model.ProjectOpLanded:
			if err := writeProjectOp(ctx, repo, task.Index, op); err != nil {
				return false, err
			}
			_, err := op.Move(ctx, anorak_model.ProjectOpDone, nil)
			return true, err
		default:
			return false, fmt.Errorf("project operation %s is live as %q", op.OpID, op.State)
		}
	}
	return false, errAgentsBusy
}

// dropProjectOp ends a row that added nothing, with why, in the one update that drops it.
func dropProjectOp(ctx context.Context, op *anorak_model.ProjectOp, reason string, clash *projectClash, message string) (bool, error) {
	set := map[string]any{"reason": reason, "message": message}
	if clash != nil {
		b, err := json.Marshal(clash.paths)
		if err != nil {
			return false, err
		}
		set["paths"], set["parent"] = string(b), clash.base
	}
	return op.Move(ctx, anorak_model.ProjectOpDropped, set)
}

// projectHolds reports whether the main branch, the row's or the one the project has now, holds the row's commit.
func projectHolds(ctx context.Context, repo *repo_model.Repository, op *anorak_model.ProjectOp) (bool, error) {
	known, err := revParseCommit(ctx, repo, op.Commit)
	if err != nil || known == "" { // a push that died never brought it
		return false, err
	}
	for _, ref := range slices.Compact([]string{op.Ref, git.BranchPrefix + repo.DefaultBranch}) {
		head, err := revParseCommit(ctx, repo, ref)
		if err != nil {
			return false, err
		}
		if head == "" {
			continue
		}
		_, _, err = gitcmd.NewCommand("merge-base", "--is-ancestor").AddDynamicArguments(op.Commit, head).WithRepo(repo).RunStdString(ctx)
		if err == nil {
			return true, nil
		} else if !gitcmd.IsErrorExitCode(err, 1) {
			return false, err // not known isn't no
		}
	}
	return false, nil
}

// writeProjectOp writes a landed row's events, once.
func writeProjectOp(ctx context.Context, repo *repo_model.Repository, index int64, op *anorak_model.ProjectOp) error {
	if op.Kind == anorak_model.ProjectOpSave {
		return writeProjectSaved(ctx, repo, index, op)
	}
	return writeProjectAdded(ctx, repo, index, op)
}

// writeProjectAdded writes a landed row's x.project.added, once.
func writeProjectAdded(ctx context.Context, repo *repo_model.Repository, index int64, op *anorak_model.ProjectOp) error {
	_, err := appendAgentTaskAs(ctx, repo, index, op.OpID, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		id := derivedEventID(fmt.Appendf(nil, "x.project.added\x00%d\x00%d\x00%s", op.RepoID, op.TaskIndex, op.Commit))
		if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: []agent.Envelope{{
			ID: id, Kind: agent.KindProjectAdded, Actor: agent.Actor{Type: agent.ActorUser, UserID: op.DriverID}, Data: json.Value(op.Data),
		}}}, nil
	})
	return err
}

// settleStaleProjectOps settles the rows no write came for, for reconciliation.
func settleStaleProjectOps(ctx context.Context) error {
	ops, err := anorak_model.StaleProjectOps(ctx, time.Now().Add(-projectOpWait))
	if err != nil {
		return err
	}
	for _, op := range ops {
		repo, err := repo_model.GetRepositoryByID(ctx, op.RepoID)
		if err != nil {
			log.Error("%s project operation %s of repo %d: %v", logPrefix, op.OpID, op.RepoID, err)
			continue
		}
		logAgentError("settle project operation", repo, op.TaskIndex, settleTaskProjectOp(ctx, repo, op))
	}
	return nil
}

func settleTaskProjectOp(ctx context.Context, repo *repo_model.Repository, op *anorak_model.ProjectOp) error {
	return globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		if _, err := settleOnly(ctx, repo, op.TaskIndex); !errors.Is(err, errAgentsDamaged) {
			return err
		}
		// a damaged task takes no event: the project holds what landed, and the chat can't say so
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, op.TaskID)
		if err != nil || !has {
			return err
		}
		live, err := anorak_model.LiveProjectOp(ctx, task.ID)
		if err != nil || live == nil {
			return err
		}
		landed := live.State == anorak_model.ProjectOpLanded
		if live.State == anorak_model.ProjectOpLanding {
			if landed, err = projectHolds(ctx, repo, live); err != nil {
				return err
			}
			if !landed && time.Since(time.UnixMilli(live.UpdatedAt)) < projectOpWait {
				return nil // it passed the fence since the list was read
			}
		}
		if !landed {
			_, err = dropProjectOp(ctx, live, anorak_model.ProjectOpInterrupted, nil, "")
			return err
		}
		log.Error("%s commit %s was added to repo %d from damaged task %d, whose journal can't say so", logPrefix, live.Commit, repo.ID, task.Index)
		_, err = live.Move(ctx, anorak_model.ProjectOpDone, nil)
		return err
	})
}

// settleOnly is a write that writes nothing of its own, for a caller that holds the repo's agent lock.
func settleOnly(ctx context.Context, repo *repo_model.Repository, index int64) (*anorak_model.AgentTask, error) {
	written, err := appendAgentTaskLocked(ctx, repo, index, func(*anorak_model.AgentTask) (*writePlan, error) {
		return &writePlan{done: true}, nil
	})
	if err != nil {
		return nil, err
	}
	return written.task, nil
}
