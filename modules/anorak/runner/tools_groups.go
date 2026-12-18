// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// applyGroups makes each tool of a group (Tool.Group, else agent.ToolGroups) follow the task's answer for its group (docs/anorak/agents.md,
// "Runner tools"): Ask me asks about every call on a card, Do it runs without one, and Never refuses every call.
func applyGroups(tools []Tool, perms agent.Permissions) []Tool {
	for i, t := range tools {
		group := cmp.Or(t.Group, agent.ToolGroups[t.Name])
		if group == "" {
			continue
		}
		switch perms[group] {
		case agent.PermissionDo:
			if agent.AlwaysAsks[t.Name] {
				tools[i].Asks = true
				continue
			}
			tools[i].Asks = false
			if t.Card != nil { // the call sends what its card would have, with no card shown
				call, card := t.Call, t.Card
				tools[i].Call = func(ctx context.Context, input json.Value) (string, error) {
					_, from, err := card(ctx, input)
					if err != nil {
						return "", err
					}
					return call(context.WithValue(ctx, approvedFromKey{}, approvedCall{from: from}), input)
				}
			}
		case agent.PermissionNever:
			tools[i].Asks = false
			refusal := errors.New(agent.PermissionNeverMessage(group))
			tools[i].Call = func(context.Context, json.Value) (string, error) { return "", refusal }
		default:
			tools[i].Asks = true // a tool with no card to show is refused rather than run unasked
		}
	}
	return tools
}

// taskPermissions are the driver's answers the task holds, every group filled in: task.created's, or the latest
// takeover's. A journal from before the groups has commands from allow_all and the starting settings.
func taskPermissions(conv []agent.Envelope) agent.Permissions {
	perms := agent.Permissions{}.Resolve(false)
	for i := range conv {
		var d struct {
			AllowAll    bool              `json:"allow_all"`
			Permissions agent.Permissions `json:"permissions"`
		}
		if (conv[i].Kind == agent.KindTaskCreated || conv[i].Kind == agent.KindTaskTakeover) && json.Unmarshal(conv[i].Data, &d) == nil {
			perms = d.Permissions.Resolve(d.AllowAll)
		}
	}
	return perms
}
