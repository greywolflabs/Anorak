// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"strings"

	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The driver's settings for what agents may do (docs/anorak/agents.md, "Whose settings"): task.created and
// task.takeover record them. The older allow-all setting reads as the commands group while the new one has none.
const (
	settingPermissions = "anorak.agents.permissions"
	settingAllowAll    = "anorak.agents.allow_all"
)

// AgentPermissionsOf is every group's answer for the user's tasks: their setting, with the starting settings for the
// groups it leaves out, and Never for site administration unless they are a site admin.
func AgentPermissionsOf(ctx context.Context, user *user_model.User) (agent.Permissions, error) {
	settings, err := user_model.GetSettings(ctx, user.ID, []string{settingPermissions, settingAllowAll})
	if err != nil {
		return nil, err
	}
	saved := agent.Permissions{}
	if s, ok := settings[settingPermissions]; ok {
		var raw map[string]any
		if json.Unmarshal([]byte(s.SettingValue), &raw) != nil {
			raw = nil // a setting that doesn't read is ignored, as unknown keys are
		}
		for k, v := range raw {
			if a, ok := v.(string); ok {
				saved[k] = agent.PermissionAnswer(a)
			}
		}
	}
	allowAll, ok := settings[settingAllowAll]
	perms := saved.Resolve(ok && allowAll.SettingValue == "true")
	if !user.IsAdmin {
		perms[agent.GroupSiteAdmin] = agent.PermissionNever
	}
	return perms, nil
}

// SetAgentPermissions saves the answers given, over the user's current ones, so a group left out keeps its answer, and
// removes the older allow-all setting, whose commands answer the current ones already carry. It answers the user's
// answers as saved.
func SetAgentPermissions(ctx context.Context, user *user_model.User, answers map[string]string) (agent.Permissions, error) {
	for _, g := range agent.PermissionGroups { // in the groups' order, so the same bad body always names the same key
		a, ok := answers[g.Key]
		switch {
		case !ok:
		case !agent.PermissionAnswer(a).Valid():
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%q isn't an answer for %q: use do, ask or never", a, g.Key)
		case g.Key == agent.GroupSiteAdmin && !user.IsAdmin && a != string(agent.PermissionNever):
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "only site admins can let agents do site administration")
		}
	}
	for k := range answers {
		if agent.PermissionGroupName(k) == k {
			return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "unknown group %q: the groups are %s", k, groupKeys())
		}
	}
	var perms agent.Permissions
	err := db.WithTx(ctx, func(ctx context.Context) error {
		var err error
		if perms, err = AgentPermissionsOf(ctx, user); err != nil {
			return err
		}
		for k, a := range answers {
			perms[k] = agent.PermissionAnswer(a)
		}
		b, err := json.Marshal(perms)
		if err != nil {
			return err
		}
		if err := user_model.SetUserSetting(ctx, user.ID, settingPermissions, string(b)); err != nil {
			return err
		}
		return user_model.DeleteUserSetting(ctx, user.ID, settingAllowAll)
	})
	return perms, err
}

func groupKeys() string {
	keys := make([]string, len(agent.PermissionGroups))
	for i, g := range agent.PermissionGroups {
		keys[i] = g.Key
	}
	return strings.Join(keys, ", ")
}
