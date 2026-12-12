// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// modelServerTexts are the texts of the model server rows and form, each under agents.model_servers.<name>.
var modelServerTexts = []string{
	"model_server", "not_signed_in", "also", "sign_in_too", "sign_in_too_label", "section", "yours", "models_one",
	"models_other", "for", "for_none", "answered", "checked", "not_checked", "key_none", "key_set", "status_answers",
	"status_no_answer", "status_key_refused", "status_error", "status_unchecked", "edit", "remove", "edit_label",
	"remove_label", "remove_header", "remove_body", "add", "add_title", "edit_title", "cancel", "address",
	"address_help", "name", "optional", "name_help", "key", "key_placeholder", "key_placeholder_set", "checking",
	"answered_from", "answered_models_one", "answered_models_other", "answered_no_models", "which", "which_help",
	"cant_use", "cant_use_why", "can_use", "kind_anthropic", "kind_openai", "and", "small_title", "small_body", "check",
	"check_again", "save", "save_anyway", "no_answer", "no_answer_on", "no_answer_after", "no_answer_tip_on",
	"no_answer_tip_ollama", "no_answer_tip_firewall", "problem_key_refused", "problem_key_refused_body",
	"problem_not_http", "problem_not_http_body", "problem_redirect", "problem_redirect_body", "problem_tls",
	"problem_tls_body", "problem_bad_answer", "problem_bad_answer_body", "problem_blocked_address",
	"problem_blocked_address_body", "problem_check_failed", "problem_check_failed_body", "problem_lapsed",
	"problem_lapsed_body", "error_url", "error_name", "error_name_taken", "error_too_many", "error_changed",
	"error_host", "error_key", "error_failed", "error_one", "from_admin", "set_up_by_admin", "use_for_mine",
	"use_for_mine_label", "used_by_one", "used_by_other", "admin_warning", "admin_remove_body_one",
	"admin_remove_body_other",
}

// ModelServerTexts are the texts of the model server rows and form, for both the person's page and the host page.
func ModelServerTexts(ctx *context.Context) map[string]string {
	texts := make(map[string]string, len(modelServerTexts))
	for _, name := range modelServerTexts {
		texts[name] = ctx.Locale.TrString("agents.model_servers." + name)
	}
	return texts
}

// ModelServerFormOf is the model server form a request sends.
func ModelServerFormOf(ctx *context.Context) *anorak_service.ModelServerForm {
	return &anorak_service.ModelServerForm{
		Host: ctx.FormInt64("host"), ID: ctx.FormInt64("id"), Name: ctx.FormString("name"), URL: ctx.FormString("url"),
		Key: ctx.Req.PostFormValue("key"), Engines: ctx.FormStrings("engines"), Check: ctx.FormInt64("check"),
	}
}

// renderAdminModelServer adds the host page's card of its model server for everyone, for whoever manages the host.
func renderAdminModelServer(ctx *context.Context, page *hostsPage, host *anorak_model.AgentRunner) error {
	if !anorak_service.AgentsOn(ctx) {
		return nil
	}
	if err := anorak_service.QueueAdminModelServerCheck(ctx, host); err != nil {
		return err
	}
	card, ok, err := anorak_service.AdminModelServerCard(ctx, host)
	if err != nil || !ok {
		return err
	}
	ctx.Data["AgentHostServer"] = card
	ctx.Data["AgentHostServerTexts"] = ModelServerTexts(ctx)
	ctx.Data["AgentHostServerURL"] = fmt.Sprintf("%s/hosts/%d/model-server", page.link, host.ID)
	return nil
}

// modelServerHost is the page's host whose model server for everyone a request changes, nil after answering 404.
func modelServerHost(ctx *context.Context) *anorak_model.AgentRunner {
	page, err := getHostsPage(ctx)
	if err != nil {
		ctx.ServerError("getHostsPage", err)
		return nil
	}
	host, err := getHost(ctx, page)
	if isAgentErr(err) {
		ctx.NotFound(nil)
		return nil
	}
	if err != nil {
		ctx.ServerError("getHost", err)
		return nil
	}
	return host
}

// writeAdminModelServer answers a change with the host's card as it is now.
func writeAdminModelServer(ctx *context.Context, host *anorak_model.AgentRunner, err error) {
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("admin model server", err)
		}
		return
	}
	card, _, err := anorak_service.AdminModelServerCard(ctx, host)
	if err != nil {
		ctx.ServerError("AdminModelServerCard", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"hosts": []*anorak_service.HostConnections{card}})
}

// AgentHostModelServerCheckPost queues a check of the host admin's form, run on the host as its own account.
func AgentHostModelServerCheckPost(ctx *context.Context) {
	host := modelServerHost(ctx)
	if host == nil {
		return
	}
	id, err := anorak_service.CheckAdminModelServerForm(ctx, ctx.Doer, host, ModelServerFormOf(ctx))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("CheckAdminModelServerForm", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"id": id})
}

// AgentHostModelServerCheck is the doer's form check, which the form polls until it ends.
func AgentHostModelServerCheck(ctx *context.Context) {
	if modelServerHost(ctx) == nil {
		return
	}
	v, err := anorak_service.ModelServerFormCheck(ctx, ctx.Doer, ctx.PathParamInt64("id"))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("ModelServerFormCheck", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, v)
}

// AgentHostModelServerPost adds or edits the host's model server for everyone on it.
func AgentHostModelServerPost(ctx *context.Context) {
	host := modelServerHost(ctx)
	if host == nil {
		return
	}
	_, err := anorak_service.SaveAdminModelServer(ctx, ctx.Doer, host, ModelServerFormOf(ctx))
	writeAdminModelServer(ctx, host, err)
}

// AgentHostModelServerDeletePost removes the host's model server for everyone on it.
func AgentHostModelServerDeletePost(ctx *context.Context) {
	host := modelServerHost(ctx)
	if host == nil {
		return
	}
	writeAdminModelServer(ctx, host, anorak_service.DeleteAdminModelServer(ctx, host))
}
