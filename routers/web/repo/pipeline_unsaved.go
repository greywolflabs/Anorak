// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// answerUnsaved answers an unsaved-changes call: a copy older than the stored one is 409 with the stored changes (none
// when they were saved or discarded meanwhile), production changing their files 409 with those files, a Save
// production's rules keep out 403 saying whether Save and ask can take it, the rest as a proposal's answer.
func answerUnsaved(ctx *context.Context, out any, err error) {
	if changed, ok := errors.AsType[*anorak_service.UnsavedChanged](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"changed": true, "path": changed.Path, "current": changed.Current, "errorMessage": changed.Error()})
		return
	}
	if moved, ok := errors.AsType[*anorak_service.HeadMoved](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"head_moved": moved, "errorMessage": moved.Error()})
		return
	}
	if refused, ok := errors.AsType[*anorak_service.SaveRefused](err); ok {
		ctx.JSON(http.StatusForbidden, map[string]any{"can_ask": refused.CanAsk, "errorMessage": refused.Message})
		return
	}
	shared_anorak.AnswerProposal(ctx, out, err)
}

func decodeUnsaved[T any](ctx *context.Context, limit int64) (*T, bool) {
	var req T
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, limit)).Decode(&req); err != nil {
		ctx.JSONError("the changes are too large or aren't JSON")
		return nil, false
	}
	return &req, true
}

// PipelineUnsavedList answers the doer's unsaved changes in this pipeline repository and their old draft when offered.
func PipelineUnsavedList(ctx *context.Context) {
	list, err := anorak_service.ListUnsaved(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo)
	answerUnsaved(ctx, list, err)
}

// PipelineUnsavedGet answers the doer's unsaved changes to the page's file at ?path=.
func PipelineUnsavedGet(ctx *context.Context) {
	u, err := anorak_service.GetUnsaved(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, ctx.FormString("path"))
	answerUnsaved(ctx, u, err)
}

// PipelineUnsavedPut keeps the doer's unsaved changes to a page's file over the version the page read.
func PipelineUnsavedPut(ctx *context.Context) {
	req, ok := decodeUnsaved[struct {
		Path    string                       `json:"path"`
		Version int64                        `json:"version"`
		Base    string                       `json:"base"`
		Files   []anorak_service.UnsavedFile `json:"files"`
	}](ctx, anorak_service.MaxUnsavedBody)
	if !ok {
		return
	}
	u, err := anorak_service.PutUnsaved(ctx, &anorak_service.PutUnsavedInput{
		Doer: ctx.Doer, Repo: pipelineSiteOf(ctx).Repo, Path: req.Path, Version: req.Version, Base: req.Base, Files: req.Files,
	})
	answerUnsaved(ctx, u, err)
}

// PipelineUnsavedDiscard deletes the doer's unsaved changes to a page's file at the version the page read.
func PipelineUnsavedDiscard(ctx *context.Context) {
	req, ok := decodeUnsaved[struct {
		Path    string `json:"path"`
		Version int64  `json:"version"`
	}](ctx, 4096)
	if !ok {
		return
	}
	err := anorak_service.DiscardUnsaved(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Path, req.Version)
	answerUnsaved(ctx, map[string]bool{"ok": true}, err)
}

type oldDraftPick struct {
	Branch string `json:"branch"` // "" for the doer's draft from before
	Head   string `json:"head"`
}

// PipelineOldDraftImport takes the doer's old draft or taken-back Save and ask, at the head the page read, in as
// unsaved changes.
func PipelineOldDraftImport(ctx *context.Context) {
	req, ok := decodeUnsaved[oldDraftPick](ctx, 4096)
	if !ok {
		return
	}
	rows, err := anorak_service.ImportOldDraft(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Branch, req.Head)
	answerUnsaved(ctx, map[string]any{"unsaved": rows}, err)
}

// PipelineOldDraftDiscard deletes the doer's old draft or taken-back Save and ask, at the head the page read, while
// it's offered.
func PipelineOldDraftDiscard(ctx *context.Context) {
	req, ok := decodeUnsaved[oldDraftPick](ctx, 4096)
	if !ok {
		return
	}
	err := anorak_service.DiscardOldDraft(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Branch, req.Head)
	answerUnsaved(ctx, map[string]bool{"ok": true}, err)
}

// PipelineUnsavedTakeBack closes the doer's Save and ask pull request and takes its changes in as unsaved again.
func PipelineUnsavedTakeBack(ctx *context.Context) {
	req, ok := decodeUnsaved[struct {
		Pull int64  `json:"pull"`
		Head string `json:"head"`
	}](ctx, 4096)
	if !ok {
		return
	}
	out, err := anorak_service.TakeBackAsk(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo, req.Pull, req.Head)
	answerUnsaved(ctx, out, err)
}

