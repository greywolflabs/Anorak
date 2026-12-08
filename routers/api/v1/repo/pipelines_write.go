// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// CreatePipeline creates a pipeline in the repo.
func CreatePipeline(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines repository repoCreatePipeline
	// ---
	// summary: Create a pipeline, as a repository admin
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
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/CreatePipelineOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/Pipeline"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	raw, ok := decodeAgentBody[map[string]json.Value](ctx)
	if !ok {
		return
	}
	p, err := anorak_service.APICreatePipeline(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, *raw)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, p)
}

// DeletePipeline deletes one of the repo's pipelines.
func DeletePipeline(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/{id} repository repoDeletePipeline
	// ---
	// summary: Delete a pipeline with its history, as a repository admin; its runs stay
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
	//   description: the pipeline version the delete is made at, refused with 409 once it moved; the current one when left out
	//   type: integer
	//   format: int64
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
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
	if err := anorak_service.APIDeletePipeline(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id, version); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// RerunPipelineRun re-runs one of the repo's pipeline runs.
func RerunPipelineRun(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/runs/{run_id}/rerun repository repoRerunPipelineRun
	// ---
	// summary: Start a new run with an ended run's commits, file and params, as Re-run on its Actions run page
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
	//   "201":
	//     "$ref": "#/responses/PipelineRunStarted"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "run_id"); ok {
		started, err := anorak_service.APIRerunPipelineRun(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id)
		if err != nil {
			writeAgentError(ctx, err)
			return
		}
		ctx.JSON(http.StatusCreated, started)
	}
}

// CancelPipelineRun cancels one of the repo's pipeline runs.
func CancelPipelineRun(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/runs/{run_id}/cancel repository repoCancelPipelineRun
	// ---
	// summary: Cancel a run and its Actions runs, as Cancel on its Actions run page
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
	//   "409":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "run_id"); ok {
		run, err := anorak_service.APICancelPipelineRun(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id)
		writePipelineAnswer(ctx, run, err)
	}
}

// ApprovePipelineRun approves one of the repo's pipeline runs waiting for approval.
func ApprovePipelineRun(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/runs/{run_id}/approve repository repoApprovePipelineRun
	// ---
	// summary: Approve an outsider's run waiting for approval, as Approve on its Actions run page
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
	//   "409":
	//     "$ref": "#/responses/AgentError"

	if id, ok := pipelineID(ctx, "run_id"); ok {
		run, err := anorak_service.APIApprovePipelineRun(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, id)
		writePipelineAnswer(ctx, run, err)
	}
}
