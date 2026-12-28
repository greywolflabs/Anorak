// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"errors"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// A repository's agent settings and its memory notes over the API, with their pages' checks (docs/anorak/agents.md,
// "Agent hosts", "Upstream" and "Memory").

func repoMemoryOwner(ctx *context.APIContext) bool {
	ok, err := common.AgentMemoryHolder(ctx.Base, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
	}
	return ok
}

// GetAgentRepoMemory gets your own note of the repository with its latest changes
func GetAgentRepoMemory(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/memory repository repoGetAgentMemory
	// ---
	// summary: Get your own note of the repository with its latest changes
	// description: Your own note of a repository whose code you read; an account without agent memory gets 404, and
	//   an agent's token 403. The repository's shared note is at /repos/{owner}/{repo}/agents/memories.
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
	if err := common.WriteAgentMemory(ctx.Base, ctx.Doer, ctx.Repo.Repository.ID, memory.NoteMine); err != nil {
		ctx.APIErrorInternal(err)
	}
}

func changeRepoMemory(ctx *context.APIContext, n memory.Note, op string) {
	if n == memory.NoteMine && !repoMemoryOwner(ctx) {
		return
	}
	if err := common.ChangeAgentMemory(ctx.Base, ctx.Doer, n, ctx.Repo.Repository.ID, op, n); err != nil {
		ctx.APIErrorInternal(err)
	}
}

// EditAgentRepoMemory replaces your own note of the repository
func EditAgentRepoMemory(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/memory repository repoEditAgentMemory
	// ---
	// summary: Replace your own note of the repository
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
	changeRepoMemory(ctx, memory.NoteMine, "")
}

// UndoAgentRepoMemoryChange undoes one of the latest changes of your own note of the repository
func UndoAgentRepoMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memory/undo repository repoUndoAgentMemoryChange
	// ---
	// summary: Undo one of the latest 20 changes of your own note of the repository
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
	changeRepoMemory(ctx, memory.NoteMine, "undo")
}

// RestoreAgentRepoMemoryChange puts your own note of the repository back as one of its changes left it
func RestoreAgentRepoMemoryChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memory/restore repository repoRestoreAgentMemoryChange
	// ---
	// summary: Put your own note of the repository back as one of its changes left it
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
	changeRepoMemory(ctx, memory.NoteMine, "restore")
}

// GetAgentRepoMemories gets the repository's shared memory note with its latest changes
func GetAgentRepoMemories(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/memories repository repoGetAgentMemories
	// ---
	// summary: Get the repository's shared memory note with its latest changes
	// description: Anyone who reads the repository's code reads it; an agent's token gets 403.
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
	if err := common.WriteAgentMemory(ctx.Base, ctx.Doer, ctx.Repo.Repository.ID, memory.NoteRepo); err != nil {
		ctx.APIErrorInternal(err)
	}
}

// EditAgentRepoMemories replaces the repository's shared memory note
func EditAgentRepoMemories(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/memories repository repoEditAgentMemories
	// ---
	// summary: Replace the repository's shared memory note
	// description: Needs write access to the code and the repository's Agents unit on, or answers 404; otherwise as
	//   PUT /user/agents/memory/{note}.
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
	changeRepoMemory(ctx, memory.NoteRepo, "")
}

// UndoAgentRepoMemoriesChange undoes one of the latest changes of the repository's shared memory note
func UndoAgentRepoMemoriesChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memories/undo repository repoUndoAgentMemoriesChange
	// ---
	// summary: Undo one of the latest 20 changes of the repository's shared memory note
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
	changeRepoMemory(ctx, memory.NoteRepo, "undo")
}

// RestoreAgentRepoMemoriesChange puts the repository's shared memory note back as one of its changes left it
func RestoreAgentRepoMemoriesChange(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/memories/restore repository repoRestoreAgentMemoriesChange
	// ---
	// summary: Put the repository's shared memory note back as one of its changes left it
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
	changeRepoMemory(ctx, memory.NoteRepo, "restore")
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
	err := anorak_service.FetchRepoUpstream(gocontext.WithoutCancel(ctx), ctx.Doer, ctx.Repo.Repository, 10*time.Minute)
	if _, refused := errors.AsType[*anorak_service.AgentError](err); refused {
		writeAgentError(ctx, err)
		return
	} else if err != nil {
		ctx.JSON(http.StatusBadGateway, api.AgentError{Error: "fetch_failed", Message: err.Error()})
		return
	}
	writeAgentRepoUpstream(ctx)
}

