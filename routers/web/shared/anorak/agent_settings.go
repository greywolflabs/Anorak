// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"errors"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/services/context"
)

// renderAgentSettings fills the admin Agents page's settings: the switch, and who uses agents.
func renderAgentSettings(ctx *context.Context) error {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return err
	}
	ctx.Data["AgentsSwitchOn"] = instance.On()
	ctx.Data["AgentsSetInINI"] = anorak_model.AgentsINI.Has()
	ctx.Data["AgentsBlocked"] = anorak_model.AgentsBlocked
	ctx.Data["AgentPolicy"] = instance.Policy
	renderPreviewSettings(ctx, instance)
	ctx.Data["AgentsMulti"] = instance.Multi()
	ctx.Data["AgentsRunsPersonal"] = instance.Multi() && instance.RunsIn == anorak_model.RunsInPersonal
	owner, err := agentOwnerName(ctx, instance)
	ctx.Data["AgentOwnerName"] = owner
	return err
}

// agentOwnerName is the instance's owner's name, empty when none is saved or the account is gone.
func agentOwnerName(ctx *context.Context, instance *anorak_model.AgentInstance) (string, error) {
	if instance.OwnerUserID == 0 {
		return "", nil
	}
	owner, err := user_model.GetUserByID(ctx, instance.OwnerUserID)
	if user_model.IsErrUserNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return owner.Name, nil
}

// AgentSettingsPost saves the admin Agents page's settings together. The switch is left alone while app.ini sets it or
// the server can't run agents, and the owner changes only with `anorak admin agents owner`.
func AgentSettingsPost(ctx *context.Context) {
	link := setting.AppSubURL + "/-/admin/agents"
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		ctx.ServerError("GetAgentInstance", err)
		return
	}
	policy := cmp.Or(ctx.FormString("policy"), instance.Policy)
	enabled := optional.None[bool]()
	if on := ctx.FormBool("enabled"); on != instance.Enabled && !anorak_model.AgentsINI.Has() && anorak_model.AgentsBlocked == "" {
		enabled = optional.Some(on)
	}
	if policy != instance.Policy || enabled.Has() {
		refused, err := saveAgentSettings(ctx, instance, policy, enabled)
		if err != nil {
			ctx.ServerError("saveAgentSettings", err)
			return
		}
		if refused != "" {
			ctx.Flash.Error(refused)
			ctx.Redirect(link)
			return
		}
	}
	if on := ctx.FormBool("previews"); !anorak_model.PreviewsINI.Has() && on == instance.PreviewsOff {
		if err := anorak_model.SetAgentPreviews(ctx, on); err != nil {
			ctx.ServerError("SetAgentPreviews", err)
			return
		}
	}
	ctx.Flash.Success(ctx.Tr("agents.settings.saved"))
	ctx.Redirect(link)
}

// saveAgentSettings saves who uses agents and the switch, keeping the owner, or answers why it can't.
func saveAgentSettings(ctx *context.Context, instance *anorak_model.AgentInstance, policy string, enabled optional.Option[bool]) (refused string, err error) {
	if policy != instance.Policy {
		owner, err := agentOwnerName(ctx, instance)
		switch {
		case err != nil:
			return "", err
		case policy != anorak_model.AgentPolicyOwner && policy != anorak_model.AgentPolicyWriters:
			return ctx.Locale.TrString("agents.settings.policy_unknown"), nil
		case policy == anorak_model.AgentPolicyOwner && owner == "":
			return ctx.Locale.TrString("agents.settings.policy_owner_none"), nil
		}
	}
	err = anorak_model.SetAgentSettings(ctx, instance.OwnerUserID, policy, enabled)
	if errors.Is(err, anorak_model.ErrAgentInstanceChanged) {
		return ctx.Locale.TrString("agents.settings.changed"), nil
	}
	return "", err
}

// renderPreviewSettings fills the Previews rows: the switch, and the address previews get (docs/anorak/agents.md,
// "The preview's web address").
func renderPreviewSettings(ctx *context.Context, instance *anorak_model.AgentInstance) {
	ctx.Data["PreviewsSwitchOn"] = anorak_model.PreviewsINI.ValueOrDefault(!instance.PreviewsOff) // as saved, also while agents are off
	ctx.Data["PreviewsSetInINI"] = anorak_model.PreviewsINI.Has()
	ctx.Data["PreviewDomain"] = setting.AnorakAgents.PreviewDomain
	ctx.Data["PreviewPorts"] = fmt.Sprintf("%d-%d", setting.AnorakAgents.PreviewPortFirst, setting.AnorakAgents.PreviewPortLast)
	ctx.Data["PreviewHost"] = setting.AppDomain
	// the ports are served beside Anorak's own TCP listener; a socket or FastCGI server has none to stand beside
	ctx.Data["PreviewsNeedDomain"] = setting.Protocol != setting.HTTP && setting.Protocol != setting.HTTPS
}
