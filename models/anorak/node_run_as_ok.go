// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Run as OK ref types: an OK is for the branch or the tags it was given on.
const (
	RunAsOnBranch = "branch"
	RunAsOnTag    = "tag"
)

// NodeRunAsOK is a person's OK for a pipeline node to run as them when no person starts its run, for one version of
// the node: Hash is its definition's, as pipeline.ResolveNodeDefinition reads it. It's for one branch, or for the
// repo's tags, where RefType and Ref say it was given: only pushes there move or clear it. A person's tag OKs of a node
// are one row.
type NodeRunAsOK struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	CIRepoID    int64              `xorm:"UNIQUE(node_ref_user) NOT NULL"`
	File        string             `xorm:"UNIQUE(node_ref_user) NOT NULL"`
	Node        string             `xorm:"UNIQUE(node_ref_user) NOT NULL"`
	UserID      int64              `xorm:"UNIQUE(node_ref_user) INDEX NOT NULL"`
	RefType     string             `xorm:"UNIQUE(node_ref_user) VARCHAR(8) NOT NULL DEFAULT ''"`
	Ref         string             `xorm:"UNIQUE(node_ref_user) NOT NULL DEFAULT ''"` // the branch or tag name
	Hash        string             `xorm:"VARCHAR(64) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*NodeRunAsOK) TableName() string {
	return "anorak_node_run_as_ok"
}

func init() {
	db.RegisterModel(new(NodeRunAsOK))
}

// NodeRunAsLockKey is the lock giving an OK, a push's reconcile, and deleting or renaming a ref of the CI repo hold.
func NodeRunAsLockKey(ciRepoID int64) string {
	return fmt.Sprintf("anorak-node-run-as:%d", ciRepoID)
}

// runAsSlot is the rows of one branch, or of the tags.
func runAsSlot(refType, ref string) builder.Cond {
	if refType == RunAsOnTag {
		return builder.Eq{"ref_type": RunAsOnTag}
	}
	return builder.Eq{"ref_type": RunAsOnBranch, "ref": ref}
}

// GetNodeRunAsOK returns the person's OK for the node on the branch, or on the tags, nil without one.
func GetNodeRunAsOK(ctx context.Context, ciRepoID int64, refType, ref, file, node string, userID int64) (*NodeRunAsOK, error) {
	ok := &NodeRunAsOK{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": ciRepoID, "file": file, "node": node, "user_id": userID}.And(runAsSlot(refType, ref))).Get(ok)
	if err != nil || !has {
		return nil, err
	}
	return ok, nil
}

// ListNodeRunAsOKs lists the OKs on the branch, or on the tags, of one node, or of every node of the CI repo when file
// is empty, oldest first.
func ListNodeRunAsOKs(ctx context.Context, ciRepoID int64, refType, ref, file, node string) ([]*NodeRunAsOK, error) {
	cond := builder.Eq{"ci_repo_id": ciRepoID}
	if file != "" {
		cond["file"], cond["node"] = file, node
	}
	oks := make([]*NodeRunAsOK, 0, 2)
	return oks, db.GetEngine(ctx).Where(cond.And(runAsSlot(refType, ref))).Asc("id").Find(&oks)
}

// ListNodeRunAsOKsOf lists the person's OKs for the node, on every branch and the tags.
func ListNodeRunAsOKsOf(ctx context.Context, ciRepoID int64, file, node string, userID int64) ([]*NodeRunAsOK, error) {
	oks := make([]*NodeRunAsOK, 0, 1)
	return oks, db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": ciRepoID, "file": file, "node": node, "user_id": userID}).Asc("id").Find(&oks)
}

// SaveNodeRunAsOK records the person's OK for the node at hash on its branch or tag, replacing the one they gave
// there before; on a tag, also the one they gave on another tag.
func SaveNodeRunAsOK(ctx context.Context, ok *NodeRunAsOK) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		old, err := GetNodeRunAsOK(ctx, ok.CIRepoID, ok.RefType, ok.Ref, ok.File, ok.Node, ok.UserID)
		if err != nil {
			return err
		}
		if old == nil {
			return db.Insert(ctx, ok)
		}
		ok.ID = old.ID
		_, err = db.GetEngine(ctx).ID(old.ID).Cols("ref", "hash").Update(ok)
		return err
	})
}

// MoveNodeRunAsOK moves an OK to another version of its node, given on ref, unless it changed or went meanwhile.
func MoveNodeRunAsOK(ctx context.Context, id int64, from, to, ref string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "hash": from}).Cols("hash", "ref").Update(&NodeRunAsOK{Hash: to, Ref: ref})
	return err
}

func DeleteNodeRunAsOK(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(NodeRunAsOK))
	return err
}

// DeleteNodeRunAsOKsOnRef deletes the OKs given on a branch or tag, which is gone.
func DeleteNodeRunAsOKsOnRef(ctx context.Context, ciRepoID int64, refType, ref string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": ciRepoID, "ref_type": refType, "ref": ref}).Delete(new(NodeRunAsOK))
	return err
}

// RenameNodeRunAsOKBranch keeps a renamed branch's OKs. Any left on the new name are a deleted branch's whose
// deletion wasn't seen, so they go.
func RenameNodeRunAsOKBranch(ctx context.Context, ciRepoID int64, from, to string) error {
	if err := DeleteNodeRunAsOKsOnRef(ctx, ciRepoID, RunAsOnBranch, to); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": ciRepoID, "ref_type": RunAsOnBranch, "ref": from}).Cols("ref").Update(&NodeRunAsOK{Ref: to})
	return err
}

// BackfillNodeRunAsOKRefs gives the OKs saved before they had a branch their CI repo's default branch, the only one
// that ran then; the run's version check covers any it's wrong for. A gone repo's go.
func BackfillNodeRunAsOKRefs(ctx context.Context) error {
	for {
		var oks []*NodeRunAsOK
		if err := db.GetEngine(ctx).Where(builder.Eq{"ref_type": ""}).OrderBy("id").Limit(500).Find(&oks); err != nil || len(oks) == 0 {
			return err
		}
		for _, ok := range oks {
			repo, err := repo_model.GetRepositoryByID(ctx, ok.CIRepoID)
			if repo_model.IsErrRepoNotExist(err) {
				err = DeleteNodeRunAsOK(ctx, ok.ID)
			} else if err == nil {
				_, err = db.GetEngine(ctx).ID(ok.ID).Cols("ref_type", "ref").Update(&NodeRunAsOK{RefType: RunAsOnBranch, Ref: repo.DefaultBranch})
			}
			if err != nil {
				return err
			}
		}
	}
}

// IterateNodeRunAsOKs calls f with every OK of every CI repo.
func IterateNodeRunAsOKs(ctx context.Context, f func(context.Context, *NodeRunAsOK) error) error {
	return db.Iterate(ctx, nil, f)
}
