// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

const (
	InviteOpen    = "open"
	InviteUsed    = "used"
	InviteExpired = "expired"
	InviteRevoked = "revoked"
)

// Invite lets one person make an account while sign-up stays closed. Only its token's hash is kept: the link is
// shown once, to the admin who made it.
type Invite struct {
	ID          int64              `xorm:"pk autoincr"`
	TokenHash   string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	Email       string             `xorm:"VARCHAR(254) NOT NULL DEFAULT ''"` // the only email it takes, when set
	CreatorID   int64              `xorm:"NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created NOT NULL"`
	ExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL"`
	UsedUnix    timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	UsedByID    int64              `xorm:"NOT NULL DEFAULT 0"`
	RevokedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*Invite) TableName() string { return "anorak_invite" }

func init() {
	db.RegisterModel(new(Invite))
}

func hashInviteToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// State is open, used, expired or revoked.
func (i *Invite) State() string {
	switch {
	case i.UsedUnix != 0:
		return InviteUsed
	case i.RevokedUnix != 0:
		return InviteRevoked
	case i.ExpiresUnix <= timeutil.TimeStampNow():
		return InviteExpired
	}
	return InviteOpen
}

// CreateInvite makes an invite lasting days and returns it with its token, which isn't kept.
func CreateInvite(ctx context.Context, creatorID int64, email string, days int) (*Invite, string, error) {
	token := base64.RawURLEncoding.EncodeToString(util.CryptoRandomBytes(32))
	i := &Invite{
		TokenHash:   hashInviteToken(token),
		Email:       strings.TrimSpace(email),
		CreatorID:   creatorID,
		ExpiresUnix: timeutil.TimeStampNow().Add(int64(days) * timeutil.Day),
	}
	return i, token, db.Insert(ctx, i)
}

// GetInviteByToken finds the invite a link carries.
func GetInviteByToken(ctx context.Context, token string) (*Invite, error) {
	i, has, err := db.Get[Invite](ctx, builder.Eq{"token_hash": hashInviteToken(token)})
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, util.ErrNotExist
	}
	return i, nil
}

// ListInvites is every invite, newest first.
func ListInvites(ctx context.Context) ([]*Invite, error) {
	invites := make([]*Invite, 0, 10)
	return invites, db.GetEngine(ctx).OrderBy("id DESC").Find(&invites)
}

// RevokeInvite ends an invite nobody has used yet.
func RevokeInvite(ctx context.Context, id int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "used_unix": 0, "revoked_unix": 0}).
		Cols("revoked_unix").Update(&Invite{RevokedUnix: timeutil.TimeStampNow()})
	return n == 1, err
}

// ClaimInvite marks an open invite used. Only one claim wins, so a link makes one account; the account is made after
// it, in the same transaction, and recorded with SetInviteUsedBy.
func ClaimInvite(ctx context.Context, id int64) (bool, error) {
	now := timeutil.TimeStampNow()
	n, err := db.GetEngine(ctx).
		Where(builder.Eq{"id": id, "used_unix": 0, "revoked_unix": 0}.And(builder.Gt{"expires_unix": now})).
		Cols("used_unix").Update(&Invite{UsedUnix: now})
	return n == 1, err
}

// SetInviteUsedBy records the account a claimed invite made.
func SetInviteUsedBy(ctx context.Context, id, userID int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("used_by_id").Update(&Invite{UsedByID: userID})
	return err
}
