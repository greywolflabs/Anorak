// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	actions_model "gitea.dev/models/actions"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/utils"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
	issue_service "gitea.dev/services/issue"
)

// The everyday and pipeline pages Gitea has no API for.

// LoadRepoLabelTemplate adds a label template's labels to the repository.
func LoadRepoLabelTemplate(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/labels/templates/{name} issue issueLoadLabelTemplate
	// ---
	// summary: Add a label template's labels to the repository, leaving out those whose name it already has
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
	// - name: name
	//   in: path
	//   description: the template, as GET /label/templates lists it
	//   type: string
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/LabelList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	labels, err := anorak_service.LoadLabelTemplate(ctx, ctx.Repo.Repository.ID, 0, ctx.PathParam("name"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, convert.ToLabelList(labels, ctx.Repo.Repository, nil))
}

// GenerateReleaseNotes builds release notes from the pull requests merged since the previous tag.
func GenerateReleaseNotes(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/releases/generate-notes repository repoGenerateReleaseNotes
	// ---
	// summary: Build release notes from the pull requests merged since the previous tag, as the new release page does
	// description: It changes nothing; the notes go into a release with POST /releases.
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
	//     "$ref": "#/definitions/GenerateReleaseNotesOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/ReleaseNotes"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt := web.GetForm[*api.GenerateReleaseNotesOption](ctx)
	content, err := anorak_service.GenerateReleaseNotes(ctx, ctx.Repo.Repository, ctx.Repo.GitRepo, *opt, ctx.Locale)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, api.ReleaseNotes{Content: content})
}

// ListDeletedBranches lists the repository's deleted branches.
func ListDeletedBranches(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/deleted_branches repository repoListDeletedBranches
	// ---
	// summary: List the repository's deleted branches that can be restored, newest first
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
	// - name: page
	//   in: query
	//   description: page number of results to return (1-based)
	//   type: integer
	// - name: limit
	//   in: query
	//   description: page size of results
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/DeletedBranchList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	branches, total, err := anorak_service.DeletedBranchesOf(ctx, ctx.Repo.Repository, utils.GetListOptions(ctx))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.SetTotalCountHeader(total)
	ctx.JSON(http.StatusOK, branches)
}

// RestoreDeletedBranch makes a deleted branch again at the commit it had.
func RestoreDeletedBranch(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/deleted_branches/{id}/restore repository repoRestoreDeletedBranch
	// ---
	// summary: Restore a deleted branch at the commit it had, as the branches page does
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
	//   description: the deleted branch's id, from GET /deleted_branches
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/Branch"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	name, err := anorak_service.RestoreDeletedBranch(ctx, ctx.Doer, ctx.Repo.Repository, ctx.Repo.GitRepo, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	commit, err := ctx.Repo.GitRepo.GetBranchCommit(ctx, name)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, ctx.Repo.Repository.ID, name)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	br, err := convert.ToBranch(ctx, ctx.Repo.Repository, name, commit, rule, ctx.Doer, ctx.Repo.Permission.IsAdmin())
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusCreated, br)
}

// EditIssueTimeEstimate sets an issue's or pull request's time estimate.
func EditIssueTimeEstimate(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/time_estimate issue issueEditTimeEstimate
	// ---
	// summary: Set an issue's or pull request's time estimate, as its sidebar does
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
	//   description: index of the issue or pull request
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/EditTimeEstimateOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Issue"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	opt := web.GetForm[*api.EditTimeEstimateOption](ctx)
	if opt.Seconds < 0 {
		ctx.APIError(http.StatusUnprocessableEntity, "seconds can't be negative")
		return
	}
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return
	}
	if !issue.IsPoster(ctx.Doer.ID) && !ctx.Repo.Permission.CanWriteIssuesOrPulls(issue.IsPull) {
		ctx.APIError(http.StatusForbidden, "only the poster or a writer sets the time estimate")
		return
	}
	if issue.TimeEstimate != opt.Seconds {
		if err := issue_service.ChangeTimeEstimate(ctx, issue, ctx.Doer, opt.Seconds); err != nil {
			ctx.APIErrorInternal(err)
			return
		}
	}
	issue, err := issues_model.GetIssueByID(ctx, issue.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, convert.ToAPIIssue(ctx, ctx.Doer, issue))
}

// GetRepoWatchOptions answers how you watch the repository.
func GetRepoWatchOptions(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/subscription/options repository repoGetWatchOptions
	// ---
	// summary: Get how you watch the repository, as its Watch menu shows it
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
	//     "$ref": "#/responses/RepoWatchOptions"
	//   "404":
	//     "$ref": "#/responses/notFound"
	w, err := anorak_service.RepoWatchOf(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, w)
}

// SetRepoWatchOptions changes how you watch the repository.
func SetRepoWatchOptions(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/subscription/options repository repoSetWatchOptions
	// ---
	// summary: Watch the repository, take part only, ignore it, or watch the events you pick, as its Watch menu does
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
	//     "$ref": "#/definitions/RepoWatchOptions"
	// responses:
	//   "200":
	//     "$ref": "#/responses/RepoWatchOptions"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.SetRepoWatch(ctx, ctx.Doer, ctx.Repo.Repository, *web.GetForm[*api.RepoWatchOptions](ctx)); err != nil {
		writeAgentError(ctx, err)
		return
	}
	GetRepoWatchOptions(ctx)
}

// ApproveAllChecks approves every Actions run of a commit that waits for approval.
func ApproveAllChecks(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/actions/approve-all-checks repository repoApproveAllChecks
	// ---
	// summary: Approve every Actions run of a commit that waits for approval, as a pull request's Approve all does
	// description: Each run is approved as POST /actions/runs/{run}/approve approves it. With run_ids, the request is
	//   refused when the runs waiting now differ.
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
	//     "$ref": "#/definitions/ApproveChecksOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/WorkflowRunsList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	opt := web.GetForm[*api.ApproveChecksOption](ctx)
	ids, err := anorak_service.ApproveWaitingChecks(ctx, ctx.Repo.Repository, ctx.Doer, opt.CommitSHA, opt.RunIDs)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	out := api.ActionWorkflowRunsResponse{Entries: []*api.ActionWorkflowRun{}}
	for _, id := range ids {
		run, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, id)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		run.Repo = ctx.Repo.Repository
		converted, err := convert.ToActionWorkflowRun(ctx, run, nil, false)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		out.Entries = append(out.Entries, converted)
	}
	out.TotalCount = int64(len(out.Entries))
	ctx.JSON(http.StatusOK, out)
}
