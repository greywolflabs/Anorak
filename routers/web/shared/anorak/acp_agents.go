// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAdminACPAdd templates.TplName = "admin/agents_acp_add"

// acpTexts are the texts of Site Administration's agents from the ACP list, each under agents.acp.<name>.
var acpTexts = []string{
	"title", "desc", "from_list", "on_list", "source_download", "checksum_list", "checksum_admin", "added_by",
	"used_none", "used_one", "used_other", "on_hosts", "hosts", "update", "updating", "remove", "remove_header", "remove_body",
	"each_host", "col_host", "col_state", "state_installed", "installed_detail", "checked_ago", "state_pending", "pending_detail",
	"not_installed", "installing_detail", "install_failed_detail", "no_download_detail", "state_blocked", "blocked_detail",
	"state_off", "off_detail", "try_again", "add", "admins_only", "error_failed", "add_title", "search", "built_in",
	"built_in_desc", "connect", "no_checksum", "no_checksum_desc", "added", "added_desc", "list_read",
	"list_builtins", "list_error", "cancel", "made_by", "version", "pinned", "comes_from", "download_from", "checksum", "runs",
	"paste", "paste_help", "check_on", "check", "check_again", "checking", "checked_ok", "checked_ok_body", "no_hosts",
	"check_mismatch", "check_mismatch_body", "check_no_download", "check_no_download_body", "check_no_program",
	"check_no_program_body", "check_not_acp", "check_not_acp_body", "check_unmapped", "check_unmapped_body", "check_failed",
	"check_failed_body", "check_lapsed", "check_lapsed_body", "sign_in", "sign_in_named", "sign_in_typed", "error_sign_in",
	"can", "feat_work", "feat_model", "feat_tools", "feat_approvals", "feat_plan", "feat_reviews", "feat_nodes",
	"feat_effort", "feat_resume", "crossed", "terms", "terms_help", "allow", "pick", "platform_linux-x86_64",
	"platform_linux-aarch64", "platform_linux-x86_64-musl", "platform_linux-aarch64-musl", "platform_darwin-x86_64",
	"platform_darwin-aarch64", "platform_macos", "package_npm", "package_pypi", "others_none", "others_one", "others_other",
	"checksum_npm", "checksum_pypi", "package_comes_from", "package_checksum", "package_pinned", "check_install_script",
	"check_install_script_body", "check_unpinnable", "check_unpinnable_body", "mode", "mode_named", "mode_typed", "starts_in",
	"edit", "edit_save", "edit_help",
}

// ACPTexts are those texts.
func ACPTexts(ctx *context.Context) map[string]string {
	texts := make(map[string]string, len(acpTexts))
	for _, name := range acpTexts {
		texts[name] = ctx.Locale.TrString("agents.acp." + name)
	}
	return texts
}

// ACPAgentsURL is where the box's calls go.
func ACPAgentsURL() string { return setting.AppSubURL + "/-/admin/agents/acp" }

func acpRefused(ctx *context.Context, what string, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		ctx.ServerError(what, err)
	}
}

func writeACPBox(ctx *context.Context, err error) {
	if err != nil {
		acpRefused(ctx, "ACP agents", err)
		return
	}
	box, err := anorak_service.ACPAdminBox(ctx)
	if err != nil {
		ctx.ServerError("ACPAdminBox", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"agents": box})
}

// ACPAgents is the box's rows.
func ACPAgents(ctx *context.Context) { writeACPBox(ctx, nil) }

// ACPAgentsList is the Add page's list of the ACP list's agents, and the hosts the doer can check one on.
func ACPAgentsList(ctx *context.Context) {
	list, err := anorak_service.GetACPAddList(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("GetACPAddList", err)
		return
	}
	ctx.JSON(http.StatusOK, list)
}

// ACPAgentsCheckPost queues the doer's check of a list entry on a host they have an account on.
func ACPAgentsCheckPost(ctx *context.Context) {
	pasted := map[string]string{}
	for _, p := range agent.ACPPlatforms() {
		if sum := strings.ToLower(strings.TrimSpace(ctx.FormString("sum_" + p))); sum != "" {
			pasted[p] = sum
		}
	}
	id, err := anorak_service.QueueACPAddCheck(ctx, ctx.Doer.ID, ctx.FormInt64("host"), ctx.FormString("agent"), pasted)
	if err != nil {
		acpRefused(ctx, "QueueACPAddCheck", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"id": id})
}

