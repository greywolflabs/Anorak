// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// What an engine loaded from the account, such as its own skills, MCP servers, plugins and instruction files, is the
// account's: the journal holds a context.loaded with those as
// counts by kind and scope, and the event as it came is kept apart for the turn's credential owner.

// accountContext is the journal's form of a context.loaded's data, and whether it left any of the account's out.
func accountContext(data json.Value) (json.Value, bool, error) {
	var d agent.ContextLoaded
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, false, err
	}
	if !accountNamed(d.Items) {
		return data, false, nil
	}
	type group struct{ kind, scope string }
	counts := map[group]int{}
	items := make([]agent.ContextItem, 0, len(d.Items))
	for _, item := range d.Items {
		if !agent.AccountScope(item.Scope) {
			items = append(items, item)
			continue
		}
		g := group{item.Kind, item.Scope}
		if _, seen := counts[g]; !seen {
			items = append(items, agent.ContextItem{Kind: item.Kind, Scope: item.Scope})
		}
		counts[g] += max(item.Count, 1)
	}
	for i := range items {
		if n, ok := counts[group{items[i].Kind, items[i].Scope}]; ok && agent.AccountScope(items[i].Scope) {
			items[i].Count = n
		}
	}
	b, err := json.Marshal(agent.ContextLoaded{Items: items})
	return b, true, err
}

func accountNamed(items []agent.ContextItem) bool {
	for _, item := range items {
		if agent.AccountScope(item.Scope) && (item.Path != "" || item.Name != "") {
			return true
		}
	}
	return false
}

// accountContextLeftOut reports whether the event may be the journal's form of a context.loaded with the account's
// items counted.
func accountContextLeftOut(e *agent.Envelope) bool {
	var d agent.ContextLoaded
	if json.Unmarshal(e.Data, &d) != nil {
		return false
	}
	for _, item := range d.Items {
		if agent.AccountScope(item.Scope) && item.Count > 0 {
			return true
		}
	}
	return false
}
