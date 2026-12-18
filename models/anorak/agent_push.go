// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// AgentPushTokenPrefix starts every agent push token, and AgentReadTokenPrefix every agent read token.
const (
	AgentPushTokenPrefix = "anorak-push-"
	AgentReadTokenPrefix = "anorak-read-"
)

// attemptTokenMAC is the MAC of an attempt's token, under a key of the token's own purpose, so one kind never passes
// for the other.
func attemptTokenMAC(purpose, attemptID string) []byte {
	key := sha256.Sum256([]byte(purpose + "\x00" + setting.SecretKey))
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(attemptID))
	return mac.Sum(nil)[:20]
}

func agentPushTokenMAC(attemptID string) []byte {
	return attemptTokenMAC("anorak-agents-push-token", attemptID)
}

func agentReadTokenMAC(attemptID string) []byte {
	return attemptTokenMAC("anorak-agents-read-token", attemptID)
}

// AgentPushToken is an attempt's git credential: its ID and a MAC of it under the server's secret. Any server
// process derives it from the attempt alone, so it is registered with the task's sanitizer without being stored. It
// works only while the attempt holds its lease.
func AgentPushToken(attemptID string) string {
	return AgentPushTokenPrefix + strings.ReplaceAll(attemptID, "-", "") + hex.EncodeToString(agentPushTokenMAC(attemptID))
}

// AgentPushTokenAttempt returns the attempt a push token names, if its MAC is valid. Only the lowercase form that
// AgentPushToken writes is taken, the one the anorak_push_token redaction rule matches.
func AgentPushTokenAttempt(token string) (string, bool) {
	return attemptOfToken(token, AgentPushTokenPrefix, agentPushTokenMAC)
}

// AgentReadToken is an attempt's credential for fetching the instance's other repositories its turn's account can
// read, made like its push token under a key of its own.
func AgentReadToken(attemptID string) string {
	return AgentReadTokenPrefix + strings.ReplaceAll(attemptID, "-", "") + hex.EncodeToString(agentReadTokenMAC(attemptID))
}

// AgentReadTokenAttempt returns the attempt a read token names, if its MAC is valid, as AgentPushTokenAttempt does.
func AgentReadTokenAttempt(token string) (string, bool) {
	return attemptOfToken(token, AgentReadTokenPrefix, agentReadTokenMAC)
}

func attemptOfToken(token, prefix string, macOf func(string) []byte) (string, bool) {
	rest, ok := strings.CutPrefix(token, prefix)
	if !ok || len(rest) != 32+40 || strings.ContainsFunc(rest, func(r rune) bool { return !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') }) {
		return "", false
	}
	id, mac := rest[:32], rest[32:]
	attemptID := id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
	want, err := hex.DecodeString(mac)
	if err != nil || !hmac.Equal(want, macOf(attemptID)) {
		return "", false
	}
	return attemptID, true
}

func GetAgentAttempt(ctx context.Context, attemptID string) (*AgentAttempt, bool, error) {
	return db.Get[AgentAttempt](ctx, builder.Eq{"attempt_id": attemptID})
}

// SetAgentAttemptRepos saves an attempt's added repos.
func SetAgentAttemptRepos(ctx context.Context, a *AgentAttempt) error {
	_, err := db.GetEngine(ctx).ID(a.ID).Cols("repos").Update(a)
	return err
}

// RecentAgentAttemptIDs lists a task's newest attempts, newest first.
func RecentAgentAttemptIDs(ctx context.Context, taskID int64, limit int) ([]string, error) {
	var ids []string
	return ids, db.GetEngine(ctx).Table(new(AgentAttempt)).Where("task_id = ?", taskID).OrderBy("id DESC").Limit(limit).Cols("attempt_id").Find(&ids)
}
