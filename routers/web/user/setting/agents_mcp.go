// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"html/template"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Settings → Agents → MCP connections: a person's own sign-ins to MCP servers
//.

// mcpFlowsKey holds the person's unfinished sign-ins in their session, which lives on the server.
const mcpFlowsKey = "anorak_mcp_flows"

// agentsMCPTexts are the texts the MCP connections card shows, each under agents.mcp.<name>.
var agentsMCPTexts = []string{
	"connected", "needs_reconnecting", "not_connected", "connect", "reconnect", "disconnect", "connected_ago",
	"last_used", "never_used", "through_app", "own_app", "in_repos", "listed_in", "for_pipelines", "needs_app",
	"needs_app_connect", "filter", "showing", "none", "no_repo_servers", "add", "add_title", "address", "address_help",
	"name", "optional", "name_help", "advanced", "client_id", "client_id_placeholder", "client_secret",
	"client_secret_placeholder", "callback", "callback_unknown", "needs_client", "cancel", "checking", "disconnect_header",
	"disconnect_body", "replace_header", "replace_connect", "privacy", "loading", "load_failed", "used_by_1", "used_by_n",
	"used_by_unknown", "use_in_chat",
}

func mcpTexts(ctx *context.Context) map[string]string {
	texts := make(map[string]string, len(agentsMCPTexts))
	for _, name := range agentsMCPTexts {
		texts[name] = ctx.Locale.TrString("agents.mcp." + name)
	}
	return texts
}

// AgentsMCP is the person's connections, for the card to show after a change.
func AgentsMCP(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	views, err := anorak_service.ListMCPConnectionViews(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("ListMCPConnectionViews", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"connections": views})
}

// AgentsMCPServers is the sign-in: person servers of the person's pipeline repos, filtered.
func AgentsMCPServers(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	servers, total, err := anorak_service.ListMCPRepoServers(ctx, ctx.Doer, ctx.FormString("q"), anorak_service.MaxMCPRepoServersShown)
	if err != nil {
		ctx.ServerError("ListMCPRepoServers", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"servers": servers, "total": total})
}

// mcpError answers a failed sign-in step: the person's own words for an MCPSignInError, else a logged server error.
func mcpError(ctx *context.Context, err error) {
	if se, ok := errors.AsType[*anorak_service.MCPSignInError](err); ok {
		ctx.JSONError(se.Message)
		return
	}
	ctx.ServerError("MCP sign-in", err)
}

// AgentsMCPDiscoverPost finds an address's sign-in, for the Add by address dialog to show the return address.
func AgentsMCPDiscoverPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	d, err := anorak_service.DiscoverMCPServer(ctx, ctx.FormString("url"))
	if err != nil {
		mcpError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, d)
}

func loadMCPFlows(ctx *context.Context) []*anorak_service.MCPFlow {
	var flows []*anorak_service.MCPFlow
	if s, ok := ctx.Session.Get(mcpFlowsKey).(string); ok {
		if err := json.Unmarshal([]byte(s), &flows); err != nil {
			return nil
		}
	}
	return slices.DeleteFunc(flows, func(f *anorak_service.MCPFlow) bool { return f.Expired() })
}

func saveMCPFlows(ctx *context.Context, flows []*anorak_service.MCPFlow) error {
	b, err := json.Marshal(flows)
	if err != nil {
		return err
	}
	return ctx.Session.Set(mcpFlowsKey, string(b))
}

// AgentsMCPConnectPost starts a sign-in and answers the provider's page to send the browser to.
func AgentsMCPConnectPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	redirect, flow, err := anorak_service.StartMCPConnect(ctx, ctx.Doer, anorak_service.MCPConnectRequest{
		URL: ctx.FormString("url"), Name: ctx.FormString("name"), ClientID: ctx.FormString("client_id"),
		ClientSecret: ctx.FormString("client_secret"), CIRepoID: ctx.FormInt64("ci_repo_id"), Server: ctx.FormString("server"),
		CodeRepoID: ctx.FormInt64("code_repo_id"), ReturnTo: ctx.FormString("return_to"), Replace: ctx.FormString("replace"),
	})
	if re, ok := errors.AsType[*anorak_service.MCPReplaceError](err); ok {
		ctx.JSON(http.StatusConflict, map[string]any{"replace": re.Message, "replace_token": re.Token})
		return
	} else if err != nil {
		mcpError(ctx, err)
		return
	}
	flows := loadMCPFlows(ctx)
	if over := len(flows) + 1 - anorak_service.MaxMCPPendingFlows; over > 0 {
		flows = flows[over:]
	}
	if err := saveMCPFlows(ctx, append(flows, flow)); err != nil {
		ctx.ServerError("saveMCPFlows", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"redirect": redirect})
}

