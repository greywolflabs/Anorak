// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/memory"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Settings → Memory and the Repository defaults card over the API (docs/anorak/agents.md, "Memory" and "Agents"),
// with the pages' checks.

var globalMemoryNotes = []memory.Note{memory.NoteUser, memory.NoteMemory}

func memoryOwner(ctx *context.APIContext) bool {
	ok, err := common.AgentMemoryHolder(ctx.Base, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
	}
	return ok
}

// GetAgentMemory gets your USER.md and MEMORY.md with their latest changes
func GetAgentMemory(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/memory user userGetAgentMemory
	// ---
	// summary: Get your USER.md and MEMORY.md with their latest changes
	// description: Your own notes; an account without agent memory gets 404, and an agent's token 403.
	// produces:
	// - application/json
	// parameters:
	// - name: older
	//   in: query
	//   description: a note (user or memory) to list up to 100 changes of, rather than 20
	//   type: string
	// - name: change
	//   in: query
	//   description: a commit to list among its note's changes, also when it is older than the list
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemory"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if !memoryOwner(ctx) {
		return
	}
	if err := common.WriteAgentMemory(ctx.Base, ctx.Doer, 0, globalMemoryNotes...); err != nil {
		ctx.APIErrorInternal(err)
	}
}

// globalMemoryNote is the note of the path, answering 404 for any other.
func globalMemoryNote(ctx *context.APIContext) (memory.Note, bool) {
	n := memory.Note(ctx.PathParam("note"))
	if n != memory.NoteUser && n != memory.NoteMemory {
		ctx.APIErrorNotFound()
		return "", false
	}
	return n, true
}

func changeGlobalMemory(ctx *context.APIContext, op string) {
	if !memoryOwner(ctx) {
		return
	}
	n, ok := globalMemoryNote(ctx)
	if !ok {
		return
	}
	if err := common.ChangeAgentMemory(ctx.Base, ctx.Doer, n, 0, op, globalMemoryNotes...); err != nil {
		ctx.APIErrorInternal(err)
	}
}

// EditAgentMemoryNote replaces your USER.md or MEMORY.md
func EditAgentMemoryNote(ctx *context.APIContext) {
	// swagger:operation PUT /user/agents/memory/{note} user userEditAgentMemoryNote
	// ---
	// summary: Replace your USER.md or MEMORY.md
	// description: Entries are split by lines of §, each scanned for secrets and within the note's limit. base is
	//   the head the text was read at; 409 stale when this note changed since.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: note
	//   in: path
	//   description: user (USER.md) or memory (MEMORY.md)
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMemoryNoteOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemory"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	changeGlobalMemory(ctx, "")
}

// UndoAgentMemoryChange undoes one of the latest changes of your USER.md or MEMORY.md
func UndoAgentMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /user/agents/memory/{note}/undo user userUndoAgentMemoryChange
	// ---
	// summary: Undo one of the latest 20 changes of your USER.md or MEMORY.md
	// description: Only while the note still holds what that change left (409 undo_stale otherwise), so a later change
	//   is never undone with it.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: note
	//   in: path
	//   description: user (USER.md) or memory (MEMORY.md)
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMemoryChangeOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemory"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	changeGlobalMemory(ctx, "undo")
}

// RestoreAgentMemoryChange puts your USER.md or MEMORY.md back as one of its changes left it
func RestoreAgentMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /user/agents/memory/{note}/restore user userRestoreAgentMemoryChange
	// ---
	// summary: Put your USER.md or MEMORY.md back as one of its changes left it
	// description: base is the head the note was read at; 409 stale when this note changed since.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: note
	//   in: path
	//   description: user (USER.md) or memory (MEMORY.md)
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMemoryChangeOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemory"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	changeGlobalMemory(ctx, "restore")
}

func writeMemoryReview(ctx *context.APIContext) {
	s, err := anorak_service.GetMemoryReviewSettings(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := &api.AgentMemoryReview{On: s.On, Models: make(map[string]*api.AgentMemoryReviewModel, len(s.Models))}
	for engine, m := range s.Models {
		out.Models[engine] = &api.AgentMemoryReviewModel{Model: m.Model, Effort: m.Effort}
	}
	ctx.JSON(http.StatusOK, out)
}

// GetAgentMemoryReview gets whether your turns get a background memory review
func GetAgentMemoryReview(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/memory/review user userGetAgentMemoryReview
	// ---
	// summary: Get whether your turns get a background memory review, and on which models
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemoryReview"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if memoryOwner(ctx) {
		writeMemoryReview(ctx)
	}
}

