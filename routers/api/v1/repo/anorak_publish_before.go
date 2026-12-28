// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"net/http"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Before each push over the API (issue 1674, rule 18): for repository
// admins; an agent's own token can only read it, in the publish state.

// SetPublishBeforePush sets what runs before each push
func SetPublishBeforePush(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/publish/before-push repository repoSetPublishBeforePush
	// ---
	// summary: Set what runs before each push
	// description: Nothing, one agent (an engine and model of the repository's agent host, and a prompt) that reads
	//   each commit about to go out and answers yes or no, or a pipeline (kind pipeline, trigger one of the ids
	//   before-push/pipelines lists). An agent runs as you, so you must be signed in to the engine on the agent host; a
	//   pipeline's nodes run as their when-no-starter person. Actions must be on in the repository. The same choice
	//   again changes nothing; a new one stops running attempts and drops held ones.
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
	//     "$ref": "#/definitions/PublishBeforePushOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.PublishBeforePushOption](ctx)
	if !ok {
		return
	}
	s, err := anorak_service.SetBeforePush(ctx, ctx.Doer, ctx.Repo.Repository, *opt)
	writePublishState(ctx, s, err, http.StatusOK)
}

// ListPublishBeforePipelines lists the pipelines that can run before each push
func ListPublishBeforePipelines(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/publish/before-push/pipelines repository repoListPublishBeforePipelines
	// ---
	// summary: List the pipelines that can run before each push
	// description: The repository's pipelines whose file starts on before_publishing. One that can't run now says why
	//   in problem.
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
	//     "$ref": "#/responses/PublishBeforePipelineList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	pipelines, err := anorak_service.BeforePushPipelines(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, pipelines)
}

// TakeOverPublishBeforePush has the agent before each push run as you
func TakeOverPublishBeforePush(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/before-push/take-over repository repoTakeOverPublishBeforePush
	// ---
	// summary: Have the agent before each push run as you
	// description: The choice stays as it is; from now on it runs as you, with your engine sign-in. For when the person
	//   it ran as can't any more (an attempt held with runs_as).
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
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	s, err := anorak_service.TakeOverBeforePush(ctx, ctx.Doer, ctx.Repo.Repository)
	writePublishState(ctx, s, err, http.StatusOK)
}

// SkipPublishAttempt lets the commit the agent is checking go without its answer
func SkipPublishAttempt(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/attempts/skip repository repoSkipPublishAttempt
	// ---
	// summary: Let the commit the agent is checking go without its answer
	// description: For that attempt (ref and attempt, from the publish state's attempts) and its commit only. Its run
	//   is cancelled. 409 stale when the attempt changed meanwhile, not_running when it isn't running.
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
	//     "$ref": "#/definitions/PublishAttemptOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	publishAttempt(ctx, anorak_service.SkipAttempt)
}

// PushPublishAttemptAnyway pushes a held commit anyway
func PushPublishAttemptAnyway(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/attempts/push-anyway repository repoPushPublishAttemptAnyway
	// ---
	// summary: Push a held commit anyway
	// description: For that attempt and its commit only; the next commit gets its own attempt. 409 stale when the
	//   attempt changed meanwhile, not_held when it isn't held.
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
	//     "$ref": "#/definitions/PublishAttemptOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	publishAttempt(ctx, anorak_service.PushAnyway)
}

// CheckPublishAttemptAgain has the agent check a held commit again
func CheckPublishAttemptAgain(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/attempts/check-again repository repoCheckPublishAttemptAgain
	// ---
	// summary: Have the agent check a held commit again
	// description: A new attempt on the held commit, also when only Push now pushes. 409 stale when the attempt changed
	//   meanwhile, not_held when it isn't held.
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
	//     "$ref": "#/definitions/PublishAttemptOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	publishAttempt(ctx, anorak_service.CheckAgain)
}

func publishAttempt(ctx *context.APIContext, do func(gocontext.Context, *user_model.User, *repo_model.Repository, api.PublishAttemptOption) (*api.PublishState, error)) {
	opt, ok := decodeAgentBody[api.PublishAttemptOption](ctx)
	if !ok {
		return
	}
	s, err := do(ctx, ctx.Doer, ctx.Repo.Repository, *opt)
	writePublishState(ctx, s, err, http.StatusOK)
}
