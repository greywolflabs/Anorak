// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package context

import (
	"context"

	repo_model "gitea.dev/models/repo"
)

// PublicOnlyTokenDeniedRepo is the public-only token rule for repos a request reaches outside a repo route, such as the
// Drive's WebDAV mount.
func PublicOnlyTokenDeniedRepo(ctx context.Context, repo *repo_model.Repository) bool {
	return publicOnlyTokenDeniedRepo(ctx, repo)
}
