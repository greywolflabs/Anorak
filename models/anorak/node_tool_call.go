// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// NodeToolCall is a node's write, reserved before the write runs: who it acts as is fixed then, so a retry or a restart
// reads back what an earlier attempt did instead of writing twice. A tool node makes one per Actions task, with no key;
// an agent node one per call its agent makes, by the call's key.
type NodeToolCall struct {
	ID            int64              `xorm:"pk autoincr"`
	ActionsTaskID int64              `xorm:"UNIQUE(call) NOT NULL"`
	CallKey       string             `xorm:"UNIQUE(call) VARCHAR(64) NOT NULL DEFAULT ''"`
	Attempt       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the agent turn's attempt that holds the call
	InputHash     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // of an agent's call's fields, which its key is bound to
	RepoID        int64              `xorm:"INDEX NOT NULL"`                  // the run's code repo
	ActorID       int64              `xorm:"NOT NULL"`
	Tool          string             `xorm:"VARCHAR(64) NOT NULL"`
	WrittenID     int64              `xorm:"NOT NULL DEFAULT 0"`                             // the comment, issue or pull request it made, or the issue it labelled or merged, stored with it
	RunID         int64              `xorm:"NOT NULL DEFAULT 0"`                             // the Anorak run, which the events its write causes are traced to
	Ref           string             `xorm:"INDEX(target) VARCHAR(255) NOT NULL DEFAULT ''"` // the ref a push or merge moves, or a new pull request's head
	OldSHA        string             `xorm:"INDEX(target) VARCHAR(64) NOT NULL DEFAULT ''"`  // the ref's commit before
	SHA           string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`                // its commit after, once known
	Result        string             `xorm:"LONGTEXT"`                                       // the outputs as JSON, once done
	Done          bool               `xorm:"INDEX NOT NULL DEFAULT false"`
	Failed        bool               `xorm:"NOT NULL DEFAULT false"` // done without writing: refused, or ended without a result
	ReservedUnix  timeutil.TimeStamp `xorm:"created"`
}

func (*NodeToolCall) TableName() string {
	return "anorak_node_tool_call"
}

func init() {
	db.RegisterModel(new(NodeToolCall))
}

// GetNodeToolCall returns the tool node's reservation of the Actions task, nil without one.
func GetNodeToolCall(ctx context.Context, actionsTaskID int64) (*NodeToolCall, error) {
	return GetNodeToolCallByKey(ctx, actionsTaskID, "")
}

// GetNodeToolCallByKey returns the Actions task's reservation of the call key, nil without one.
func GetNodeToolCallByKey(ctx context.Context, actionsTaskID int64, key string) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).Where("actions_task_id = ? AND call_key = ?", actionsTaskID, key).Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// ReserveNodeToolCall inserts c, or returns the reservation its Actions task already has for its key.
func ReserveNodeToolCall(ctx context.Context, c *NodeToolCall) (*NodeToolCall, error) {
	if old, err := GetNodeToolCallByKey(ctx, c.ActionsTaskID, c.CallKey); err != nil || old != nil {
		return old, err
	}
	if err := db.Insert(ctx, c); err != nil {
		if old, getErr := GetNodeToolCallByKey(ctx, c.ActionsTaskID, c.CallKey); getErr == nil && old != nil { // another reserved it meanwhile
			return old, nil
		}
		return nil, err
	}
	return c, nil
}

// FindNodeToolCallOfEarlierAttempt returns the newest call of an agent node that another attempt of its turn made with
// the same tool, fields and person, nil without one: the call a restart of its host cut off, which the agent repeats.
func FindNodeToolCallOfEarlierAttempt(ctx context.Context, actionsTaskID, actorID int64, tool, inputHash, attempt string) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"actions_task_id": actionsTaskID, "actor_id": actorID, "tool": tool, "input_hash": inputHash}.
			And(builder.Neq{"call_key": "", "attempt": attempt})).
		Desc("id").Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// AdoptNodeToolCall makes the call c the one of key in attempt, so it's adopted once.
func AdoptNodeToolCall(ctx context.Context, c *NodeToolCall, key, attempt string) error {
	c.CallKey, c.Attempt = key, attempt
	_, err := db.GetEngine(ctx).ID(c.ID).Cols("call_key", "attempt").Update(c)
	return err
}

// SetNodeToolCallWritten stores what the call made, in the transaction that makes it.
func SetNodeToolCallWritten(ctx context.Context, id, writtenID int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("written_id").Update(&NodeToolCall{WrittenID: writtenID})
	return err
}

// SetNodeToolCallTarget stores the ref the call's write moves, before the write.
func SetNodeToolCallTarget(ctx context.Context, id, runID int64, ref, oldSHA, sha string) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("run_id", "ref", "old_sha", "sha").Update(&NodeToolCall{RunID: runID, Ref: ref, OldSHA: oldSHA, SHA: sha})
	return err
}

// SetNodeToolCallSHA stores the commit a merge made, once it's made.
func SetNodeToolCallSHA(ctx context.Context, id int64, sha string) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("sha").Update(&NodeToolCall{SHA: sha})
	return err
}

// FindNodeToolCallCause returns the write that moved ref from oldSHA to sha as the person, nil when no tool node's
// write did: one that wrote or is writing, so never a refused one or one that ended without a result. A row whose
// commit isn't known yet is a merge in flight, which matches any new commit.
func FindNodeToolCallCause(ctx context.Context, repoID, actorID int64, ref, oldSHA, sha string) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"repo_id": repoID, "actor_id": actorID, "ref": ref, "old_sha": oldSHA}.And(builder.Gt{"run_id": 0})).
		And(builder.Eq{"sha": sha}.Or(builder.Eq{"sha": "", "done": false})).
		And(builder.Eq{"failed": false}).
		Desc("id").Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FindDoneNodeToolCall returns the finished write that moved ref from oldSHA to sha as the person, nil when no tool
// node's did: a reservation, a refused write or one still going never counts.
func FindDoneNodeToolCall(ctx context.Context, repoID, actorID int64, ref, oldSHA, sha string) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"repo_id": repoID, "actor_id": actorID, "ref": ref, "old_sha": oldSHA, "sha": sha, "done": true, "failed": false}.And(builder.Gt{"run_id": 0})).
		Desc("id").Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FindNodeToolCallByWritten returns the write that made the pull request issueID, nil when no tool node's did.
func FindNodeToolCallByWritten(ctx context.Context, repoID int64, tool string, writtenID int64) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "tool": tool, "written_id": writtenID}.And(builder.Gt{"run_id": 0})).Desc("id").Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FindRunningNodeToolCall returns actorID's write by tool to writtenID that isn't done yet, nil when there is none.
func FindRunningNodeToolCall(ctx context.Context, repoID, actorID int64, tool string, writtenID int64) (*NodeToolCall, error) {
	c := &NodeToolCall{}
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"repo_id": repoID, "actor_id": actorID, "tool": tool, "written_id": writtenID, "done": false}.And(builder.Gt{"run_id": 0})).
		Desc("id").Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FinishNodeToolCall stores the call's outcome; an empty result is a call that ended without one.
func FinishNodeToolCall(ctx context.Context, id int64, result string, failed bool) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("result", "done", "failed").Update(&NodeToolCall{Result: result, Done: true, Failed: failed || result == ""})
	return err
}

// NodeToolCallsLeftOpen lists the reservations still open although their Actions task ended.
func NodeToolCallsLeftOpen(ctx context.Context) ([]*NodeToolCall, error) {
	ended := builder.Select("id").From("action_task").Where(builder.In("status", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped))
	calls := make([]*NodeToolCall, 0, 4)
	return calls, db.GetEngine(ctx).Where(builder.Eq{"done": false}.And(builder.In("actions_task_id", ended))).Find(&calls)
}
