// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Based on https://paragonie.com/blog/2015/04/secure-authentication-php-with-long-term-persistence#secure-remember-me-cookies

// The auth token consists of two parts: ID and token hash
// Every device login creates a new auth token with an individual id and hash.
// If a device uses the token to login into the instance, a fresh token gets generated which has the same id but a new hash.

var (
	ErrAuthTokenInvalidFormat    = util.NewInvalidArgumentErrorf("auth token has an invalid format")
	ErrAuthTokenExpired          = util.NewInvalidArgumentErrorf("auth token has expired")
	ErrAuthTokenInvalidHash      = util.NewInvalidArgumentErrorf("auth token is invalid")
	ErrAuthTokenRotationConflict = util.NewInvalidArgumentErrorf("auth token was rotated by another request")
)

// authTokenRotationGrace is how long the hash a token was rotated away from still counts, for page loads that set off
// together with the old cookie (tabs restored at once).
const authTokenRotationGrace = 60

func rotatedAuthTokenKey(id, hash string) string {
	return "auth_token_rotated:" + id + ":" + hash
}

func splitAuthToken(value string) (id, hash string, err error) {
	id, token, ok := strings.Cut(value, ":")
	if !ok {
		return "", "", ErrAuthTokenInvalidFormat
	}
	hashed := sha256.Sum256([]byte(token))
	return id, hex.EncodeToString(hashed[:]), nil
}

// CheckAuthToken returns the token a remember-me cookie names. With ErrAuthTokenRotationConflict it still returns the
// token: the cookie holds the hash another request rotated away from moments ago, and the browser has the new one.
func CheckAuthToken(ctx context.Context, value string) (*auth_model.AuthToken, error) {
	if len(value) == 0 {
		return nil, nil //nolint:nilnil // the auth method is not applicable
	}

	id, presentedHash, err := splitAuthToken(value)
	if err != nil {
		return nil, err
	}

	t, err := auth_model.GetAuthTokenByID(ctx, id)
	if err != nil {
		if errors.Is(err, util.ErrNotExist) {
			return nil, ErrAuthTokenExpired
		}
		return nil, err
	}

	if t.ExpiresUnix < timeutil.TimeStampNow() {
		return nil, ErrAuthTokenExpired
	}

	if !util.CryptoConstTimeEqual(t.TokenHash, presentedHash) {
		if c := cache.GetCache(); c != nil && c.IsExist(rotatedAuthTokenKey(t.ID, presentedHash)) {
			return t, ErrAuthTokenRotationConflict
		}
		// If an attacker steals a token and uses the token to create a new session the hash gets updated.
		// When the victim uses the old token the hashes don't match anymore and the victim should be notified about the compromised token.
		// Revoke the token so the attacker's rotated token (which shares this ID) can no longer be used.
		if err := auth_model.DeleteAuthTokenByID(ctx, t.ID); err != nil {
			return nil, err
		}
		return nil, ErrAuthTokenInvalidHash
	}

	return t, nil
}

func RegenerateAuthToken(ctx context.Context, t *auth_model.AuthToken) (*auth_model.AuthToken, string, error) {
	token, hash := generateTokenAndHash()

	newToken := &auth_model.AuthToken{
		ID:          t.ID,
		TokenHash:   hash,
		UserID:      t.UserID,
		ExpiresUnix: timeutil.TimeStampNow().AddDuration(time.Duration(setting.LogInRememberDays*24) * time.Hour),
	}

	updated, err := auth_model.UpdateAuthTokenByID(ctx, newToken, t.TokenHash)
	if err != nil {
		return nil, "", err
	}
	if !updated {
		current, err := auth_model.GetAuthTokenByID(ctx, t.ID)
		if errors.Is(err, util.ErrNotExist) {
			return nil, "", ErrAuthTokenExpired
		}
		if err != nil {
			return nil, "", err
		}
		if current.ExpiresUnix < timeutil.TimeStampNow() {
			return nil, "", ErrAuthTokenExpired
		}
		return nil, "", ErrAuthTokenRotationConflict
	}
	if c := cache.GetCache(); c != nil {
		if err := c.Put(rotatedAuthTokenKey(t.ID, t.TokenHash), "1", authTokenRotationGrace); err != nil {
			log.Warn("Remembering the rotated auth token %s: %v", t.ID, err)
		}
	}

	return newToken, token, nil
}

// ExtendAuthToken pushes a live token's expiry out by LOGIN_REMEMBER_DAYS without changing it, so a device stays
// signed in while it is used; false when the cookie names no live token.
func ExtendAuthToken(ctx context.Context, value string) (bool, error) {
	id, hash, err := splitAuthToken(value)
	if err != nil {
		return false, nil //nolint:nilerr // a malformed cookie names no token
	}
	return auth_model.ExtendAuthToken(ctx, id, hash, timeutil.TimeStampNow().AddDuration(time.Duration(setting.LogInRememberDays*24)*time.Hour))
}

// DeleteAuthToken revokes the token a remember-me cookie names, by ID, so a page load that rotated it a moment
// earlier can't keep it alive.
func DeleteAuthToken(ctx context.Context, value string) error {
	id, _, err := splitAuthToken(value)
	if err != nil {
		return nil //nolint:nilerr // a malformed cookie names no token
	}
	return auth_model.DeleteAuthTokenByID(ctx, id)
}

func CreateAuthTokenForUserID(ctx context.Context, userID int64) (*auth_model.AuthToken, string, error) {
	t := &auth_model.AuthToken{
		UserID:      userID,
		ExpiresUnix: timeutil.TimeStampNow().AddDuration(time.Duration(setting.LogInRememberDays*24) * time.Hour),
	}

	t.ID = util.CryptoRandomString(10)

	token, hash := generateTokenAndHash()

	t.TokenHash = hash

	if err := auth_model.InsertAuthToken(ctx, t); err != nil {
		return nil, "", err
	}

	return t, token, nil
}

func generateTokenAndHash() (string, string) {
	buf := util.CryptoRandomBytes(32)

	token := hex.EncodeToString(buf)

	hashedToken := sha256.Sum256([]byte(token))

	return token, hex.EncodeToString(hashedToken[:])
}
