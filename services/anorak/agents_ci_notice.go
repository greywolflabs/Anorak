// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	user_model "gitea.dev/models/user"
)

// The user's setting that they dismissed the notice on CI repos' AI pages, which explains how their files' on: works.
const settingCIRepoNoticeDismissed = "anorak.agents.ci_repo_notice_dismissed"

func CIRepoNoticeDismissed(ctx context.Context, userID int64) (bool, error) {
	v, err := user_model.GetUserSetting(ctx, userID, settingCIRepoNoticeDismissed)
	return v == "true", err
}

func DismissCIRepoNotice(ctx context.Context, userID int64) error {
	return user_model.SetUserSetting(ctx, userID, settingCIRepoNoticeDismissed, "true")
}
