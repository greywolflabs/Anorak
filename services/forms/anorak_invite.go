// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package forms

import "gitea.dev/modules/web/middleware"

// AnorakInviteForm makes an invite link, optionally for one email only
type AnorakInviteForm struct {
	middleware.FormDefaultValidator
	Email string `binding:"MaxSize(254)"`
	Days  int    `binding:"Range(1,30)"`
}

// AnorakJoinForm makes an account from an invite link; an empty username takes the one suggested from the email
type AnorakJoinForm struct {
	middleware.FormDefaultValidator
	Email    string `binding:"MaxSize(254)"` // checked after a locked invite fills it in
	UserName string `binding:"MaxSize(40)"`
	Password string `binding:"MaxSize(255)"`
	Retype   string
}
