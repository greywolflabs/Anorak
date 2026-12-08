// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Fleet is an owner's runner fleet, owner 0 being the instance's: the CI repo whose runners/ folder holds its runner
// templates.
type Fleet struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"UNIQUE NOT NULL DEFAULT 0"`
	RepoID      int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 for none
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*Fleet) TableName() string { return "anorak_fleet" }

// FleetLabel is a runner label an applied fleet's template owns, which no other runner may take. Only Apply writes it.
type FleetLabel struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"UNIQUE(owner_label) NOT NULL DEFAULT 0"`
	Label       string             `xorm:"UNIQUE(owner_label) VARCHAR(31) NOT NULL"` // lowercase
	Template    string             `xorm:"VARCHAR(31) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*FleetLabel) TableName() string { return "anorak_fleet_label" }

func init() {
	db.RegisterModel(new(Fleet))
	db.RegisterModel(new(FleetLabel))
}

var ErrNotCIRepo = util.NewInvalidArgumentErrorf("pick a pipeline repository")

func GetFleetRepoID(ctx context.Context, ownerID int64) (int64, error) {
	row := &Fleet{}
	has, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Get(row)
	if err != nil || !has {
		return 0, err
	}
	return row.RepoID, nil
}

// SetFleetRepoID saves the fleet's CI repo, 0 for none. The CI repo's row is locked until the save commits, so an
// unmark or delete of the repo, which clears the setting, can't commit in between; ErrNotCIRepo when it isn't one.
func SetFleetRepoID(ctx context.Context, ownerID, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if repoID != 0 {
			sess := db.GetEngine(ctx).Where("repo_id = ?", repoID)
			if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
				sess = sess.ForUpdate()
			}
			if has, err := sess.Get(new(PipelineRepo)); err != nil {
				return err
			} else if !has {
				return ErrNotCIRepo
			}
		}
		has, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Exist(new(Fleet))
		if err != nil {
			return err
		}
		if !has {
			return db.Insert(ctx, &Fleet{OwnerID: ownerID, RepoID: repoID})
		}
		_, err = db.GetEngine(ctx).Where("owner_id = ?", ownerID).Cols("repo_id").Update(&Fleet{RepoID: repoID})
		return err
	})
}

func clearFleetRepo(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Table(new(Fleet)).Where("repo_id = ?", repoID).Update(map[string]any{"repo_id": 0})
	return err
}

// FleetLabelsLockKey is the lock Apply holds around its conflict check and its writes of the labels, and that a runner
// registering, declaring or being added holds from its label check until its row is written.
const FleetLabelsLockKey = "anorak_fleet_labels"

// ErrFleetLabel is a runner label the instance's fleet owns. It names the template, so only site admins see it.
type ErrFleetLabel struct{ Label, Template string }

func (e ErrFleetLabel) Error() string {
	return fmt.Sprintf("the %q runner label belongs to the fleet's %s runner template", e.Label, e.Template)
}

func (e ErrFleetLabel) Unwrap() error { return util.ErrInvalidArgument }

// CheckFleetLabels refuses labels, `name` or `name:image` in any case, that the instance's fleet owns. Callers hold
// WithFleetLabels from the check until their runner row is written.
func CheckFleetLabels(ctx context.Context, labels []string) error {
	names := make(map[string]string, len(labels))
	for _, l := range labels {
		name, _, _ := strings.Cut(l, ":")
		name = strings.TrimSpace(name)
		names[strings.ToLower(name)] = name
	}
	if len(names) == 0 {
		return nil
	}
	var owned []*FleetLabel
	if err := db.GetEngine(ctx).Where("owner_id = 0").In("label", util.KeysOfMap(names)).OrderBy("label").Find(&owned); err != nil {
		return err
	}
	if len(owned) > 0 {
		return ErrFleetLabel{Label: names[owned[0].Label], Template: owned[0].Template}
	}
	return nil
}

// WithFleetLabels runs f under FleetLabelsLockKey. Lock order: the runner containers' lock first, then this one.
func WithFleetLabels(ctx context.Context, f func(context.Context) error) error {
	return globallock.LockAndDo(ctx, FleetLabelsLockKey, f)
}
