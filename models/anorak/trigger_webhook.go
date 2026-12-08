// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// TriggerWebhook is the secret of a trigger's webhook URL, kept only as a hash: a random 160-bit token needs no salt.
type TriggerWebhook struct {
	ID            int64              `xorm:"pk autoincr"`
	RepoID        int64              `xorm:"INDEX NOT NULL"`
	TriggerID     int64              `xorm:"UNIQUE NOT NULL"`
	TokenHash     string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	TokenLastFour string             `xorm:"VARCHAR(4) NOT NULL DEFAULT ''"`
	CreatedBy     int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
}

func (*TriggerWebhook) TableName() string { return "anorak_trigger_webhook" }

func init() {
	db.RegisterModel(new(TriggerWebhook))
}

// HashWebhookToken is what a webhook token is stored and looked up as.
func HashWebhookToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewTriggerWebhook gives a trigger a new webhook token, replacing its old one, and returns the token, which is stored
// only as its hash.
func NewTriggerWebhook(ctx context.Context, repoID, triggerID, doerID int64) (string, error) {
	token := hex.EncodeToString(util.CryptoRandomBytes(20))
	return token, db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Delete(new(TriggerWebhook)); err != nil {
			return err
		}
		return db.Insert(ctx, &TriggerWebhook{
			RepoID: repoID, TriggerID: triggerID, TokenHash: HashWebhookToken(token), TokenLastFour: token[len(token)-4:], CreatedBy: doerID,
		})
	})
}

// GetTriggerWebhook is a trigger's webhook secret, util.ErrNotExist for none.
func GetTriggerWebhook(ctx context.Context, repoID, triggerID int64) (*TriggerWebhook, error) {
	w := &TriggerWebhook{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND trigger_id = ?", repoID, triggerID).Get(w)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return w, nil
}

// GetTriggerWebhookByToken finds the secret a webhook URL's token belongs to, util.ErrNotExist for none.
func GetTriggerWebhookByToken(ctx context.Context, token string) (*TriggerWebhook, error) {
	w := &TriggerWebhook{}
	has, err := db.GetEngine(ctx).Where("token_hash = ?", HashWebhookToken(token)).Get(w)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return w, nil
}

// DeleteTriggerWebhook removes a trigger's webhook secret, so its URL stops working.
func DeleteTriggerWebhook(ctx context.Context, triggerID int64) error {
	_, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Delete(new(TriggerWebhook))
	return err
}