// PullReviewFixesOn answers 404 while Fix with an agent is switched off.
func PullReviewFixesOn(ctx *context.APIContext) {
	if !setting.AnorakAgents.PullReviews || !setting.AnorakAgents.PullReviewFixes {
		ctx.APIErrorNotFound()
	}
}

// PullReviewsOn answers 404 while pull request reviews are switched off.
func PullReviewsOn(ctx *context.APIContext) {
	if !setting.AnorakAgents.PullReviews {
		ctx.APIErrorNotFound()
	}
}

func writeAgentRepoPullReviews(ctx *context.APIContext) {
	s, err := anorak_service.GetRepoPullReviews(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := api.AgentRepoPullReviews{
		Enabled: s.Enabled, Reviewers: make([]*api.AgentPullReviewer, 0, len(s.Reviewers)),
		CountApproval: s.CountApproval, SkipDrafts: s.SkipDrafts, ReviewNewCommits: s.ReviewNewCommits,
	}
	if s.RunAs != nil {
		out.RunAs = convert.ToUser(ctx, s.RunAs, ctx.Doer)
	}
	for _, p := range s.Reviewers {
		out.Reviewers = append(out.Reviewers, &api.AgentPullReviewer{ID: p.ID, Name: p.Name, Engine: p.Engine, Model: p.Model})
	}
	ctx.JSON(http.StatusOK, out)
}

// GetAgentRepoPullReviews gets how the repository reviews its pull requests
func GetAgentRepoPullReviews(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/pull-reviews repository repoGetAgentPullReviews
	// ---
	// summary: Get how the repository reviews its pull requests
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
	//     "$ref": "#/responses/AgentRepoPullReviews"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	writeAgentRepoPullReviews(ctx)
}

// SetAgentRepoPullReviews changes how the repository reviews its pull requests
func SetAgentRepoPullReviews(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/pull-reviews repository repoSetAgentPullReviews
	// ---
	// summary: Change how the repository reviews its pull requests
	// description: Reviews run only as you, and only that person picks the reviewers and whether Looks good counts as
	//   their approval. Naming yourself as run_as takes reviews over, with the reviewers and approval the same request
	//   names, as does switching on someone else's. Switching off is open to every repository admin; an agent's token
	//   only switches off. It refuses with 403 not_eligible (agents can't run here), not_yours (another person's reviewers or
	//   approval) and refused (an agent's token doing more than switching off); 409 stale (reviews moved to someone else
	//   meanwhile); 422 invalid (another person as run_as, a reviewer not in your Reviewers list or on an engine that
	//   can't review pull requests, more than 8 or one twice, no reviewer that can run, or you can't run agents here).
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
	//     "$ref": "#/definitions/AgentRepoPullReviewsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoPullReviews"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.AgentRepoPullReviewsOption](ctx)
	if !ok {
		return
	}
	attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string)
	change := &anorak_service.PullReviewChange{
		Enabled: opt.Enabled, CountApproval: opt.CountApproval, SkipDrafts: opt.SkipDrafts, ReviewNewCommits: opt.ReviewNewCommits,
		Reviewers: opt.Reviewers, Agent: attemptID != "",
	}
	if opt.RunAs != nil && change.Agent {
		change.RunAs = &user_model.User{Name: *opt.RunAs} // refused whoever it names
	} else if opt.RunAs != nil {
		u, err := user_model.GetUserByName(ctx, *opt.RunAs)
		if user_model.IsErrUserNotExist(err) {
			ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "no user " + *opt.RunAs})
			return
		} else if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		change.RunAs = u
	}
	if err := anorak_service.SetRepoPullReviews(ctx, ctx.Doer, ctx.Repo.Repository, change); err != nil {
		writeAgentError(ctx, err)
		return
	}
	writeAgentRepoPullReviews(ctx)
}

