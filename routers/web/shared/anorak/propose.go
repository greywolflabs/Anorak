// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"net/http"

	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ProposeFile is one file of a changeset as the editors post it
type ProposeFile struct {
	Path    string `json:"path"`
	Op      string `json:"op"`
	From    string `json:"from"`
	Content string `json:"content"`
	Blob    string `json:"blob"`
}

// ProposalFiles turns the posted files into the changeset the service checks
func ProposalFiles(files []ProposeFile) []anorak_service.ProposalFile {
	out := make([]anorak_service.ProposalFile, 0, len(files))
	for _, f := range files {
		out = append(out, anorak_service.ProposalFile{Path: f.Path, Op: f.Op, From: f.From, Content: []byte(f.Content), Blob: f.Blob})
	}
	return out
}

// AnswerProposal answers a changeset's check or pull request, or why it was refused, as the editors' dialog reads it
func AnswerProposal(ctx *context.Context, out any, err error) {
	var field *anorak_service.ProposalFieldError
	var refused *anorak_service.ProposalRefused
	var invalid *anorak_service.ProposalInvalid
	var stale *anorak_service.ProposalStale
	var changeset *anorak_service.ChangesetError
	var behind *anorak_service.DraftBehind
	var blocked *anorak_service.PromoteBlocked
	var waiting *anorak_service.RestoreWaiting
	switch {
	case err == nil:
		ctx.JSON(http.StatusOK, out)
	case errors.Is(err, util.ErrNotExist), errors.Is(err, util.ErrPermissionDenied):
		ctx.JSONErrorNotFound()
	case errors.As(err, &behind):
		ctx.JSON(http.StatusConflict, map[string]any{"behind": true, "errorMessage": behind.Error()})
	case errors.As(err, &blocked):
		ctx.JSON(http.StatusConflict, map[string]any{"blocked": true, "pull": blocked.Pull, "errorMessage": blocked.Message})
	case errors.As(err, &waiting):
		ctx.JSON(http.StatusConflict, map[string]any{"waiting": true, "pull": waiting.Pull, "errorMessage": waiting.Error()})
	case errors.As(err, &stale):
		ctx.JSON(http.StatusConflict, map[string]any{"stale": true, "file": stale.File, "errorMessage": stale.Error()})
	case errors.As(err, &changeset):
		ctx.JSONError(changeset.Message)
	case errors.As(err, &field):
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"field": field.Field, "errorMessage": field.Message})
	case errors.As(err, &invalid):
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"errors": invalid.Findings, "errorMessage": invalid.Error()})
	case errors.As(err, &refused):
		ctx.JSON(http.StatusForbidden, map[string]any{"errorMessage": refused.Message})
	default:
		ctx.ServerError("Propose", err)
	}
}
