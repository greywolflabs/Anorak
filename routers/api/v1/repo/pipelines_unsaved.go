// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func toAPIUnsaved(u *anorak_service.Unsaved) *api.PipelineUnsaved {
	files := make([]*api.PipelineUnsavedFile, 0, len(u.Files))
	for _, f := range u.Files {
		files = append(files, &api.PipelineUnsavedFile{Path: f.Path, Op: f.Op, From: f.From, Content: f.Content, Blob: f.Blob})
	}
	return &api.PipelineUnsaved{
		Path: u.Path, Version: u.Version, Base: u.Base, Files: files, Size: u.Size, FromOldDraft: u.FromOldDraft,
		Updated: timeutil.TimeStamp(u.UpdatedUnix).AsTime(), KeptUntil: timeutil.TimeStamp(u.KeptUntilUnix).AsTime(),
	}
}

// writeUnsavedError answers a refused unsaved-changes call: 404 for anything not the doer's to reach, 409 for a copy
// older than the stored one with the stored changes or production having changed their files (moved, with those files),
// 422 for changes that can't be kept or go live, 403 for a refusal (a Save's says can_ask).
func toAPIOldDraft(d *anorak_service.OldDraft) *api.PipelineOldDraft {
	out := &api.PipelineOldDraft{Branch: d.Branch, Head: d.Head, Base: d.Base, Problem: d.Problem, Pull: d.Pull, Changes: make([]*api.PipelineDraftChange, 0, len(d.Changes))}
	for _, c := range d.Changes {
		out.Changes = append(out.Changes, &api.PipelineDraftChange{Path: c.Path, From: c.From, Op: c.Op})
	}
	return out
}

func writeUnsavedError(ctx *context.APIContext, err error) {
	var changed *anorak_service.UnsavedChanged
	var stale *anorak_service.ProposalStale
	var changeset *anorak_service.ChangesetError
	var field *anorak_service.ProposalFieldError
	var refused *anorak_service.ProposalRefused
	var moved *anorak_service.HeadMoved
	var saveRefused *anorak_service.SaveRefused
	var invalid *anorak_service.ProposalInvalid
	var behind *anorak_service.DraftBehind
	var waiting *anorak_service.RestoreWaiting
	var blocked *anorak_service.PromoteBlocked
	var try *anorak_service.TryError
	switch {
	case errors.Is(err, util.ErrNotExist), errors.Is(err, util.ErrPermissionDenied):
		ctx.APIErrorNotFound()
	case errors.As(err, &moved):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "moved", Message: moved.Error(), Current: map[string]any{"head": moved.Head, "files": moved.Files}})
	case errors.As(err, &saveRefused):
		ctx.JSON(http.StatusForbidden, api.AgentError{Error: "refused", Message: saveRefused.Message, Current: map[string]any{"can_ask": saveRefused.CanAsk}})
	case errors.As(err, &invalid):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: invalid.Error(), Current: map[string]any{"findings": invalid.Findings}})
	case errors.As(err, &behind):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "stale", Message: behind.Error()})
	case errors.As(err, &blocked):
		current := map[string]any{}
		if blocked.Pull != nil {
			current["pull"] = toAPIPromotion(blocked.Pull)
		}
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "blocked", Message: blocked.Message, Current: current})
	case errors.As(err, &waiting):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "waiting", Message: waiting.Error()})
	case errors.As(err, &try) && try.Forbidden:
		ctx.JSON(http.StatusForbidden, api.AgentError{Error: "refused", Message: try.Message})
	case errors.As(err, &try):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: try.Message})
	case errors.As(err, new(pipeline.FieldErrors)):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: err.Error()})
	case errors.As(err, &changed):
		current := map[string]any{"unsaved": nil, "path": changed.Path}
		if changed.Current != nil {
			current["unsaved"] = toAPIUnsaved(changed.Current)
		}
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "stale", Message: changed.Error(), Current: current})
	case errors.As(err, &stale):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "stale", Message: stale.Message})
	case errors.As(err, &changeset):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: changeset.Message})
	case errors.As(err, &field):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: field.Message})
	case errors.As(err, &refused):
		ctx.JSON(http.StatusForbidden, api.AgentError{Error: "refused", Message: refused.Message})
	default:
		ctx.APIErrorInternal(err)
	}
}

