// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"html/template"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/services/context"
)

// CIRepoNameError is the message for a name a new CI repo can't take, or empty for another error.
func CIRepoNameError(ctx *context.Context, err error) template.HTML {
	var reserved db.ErrNameReserved
	var pattern db.ErrNamePatternNotAllowed
	var chars db.ErrNameCharsNotAllowed
	switch {
	case repo_model.IsErrRepoAlreadyExist(err), repo_model.IsErrRepoFilesAlreadyExist(err):
		return ctx.Tr("form.repo_name_been_taken")
	case repo_model.IsErrReachLimitOfRepo(err):
		return ctx.Tr("repo.settings.pipelines_link_create_limit")
	case errors.As(err, &reserved):
		return ctx.Tr("repo.form.name_reserved", reserved.Name)
	case errors.As(err, &pattern):
		return ctx.Tr("repo.form.name_pattern_not_allowed", pattern.Pattern)
	case errors.As(err, &chars):
		return ctx.Tr("form.alpha_dash_dot_error", ctx.Tr("repo.repo_name"))
	}
	return ""
}
