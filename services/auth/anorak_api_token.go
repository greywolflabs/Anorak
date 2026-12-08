// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/auth/httpauth"
)

var _ Method = &AnorakAPIToken{}

const AnorakAPITokenMethodName = "anorak_api_token"

// AnorakAPIToken authenticates an agent attempt's push token on the API as the task's driver, with the driver's whole
// access, so the agent's tea works like the driver's own. It records the attempt under AnorakPushAttemptKey: the API
// must refuse the request unless the attempt still holds its lease.
type AnorakAPIToken struct{}

func (*AnorakAPIToken) Name() string {
	return AnorakAPITokenMethodName
}

func (*AnorakAPIToken) Verify(req *http.Request, _ http.ResponseWriter, store DataStore, _ SessionStore) (*user_model.User, error) {
	token := parseAuthBasic(req).authToken
	if parsed, ok := httpauth.ParseAuthorizationHeader(req.Header.Get("Authorization")); ok && parsed.BearerToken != nil {
		token = parsed.BearerToken.Token // tea sends "token <token>"
	}
	return verifyAttemptToken(req, token, store, AnorakAPITokenMethodName, AnorakPushAttemptKey, anorak_model.AgentPushTokenAttempt, driverOf)
}