type unsavedPicks struct {
	Rows      []anorak_service.UnsavedPick `json:"rows"`
	Note      string                       `json:"note"`
	Reviewers []int64                      `json:"reviewers"`
	Teams     []int64                      `json:"teams"`
	Head      string                       `json:"head"` // production's head the dialog's check read
}

// PipelineUnsavedCheck answers the Save dialog for the doer's picked unsaved changes.
func PipelineUnsavedCheck(ctx *context.Context) {
	req, ok := decodeUnsaved[unsavedPicks](ctx, 64*1024)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	c, err := anorak_service.CheckUnsaved(ctx, ctx.Doer, site.Perm, site.Repo, req.Rows)
	if err == nil {
		for _, f := range c.Files {
			labelStarts(ctx, f)
		}
	}
	answerUnsaved(ctx, c, err)
}

// PipelineUnsavedSave puts the doer's picked unsaved changes live as one version.
func PipelineUnsavedSave(ctx *context.Context) {
	req, ok := decodeUnsaved[unsavedPicks](ctx, 64*1024)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	saved, err := anorak_service.SaveUnsaved(ctx, &anorak_service.SaveUnsavedInput{Doer: ctx.Doer, Perm: site.Perm, Repo: site.Repo, Rows: req.Rows, Note: req.Note, Head: req.Head})
	answerUnsaved(ctx, saved, err)
}

// PipelineUnsavedAsk sends the doer's picked unsaved changes out as a pull request into production, asking the picked
// people.
func PipelineUnsavedAsk(ctx *context.Context) {
	req, ok := decodeUnsaved[unsavedPicks](ctx, 64*1024)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	out, err := anorak_service.AskUnsaved(ctx, &anorak_service.AskUnsavedInput{
		Doer: ctx.Doer, Perm: site.Perm, Repo: site.Repo, Rows: req.Rows, Note: req.Note, Reviewers: req.Reviewers, Teams: req.Teams, Head: req.Head,
	})
	answerUnsaved(ctx, out, err)
}

// PipelineUnsavedTry is Try first for the doer's picked unsaved changes: with check, what its dialog offers; else it runs
// one pipeline once with them on production and answers the page that draws the run.
func PipelineUnsavedTry(ctx *context.Context) {
	req, ok := decodeUnsaved[struct {
		Check  bool                         `json:"check"`
		Rows   []anorak_service.UnsavedPick `json:"rows"`
		File   string                       `json:"file"`
		Page   string                       `json:"page"`
		RepoID int64                        `json:"repo_id"`
		Ref    string                       `json:"ref"`
		Params map[string]any               `json:"params"`
	}](ctx, 64*1024)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	var out any
	var err error
	if req.Check {
		out, err = anorak_service.TryUnsavedCheck(ctx, ctx.Doer, site.Repo, req.Rows, anorak_service.TryOptions{File: req.File, Page: req.Page, RepoID: req.RepoID})
	} else {
		var run *anorak_model.Run
		in := &anorak_service.TryUnsavedInput{Doer: ctx.Doer, Repo: site.Repo, Rows: req.Rows, File: req.File, RepoID: req.RepoID, Ref: git.RefName(req.Ref), Params: req.Params}
		if run, err = anorak_service.TryUnsaved(ctx, in); err == nil {
			var link string
			if link, err = tryRunPage(ctx, site, run, ""); err == nil {
				out = map[string]any{"run_id": run.ID, "link": link, "status": run.Status, "message": run.Message}
			}
		}
	}
	if _, ok := errors.AsType[*anorak_service.TryError](err); ok || errors.Is(err, anorak_service.ErrRunNotRecorded) || errors.As(err, new(pipeline.FieldErrors)) {
		answerTry(ctx, out, err)
		return
	}
	answerUnsaved(ctx, out, err)
}

// PipelineUndoPost puts production back to the version before a save, while that save is still production's head.
func PipelineUndoPost(ctx *context.Context) {
	req, ok := decodeUnsaved[struct {
		Commit    string  `json:"commit"`
		Note      string  `json:"note"`
		Reviewers []int64 `json:"reviewers"`
		Teams     []int64 `json:"teams"`
	}](ctx, 64*1024)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	out, err := anorak_service.UndoSave(ctx, &anorak_service.UndoInput{
		Doer: ctx.Doer, Perm: site.Perm, Repo: site.Repo, Commit: req.Commit, Note: req.Note, Reviewers: req.Reviewers, Teams: req.Teams,
	})
	answerUnsaved(ctx, out, err)
}