// AgentsMCPCallback is where the provider sends the browser back. The sign-in leaves the session, and the connection
// takes only the sign-in it's waiting for, so a code is used once.
func AgentsMCPCallback(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	key, state := ctx.PathParam("key"), ctx.FormString("state")
	flows := loadMCPFlows(ctx)
	i := slices.IndexFunc(flows, func(f *anorak_service.MCPFlow) bool { return state != "" && f.State == state })
	if !anorak_service.IsMCPIssuerKey(key) || i < 0 {
		ctx.Flash.Error(ctx.Tr("agents.mcp.callback_unknown_flow"))
		ctx.Redirect(anorak_service.SafeMCPReturnTo(""))
		return
	}
	flow := flows[i]
	if err := saveMCPFlows(ctx, slices.Delete(flows, i, i+1)); err != nil {
		ctx.ServerError("saveMCPFlows", err)
		return
	}
	err := anorak_service.FinishMCPConnect(ctx, ctx.Doer, flow, key, ctx.Req.URL.Query())
	se, isSignIn := errors.AsType[*anorak_service.MCPSignInError](err)
	switch {
	case isSignIn:
		log.Info("MCP sign-in of user %d to %s didn't finish: %s", ctx.Doer.ID, anorak_service.MCPLogURL(flow.URL), se.Message)
		ctx.Flash.Error(template.HTMLEscapeString(util.EllipsisDisplayString(se.Message, 300))) // a cookie, rendered as HTML
	case err != nil:
		ctx.ServerError("FinishMCPConnect", err)
		return
	default:
		anorak_service.ForgetMCPRepoServers(ctx.Doer.ID)
		ctx.Flash.Success(ctx.Tr("agents.mcp.connected_flash", flow.Name))
	}
	ctx.Redirect(flow.ReturnTo)
}

// AgentsMCPDisconnectPost signs out at the provider when it can, then forgets the sign-in.
func AgentsMCPDisconnectPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	if err := anorak_service.DisconnectMCP(ctx, ctx.Doer, ctx.PathParamInt64("id")); errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("DisconnectMCP", err)
		return
	}
	anorak_service.ForgetMCPRepoServers(ctx.Doer.ID)
	ctx.JSONOK()
}

// AgentsMCPChatPost switches whether the person's chat tasks use one of their connections, by the form's on.
func AgentsMCPChatPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	ok, err := anorak_model.SetMCPConnectionChatOff(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"), !ctx.FormBool("on"))
	if err != nil {
		ctx.ServerError("SetMCPConnectionChatOff", err)
		return
	}
	if !ok {
		ctx.JSONErrorNotFound()
		return
	}
	ctx.JSONOK()
}

// AgentsMCPNeedDismissPost takes a node that needed one of the person's connections off their Home.
func AgentsMCPNeedDismissPost(ctx *context.Context) {
	ok, err := anorak_service.DismissMCPConnectNeed(ctx, ctx.Doer, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerError("DismissMCPConnectNeed", err)
		return
	}
	if !ok {
		ctx.JSONErrorNotFound()
		return
	}
	ctx.JSONOK()
}

// AgentsMCPClientDocument is Anorak's client ID metadata document for one issuer, which the provider fetches.
func AgentsMCPClientDocument(ctx *context.Context) {
	doc := anorak_service.MCPClientDocument(ctx.PathParam("key"))
	if doc == nil {
		ctx.NotFound(nil)
		return
	}
	ctx.JSON(http.StatusOK, doc)
}
