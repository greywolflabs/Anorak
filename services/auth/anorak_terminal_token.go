// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
)

var _ Method = &AnorakTerminalToken{}

const (
	AnorakTerminalTokenMethodName = "anorak_terminal_token"
	// AnorakTerminalGrantKey holds, in the request's data, the grant of the terminal read token that authenticated it.
	AnorakTerminalGrantKey = "AnorakTerminalGrant"
)

// AnorakTerminalToken authenticates a person's terminal read token as the person, until it expires, and records its
// grant so the git handler limits the request to it. Only add it to git HTTP routes.
type AnorakTerminalToken struct{}

func (*AnorakTerminalToken) Name() string {
	return AnorakTerminalTokenMethodName
}

func (*AnorakTerminalToken) Verify(req *http.Request, _ http.ResponseWriter, store DataStore, _ SessionStore) (*user_model.User, error) {
	grant, ok := anorak_model.AgentTerminalTokenGrant(parseAuthBasic(req).authToken)
	if !ok {
		return nil, nil //nolint:nilnil // not a terminal token, let the other methods try
	}
	if grant.Expires <= timeutil.TimeStampNow() {
		return nil, nil //nolint:nilnil // an expired token authenticates nobody
	}
	u, err := user_model.GetUserByID(req.Context(), grant.Person)
	if user_model.IsErrUserNotExist(err) {
		return nil, nil //nolint:nilnil // a deleted person's token authenticates nobody
	}
	if err != nil {
		return nil, err
	}
	store.GetData()["LoginMethod"] = AnorakTerminalTokenMethodName
	store.GetData()[AnorakTerminalGrantKey] = grant
	return u, nil
}