// ListPipelineUnsaved lists the doer's unsaved changes in a pipeline repository.
func ListPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/unsaved repository repoListPipelineUnsaved
	// ---
	// summary: List your unsaved pipeline changes in a pipeline repository, without the files' text, and your draft from before when it's offered
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineUnsavedList"
	//   "404":
	//     "$ref": "#/responses/notFound"

	list, err := anorak_service.ListUnsaved(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	out := &api.PipelineUnsavedList{Unsaved: make([]*api.PipelineUnsaved, 0, len(list.Unsaved))}
	for _, u := range list.Unsaved {
		out.Unsaved = append(out.Unsaved, toAPIUnsaved(u))
	}
	if d := list.OldDraft; d != nil {
		out.OldDraft = toAPIOldDraft(d)
	}
	for _, d := range list.TakenBack {
		out.TakenBack = append(out.TakenBack, toAPIOldDraft(d))
	}
	ctx.JSON(http.StatusOK, out)
}

// GetPipelineUnsaved reads the doer's unsaved changes to one page's file.
func GetPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/unsaved/files/{filepath} repository repoGetPipelineUnsaved
	// ---
	// summary: Get your unsaved changes to one pipeline, node or MCP server file, with the files' text
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: filepath
	//   in: path
	//   description: the page's file, such as pipelines/build.yaml
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineUnsaved"
	//   "404":
	//     "$ref": "#/responses/notFound"

	u, err := anorak_service.GetUnsaved(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParam("*"))
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIUnsaved(u))
}

// PutPipelineUnsaved writes the doer's unsaved changes to one page's file.
func PutPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/pipelines/unsaved/files/{filepath} repository repoPutPipelineUnsaved
	// ---
	// summary: Keep your unsaved changes to one pipeline, node or MCP server file, over the version you read
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: filepath
	//   in: path
	//   description: the page's file, such as pipelines/build.yaml
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/PutPipelineUnsavedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineUnsaved"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.PutPipelineUnsavedOption](ctx.Base, anorak_service.MaxUnsavedBody)
	if !ok {
		return
	}
	files := make([]anorak_service.UnsavedFile, 0, len(opt.Files))
	for _, f := range opt.Files {
		if f != nil {
			files = append(files, anorak_service.UnsavedFile{Path: f.Path, Op: f.Op, From: f.From, Content: f.Content, Blob: f.Blob})
		}
	}
	u, err := anorak_service.PutUnsaved(ctx, &anorak_service.PutUnsavedInput{
		Doer: ctx.Doer, Repo: ctx.Repo.Repository, Path: ctx.PathParam("*"), Version: opt.Version, Base: opt.Base, Files: files,
	})
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIUnsaved(u))
}

// DiscardPipelineUnsaved deletes the doer's unsaved changes to one page's file.
func DiscardPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/unsaved/files/{filepath} repository repoDiscardPipelineUnsaved
	// ---
	// summary: Discard your unsaved changes to one pipeline, node or MCP server file, at the version you read
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: filepath
	//   in: path
	//   description: the page's file, such as pipelines/build.yaml
	//   type: string
	//   required: true
	// - name: version
	//   in: query
	//   description: the version you read
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	if err := anorak_service.DiscardUnsaved(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParam("*"), ctx.FormInt64("version")); err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// ImportPipelineOldDraft takes the doer's draft branch from before in as unsaved changes.
func ImportPipelineOldDraft(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/old-draft repository repoImportPipelineOldDraft
	// ---
	// summary: Take your draft branch from before, or a taken-back Save and ask, in as unsaved changes, one per file it changes
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/ImportPipelineOldDraftOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineUnsavedList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	opt, ok := decodeAgentBody[api.ImportPipelineOldDraftOption](ctx)
	if !ok {
		return
	}
	rows, err := anorak_service.ImportOldDraft(ctx, ctx.Doer, ctx.Repo.Repository, opt.Branch, opt.Head)
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	out := &api.PipelineUnsavedList{Unsaved: make([]*api.PipelineUnsaved, 0, len(rows))}
	for _, u := range rows {
		out.Unsaved = append(out.Unsaved, toAPIUnsaved(u))
	}
	ctx.JSON(http.StatusOK, out)
}

