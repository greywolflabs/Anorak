// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplSettingsAgents templates.TplName = "user/settings/agents"

// agentsTexts are the texts the Agents page's script shows, each under agents.connections.<name>.
var agentsTexts = []string{
	"connect", "reconnect", "disconnect", "connected", "not_connected", "subscription", "api_key", "checked",
	"builtin", "unnamed", "offline", "no_sign_in", "no_engines", "sign_in_to", "sign_out_of", "close",
	"disconnect_header", "disconnect_body", "no_hosts", "connect_label", "reconnect_label", "disconnect_label",
}

// repoLanding fills the Appearance page's choice of where repos open, for whom may use agents.
func repoLanding(ctx *context.Context) bool {
	if on, _ := ctx.Data["EnableAgentConnections"].(bool); !on {
		return true
	}
	code, err := anorak_model.RepoLandingIsCode(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("RepoLandingIsCode", err)
		return false
	}
	ctx.Data["RepoLandingCode"] = code
	return true
}

// RepoLandingPost saves where the repos whose agents the doer may run open: on AI or on Code.
func RepoLandingPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	v := ctx.FormString("repo_landing")
	if v != anorak_model.RepoLandingAI && v != anorak_model.RepoLandingCode {
		ctx.Flash.Error(ctx.Tr("invalid_data", util.EllipsisDisplayString(v, 40))) // the flash is a cookie
		ctx.Redirect(setting.AppSubURL + "/user/settings/appearance")
		return
	}
	if err := user_model.SetUserSetting(ctx, ctx.Doer.ID, anorak_model.SettingRepoLanding, v); err != nil {
		ctx.ServerError("SetUserSetting", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("settings.saved_successfully"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/appearance")
}

// mayConnectAgents answers for the doer who may not use agents as for a page that isn't there.
func mayConnectAgents(ctx *context.Context) bool {
	ok, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanConnectAgents", err)
		return false
	}
	if !ok {
		ctx.NotFound(nil)
	}
	return ok
}

// Agents is the doer's Settings → Agents page: the hosts that map them and their sign-in to each engine there, which
// they connect, reconnect and disconnect in a private terminal running the engine's own program
//.
func Agents(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	hosts, err := anorak_service.AgentConnections(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentConnections", err)
		return
	}
	texts := make(map[string]string, len(agentsTexts))
	for _, name := range agentsTexts {
		texts[name] = ctx.Locale.TrString("agents.connections." + name)
	}
	ctx.Data["Title"] = ctx.Tr("agents.connections.title")
	ctx.Data["PageIsSettingsAgents"] = true
	ctx.Data["AgentHosts"] = hosts
	ctx.Data["AgentsTexts"] = texts
	perms, err := anorak_service.AgentPermissionsOf(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentPermissionsOf", err)
		return
	}
	ctx.Data["AgentPermissionRows"] = permissionRows(ctx.Doer, perms)
	ctx.Data["AgentPermissionAnswers"] = []agent.PermissionAnswer{agent.PermissionDo, agent.PermissionAsk, agent.PermissionNever}
	mcpConns, err := anorak_service.ListMCPConnectionViews(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("ListMCPConnectionViews", err)
		return
	}
	ctx.Data["AgentsMCPConnections"] = mcpConns
	ctx.Data["AgentsMCPTexts"] = mcpTexts(ctx)
	card, err := agentProfilesState(ctx)
	if err != nil {
		ctx.ServerError("agentProfilesState", err)
		return
	}
	ctx.Data["AgentProfilesCard"] = card
	profileTexts := make(map[string]string, len(agentProfilesTexts))
	for _, name := range agentProfilesTexts {
		profileTexts[name] = ctx.Locale.TrString("agents.profiles." + name)
	}
	profileTexts["save"], profileTexts["cancel"] = ctx.Locale.TrString("save"), ctx.Locale.TrString("cancel")
	ctx.Data["AgentProfilesTexts"] = profileTexts
	ctx.Data["AgentsListLimit"] = agent.MaxAgentList
	engines := []string{}
	for _, h := range hosts {
		for _, e := range h.Engines {
			if !slices.Contains(engines, e.Name) {
				engines = append(engines, e.Name)
			}
		}
	}
	ctx.Data["AgentsEngineNames"] = engines
	ctx.Data["AgentsConnectedEngines"] = append([]string{}, anorak_service.RunnableEngines(hosts)...) // [] in JSON, not null
	choices, err := anorak_service.UserModelChoices(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("UserModelChoices", err)
		return
	}
	shared_anorak.ModelPicker(ctx, choices)
	rows, err := repoDefaultsState(ctx)
	if err != nil {
		ctx.ServerError("repoDefaultsState", err)
		return
	}
	ctx.Data["AgentRepoDefaults"] = rows
	repoTexts := make(map[string]string, len(repoDefaultsTexts))
	for _, name := range repoDefaultsTexts {
		repoTexts[name] = ctx.Locale.TrString("agents.repo_defaults." + name)
	}
	repoTexts["save"] = ctx.Locale.TrString("save")
	ctx.Data["AgentRepoDefaultsTexts"] = repoTexts
	// the sign-in terminal says these its own way
	ctx.Data["AgentsTerminalTexts"] = shared_anorak.TerminalTexts(ctx, "agents.connections.terminal.", "preparing", "ended", "denied", "unsupported", "unmapped", "busy", "reconnect")
	ctx.HTML(http.StatusOK, tplSettingsAgents)
}

type permissionRow struct {
	Key    string
	Answer agent.PermissionAnswer
	Risky  bool
}

// permissionRows are What agents may do's rows: Site administration only for site admins.
func permissionRows(doer *user_model.User, perms agent.Permissions) []permissionRow {
	rows := make([]permissionRow, 0, len(agent.PermissionGroups))
	for _, g := range agent.PermissionGroups {
		if g.Key != agent.GroupSiteAdmin || doer.IsAdmin {
			rows = append(rows, permissionRow{g.Key, perms[g.Key], g.Risky})
		}
	}
	return rows
}

// AgentsPermissionsPost saves What agents may do.
func AgentsPermissionsPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	answers := map[string]string{}
	for _, g := range agent.PermissionGroups {
		if v := ctx.Req.PostFormValue(g.Key); v != "" {
			answers[g.Key] = v
		}
	}
	if _, err := anorak_service.SetAgentPermissions(ctx, ctx.Doer, answers); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.Flash.Error(util.EllipsisDisplayString(ae.Msg, 200)) // the flash is a cookie
			ctx.Redirect(setting.AppSubURL + "/user/settings/agents")
			return
		}
		ctx.ServerError("SetAgentPermissions", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("agents.permissions.saved"))
	ctx.Redirect(setting.AppSubURL + "/user/settings/agents")
}

// AgentsCIRepoNoticePost dismisses the notice on CI repos' AI pages for good, then goes back to the page it was on. A
// reader who may not connect agents sees it too, so it needs only a signed-in user.
func AgentsCIRepoNoticePost(ctx *context.Context) {
	if err := anorak_service.DismissCIRepoNotice(ctx, ctx.Doer.ID); err != nil {
		ctx.ServerError("DismissCIRepoNotice", err)
		return
	}
	ctx.RedirectToCurrentSite(ctx.FormString("redirect_to"), setting.AppSubURL+"/")
}

// AgentsConnections is the Agents page's state, which it asks for again when a sign-in changes.
func AgentsConnections(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	hosts, err := anorak_service.AgentConnections(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentConnections", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"hosts": hosts})
}
