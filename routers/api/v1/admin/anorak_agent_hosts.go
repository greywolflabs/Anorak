// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/routers/api/v1/shared"
	"gitea.dev/services/context"
)

var instanceHosts = anorak_model.HostScope{Level: anorak_model.HostLevelInstance}

// ListAgentHosts lists the instance's agent hosts
func ListAgentHosts(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/hosts admin adminListAgentHosts
	// ---
	// summary: List the instance's agent hosts
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunnerList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListAgentHosts(ctx, instanceHosts)
}

// DeleteAgentHost removes one of the instance's agent hosts
func DeleteAgentHost(ctx *context.APIContext) {
	// swagger:operation DELETE /admin/agents/hosts/{host_id} admin adminDeleteAgentHost
	// ---
	// summary: Remove one of the instance's agent hosts
	// description: Removing a host retires it. It takes no new work and the turns it runs stop, while queued turns wait for the repo's next host. It saves its people's work on the server and removes what it holds, then the server deletes it. Answers the host with its retirement, and removing it again answers the same retirement.
	// produces:
	// - application/json
	// parameters:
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
	shared.DeleteAgentHost(ctx, instanceHosts)
}

// ListAgentHostTokens lists the instance's unused agent host registration tokens
func ListAgentHostTokens(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/hosts/registration-tokens admin adminListAgentHostTokens
	// ---
	// summary: List the instance's agent host registration tokens that can still register a host
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunnerRegistrationTokenList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListAgentHostTokens(ctx, instanceHosts)
}

// CreateAgentHostToken creates a single-use agent host registration token
func CreateAgentHostToken(ctx *context.APIContext) {
	// swagger:operation POST /admin/agents/hosts/registration-tokens admin adminCreateAgentHostToken
	// ---
	// summary: Create a single-use token that registers one agent host for the instance
	// description: The token is returned only in this response, and expires after an hour.
	// produces:
	// - application/json
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentRunnerRegistrationToken"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	shared.CreateAgentHostToken(ctx, instanceHosts)
}

// DeleteAgentHostToken revokes one of the instance's unused agent host registration tokens
func DeleteAgentHostToken(ctx *context.APIContext) {
	// swagger:operation DELETE /admin/agents/hosts/registration-tokens/{token_id} admin adminDeleteAgentHostToken
	// ---
	// summary: Revoke an unused agent host registration token
	// produces:
	// - application/json
	// parameters:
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
	shared.DeleteAgentHostToken(ctx, instanceHosts)
}

// GetAgentHost shows any agent host, with where its retirement stands while it retires
func GetAgentHost(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/hosts/{host_id} admin adminGetAgentHostByID
	// ---
	// summary: Get any agent host
	// description: A retiring host also shows where its retirement stands and what it waits for.
	// produces:
	// - application/json
	// parameters:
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
	shared.GetAgentHost(ctx, shared.AnyHost)
}

// ListAgentHostRetirementRecords lists what an agent host of any level holds or held while retiring that isn't saved or removed yet
func ListAgentHostRetirementRecords(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/hosts/{host_id}/retirement/records admin adminListAgentHostRetirementRecords
	// ---
	// summary: List what a retiring agent host holds or held that isn't saved or removed yet
	// description: Each record as the host last reported it, with its blocker and the state of the save of its work. An active host has none.
	// produces:
	// - application/json
	// parameters:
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
	shared.ListAgentHostRetirementRecords(ctx, shared.AnyHost)
}

// ListOrphanedAgentHosts lists the retiring agent hosts whose organization or repository is gone
func ListOrphanedAgentHosts(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/hosts/orphaned admin adminListOrphanedAgentHosts
	// ---
	// summary: List the retiring agent hosts whose organization or repository is gone
	// description: No other page lists them. Their retirement goes on; site admins can see where it stands.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentRunnerList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	shared.ListOrphanedAgentHosts(ctx)
}

// ForgetAgentHost gives up the retirement of a retiring agent host of any level, and deletes it
func ForgetAgentHost(ctx *context.APIContext) {
	// swagger:operation POST /admin/agents/hosts/{host_id}/forget admin adminForgetAgentHost
	// ---
	// summary: Forget a retiring agent host of any level
	// description: The server stops waiting for its retirement and deletes it at once. Saves of its work not uploaded yet are cancelled and that work is lost; completed saves stay. What is left on the machine is its admin's to clean up. Only a retiring host is forgotten, under the retirement it shows.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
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
	shared.ForgetAgentHost(ctx, shared.AnyHost)
}

// SetAgentHostKeepSessions turns an agent host's kept sessions switch on or off
func SetAgentHostKeepSessions(ctx *context.APIContext) {
	// swagger:operation PUT /admin/agents/hosts/{host_id}/keep-sessions admin adminSetAgentHostKeepSessions
	// ---
	// summary: Turn an agent host's kept sessions switch on or off
	// description: The switch on the host's page, whether the host continues each task's agent session from its next turn, for everyone on it, with no restart. The host's own file wins when it says keep_sessions true or false, and a host older than the switch ignores it; the answer's keep_sessions says what applies. A retiring host has no switch.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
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
	shared.SetAgentHostKeepSessions(ctx, shared.AnyHost)
}
