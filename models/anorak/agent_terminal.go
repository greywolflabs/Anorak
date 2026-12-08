// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentTerminalControl records which server process holds a host's terminal control socket, so the others route its
// attachments there. Each claim takes the next generation, and an attachment is bound to the generation it began
// under. Releasing a claim empties it but keeps the row, so a generation is never handed out twice.
type AgentTerminalControl struct {
	ID     int64 `xorm:"pk autoincr"`
	HostID int64 `xorm:"UNIQUE NOT NULL"`
	// Process is the holding process's incarnation, new each time a process starts; empty once released.
	Process string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	// Endpoint is where the other processes reach the holding one.
	Endpoint    string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Generation  int64              `xorm:"NOT NULL DEFAULT 0"`
	ExpiresUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*AgentTerminalControl) TableName() string { return "anorak_agent_terminal_control" }

func init() {
	db.RegisterModel(new(AgentTerminalControl))
}

// Live reports whether the claim is held at now.
func (c *AgentTerminalControl) Live(now timeutil.TimeStamp) bool {
	return c.Process != "" && c.ExpiresUnix > now
}

// ClaimAgentTerminalControl claims the host's terminal control for the process until expires, and answers the
// claim's generation, or false while another claim is live: a host keeps one control socket, so a second one waits
// for the first to be released or to expire rather than fence it. A released or expired claim is taken by a compare
// and swap on the generation it was read with, so the claim's generation is the one it set, whatever happens after;
// each step is one statement, so no database's failed statement spoils another's transaction.
func ClaimAgentTerminalControl(ctx context.Context, hostID int64, process, endpoint string, now, expires timeutil.TimeStamp) (int64, bool, error) {
	c, has, err := GetAgentTerminalControl(ctx, hostID)
	if err != nil {
		return 0, false, err
	}
	if !has {
		if err := db.Insert(ctx, &AgentTerminalControl{HostID: hostID, Process: process, Endpoint: endpoint, Generation: 1, ExpiresUnix: expires}); err != nil {
			if has, _ := db.Exist[AgentTerminalControl](ctx, builder.Eq{"host_id": hostID}); has {
				return 0, false, nil // another process's first claim won
			}
			return 0, false, err
		}
		return 1, true, nil
	}
	if c.Live(now) {
		return 0, false, nil
	}
	n, err := db.GetEngine(ctx).Where("host_id = ? AND generation = ? AND (process = '' OR expires_unix <= ?)", hostID, c.Generation, now).
		Cols("process", "endpoint", "generation", "expires_unix").
		Update(&AgentTerminalControl{Process: process, Endpoint: endpoint, Generation: c.Generation + 1, ExpiresUnix: expires})
	if err != nil || n != 1 {
		return 0, false, err // n is 0 when another claim took it since: held
	}
	return c.Generation + 1, true, nil
}

// RenewAgentTerminalControl extends the process's live claim of that generation until expires, and reports false
// once the claim is gone: expired, released or taken.
func RenewAgentTerminalControl(ctx context.Context, hostID int64, process string, gen int64, now, expires timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("host_id = ? AND process = ? AND generation = ? AND expires_unix > ?", hostID, process, gen, now).
		Cols("expires_unix").Update(&AgentTerminalControl{ExpiresUnix: expires})
	if err != nil || n == 1 {
		return n == 1, err
	}
	// MySQL counts only rows it changed, so a renewal within the same second counts none
	c, has, err := GetAgentTerminalControl(ctx, hostID)
	return err == nil && has && c.Process == process && c.Generation == gen && c.ExpiresUnix == expires, err
}

// ReleaseAgentTerminalControl empties the process's claim of that generation, keeping the generation; a claim
// already taken by another generation is left as it is.
func ReleaseAgentTerminalControl(ctx context.Context, hostID int64, process string, gen int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentTerminalControl)).Where("host_id = ? AND process = ? AND generation = ?", hostID, process, gen).
		Update(map[string]any{"process": "", "endpoint": "", "expires_unix": 0})
	return err
}

// GetAgentTerminalControl returns the host's terminal control claim, live or not.
func GetAgentTerminalControl(ctx context.Context, hostID int64) (*AgentTerminalControl, bool, error) {
	return db.Get[AgentTerminalControl](ctx, builder.Eq{"host_id": hostID})
}

// AgentTerminalGrant is what a terminal read token grants: a fetch of the repo, for the person, through the host's
// control claim of that generation, until it expires.
type AgentTerminalGrant struct {
	Host, Person, Repo, Generation int64
	Expires                        timeutil.TimeStamp
}

func agentTerminalTokenMAC(body []byte) []byte {
	key := sha256.Sum256([]byte("anorak-agents-terminal-token\x00" + setting.SecretKey))
	mac := hmac.New(sha256.New, key[:])
	mac.Write(body)
	return mac.Sum(nil)[:20]
}

// AgentTerminalToken is the read token a person's first terminal in a repo fetches with: the grant and a MAC of it
// under the server's secret, so any server process checks it without storing it.
func AgentTerminalToken(g AgentTerminalGrant) string {
	body := make([]byte, 0, 40)
	for _, v := range []int64{g.Host, g.Person, g.Repo, g.Generation, int64(g.Expires)} {
		body = binary.BigEndian.AppendUint64(body, uint64(v))
	}
	return agent.TerminalTokenPrefix + hex.EncodeToString(body) + hex.EncodeToString(agentTerminalTokenMAC(body))
}

// AgentTerminalTokenGrant returns what a terminal read token grants, if its MAC is valid, whether or not it expired.
// Only the lowercase form that AgentTerminalToken writes is taken.
func AgentTerminalTokenGrant(token string) (AgentTerminalGrant, bool) {
	rest, ok := strings.CutPrefix(token, agent.TerminalTokenPrefix)
	if !ok || len(rest) != 80+40 || strings.ContainsFunc(rest, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') }) {
		return AgentTerminalGrant{}, false
	}
	body, err1 := hex.DecodeString(rest[:80])
	mac, err2 := hex.DecodeString(rest[80:])
	if err1 != nil || err2 != nil || !hmac.Equal(mac, agentTerminalTokenMAC(body)) {
		return AgentTerminalGrant{}, false
	}
	v := func(i int) int64 { return int64(binary.BigEndian.Uint64(body[i*8:])) }
	return AgentTerminalGrant{Host: v(0), Person: v(1), Repo: v(2), Generation: v(3), Expires: timeutil.TimeStamp(v(4))}, true
}
