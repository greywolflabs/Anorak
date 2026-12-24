// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/routers/api/v1/shared"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func agentHostScope(ctx *context.APIContext) anorak_model.HostScope {
	return anorak_model.HostScope{Level: anorak_model.HostLevelRepo, RepoID: ctx.Repo.Repository.ID}
}

// ListAgentHosts lists a repository's agent hosts
func ListAgentHosts(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/hosts repository repoListAgentHosts
	// ---
	// summary: List a repository's agent hosts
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
	//     "$ref": "#/responses/AgentRunnerList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListAgentHosts(ctx, agentHostScope(ctx))
}

// DeleteAgentHost removes one of a repository's agent hosts
func DeleteAgentHost(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/hosts/{host_id} repository repoDeleteAgentHost
	// ---
	// summary: Remove one of a repository's agent hosts
	// description: Removing a host retires it. It takes no new work and the turns it runs stop, while queued turns wait for the repo's next host. It saves its people's work on the server and removes what it holds, then the server deletes it. Answers the host with its retirement, and removing it again answers the same retirement.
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
	// - name: host_id
	//   in: path
	//   description: id of the agent host
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "202":
	//     "$ref": "#/responses/AgentRunner"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.DeleteAgentHost(ctx, agentHostScope(ctx))
}

// ListAgentHostTokens lists a repository's unused agent host registration tokens
func ListAgentHostTokens(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/hosts/registration-tokens repository repoListAgentHostTokens
	// ---
	// summary: List a repository's agent host registration tokens that can still register a host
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
	//     "$ref": "#/responses/AgentRunnerRegistrationTokenList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListAgentHostTokens(ctx, agentHostScope(ctx))
}

// CreateAgentHostToken creates a single-use agent host registration token
func CreateAgentHostToken(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/hosts/registration-tokens repository repoCreateAgentHostToken
	// ---
	// summary: Create a single-use token that registers one agent host for the repository
	// description: The token is returned only in this response, and expires after an hour.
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
	//   "201":
	//     "$ref": "#/responses/AgentRunnerRegistrationToken"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	shared.CreateAgentHostToken(ctx, agentHostScope(ctx))
}

// DeleteAgentHostToken revokes one of a repository's unused agent host registration tokens
func DeleteAgentHostToken(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/hosts/registration-tokens/{token_id} repository repoDeleteAgentHostToken
	// ---
	// summary: Revoke an unused agent host registration token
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
	// - name: token_id
	//   in: path
	//   description: id of the registration token
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.DeleteAgentHostToken(ctx, agentHostScope(ctx))
}

// GetAgentRepoHost gets the agent host a repository's agents run on
func GetAgentRepoHost(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/host repository repoGetAgentHost
	// ---
	// summary: Get the agent host a repository's agents run on, and the hosts it may use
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
	//     "$ref": "#/responses/AgentRepoHost"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	writeAgentRepoHost(ctx)
}

// SetAgentRepoHost picks the agent host a repository's agents run on
func SetAgentRepoHost(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/host repository repoSetAgentHost
	// ---
	// summary: Pick the agent host a repository's agents run on
	// description: Only a host of the instance, of the repository's organization or of the repository itself, or, with
	//   runs_in personal on a multi-user install, each person's own container. Turns running on the previous host are
	//   stopped and get new attempts on the new one.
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
	//     "$ref": "#/definitions/SetAgentRepoHostOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRepoHost"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.SetAgentRepoHostOption](ctx)
	if !ok {
		return
	}
	var err error
	switch string(opt.RunsIn) {
	case anorak_model.RunsInPersonal:
		err = anorak_service.SetRepoRunsPersonal(ctx, ctx.Repo.Repository)
	case "", anorak_model.RunsInHost:
		err = anorak_service.SetRepoAgentHost(ctx, ctx.Repo.Repository, opt.HostID)
	default:
		err = anorak_service.ErrBadRunsIn
	}
	if err != nil {
		shared.WriteAgentError(ctx, err)
		return
	}
	writeAgentRepoHost(ctx)
}

func writeAgentRepoHost(ctx *context.APIContext) {
	host, err := anorak_service.RepoAgentHost(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	usable, err := anorak_service.UsableAgentHosts(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	personal, err := anorak_service.RepoRunsPersonal(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := &api.AgentRepoHost{RunsIn: util.Iif(personal, api.AgentRunsInPersonal, api.AgentRunsInHost), Usable: make([]*api.AgentRunner, 0, len(usable))}
	if host != nil {
		out.Host = shared.ToAgentHost(host)
	}
	for _, h := range usable {
		out.Usable = append(out.Usable, shared.ToAgentHost(h))
	}
	ctx.JSON(http.StatusOK, out)
}

// GetAgentHost shows one of a repository's agent hosts, with where its retirement stands while it retires
func GetAgentHost(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/hosts/{host_id} repository repoGetAgentHostByID
	// ---
	// summary: Get one of a repository's agent hosts
	// description: A retiring host also shows where its retirement stands and what it waits for.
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
	// - name: host_id
	//   in: path
	//   description: id of the agent host
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunner"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.GetAgentHost(ctx, shared.ScopedHosts(agentHostScope(ctx)))
}

// ListAgentHostRetirementRecords lists what a repository's agent hosts holds or held while retiring that isn't saved or removed yet
func ListAgentHostRetirementRecords(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/hosts/{host_id}/retirement/records repository repoListAgentHostRetirementRecords
	// ---
	// summary: List what a retiring agent host holds or held that isn't saved or removed yet
	// description: Each record as the host last reported it, with its blocker and the state of the save of its work. An active host has none.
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
	// - name: host_id
	//   in: path
	//   description: id of the agent host
	//   type: integer
	//   format: int64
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
	//     "$ref": "#/responses/AgentRunnerRetirementRecordList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListAgentHostRetirementRecords(ctx, shared.ScopedHosts(agentHostScope(ctx)))
}

// ForgetAgentHost gives up the retirement of one of a repository's retiring agent hosts, and deletes it
func ForgetAgentHost(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/hosts/{host_id}/forget repository repoForgetAgentHost
	// ---
	// summary: Forget one of a repository's retiring agent hosts
	// description: The server stops waiting for its retirement and deletes it at once. Saves of its work not uploaded yet are cancelled and that work is lost; completed saves stay. What is left on the machine is its admin's to clean up. Only a retiring host is forgotten, under the retirement it shows.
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
	// - name: host_id
	//   in: path
	//   description: id of the agent host
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/ForgetAgentRunnerOption"
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	shared.ForgetAgentHost(ctx, shared.ScopedHosts(agentHostScope(ctx)))
}

// SetAgentHostKeepSessions turns one of a repository's agent hosts' kept sessions switch on or off
func SetAgentHostKeepSessions(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/hosts/{host_id}/keep-sessions repository repoSetAgentHostKeepSessions
	// ---
	// summary: Turn one of a repository's agent hosts' kept sessions switch on or off
	// description: The switch on the host's page, whether the host continues each task's agent session from its next turn, for everyone on it, with no restart. The host's own file wins when it says keep_sessions true or false, and a host older than the switch ignores it; the answer's keep_sessions says what applies. A retiring host has no switch.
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
	// - name: host_id
	//   in: path
	//   description: id of the agent host
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/SetAgentRunnerKeepSessionsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunner"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	shared.SetAgentHostKeepSessions(ctx, shared.ScopedHosts(agentHostScope(ctx)))
}
