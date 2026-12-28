// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	"gitea.dev/modules/anorak/secretscan"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Publishing a repository to GitHub, GitLab or Bitbucket over the API (issue 1598, rule 15):
// for repository admins; an agent's own token can only read it.

func writePublishState(ctx *context.APIContext, s *api.PublishState, err error, status int) {
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(status, s)
}

// GetPublish gets where the repository is published and how its pushes are going
func GetPublish(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/publish repository repoGetPublish
	// ---
	// summary: Get where the repository is published and how its pushes are going
	// description: For repository admins. Published is false when it isn't published.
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
	s, err := anorak_service.GetPublishState(ctx, ctx.Doer, ctx.Repo.Repository)
	writePublishState(ctx, s, err, http.StatusOK)
}

// GetPublishOwners lists the hosts the repository can be published to and who under, with your sign-in
func GetPublishOwners(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/publish/owners repository repoGetPublishOwners
	// ---
	// summary: List where the repository can be published, and who under
	// description: The hosts you can publish with (GitHub with the repository's own sign-in or yours, each GitLab
	//   and Bitbucket you are signed in to), and for one of them the sign-in Anorak would publish with, its login and
	//   its organizations, the groups it can make projects in, or its Bitbucket workspaces. Another owner can be
	//   given; the host decides when the repository is made.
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
	// - name: host
	//   in: query
	//   description: github, gitlab or bitbucket; the first host when empty
	//   type: string
	// - name: base_url
	//   in: query
	//   description: a self-hosted GitLab's address, as under Settings → Git hosts
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishOwners"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	owners, err := anorak_service.PublishOwners(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormTrim("host"), ctx.FormTrim("base_url"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, owners)
}

// CheckPublishTarget checks whether the repository can be published to a place on a host
func CheckPublishTarget(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/publish/target repository repoCheckPublishTarget
	// ---
	// summary: Check whether the repository can be published to a place on GitHub, a GitLab or Bitbucket
	// description: A new repository, or an existing one that is empty or already has this repository's history, and
	//   that no other Anorak repository or push mirror writes to. For a new Bitbucket repository it also lists the
	//   workspace's projects it can go in (projects_unread when Bitbucket wouldn't let the sign-in read them).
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
	// - name: host_owner
	//   in: query
	//   description: the user, organization, group or Bitbucket workspace on the host
	//   type: string
	//   required: true
	// - name: host_name
	//   in: query
	//   description: the repository's name on the host
	//   type: string
	//   required: true
	// - name: host
	//   in: query
	//   description: github (the default), gitlab or bitbucket
	//   type: string
	// - name: base_url
	//   in: query
	//   description: a self-hosted GitLab's address, as under Settings → Git hosts
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishTarget"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	target, err := anorak_service.CheckPublishTarget(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormTrim("host"), ctx.FormTrim("base_url"), ctx.FormString("host_owner"), ctx.FormString("host_name"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, target)
}

// CreatePublish publishes the repository to GitHub, GitLab or Bitbucket
func CreatePublish(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish repository repoCreatePublish
	// ---
	// summary: Publish the repository to GitHub, GitLab or Bitbucket
	// description: Makes the repository on the host when it is new and queues the first push, which runs in the
	//   background. Also Publish again, after a pause that needs a new sign-in or place.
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
	//     "$ref": "#/definitions/PublishOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.PublishOption](ctx)
	if !ok {
		return
	}
	s, err := anorak_service.Publish(ctx, ctx.Doer, ctx.Repo.Repository, *opt)
	writePublishState(ctx, s, err, http.StatusCreated)
}

// ChangePublish changes how the published repository keeps up to date
func ChangePublish(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/publish repository repoChangePublish
	// ---
	// summary: Change how the published repository keeps up to date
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
	//     "$ref": "#/definitions/PublishChangeOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.PublishChangeOption](ctx)
	if !ok {
		return
	}
	s, err := anorak_service.ChangePublish(ctx, ctx.Doer, ctx.Repo.Repository, opt.Sync, opt.BeforePush)
	writePublishState(ctx, s, err, http.StatusOK)
}

// PushPublish pushes the published repository now
func PushPublish(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/push repository repoPushPublish
	// ---
	// summary: Push the published repository now
	// description: Ends a pause a push can end. skip_check pushes once without the public check, only when the
	//   check couldn't run.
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
	//     "$ref": "#/definitions/PublishPushOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.PublishPushOption](ctx)
	if !ok {
		return
	}
	s, err := anorak_service.PushNow(ctx, ctx.Doer, ctx.Repo.Repository, opt.SkipCheck)
	writePublishState(ctx, s, err, http.StatusOK)
}

// MarkPublishNotSecret marks one public check finding as not a secret
func MarkPublishNotSecret(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/not-secret repository repoMarkPublishNotSecret
	// ---
	// summary: Mark one public check finding as not a secret
	// description: It holds for that rule, file, line and commit only. Push now afterwards.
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
	//     "$ref": "#/definitions/PublishNotSecretOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	opt, ok := decodeAgentBody[api.PublishNotSecretOption](ctx)
	if !ok {
		return
	}
	f := secretscan.Finding{Rule: opt.Rule, Path: opt.Path, Line: opt.Line, Commit: opt.Commit}
	s, err := anorak_service.MarkNotSecret(ctx, ctx.Doer, ctx.Repo.Repository, f)
	writePublishState(ctx, s, err, http.StatusOK)
}

// BringInPublish brings the host's commits on a branch into Anorak
func BringInPublish(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/bring-in repository repoBringInPublish
	// ---
	// summary: Bring the host's commits on a branch into Anorak
	// description: For a branch the publish state lists while it is paused because the host has commits Anorak
	//   doesn't. Merges the host's commit (theirs, or the one the state shows) into Anorak's branch as you, through
	//   Anorak's own push path; then pushing carries on. When it can't merge cleanly, or branch protection doesn't let
	//   you push, nothing changes and the branch's not_merged says why.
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
	//     "$ref": "#/definitions/PublishBringInOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PublishState"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.PublishBringInOption](ctx)
	if !ok {
		return
	}
	s, err := anorak_service.BringInPublished(ctx, ctx.Doer, ctx.Repo.Repository, opt.Branch, opt.Theirs)
	writePublishState(ctx, s, err, http.StatusOK)
}

// TakeOverPublish takes pushing over with your own sign-in
func TakeOverPublish(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/publish/take-over repository repoTakeOverPublish
	// ---
	// summary: Push with your own sign-in from now on
	// description: When pushing paused because the sign-in that pushed stopped working or its owner can't publish any
	//   more (take_over_allowed). The repository's own sign-in still pushes first when it has one; else your account
	//   sign-in, checked with the host now. You become the publisher.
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
	s, err := anorak_service.TakeOverPublish(ctx, ctx.Doer, ctx.Repo.Repository)
	writePublishState(ctx, s, err, http.StatusOK)
}

// DeletePublish stops publishing the repository
func DeletePublish(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/publish repository repoDeletePublish
	// ---
	// summary: Stop publishing the repository
	// description: Anorak stops pushing; the repository on the host stays as it is.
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
	if err := anorak_service.StopPublishing(ctx, ctx.Doer, ctx.Repo.Repository); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
