// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"slices"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// AgentPreviewAddress is a preview's web address (docs/anorak/agents.md, "The preview's web address"): in port mode a
// row per port of PREVIEW_PORTS, kept; in domain mode a row per label, deleted once freed. A claimed row names the app
// run and port it serves and the server process serving it, whose claim expires unless renewed.
type AgentPreviewAddress struct {
	ID               int64              `xorm:"pk autoincr"`
	AddrKey          string             `xorm:"VARCHAR(80) UNIQUE NOT NULL"` // "port:<n>" or "label:<label>"
	Port             int                `xorm:"NOT NULL DEFAULT 0"`
	Label            string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AppID            string             `xorm:"INDEX(app) VARCHAR(36) NOT NULL DEFAULT ''"`
	AppPort          int                `xorm:"INDEX(app) NOT NULL DEFAULT 0"`
	UserID           int64              `xorm:"NOT NULL DEFAULT 0"` // who used it last, who gets it back first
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
	BrowserHash  string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // port mode's second secret, in a cookie of Anorak's host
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
}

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
	if _, err := db.GetEngine(ctx).Where("redeemed_unix = 0 AND expires_unix < ?", now).Delete(new(AgentPreviewPass)); err != nil {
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
		_, err = db.GetEngine(ctx).Where(builder.Eq{"session_id": p.SessionID, "app_id": p.AppID, "app_port": p.AppPort, "tab": p.Tab}.
			And(builder.Neq{"id": p.ID}).And(builder.Gt{"redeemed_unix": 0})).Delete(new(AgentPreviewPass))
		return true, err
	})
}

// DeleteAgentPreviewPass removes a pass, which ends the cookie it backs.
func DeleteAgentPreviewPass(ctx context.Context, id string) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(AgentPreviewPass))
	return err
}

// DeleteAgentAppPreviews drops what an ended run's previews hold: its passes and its addresses (domain mode's go,
// port mode's are freed, keeping who used them last).
func DeleteAgentAppPreviews(ctx context.Context, appID string) error {
	if _, err := db.GetEngine(ctx).Where("app_id = ?", appID).Delete(new(AgentPreviewPass)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where("app_id = ? AND label <> ''", appID).Delete(new(AgentPreviewAddress)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("app_id = ?", appID).Cols("app_id", "app_port", "claim_process", "claim_expires_unix").
		Update(&AgentPreviewAddress{})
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

// PortAddressCandidates are port mode's addresses free to claim, those the person used last first: unclaimed or with
// an expired claim, which its process stopped serving.
func PortAddressCandidates(ctx context.Context, userID int64, now timeutil.TimeStamp) ([]*AgentPreviewAddress, error) {
	var rows []*AgentPreviewAddress
	if err := db.GetEngine(ctx).Where("label = '' AND (app_id = '' OR claim_expires_unix <= ?)", now).OrderBy("port").Find(&rows); err != nil {
		return nil, err
	}
	notTheirs := func(a *AgentPreviewAddress) int { return util.Iif(a.UserID == userID, 0, 1) }
	slices.SortStableFunc(rows, func(a, b *AgentPreviewAddress) int { return cmp.Compare(notTheirs(a), notTheirs(b)) })
	return rows, nil
}

// EnsurePortAddresses makes port mode's rows for a range of ports, keeping those there.
func EnsurePortAddresses(ctx context.Context, first, last int) error {
	var have []int
	if err := db.GetEngine(ctx).Table(new(AgentPreviewAddress)).Where("label = ''").Cols("port").Find(&have); err != nil {
		return err
	}
	known := map[int]bool{}
	for _, p := range have {
		known[p] = true
	}
	for p := first; p <= last; p++ {
		if !known[p] {
			if err := db.Insert(ctx, &AgentPreviewAddress{AddrKey: "port:" + strconv.Itoa(p), Port: p}); err != nil {
				if made, _ := db.GetEngine(ctx).Where("label = '' AND port = ?", p).Exist(new(AgentPreviewAddress)); !made {
					return err
				} // another process made it first
			}
		}
	}
	return nil
}

// ClaimAgentPreviewAddress takes an address for a run's port in one step with the check that it is still free, so
// two processes can't both win: true for the one that did.
func ClaimAgentPreviewAddress(ctx context.Context, id int64, appID string, appPort int, userID int64, process string, now, expires timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND (app_id = '' OR claim_expires_unix <= ?)", id, now).
		Cols("app_id", "app_port", "user_id", "claim_process", "claim_expires_unix").
		Update(&AgentPreviewAddress{AppID: appID, AppPort: appPort, UserID: userID, ClaimProcess: process, ClaimExpiresUnix: expires})
	return n == 1, err
}

// InsertLabelAddress makes domain mode's address for a run's port, claimed by this process.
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

// ReleaseAgentPreviewAddress frees a claim this process holds: domain mode's row goes, port mode's keeps its person.
func ReleaseAgentPreviewAddress(ctx context.Context, a *AgentPreviewAddress, process string) error {
	cond := builder.Eq{"id": a.ID, "app_id": a.AppID, "app_port": a.AppPort, "claim_process": process}
	if a.Label != "" {
		_, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentPreviewAddress))
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Cols("app_id", "app_port", "claim_process", "claim_expires_unix").Update(&AgentPreviewAddress{})
	return err
}

// GetAgentPreviewAddressByLabel returns domain mode's address for a label, nil when there is none.
func GetAgentPreviewAddressByLabel(ctx context.Context, label string) (*AgentPreviewAddress, error) {
	a, has, err := db.Get[AgentPreviewAddress](ctx, builder.Eq{"addr_key": "label:" + label})
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}
