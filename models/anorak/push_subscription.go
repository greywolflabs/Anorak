// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// MaxPushDevices is how many devices one person can turn push notifications on for.
const MaxPushDevices = 10

var ErrTooManyPushDevices = errors.New("too many push devices")

// PushSubscription is one browser or phone a person turned push notifications on for. A device belongs to one person
// at a time: subscribing it again as someone else moves it.
type PushSubscription struct {
	ID           int64              `xorm:"pk autoincr"`
	UserID       int64              `xorm:"INDEX NOT NULL"`
	Endpoint     string             `xorm:"TEXT NOT NULL"`
	EndpointHash string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	P256dh       string             `xorm:"TEXT NOT NULL"` // encrypted with the instance's secret key, as Auth
	Auth         string             `xorm:"TEXT NOT NULL"`
	Label        string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // what the browser said it is, for the device list
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
	LastUsedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*PushSubscription) TableName() string { return "anorak_push_subscription" }

func init() {
	db.RegisterModel(new(PushSubscription))
}

// PushEndpointHash is the key a device is found by, since endpoints are too long to index.
func PushEndpointHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

// SavePushSubscription stores sub for its person, moving the device from whoever had it, or ErrTooManyPushDevices
// when the person has MaxPushDevices others already; the device leaves its previous person either way.
func SavePushSubscription(ctx context.Context, sub *PushSubscription) error {
	sub.EndpointHash = PushEndpointHash(sub.Endpoint)
	release, err := globallock.Lock(ctx, "anorak_push_devices_"+strconv.FormatInt(sub.UserID, 10)) // the count holds against concurrent saves
	if err != nil {
		return err
	}
	defer release()
	releaseDevice, err := globallock.Lock(ctx, "anorak_push_device_"+sub.EndpointHash) // always after the person's, never before
	if err != nil {
		return err
	}
	defer releaseDevice()
	tooMany := false
	err = db.WithTx(ctx, func(ctx context.Context) error {
		existing := &PushSubscription{}
		has, err := db.GetEngine(ctx).Where("endpoint_hash = ?", sub.EndpointHash).Get(existing)
		if err != nil {
			return err
		}
		if !has || existing.UserID != sub.UserID {
			n, err := db.GetEngine(ctx).Where("user_id = ?", sub.UserID).Count(new(PushSubscription))
			if err != nil {
				return err
			}
			if n >= MaxPushDevices {
				tooMany = true
				if has { // someone else signed in on it, so it stops being the previous person's
					_, err = db.GetEngine(ctx).ID(existing.ID).Delete(new(PushSubscription))
				}
				return err
			}
		}
		if !has {
			return db.Insert(ctx, sub)
		}
		sub.ID = existing.ID
		existing.UserID, existing.Endpoint, existing.P256dh, existing.Auth, existing.Label =
			sub.UserID, sub.Endpoint, sub.P256dh, sub.Auth, sub.Label
		_, err = db.GetEngine(ctx).ID(existing.ID).Cols("user_id", "endpoint", "p256dh", "auth", "label").Update(existing)
		return err
	})
	if err == nil && tooMany {
		return ErrTooManyPushDevices
	}
	return err
}

// ListPushSubscriptions lists a person's devices, oldest first.
func ListPushSubscriptions(ctx context.Context, userID int64) ([]*PushSubscription, error) {
	subs := make([]*PushSubscription, 0, MaxPushDevices)
	return subs, db.GetEngine(ctx).Where("user_id = ?", userID).OrderBy("id").Find(&subs)
}

// HasPushSubscription reports whether the person has any device with push on.
func HasPushSubscription(ctx context.Context, userID int64) (bool, error) {
	return db.Exist[PushSubscription](ctx, builder.Eq{"user_id": userID})
}

// GetPushSubscription gets one of the person's devices; another person's is not found.
func GetPushSubscription(ctx context.Context, userID, id int64) (*PushSubscription, bool, error) {
	return db.Get[PushSubscription](ctx, builder.Eq{"id": id, "user_id": userID})
}

// DeletePushSubscription removes one of the person's devices, reporting whether there was one.
func DeletePushSubscription(ctx context.Context, userID, id int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND user_id = ?", id, userID).Delete(new(PushSubscription))
	return n > 0, err
}

// DeletePushSubscriptionByEndpoint removes the person's device with that endpoint, if it is theirs.
func DeletePushSubscriptionByEndpoint(ctx context.Context, userID int64, endpoint string) error {
	_, err := db.GetEngine(ctx).Where("endpoint_hash = ? AND user_id = ?", PushEndpointHash(endpoint), userID).Delete(new(PushSubscription))
	return err
}

// ForgetPushSubscription removes a device its push service no longer knows, unless it subscribed anew meanwhile.
func ForgetPushSubscription(ctx context.Context, sub *PushSubscription) error {
	_, err := db.GetEngine(ctx).Where("id = ? AND endpoint_hash = ?", sub.ID, sub.EndpointHash).Delete(new(PushSubscription))
	return err
}

// TouchPushSubscription records that a push reached the device's service.
func TouchPushSubscription(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("last_used_unix").NoAutoTime().Update(&PushSubscription{LastUsedUnix: timeutil.TimeStampNow()})
	return err
}
