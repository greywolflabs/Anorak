// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// Node test kinds: the whole node, or its job up to one step.
const (
	NodeTestNode = "node"
	NodeTestUpTo = "upto"
)

// NodeTestNeed is one need of a tested node as the source run gave it.
type NodeTestNeed struct {
	Result  actions_model.Status `json:"result"`
	Outputs map[string]string    `json:"outputs"`
}

// NodeTest is a one-off Actions run of one node of a pipeline file, with the needs and inputs the node had in a
// trigger run pinned. It has no Run, so it posts no status and isn't a run of the file.
type NodeTest struct {
	ID          int64  `xorm:"pk autoincr"`
	RepoID      int64  `xorm:"INDEX NOT NULL"` // the code repo the test's Actions run is in
	CIRepoID    int64  `xorm:"INDEX(ci_node) NOT NULL"`
	File        string `xorm:"INDEX(ci_node) NOT NULL"`
	NodeID      string `xorm:"INDEX(ci_node) NOT NULL"`
	Kind        string `xorm:"VARCHAR(8) NOT NULL"`
	Step        int    `xorm:"NOT NULL DEFAULT 0"` // the last step an upto test runs, 0-based
	SourceRunID int64  `xorm:"NOT NULL"`
	TriggerID   int64  `xorm:"NOT NULL"` // the source run's, whose debug runs the tester must be allowed to start
	// SourceActionRunID is the workflow run a test of a workflow file's job is pinned from; SourceRunID and TriggerID are 0 then
	SourceActionRunID int64                    `xorm:"NOT NULL DEFAULT 0"`
	ActionRunID       int64                    `xorm:"INDEX NOT NULL"` // 0 while its Actions run is being inserted
	DoerID            int64                    `xorm:"INDEX NOT NULL"`
	CICommitSHA       string                   `xorm:"VARCHAR(64) NOT NULL"`
	Drafted           bool                     `xorm:"NOT NULL DEFAULT false"` // unsaved changes were in what ran
	Called            bool                     `xorm:"NOT NULL DEFAULT false"` // the node ran as a called file's job in the source run
	Pinned            map[string]*NodeTestNeed `xorm:"JSON TEXT"`
	Inputs            map[string]any           `xorm:"JSON TEXT"`
	NodeFiles         map[string]string        `xorm:"JSON LONGTEXT"` // the node files the job uses, as they were read when it started
	CreatedUnix       timeutil.TimeStamp       `xorm:"created"`
}

func (*NodeTest) TableName() string {
	return "anorak_node_test"
}

func init() {
	db.RegisterModel(new(NodeTest))
}

func InsertNodeTest(ctx context.Context, t *NodeTest) error {
	return db.Insert(ctx, t)
}

// SetNodeTestActionRun links a test saved before its Actions run to that run.
func SetNodeTestActionRun(ctx context.Context, id, actionRunID int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("action_run_id").Update(&NodeTest{ActionRunID: actionRunID})
	return err
}

// DeleteNodeTest removes a test whose Actions run couldn't be inserted.
func DeleteNodeTest(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(&NodeTest{})
	return err
}

// HasPendingNodeTest reports whether doer is starting a test of the file whose Actions run isn't linked yet.
func HasPendingNodeTest(ctx context.Context, repoID, ciRepoID, doerID int64, file string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{
		"repo_id": repoID, "ci_repo_id": ciRepoID, "doer_id": doerID, "file": file, "action_run_id": 0,
	}).Exist(&NodeTest{})
}

// GetNodeTest returns util.ErrNotExist when there's no such test.
func GetNodeTest(ctx context.Context, id int64) (*NodeTest, error) {
	t := &NodeTest{}
	has, err := db.GetEngine(ctx).ID(id).Get(t)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.NewNotExistErrorf("node test %d not found", id)
	}
	return t, nil
}

// GetNodeTestByActionRun returns the test the Actions run runs, nil for any other run.
func GetNodeTestByActionRun(ctx context.Context, actionRunID int64) (*NodeTest, error) {
	t := &NodeTest{}
	has, err := db.GetEngine(ctx).Where("action_run_id = ? AND action_run_id <> 0", actionRunID).Get(t)
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

// ListRunningNodeTests lists a person's tests of one node whose Actions runs haven't ended, oldest first.
func ListRunningNodeTests(ctx context.Context, doerID, ciRepoID int64, file, nodeID string) ([]*NodeTest, error) {
	tests := make([]*NodeTest, 0, 2)
	return tests, db.GetEngine(ctx).
		Join("INNER", "action_run", "action_run.id = anorak_node_test.action_run_id").
		Where(builder.Eq{
			"anorak_node_test.doer_id": doerID, "anorak_node_test.ci_repo_id": ciRepoID,
			"anorak_node_test.file": file, "anorak_node_test.node_id": nodeID,
		}).
		And(builder.NotIn("action_run.status", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped, actions_model.StatusCancelling)).
		Asc("anorak_node_test.id").
		Find(&tests)
}

// DeleteNodeTestsByRepo removes the tests run in a code repo or of a CI repo's files.
func DeleteNodeTestsByRepo(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Or(builder.Eq{"repo_id": repoID}, builder.Eq{"ci_repo_id": repoID})).Delete(new(NodeTest))
	return err
}
