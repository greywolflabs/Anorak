// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
)

var _ Method = &AnorakReadToken{}

const (
	AnorakReadTokenMethodName = "anorak_read_token"
	// AnorakReadAttemptKey holds, in the request's data, the attempt whose read token authenticated it.
	AnorakReadAttemptKey = "AnorakReadAttempt"
)

// AnorakReadToken authenticates an agent attempt's read token as its turn's credential owner, and records the attempt
// so the git handler allows a fetch only, of a repository that account can read. Only add it to git HTTP routes.
type AnorakReadToken struct{}

func (*AnorakReadToken) Name() string {
	return AnorakReadTokenMethodName
}

func (*AnorakReadToken) Verify(req *http.Request, _ http.ResponseWriter, store DataStore, _ SessionStore) (*user_model.User, error) {
	return verifyAttemptToken(req, parseAuthBasic(req).authToken, store, AnorakReadTokenMethodName, AnorakReadAttemptKey, anorak_model.AgentReadTokenAttempt,
		func(turn *anorak_model.AgentTurn) int64 { return turn.Identity.CredentialOwnerID })
}
