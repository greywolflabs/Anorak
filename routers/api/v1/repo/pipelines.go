// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The pipelines API, specified in docs/anorak/agents.md ("Pipelines over REST"): the pipeline tools' answers and
// changes, as the token's user. Its routes need Code read, whether or not agents are on.

func pipelineID(ctx *context.APIContext, param string) (int64, bool) {
	id := ctx.PathParamInt64(param)
	if id <= 0 {
		ctx.APIErrorNotFound()
		return 0, false
	}
	return id, true
}

// pipelineVersion is the version query parameter a change is made at, when given.
func pipelineVersion(ctx *context.APIContext) (optional.Option[int64], bool) {
	s := ctx.FormString("version")
	if s == "" {
		return optional.None[int64](), true
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "version must be a pipeline version"})
		return optional.None[int64](), false
	}
	return optional.Some(v), true
}

func writePipelineAnswer[T any](ctx *context.APIContext, v *T, err error) {
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, v)
}

// ListPipelines lists the repo's pipelines.
func ListPipelines(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines repository repoListPipelines
	// ---
	// summary: List the repository's pipelines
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
	//     "$ref": "#/responses/PipelineList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"

	list, err := anorak_service.APIPipelines(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission)
	writePipelineAnswer(ctx, list, err)
}

// GetPipeline reads one of the repo's pipelines.
func GetPipeline(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/{id} repository repoGetPipeline
	// ---
	// summary: Get a pipeline with its triggers' settings and its last changes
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
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "id"); ok {
		p, err := anorak_service.APIPipeline(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id)
		writePipelineAnswer(ctx, p, err)
	}
}

// ListPipelineRuns lists a pipeline's latest runs.
func ListPipelineRuns(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/{id}/runs repository repoListPipelineRuns
	// ---
	// summary: List a pipeline's latest runs, newest first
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
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: limit
	//   in: query
	//   description: how many, 10 by default and at most 50
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineRunList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "id"); ok {
		list, err := anorak_service.APIPipelineRuns(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, ctx.FormInt("limit"))
		writePipelineAnswer(ctx, list, err)
	}
}

// GetPipelineRun reads one of the repo's pipeline runs.
func GetPipelineRun(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/runs/{run_id} repository repoGetPipelineRun
	// ---
	// summary: Get a pipeline run with its stages and Actions jobs, and failed jobs' last log lines for Actions readers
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
	// - name: run_id
	//   in: path
	//   description: id of the run
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineRunDetail"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "run_id"); ok {
		run, err := anorak_service.APIPipelineRun(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id)
		writePipelineAnswer(ctx, run, err)
	}
}

// AddPipelineTrigger adds a trigger to a pipeline.
func AddPipelineTrigger(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/{id}/triggers repository repoAddPipelineTrigger
	// ---
	// summary: Add a trigger of a type the pipeline doesn't have yet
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
	// - name: id
	//   in: path
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: version
	//   in: query
	//   description: the pipeline version the change is made at, refused with 409 once it moved; the current one when left out
	//   type: integer
	//   format: int64
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/AddPipelineTriggerOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	id, ok := pipelineID(ctx, "id")
	if !ok {
		return
	}
	version, ok := pipelineVersion(ctx)
	if !ok {
		return
	}
	add, ok := decodeAgentBody[agent.PipelineTriggerAddition](ctx)
	if !ok {
		return
	}
	p, err := anorak_service.APIAddPipelineTrigger(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, *add, version)
	writePipelineAnswer(ctx, p, err)
}