// DiscardPipelineOldDraft deletes the doer's draft branch from before.
func DiscardPipelineOldDraft(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/unsaved/old-draft repository repoDiscardPipelineOldDraft
	// ---
	// summary: Discard your draft branch from before, or a taken-back Save and ask, while it's offered
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: branch
	//   in: query
	//   description: the offer's branch; empty for your draft from before
	//   type: string
	// - name: head
	//   in: query
	//   description: the branch's head you read
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	if err := anorak_service.DiscardOldDraft(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormString("branch"), ctx.FormString("head")); err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

func unsavedPicks(rows []*api.PipelineUnsavedPick) []anorak_service.UnsavedPick {
	picks := make([]anorak_service.UnsavedPick, 0, len(rows))
	for _, r := range rows {
		if r != nil {
			picks = append(picks, anorak_service.UnsavedPick{Path: r.Path, Version: r.Version})
		}
	}
	return picks
}

func toAPIPromotion(p *anorak_service.Promoted) *api.PipelinePromotion {
	return &api.PipelinePromotion{Number: p.Number, URL: p.URL, Waiting: p.Waiting, Why: p.Why}
}

// CheckPipelineUnsaved checks what saving some of the doer's unsaved changes would do.
func CheckPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/check repository repoCheckPipelineUnsaved
	// ---
	// summary: Check what saving some of your unsaved changes together would do, whether Save can put them live and why not, and who Save and ask can ask
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/SavePipelineUnsavedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineUnsavedCheck"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.SavePipelineUnsavedOption](ctx.Base, 64*1024)
	if !ok {
		return
	}
	c, err := anorak_service.CheckUnsaved(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, unsavedPicks(opt.Rows))
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	out := &api.PipelineUnsavedCheck{Head: c.Head, Title: c.Title, CanSave: c.CanSave, Why: c.Why, CanAsk: c.CanAsk, Files: []*api.PipelineUnsavedCheckFile{}, Candidates: []*api.PipelineReviewCandidate{}}
	for _, f := range c.Files {
		file := &api.PipelineUnsavedCheckFile{Path: f.Path, From: f.From, Op: f.Op, Changed: f.Changed}
		for _, u := range f.UsedBy {
			file.UsedBy = append(file.UsedBy, &api.PipelineFileCaller{File: u.File, Node: u.Node})
		}
		if s := f.StartsOn; s != nil {
			file.StartsOn = &api.PipelineStartsOnChange{Added: s.Added, Removed: s.Removed, Changed: s.Changed, Summary: s.Summary, NextPush: s.NextPush, RunsHere: s.RunsHere}
		}
		if s := f.StartsIn; s != nil {
			in := &api.PipelineStartsInChange{Added: s.Added, Removed: s.Removed, Changed: s.Changed, Stops: s.Stops, Repos: make([]*api.PipelineStartsInRepo, 0, len(s.Repos))}
			for _, r := range s.Repos {
				in.Repos = append(in.Repos, &api.PipelineStartsInRepo{Repo: r.Repo, On: r.On, NextPush: r.NextPush})
			}
			file.StartsIn = in
		}
		out.Files = append(out.Files, file)
	}
	if c.Review != nil {
		out.Approvals = c.Review.Approvals
		for _, r := range c.Review.Candidates {
			out.Candidates = append(out.Candidates, &api.PipelineReviewCandidate{ID: r.ID, Name: r.Name, Team: r.Team})
		}
	}
	ctx.JSON(http.StatusOK, out)
}

// TryPipelineUnsaved runs a pipeline once with some of the doer's unsaved changes on production.
func TryPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/try repository repoTryPipelineUnsaved
	// ---
	// summary: Try first, running a pipeline once as production with some of your unsaved changes on it, which stay unsaved
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/TryPipelineUnsavedOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/PipelineRunStarted"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.TryPipelineUnsavedOption](ctx.Base, 64*1024)
	if !ok {
		return
	}
	started, err := anorak_service.TryUnsavedStarted(ctx, &anorak_service.TryUnsavedInput{
		Doer: ctx.Doer, Repo: ctx.Repo.Repository, Rows: unsavedPicks(opt.Rows), File: opt.File, RepoID: opt.RepoID, Ref: git.RefName(opt.Ref), Params: opt.Params,
	})
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, started)
}

