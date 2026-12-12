// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// Fleet is an owner's runner fleet, owner 0 being the instance's: the repo whose runners/ folder holds its runner
// templates. The instance's is a hidden repo Anorak makes
// itself; the other columns follow its making and the move
// of an older fleet repo into it.
type Fleet struct {
	ID            int64              `xorm:"pk autoincr"`
	OwnerID       int64              `xorm:"UNIQUE NOT NULL DEFAULT 0"`
	RepoID        int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 for none
	MakingOwnerID int64              `xorm:"NOT NULL DEFAULT 0"`       // a repo being made: saved before it is created, so a retry adopts it
	MakingName    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	MovingRepoID  int64              `xorm:"NOT NULL DEFAULT 0"`               // the hidden repo an older fleet repo is being copied into
	MoveHead      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`  // the copy's pushed tip
	MoveNext      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`  // the tip being pushed, saved before the push
	MovedHow      string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`   // FleetMoved*
	MovedFrom     string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // the older fleet repo's full name
	MovedSeen     bool               `xorm:"NOT NULL DEFAULT false"`           // its notice was dismissed
	MoveError     string             `xorm:"TEXT"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

// How an older fleet repo moved into the hidden one
const (
	FleetMovedTucking = "tucking" // its pipeline mark is gone, its rename is still to do
	FleetMovedTucked  = "tucked"
	FleetMovedCopied  = "copied"
)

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

func GetFleetRepoID(ctx context.Context, ownerID int64) (int64, error) {
	row, err := GetFleet(ctx, ownerID)
	if err != nil || row == nil {
		return 0, err
	}
	return row.RepoID, nil
}

// GetFleet is the owner's fleet row, nil for none
func GetFleet(ctx context.Context, ownerID int64) (*Fleet, error) {
	row := &Fleet{}
	has, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Get(row)
	if err != nil || !has {
		return nil, err
	}
	return row, nil
}

// UpdateFleet writes the columns of the owner's fleet row, making the row first when there is none
func UpdateFleet(ctx context.Context, ownerID int64, row *Fleet, cols ...string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Exist(new(Fleet))
		if err != nil {
			return err
		}
		row.OwnerID = ownerID
		if !has {
			return db.Insert(ctx, row)
		}
		_, err = db.GetEngine(ctx).Where("owner_id = ?", ownerID).Cols(cols...).Update(row)
		return err
	})
}

// SetFleetRepoID saves the fleet's repo, 0 for none
func SetFleetRepoID(ctx context.Context, ownerID, repoID int64) error {
	return UpdateFleet(ctx, ownerID, &Fleet{RepoID: repoID}, "repo_id")
}

// IsFleetRepo reports whether the repo is the instance fleet's, or the hidden repo an older one is being copied into
func IsFleetRepo(ctx context.Context, repoID int64) (bool, error) {
	if repoID <= 0 {
		return false, nil
	}
	return db.GetEngine(ctx).Where(builder.Eq{"owner_id": 0}.And(builder.Eq{"repo_id": repoID}.Or(builder.Eq{"moving_repo_id": repoID}))).Exist(new(Fleet))
}

// ErrFleetRepoLocked refuses what would take the instance's fleet repo out of its admins' hands
type ErrFleetRepoLocked struct{ What string }

func (e ErrFleetRepoLocked) Error() string {
	return "this is the instance's runner fleet: it can't be " + e.What + " while it is"
}

func (e ErrFleetRepoLocked) Unwrap() error { return util.ErrInvalidArgument }

// CheckFleetRepoChange refuses making the fleet repo public, transferring or archiving it: what is "made public",
// "transferred" or "archived"
func CheckFleetRepoChange(ctx context.Context, repoID int64, what string) error {
	if is, err := IsFleetRepo(ctx, repoID); err != nil {
		return err
	} else if is {
		return ErrFleetRepoLocked{What: what}
	}
	return nil
}

// clearFleetRepo forgets a deleted repo as the fleet's, or as the one being copied into
func clearFleetRepo(ctx context.Context, repoID int64) error {
	if _, err := db.GetEngine(ctx).Table(new(Fleet)).Where("repo_id = ?", repoID).Update(map[string]any{"repo_id": 0}); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Table(new(Fleet)).Where("moving_repo_id = ?", repoID).Update(map[string]any{"moving_repo_id": 0, "move_head": "", "move_next": ""})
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