// AskAgentPullReview asks for a fresh review of a pull request, or says yes to one that needs it
func AskAgentPullReview(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/{index}/agent-review repository repoAskAgentPullReview
	// ---
	// summary: Ask for a fresh review of a pull request, or say yes to one from a fork
	// description: review asks for a review of the whole pull request (Review again); yes lets one from a fork, or from
	//   someone who can't write here, be reviewed until it is closed. Both name the head you looked at (409 moved when
	//   new commits arrived) and need an Idempotency-Key, bound to the action and the head. A request the review can't
	//   start yet waits and answers 202 with the state that holds it. It refuses with 403 forbidden (yes without write access,
	//   review by someone who may not ask); 409 moved, state (not waiting for a yes, waiting for one, closed, or reviews
	//   off here) and idempotency_key_reused; 422 invalid (action or head malformed).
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
	// - name: index
	//   in: path
	//   description: index of the pull request
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentPullReviewAskOption"
	// responses:
	//   "202":
	//     "$ref": "#/responses/AgentPullReviewAnswer"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.AgentPullReviewAskOption](ctx)
	if !ok {
		return
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if issues_model.IsErrPullRequestNotExist(err) {
		ctx.APIErrorNotFound()
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	answer, err := anorak_service.AskPullReviewAs(ctx, ctx.Doer, ctx.Repo.Repository, pr, opt.Action, opt.Head, ctx.Req.Header.Get("Idempotency-Key"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, api.AgentPullReviewAnswer{State: string(answer.State), Queued: answer.Queued, AlreadyQueued: answer.AlreadyQueued})
}

// ApplyPullSuggestion commits a review comment's suggested change to its pull request's head branch
func ApplyPullSuggestion(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/comments/{id}/apply repository repoApplyPullSuggestion
	// ---
	// summary: Apply the suggested change of an agent's review comment
	// description: Commits the comment's suggested lines to the pull request's head branch as you, once (a retry with
	//   the same Idempotency-Key answers the same). You need to be able to push to that branch; branch protection and
	//   signing rules hold as in the web editor. Lines that changed since the review are refused, never guessed.
	//   It refuses with 403 forbidden (you can't push to the head branch); 409 closed, applied (with its sha), applying,
	//   stale (the lines or their context changed, or the head branch is gone), moved (new commits arrived) and
	//   protected (branch protection or signing refused the push); 422 no_suggestion.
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
	// - name: id
	//   in: path
	//   description: id of the review comment
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentSuggestionApplied"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	answer, err := anorak_service.ApplySuggestion(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParamInt64("id"), ctx.Req.Header.Get("Idempotency-Key"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, api.AgentSuggestionApplied{SHA: answer.SHA, By: answer.By, AppliedAt: answer.AppliedAt})
}

// FixPullSuggestion hands the suggested change of an agent's review comment to a coding agent of yours
func FixPullSuggestion(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pulls/comments/{id}/fix repository repoFixPullSuggestion
	// ---
	// summary: Fix the suggested change of an agent's review comment with your coding agent
	// description: Starts a task on your login and your coding agent with the finding and its suggested change, on a
	//   branch of its own from the pull request's head. When its work ends, the server pushes its commits to the pull
	//   request's head branch as you, only as a fast-forward of the head it started from (a retry with the same
	//   Idempotency-Key answers the same task). Nothing is pushed when the pull request moved on, the task's branch
	//   no longer builds on that head, or the push is refused; the comment's suggested change box and the task say
	//   why, and asking again starts a new task. You need to be able to run agents here and push to that branch, and
	//   the pull request must be open and from this repository. It refuses with 403 forbidden; 409 not_connected
	//   (with connect_url), closed, fork, no_branch (an AGit pull request), fixing (with its task), applying, applied
	//   and fixed (with their sha); 422 no_suggestion.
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
	// - name: id
	//   in: path
	//   description: id of the review comment
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   type: string
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentFixStarted"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	answer, err := anorak_service.FixSuggestion(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParamInt64("id"), ctx.Req.Header.Get("Idempotency-Key"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, api.AgentFixStarted{Task: answer.Task})
}