// SetAgentMemoryReview sets whether your turns get a background memory review
func SetAgentMemoryReview(ctx *context.APIContext) {
	// swagger:operation PUT /user/agents/memory/review user userSetAgentMemoryReview
	// ---
	// summary: Set whether your turns get a background memory review, and on which models
	// description: An engine left out of models keeps its model.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMemoryReview"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemoryReview"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	if !memoryOwner(ctx) {
		return
	}
	opt, ok := common.DecodeAgentBody[api.AgentMemoryReview](ctx.Base)
	if !ok {
		return
	}
	s := &anorak_service.MemoryReviewSettings{On: opt.On, Models: make(map[string]anorak_service.MemoryReviewModel, len(opt.Models))}
	for engine, m := range opt.Models {
		if m == nil {
			continue
		}
		s.Models[engine] = anorak_service.MemoryReviewModel{Model: m.Model, Effort: m.Effort}
	}
	if err := anorak_service.SetMemoryReviewSettings(ctx, ctx.Doer.ID, s); err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	writeMemoryReview(ctx)
}

func toAPIRepoDefault(r *anorak_model.AgentRepoDefault, repo *repo_model.Repository, project *anorak_model.Project) *api.AgentRepoDefault {
	out := &api.AgentRepoDefault{RepoID: r.RepoID, Repository: repo.FullName(), CodingAgent: r.CodingAgent, CodingGone: r.CodingGone, ReviewersGone: r.ReviewersGone}
	if r.OnlyReviewers {
		out.Reviewers = r.Reviewers
	}
	if project != nil {
		out.Project, out.ProjectName = true, project.Name
	}
	return out
}

// ListAgentRepoDefaults lists your coding agent and reviewers per repository
func ListAgentRepoDefaults(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/repos user userListAgentRepoDefaults
	// ---
	// summary: List your coding agent and reviewers per repository
	// description: Only repositories you can still start tasks in, by name.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoDefaultList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	list, err := anorak_service.ListRepoDefaults(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ids := make([]int64, len(list))
	for i, r := range list {
		ids[i] = r.RepoID
	}
	projects, err := anorak_model.ProjectsOf(ctx, ids)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentRepoDefault, 0, len(list))
	for _, r := range list {
		out = append(out, toAPIRepoDefault(r.AgentRepoDefault, r.Repo, projects[r.RepoID]))
	}
	ctx.JSON(http.StatusOK, out)
}

// SetAgentRepoDefault changes your coding agent or reviewers for a repository
func SetAgentRepoDefault(ctx *context.APIContext) {
	// swagger:operation PUT /user/agents/repos/{owner}/{repo} user userSetAgentRepoDefault
	// ---
	// summary: Change your coding agent or reviewers for a repository
	// description: What the body leaves out stays. A row left with your default agent, your Reviewers and no warning
	//   is removed, answering 204. A repository you can't start tasks in answers 404.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentRepoDefaultOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoDefault"
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, ctx.PathParam("owner"), ctx.PathParam("repo"))
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		ctx.APIErrorInternal(err)
		return
	}
	if repo != nil {
		may, err := anorak_service.MayStartTasks(ctx, ctx.Doer, repo)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		if !may {
			repo = nil
		}
	}
	if repo == nil { // one answer whether it's missing or not theirs
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "you can't start tasks in that repository"})
		return
	}
	opt, ok := common.DecodeAgentBody[api.AgentRepoDefaultOption](ctx.Base)
	if !ok {
		return
	}
	c := &anorak_service.RepoDefaultChange{RepoID: repo.ID, CodingAgent: opt.CodingAgent}
	switch opt.ReviewersMode {
	case "":
	case "yours":
		c.SetReviewers = true
	case "only":
		c.SetReviewers, c.Reviewers = true, append([]int64{}, opt.Reviewers...)
	default:
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: `reviewers_mode is "yours" or "only"`})
		return
	}
	row, err := anorak_service.SetRepoDefault(ctx, ctx.Doer, repo, c)
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	if row == nil {
		ctx.Status(http.StatusNoContent)
		return
	}
	project, err := anorak_model.ProjectOf(ctx, repo.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIRepoDefault(row, repo, project))
}

// DeleteAgentRepoDefault removes your row for a repository, so your default agent and Reviewers apply there
func DeleteAgentRepoDefault(ctx *context.APIContext) {
	// swagger:operation DELETE /user/agents/repos/{owner}/{repo} user userDeleteAgentRepoDefault
	// ---
	// summary: Remove your row for a repository, so your default agent and Reviewers apply there
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/notFound"
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, ctx.PathParam("owner"), ctx.PathParam("repo"))
	if repo_model.IsErrRepoNotExist(err) {
		ctx.Status(http.StatusNoContent) // nothing of theirs is there
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if err := anorak_service.SaveRepoDefaults(ctx, ctx.Doer, &anorak_service.RepoDefaultsSave{Removed: []int64{repo.ID}}); err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
