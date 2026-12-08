// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
)

var _ Method = &AnorakPushToken{}

const (
	AnorakPushTokenMethodName = "anorak_push_token"
	// AnorakPushAttemptKey holds, in the request's data, the attempt whose push token authenticated it.
	AnorakPushAttemptKey = "AnorakPushAttempt"
)

// AnorakPushToken authenticates an agent attempt's push token as the task's driver, and records the attempt so the
// git handler and the pre-receive hook apply its limits. Only add it to git HTTP routes.
type AnorakPushToken struct{}

func (*AnorakPushToken) Name() string {
	return AnorakPushTokenMethodName
}

func (*AnorakPushToken) Verify(req *http.Request, _ http.ResponseWriter, store DataStore, _ SessionStore) (*user_model.User, error) {
	return verifyAttemptToken(req, parseAuthBasic(req).authToken, store, AnorakPushTokenMethodName, AnorakPushAttemptKey, anorak_model.AgentPushTokenAttempt, driverOf)
}

func driverOf(turn *anorak_model.AgentTurn) int64 { return turn.Identity.DriverID }

// verifyAttemptToken authenticates an attempt's token, which attemptOf reads, as the account of its turn that accountOf
// names, and records the attempt under key.
func verifyAttemptToken(req *http.Request, token string, store DataStore, method, key string, attemptOf func(string) (string, bool), accountOf func(*anorak_model.AgentTurn) int64) (*user_model.User, error) {
	attemptID, ok := attemptOf(token)
	if !ok {
		return nil, nil //nolint:nilnil // not this kind of token, let the other methods try
	}
	attempt, has, err := anorak_model.GetAgentAttempt(req.Context(), attemptID)
	if err != nil || !has {
		return nil, err
	}
	turn, has, err := anorak_model.GetAgentTurn(req.Context(), attempt.TurnID)
	if err != nil || !has {
		return nil, err
	}
	u, err := user_model.GetUserByID(req.Context(), accountOf(turn))
	if user_model.IsErrUserNotExist(err) {
		return nil, nil //nolint:nilnil // a deleted account's token authenticates nobody
	}
	if err != nil {
		return nil, err
	}
	store.GetData()["LoginMethod"] = method
	store.GetData()[key] = attempt.AttemptID
	return u, nil
}
