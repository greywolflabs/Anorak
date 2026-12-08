// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"errors"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// A repository's agent settings and its memory note over the API, with their pages' checks (docs/anorak/agents.md,
// "Agent hosts", "Upstream" and "Memory").

func repoMemoryOwner(ctx *context.APIContext) bool {
	ok, err := common.AgentMemoryHolder(ctx.Base, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
	}
	return ok
}

// GetAgentRepoMemory gets the repository's memory note with its latest changes
func GetAgentRepoMemory(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/memory repository repoGetAgentMemory
	// ---
	// summary: Get the repository's memory note with its latest changes
	// description: Your own note of a repository whose code you read; an account without agent memory gets 404, and
	//   an agent's token 403.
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
	// - name: older
	//   in: query
	//   description: repo, to list up to 100 changes rather than 20
	//   type: string
	// - name: change
	//   in: query
	//   description: a commit to list among the note's changes, also when it is older than the list
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentMemory"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if !repoMemoryOwner(ctx) {
		return
	}
	if err := common.WriteAgentMemory(ctx.Base, ctx.Doer, ctx.Repo.Repository.ID, memory.NoteRepo); err != nil {
		ctx.APIErrorInternal(err)
	}
}

func changeRepoMemory(ctx *context.APIContext, op string) {
	if !repoMemoryOwner(ctx) {
		return
	}
	id := ctx.Repo.Repository.ID
	if err := common.ChangeAgentMemory(ctx.Base, ctx.Doer, memory.NoteRepo, id, op, memory.NoteRepo); err != nil {
		ctx.APIErrorInternal(err)
	}
}

// EditAgentRepoMemory replaces the repository's memory note
func EditAgentRepoMemory(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/memory repository repoEditAgentMemory
	// ---
	// summary: Replace the repository's memory note
	// description: As PUT /user/agents/memory/{note} does for USER.md and MEMORY.md.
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
	changeRepoMemory(ctx, "")
}

// UndoAgentRepoMemoryChange undoes one of the latest changes of the repository's memory note
func UndoAgentRepoMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memory/undo repository repoUndoAgentMemoryChange
	// ---
	// summary: Undo one of the latest 20 changes of the repository's memory note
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
	changeRepoMemory(ctx, "undo")
}

// RestoreAgentRepoMemoryChange puts the repository's memory note back as one of its changes left it
func RestoreAgentRepoMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memory/restore repository repoRestoreAgentMemoryChange
	// ---
	// summary: Put the repository's memory note back as one of its changes left it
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
	changeRepoMemory(ctx, "restore")
}

func writeAgentRepoWorkspace(ctx *context.APIContext) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, api.AgentRepoWorkspace{WorkspaceMode: string(s.WorkspaceMode.OrDefault())})
}

// GetAgentRepoWorkspace gets where the repository's new tasks write code
func GetAgentRepoWorkspace(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/workspace repository repoGetAgentWorkspace
	// ---
	// summary: Get where the repository's new tasks write code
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoWorkspace"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	writeAgentRepoWorkspace(ctx)
}

// SetAgentRepoWorkspace sets where the repository's new tasks write code
func SetAgentRepoWorkspace(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/workspace repository repoSetAgentWorkspace
	// ---
	// summary: Set where the repository's new tasks write code
	// description: Tasks already started keep theirs.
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
	//     "$ref": "#/definitions/AgentRepoWorkspace"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoWorkspace"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.AgentRepoWorkspace](ctx)
	if !ok {
		return
	}
	if err := anorak_service.SetRepoWorkspaceMode(ctx, ctx.Repo.Repository, agent.WorkspaceMode(opt.WorkspaceMode)); err != nil {
		writeAgentError(ctx, err)
		return
	}
	writeAgentRepoWorkspace(ctx)
}

func timePtr(ts timeutil.TimeStamp) *time.Time {
	if ts == 0 {
		return nil
	}
	t := ts.AsTime()
	return &t
}

// writeAgentRepoUpstream answers the repository's upstream as its settings show it, 409 no_upstream without one.
func writeAgentRepoUpstream(ctx *context.APIContext) {
	u, has, err := anorak_service.GetRepoUpstream(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !has {
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "no_upstream", Message: "this repository wasn't imported from GitHub"})
		return
	}
	ctx.JSON(http.StatusOK, api.AgentRepoUpstream{
		Upstream: u.Owner + "/" + u.Name, Kind: u.Kind, TokenHint: u.TokenHint, TokenLogin: u.TokenLogin, AppID: u.AppID, Fork: u.Fork,
		CheckedAt: timePtr(u.CheckedAt), FetchedAt: timePtr(u.FetchedAt), FetchError: u.FetchError,
	})
}

// GetAgentRepoUpstream gets the repository's upstream on GitHub and how Anorak signs in to it
func GetAgentRepoUpstream(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/upstream repository repoGetAgentUpstream
	// ---
	// summary: Get the repository's upstream on GitHub and how Anorak signs in to it
	// description: Never the secret itself. 409 no_upstream for a repository not imported from GitHub.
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoUpstream"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	writeAgentRepoUpstream(ctx)
}

// SetAgentRepoUpstream checks and keeps how Anorak signs in to the repository's upstream
func SetAgentRepoUpstream(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/upstream repository repoSetAgentUpstream
	// ---
	// summary: Check and keep how Anorak signs in to the repository's upstream
	// description: A fine-grained or classic token, or a GitHub App's ID and private key, never both; Anorak checks it
	//   with GitHub before keeping it, encrypted.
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
	//     "$ref": "#/definitions/AgentRepoUpstreamOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoUpstream"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.AgentRepoUpstreamOption](ctx)
	if !ok {
		return
	}
	auth := anorak_service.UpstreamAuth{Token: opt.Token, AppID: opt.AppID, AppKey: opt.AppKey, Fork: opt.Fork}
	if err := anorak_service.SetRepoUpstreamAuth(ctx, ctx.Repo.Repository, auth); err != nil {
		writeAgentError(ctx, err)
		return
	}
	writeAgentRepoUpstream(ctx)
}

// DeleteAgentRepoUpstream forgets how Anorak signs in to the repository's upstream
func DeleteAgentRepoUpstream(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/upstream repository repoDeleteAgentUpstream
	// ---
	// summary: Forget how Anorak signs in to the repository's upstream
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
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if err := anorak_service.RemoveRepoUpstreamAuth(ctx, ctx.Repo.Repository); err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// FetchAgentRepoUpstream fetches the upstream's branches now
func FetchAgentRepoUpstream(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/upstream/fetch repository repoFetchAgentUpstream
	// ---
	// summary: Fetch the upstream's branches now
	// description: Up to 10 minutes, finishing even if the client goes. A fetch that fails answers 502 fetch_failed,
	//   and the upstream keeps the error; 409 fetching while another runs.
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoUpstream"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "502":
	//     "$ref": "#/responses/AgentError"
	err := anorak_service.FetchRepoUpstream(gocontext.WithoutCancel(ctx), ctx.Repo.Repository, 10*time.Minute)
	if _, refused := errors.AsType[*anorak_service.AgentError](err); refused {
		writeAgentError(ctx, err)
		return
	} else if err != nil {
		ctx.JSON(http.StatusBadGateway, api.AgentError{Error: "fetch_failed", Message: err.Error()})
		return
	}
	writeAgentRepoUpstream(ctx)
}