// UpdatePipelineTrigger changes the settings of a pipeline's trigger.
func UpdatePipelineTrigger(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/pipelines/{id}/triggers/{type} repository repoUpdatePipelineTrigger
	// ---
	// summary: Change the settings of the pipeline's trigger of a type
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
	// - name: id
	//   in: path
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: type
	//   in: path
	//   description: the trigger's type, which is its id
	//   type: string
	//   required: true
	// - name: version
	//   in: query
	//   description: the pipeline version the change is made at, refused with 409 once it moved; the current one when left out
	//   type: integer
	//   format: int64
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/PipelineTriggerSettings"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	id, ok := pipelineID(ctx, "id")
	if !ok {
		return
	}
	version, ok := pipelineVersion(ctx)
	if !ok {
		return
	}
	settings, ok := decodeAgentBody[map[string]json.Value](ctx)
	if !ok {
		return
	}
	p, err := anorak_service.APIUpdatePipelineTrigger(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, ctx.PathParam("type"), *settings, version)
	writePipelineAnswer(ctx, p, err)
}

// RemovePipelineTrigger removes a pipeline's trigger.
func RemovePipelineTrigger(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/{id}/triggers/{type} repository repoRemovePipelineTrigger
	// ---
	// summary: Remove the pipeline's trigger of a type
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
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: type
	//   in: path
	//   description: the trigger's type, which is its id
	//   type: string
	//   required: true
	// - name: version
	//   in: query
	//   description: the pipeline version the change is made at, refused with 409 once it moved; the current one when left out
	//   type: integer
	//   format: int64
	// responses:
	//   "200":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	id, ok := pipelineID(ctx, "id")
	if !ok {
		return
	}
	version, ok := pipelineVersion(ctx)
	if !ok {
		return
	}
	p, err := anorak_service.APIRemovePipelineTrigger(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, ctx.PathParam("type"), version)
	writePipelineAnswer(ctx, p, err)
}

// UpdatePipeline changes a pipeline's own fields.
func UpdatePipeline(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/pipelines/{id} repository repoUpdatePipeline
	// ---
	// summary: Change a pipeline's name, enabled, source, cancel_older or params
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
	// - name: id
	//   in: path
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: version
	//   in: query
	//   description: the pipeline version the change is made at, refused with 409 once it moved; the current one when left out
	//   type: integer
	//   format: int64
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/UpdatePipelineOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	id, ok := pipelineID(ctx, "id")
	if !ok {
		return
	}
	version, ok := pipelineVersion(ctx)
	if !ok {
		return
	}
	fields, ok := decodeAgentBody[map[string]json.Value](ctx)
	if !ok {
		return
	}
	p, err := anorak_service.APIUpdatePipeline(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, *fields, version)
	writePipelineAnswer(ctx, p, err)
}

// GetPipelineRunPreview answers what a manual run of a pipeline would run now.
func GetPipelineRunPreview(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/{id}/run-preview repository repoGetPipelineRunPreview
	// ---
	// summary: Get the commits, pipelines and params a manual run of the pipeline would start with now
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
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: ref
	//   in: query
	//   description: a branch or tag of the repo, by its full or short name; the default branch when left out
	//   type: string
	// - name: ci_ref
	//   in: query
	//   description: a branch or tag of the pipeline repo; the pipeline's own when left out
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineRunPreview"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "id"); ok {
		p, err := anorak_service.APIPipelineRunPreview(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, ctx.FormString("ref"), ctx.FormString("ci_ref"))
		writePipelineAnswer(ctx, p, err)
	}
}

// RunPipeline starts a manual run of a pipeline.
func RunPipeline(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/{id}/runs repository repoRunPipeline
	// ---
	// summary: Run a pipeline by hand, as a debug run for a repository admin when it has no Manual trigger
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
	// - name: id
	//   in: path
	//   description: id of the pipeline
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   description: what to run; send {} to run the pipeline's defaults on the default branch
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/RunPipelineOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/PipelineRunStarted"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "500":
	//     "$ref": "#/responses/AgentError"

	id, ok := pipelineID(ctx, "id")
	if !ok {
		return
	}
	opts, ok := decodeAgentBody[api.RunPipelineOption](ctx)
	if !ok {
		return
	}
	started, err := anorak_service.APIRunPipeline(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, *opts)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, started)
}
