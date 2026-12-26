// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentPreviewAddress is a Real page's web address under PREVIEW_DOMAIN (docs/anorak/agents.md, "The preview's web
// address"): a row per label, deleted once freed. It names the app run and port it serves and the server process that
// made it, whose claim expires unless renewed.
type AgentPreviewAddress struct {
	ID               int64              `xorm:"pk autoincr"`
	AddrKey          string             `xorm:"VARCHAR(80) UNIQUE NOT NULL"` // "label:<label>"
	Label            string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AppID            string             `xorm:"INDEX(app) VARCHAR(36) NOT NULL DEFAULT ''"`
	AppPort          int                `xorm:"INDEX(app) NOT NULL DEFAULT 0"`
	UserID           int64              `xorm:"NOT NULL DEFAULT 0"`
	ClaimProcess     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ClaimExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*AgentPreviewAddress) TableName() string { return "anorak_agent_preview_address" }

// AgentPreviewPass is a pass to a preview (docs/anorak/agents.md, "Getting in"): made for the driver's session, good
// once within its minute; redeemed, it backs the preview's cookie until its run ends or a check fails. Secrets are kept
// as their SHA-256.
type AgentPreviewPass struct {
	ID           string             `xorm:"pk VARCHAR(32)"`
	SecretHash   string             `xorm:"VARCHAR(64) NOT NULL"`
	CookieHash   string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AppID        string             `xorm:"INDEX VARCHAR(36) NOT NULL"`
	AppPort      int                `xorm:"NOT NULL"`
	UserID       int64              `xorm:"NOT NULL"`
	SessionID    string             `xorm:"VARCHAR(64) NOT NULL"`
	Tab          bool               `xorm:"NOT NULL DEFAULT false"`
	Path         string             `xorm:"TEXT"`
	CreatedUnix  timeutil.TimeStamp `xorm:"NOT NULL"`
	ExpiresUnix  timeutil.TimeStamp `xorm:"INDEX NOT NULL"`
	RedeemedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	// A picture's ticket (PassFor PassForPicture): the picture it opens or comes back to and the panel's view. Once
	// redeemed, ExpiresUnix is its socket's lease, which the socket renews while it is open.
	PassFor string            `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`
	Pic     string            `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	View    agent.PictureView `xorm:"JSON TEXT"`
}

// PassForPicture marks a pass row that is a picture's ticket.
const PassForPicture = "picture"

func (*AgentPreviewPass) TableName() string { return "anorak_agent_preview_pass" }

func init() {
	db.RegisterModel(new(AgentPreviewAddress))
	db.RegisterModel(new(AgentPreviewPass))
}

// PreviewSecretHash is how a pass's secrets are kept.
func PreviewSecretHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// PreviewSecretMatches compares a secret with its kept hash in constant time.
func PreviewSecretMatches(secret, hash string) bool {
	return hash != "" && subtle.ConstantTimeCompare([]byte(PreviewSecretHash(secret)), []byte(hash)) == 1
}

// InsertAgentPreviewPass keeps a new pass, dropping the passes nobody redeemed in time.
func InsertAgentPreviewPass(ctx context.Context, p *AgentPreviewPass, now timeutil.TimeStamp) error {
	if _, err := db.GetEngine(ctx).Where("(redeemed_unix = 0 OR pass_for = ?) AND expires_unix < ?", PassForPicture, now).Delete(new(AgentPreviewPass)); err != nil {
		return err
	}
	return db.Insert(ctx, p)
}

// GetAgentPreviewPass returns a pass, nil when there is none.
func GetAgentPreviewPass(ctx context.Context, id string) (*AgentPreviewPass, error) {
	p, has, err := db.Get[AgentPreviewPass](ctx, builder.Eq{"id": id})
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// RedeemAgentPreviewPass spends a pass once, before it expires, keeping the cookie's secret it now backs: true for the
// one request that won. Older redeemed passes of the same session, run, port and kind go, as their cookie was replaced.
func RedeemAgentPreviewPass(ctx context.Context, p *AgentPreviewPass, cookieHash string, now timeutil.TimeStamp) (bool, error) {
	return db.WithTx2(ctx, func(ctx context.Context) (bool, error) {
		n, err := db.GetEngine(ctx).Where("id = ? AND redeemed_unix = 0 AND expires_unix >= ?", p.ID, now).
			Cols("redeemed_unix", "cookie_hash").Update(&AgentPreviewPass{RedeemedUnix: now, CookieHash: cookieHash})
		if err != nil || n != 1 {
			return false, err
		}
		_, err = db.GetEngine(ctx).Where(builder.Eq{"session_id": p.SessionID, "app_id": p.AppID, "app_port": p.AppPort, "tab": p.Tab, "pass_for": ""}.
			And(builder.Neq{"id": p.ID}).And(builder.Gt{"redeemed_unix": 0})).Delete(new(AgentPreviewPass))
		return true, err
	})
}

// RedeemPictureTicket spends a picture's ticket once, before it expires and only for the session that asked for it:
// true for the one request that won, whose socket the row then backs, its lease running until leaseEnd.
func RedeemPictureTicket(ctx context.Context, id, sessionID string, now, leaseEnd timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND pass_for = ? AND session_id = ? AND redeemed_unix = 0 AND expires_unix >= ?", id, PassForPicture, sessionID, now).
		Cols("redeemed_unix", "expires_unix").Update(&AgentPreviewPass{RedeemedUnix: now, ExpiresUnix: leaseEnd})
	return n == 1, err
}

// RenewPictureTicket keeps a redeemed ticket's lease while its socket is open: false once its row is gone.
func RenewPictureTicket(ctx context.Context, id string, leaseEnd timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND pass_for = ? AND redeemed_unix > 0", id, PassForPicture).
		Cols("expires_unix").Update(&AgentPreviewPass{ExpiresUnix: leaseEnd})
	return n == 1, err
}

// LivePicture is the redeemed ticket backing an open socket of pic, for the session and person, nil when there is
// none.
func LivePicture(ctx context.Context, sessionID string, userID int64, pic string, now timeutil.TimeStamp) (*AgentPreviewPass, error) {
	p := &AgentPreviewPass{}
	has, err := db.GetEngine(ctx).Where("pass_for = ? AND session_id = ? AND user_id = ? AND pic = ? AND redeemed_unix > 0 AND expires_unix >= ?", PassForPicture, sessionID, userID, pic, now).Get(p)
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// OpenPictures are the pictures a person has tickets of, waiting or backing an open socket, but except.
func OpenPictures(ctx context.Context, userID int64, except string, now timeutil.TimeStamp) ([]string, error) {
	var pics []string
	err := db.GetEngine(ctx).Table(new(AgentPreviewPass)).Where("pass_for = ? AND user_id = ? AND pic <> ? AND expires_unix >= ?", PassForPicture, userID, except, now).
		Distinct("pic").Find(&pics)
	return pics, err
}

// DeleteAgentPreviewPass removes a pass, which ends the cookie it backs.
func DeleteAgentPreviewPass(ctx context.Context, id string) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(AgentPreviewPass))
	return err
}

// DeleteAgentAppPreviews drops what an ended run's previews hold: its passes and its addresses.
func DeleteAgentAppPreviews(ctx context.Context, appID string) error {
	if _, err := db.GetEngine(ctx).Where("app_id = ?", appID).Delete(new(AgentPreviewPass)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("app_id = ?", appID).Delete(new(AgentPreviewAddress))
	return err
}

// AgentPreviewAddressOf returns the address serving a run's port under a claim still live, nil when none does.
func AgentPreviewAddressOf(ctx context.Context, appID string, appPort int, now timeutil.TimeStamp) (*AgentPreviewAddress, error) {
	a, has, err := db.Get[AgentPreviewAddress](ctx, builder.Eq{"app_id": appID, "app_port": appPort}.And(builder.Gt{"claim_expires_unix": now}))
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// InsertLabelAddress makes the address for a run's port, claimed by this process.
func InsertLabelAddress(ctx context.Context, label, appID string, appPort int, userID int64, process string, expires timeutil.TimeStamp) (*AgentPreviewAddress, error) {
	a := &AgentPreviewAddress{AddrKey: "label:" + label, Label: label, AppID: appID, AppPort: appPort, UserID: userID, ClaimProcess: process, ClaimExpiresUnix: expires}
	return a, db.Insert(ctx, a)
}

// RenewAgentPreviewAddress keeps a claim this process holds: false once it lost it.
func RenewAgentPreviewAddress(ctx context.Context, id int64, appID string, appPort int, process string, now, expires timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND app_id = ? AND app_port = ? AND claim_process = ? AND claim_expires_unix > ?", id, appID, appPort, process, now).
		Cols("claim_expires_unix").Update(&AgentPreviewAddress{ClaimExpiresUnix: expires})
	return n == 1, err
}

// ReleaseAgentPreviewAddress removes an address whose claim this process holds.
func ReleaseAgentPreviewAddress(ctx context.Context, id int64, appID string, appPort int, process string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "app_id": appID, "app_port": appPort, "claim_process": process}).Delete(new(AgentPreviewAddress))
	return err
}

// GetAgentPreviewAddressByLabel returns the address for a label, nil when there is none.
func GetAgentPreviewAddressByLabel(ctx context.Context, label string) (*AgentPreviewAddress, error) {
	a, has, err := db.Get[AgentPreviewAddress](ctx, builder.Eq{"addr_key": "label:" + label})
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}
