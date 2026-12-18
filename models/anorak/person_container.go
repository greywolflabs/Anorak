// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// PersonContainer states
const (
	PersonContainerActive   = "active"   // its container should run
	PersonContainerRemoving = "removing" // a removal under way, which the next ensure, remove or reconcile finishes
	PersonContainerKept     = "kept"     // container and secret gone, the volume kept, so the slot is still held
)

// PersonContainer is a person's agent host container on a multi-user server
//, written before anything is made: it holds the person's uid/gid
// slot until their volume is gone.
type PersonContainer struct {
	ID     int64 `xorm:"pk autoincr"`
	UserID int64 `xorm:"UNIQUE NOT NULL"`
	Slot   int   `xorm:"UNIQUE NOT NULL"`
	HostID int64 `xorm:"NOT NULL DEFAULT 0"`
	// TokenHash is the host's token hash when its secret was last written, so a secret a crash left behind never counts
	TokenHash    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Image        string             `xorm:"VARCHAR(80) NOT NULL DEFAULT ''"`
	State        string             `xorm:"VARCHAR(16) NOT NULL"`
	RemoveVolume bool               `xorm:"NOT NULL DEFAULT false"` // what the removal under way was asked
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated"`
}

func (*PersonContainer) TableName() string { return "anorak_person_container" }

func init() {
	db.RegisterModel(new(PersonContainer))
}

// PersonSlotsLockKey serializes handing out slots, inside the person's own lock.
const PersonSlotsLockKey = "anorak_person_slots"

// GetPersonContainer returns the person's row, nil when there is none.
func GetPersonContainer(ctx context.Context, userID int64) (*PersonContainer, error) {
	row := new(PersonContainer)
	has, err := db.GetEngine(ctx).Where("user_id = ?", userID).Get(row)
	if err != nil || !has {
		return nil, err
	}
	return row, nil
}

// PersonContainers lists every row, by slot.
func PersonContainers(ctx context.Context) ([]*PersonContainer, error) {
	var rows []*PersonContainer
	return rows, db.GetEngine(ctx).OrderBy("slot").Find(&rows)
}