// ACPAgentsCheck is a check, which the Add page polls until it ends.
func ACPAgentsCheck(ctx *context.Context) {
	c, err := anorak_service.GetACPAgentCheck(ctx, ctx.PathParamInt64("id"))
	if err != nil {
		acpRefused(ctx, "GetACPAgentCheck", err)
		return
	}
	state := string(c.State)
	if c.State != anorak_model.ModelCheckDone && c.ExpiresUnix < timeutil.TimeStampNow() {
		state = "lapsed"
	}
	ctx.JSON(http.StatusOK, map[string]any{"id": c.ID, "agent": c.AgentID, "state": state, "result": c.Result, "program": programOf(&c.Candidate)})
}

func programOf(pin *agent.ACPAgent) string { return anorak_service.ACPProgram(pin) }

// signInArgs are the arguments of the sign-in command the form gives for pin, after its program; ok is false once it
// answered why it can't take it. Not nil: the program alone signs in too.
func signInArgs(ctx *context.Context, pin *agent.ACPAgent) (args []string, ok bool) {
	fields := strings.Fields(ctx.FormString("sign_in"))
	if len(fields) == 0 { // the row's Connect runs it: the Terminal doesn't have the agent's program
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"error": "sign_in", "message": ctx.Locale.TrString("agents.acp.error_sign_in_empty", pin.Name)})
		return nil, false
	}
	if fields[0] != programOf(pin) {
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"error": "sign_in", "message": ctx.Locale.TrString("agents.acp.error_sign_in", programOf(pin))})
		return nil, false
	}
	return append([]string{}, fields[1:]...), true
}

// ACPAgentsAllowPost adds the agent a passed check checked, once the admin ticked that its terms allow it.
func ACPAgentsAllowPost(ctx *context.Context) {
	if ctx.FormString("terms") != "on" {
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"error": "terms", "message": ctx.Locale.TrString("agents.acp.terms")})
		return
	}
	c, err := anorak_service.GetACPAgentCheck(ctx, ctx.FormInt64("check"))
	if err != nil {
		acpRefused(ctx, "GetACPAgentCheck", err)
		return
	}
	signIn, ok := signInArgs(ctx, &c.Candidate)
	if !ok {
		return
	}
	writeACPBox(ctx, anorak_service.AllowACPAgent(ctx, ctx.Doer.ID, c.ID, signIn, ctx.FormString("mode")))
}

// ACPAgentsUpdatePost queues the check that updates an agent to the version the list shows.
func ACPAgentsUpdatePost(ctx *context.Context) {
	id, err := anorak_service.UpdateACPAgentToList(ctx, ctx.Doer.ID, ctx.PathParam("agent"))
	if err != nil {
		acpRefused(ctx, "UpdateACPAgentToList", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"id": id})
}

// ACPAgentsEditPost changes an agent's sign-in command and start mode.
func ACPAgentsEditPost(ctx *context.Context) {
	pins, err := anorak_service.ACPAgentPins(ctx)
	if err != nil {
		ctx.ServerError("ACPAgentPins", err)
		return
	}
	i := slices.IndexFunc(pins, func(p agent.ACPAgent) bool { return p.ID == ctx.PathParam("agent") })
	if i < 0 {
		ctx.NotFound(nil)
		return
	}
	signIn, ok := signInArgs(ctx, &pins[i])
	if !ok {
		return
	}
	writeACPBox(ctx, anorak_service.EditACPAgent(ctx, pins[i].ID, pins[i].Revision, signIn, strings.TrimSpace(ctx.FormString("mode"))))
}

// ACPAgentsRetryPost has every host install the agent afresh.
func ACPAgentsRetryPost(ctx *context.Context) {
	writeACPBox(ctx, anorak_service.TryAgainACPAgent(ctx, ctx.PathParam("agent")))
}

// ACPAgentsDeletePost takes an agent away.
func ACPAgentsDeletePost(ctx *context.Context) {
	writeACPBox(ctx, anorak_service.RemoveACPAgent(ctx, ctx.PathParam("agent")))
}

// ACPAgentsAdd is the Add from the ACP list page.
func ACPAgentsAdd(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Locale.Tr("agents.acp.add_title")
	ctx.Data["PageIsAgentHosts"] = true
	ctx.Data["ACPAgentsURL"] = ACPAgentsURL()
	ctx.Data["ACPTexts"] = ACPTexts(ctx)
	ctx.Data["ACPBack"] = setting.AppSubURL + "/-/admin/agents"
	if ctx.FormString("from") == "settings" { // back to where the admin came from, never a URL from the request
		ctx.Data["ACPBack"] = setting.AppSubURL + "/user/settings/agents"
	}
	ctx.HTML(http.StatusOK, tplAdminACPAdd)
}