// SavePipelineUnsaved puts some of the doer's unsaved changes live as one version.
func SavePipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/save repository repoSavePipelineUnsaved
	// ---
	// summary: Save some of your unsaved changes, which go live together as one version through the repository's branch rules and push hooks
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/SavePipelineUnsavedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineSaved"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.SavePipelineUnsavedOption](ctx.Base, 64*1024)
	if !ok {
		return
	}
	saved, err := anorak_service.SaveUnsaved(ctx, &anorak_service.SaveUnsavedInput{
		Doer: ctx.Doer, Perm: ctx.Repo.Permission, Repo: ctx.Repo.Repository, Rows: unsavedPicks(opt.Rows), Note: opt.Note, Head: opt.Head,
	})
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	out := &api.PipelineSaved{Commit: saved.Commit, Previous: saved.Previous, Version: saved.Version, NextPush: saved.NextPush}
	for file, repos := range saved.NextPushIn {
		if out.NextPushIn == nil {
			out.NextPushIn = map[string][]*api.PipelineNextPush{}
		}
		for _, r := range repos {
			out.NextPushIn[file] = append(out.NextPushIn[file], &api.PipelineNextPush{Repo: r.Repo, Branch: r.Branch})
		}
	}
	ctx.JSON(http.StatusOK, out)
}

// TakeBackPipelineAsk closes the doer's Save and ask pull request and takes its changes in as unsaved changes again.
func TakeBackPipelineAsk(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/take-back repository repoTakeBackPipelineAsk
	// ---
	// summary: Take back your Save and ask, closing its pull request, and have its changes as unsaved changes again
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/TakeBackPipelineAskOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineTakeBack"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	opt, ok := decodeAgentBody[api.TakeBackPipelineAskOption](ctx)
	if !ok {
		return
	}
	out, err := anorak_service.TakeBackAsk(ctx, ctx.Doer, ctx.Repo.Repository, opt.Pull, opt.Head)
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	back := &api.PipelineTakeBack{Unsaved: make([]*api.PipelineUnsaved, 0, len(out.Unsaved)), Problem: out.Problem}
	for _, u := range out.Unsaved {
		back.Unsaved = append(back.Unsaved, toAPIUnsaved(u))
	}
	ctx.JSON(http.StatusOK, back)
}

// AskPipelineUnsaved sends some of the doer's unsaved changes out as a pull request into production.
func AskPipelineUnsaved(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/unsaved/ask repository repoAskPipelineUnsaved
	// ---
	// summary: Save and ask, sending some of your unsaved changes out as a pull request into production that asks the people and teams picked
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/SavePipelineUnsavedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelinePromotion"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.SavePipelineUnsavedOption](ctx.Base, 64*1024)
	if !ok {
		return
	}
	out, err := anorak_service.AskUnsaved(ctx, &anorak_service.AskUnsavedInput{
		Doer: ctx.Doer, Perm: ctx.Repo.Permission, Repo: ctx.Repo.Repository, Rows: unsavedPicks(opt.Rows), Note: opt.Note,
		Reviewers: opt.Reviewers, Teams: opt.Teams, Head: opt.Head,
	})
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIPromotion(out))
}

// UndoPipelineSave puts production back to the version before a save.
func UndoPipelineSave(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/undo repository repoUndoPipelineSave
	// ---
	// summary: Undo a save, putting production back to the version before it as a restore does, while that save is still production's newest version
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/UndoPipelineSaveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelinePromotion"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	opt, ok := common.DecodeAgentBodyOf[api.UndoPipelineSaveOption](ctx.Base, 64*1024)
	if !ok {
		return
	}
	out, err := anorak_service.UndoSave(ctx, &anorak_service.UndoInput{
		Doer: ctx.Doer, Perm: ctx.Repo.Permission, Repo: ctx.Repo.Repository, Commit: opt.Commit, Note: opt.Note,
		Reviewers: opt.Reviewers, Teams: opt.Teams,
	})
	if err != nil {
		writeUnsavedError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIPromotion(out))
}
