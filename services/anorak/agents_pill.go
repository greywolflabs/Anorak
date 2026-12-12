// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
)

// The navbar pill of docs/anorak/agents.md ("Home"): whether the person's agents can run, over the hosts they may sign
// in on.
const (
	PillOK        = "ok"         // an online host has an engine connected
	PillOffline   = "offline"    // none of the hosts with a connected engine is online, or none is online at all
	PillNotSigned = "not_signed" // a host is online, but nothing is connected on any host
)

// AgentsPill is what the pill shows; nil shows none.
type AgentsPill struct {
	State string     `json:"state"`
	Hosts []PillHost `json:"hosts"`
}

// PillHost is one host of the pill's tooltip.
type PillHost struct {
	Name    string   `json:"name"`
	Builtin bool     `json:"builtin"`
	Online  bool     `json:"online"`
	Engines []string `json:"engines"` // those connected
}

// pillState sums the person's hosts up, nil when they have none.
func pillState(hosts []*HostConnections) *AgentsPill {
	if len(hosts) == 0 {
		return nil
	}
	pill := &AgentsPill{Hosts: make([]PillHost, 0, len(hosts))}
	var usable, connected, online bool
	for _, h := range hosts {
		host := PillHost{Name: h.Name, Builtin: h.Builtin, Online: h.Online, Engines: []string{}}
		for _, e := range h.Engines {
			if e.Connection != nil && e.Connection.Connected || len(e.Servers) > 0 {
				host.Engines = append(host.Engines, e.Name)
			}
		}
		usable = usable || h.Online && len(host.Engines) > 0
		connected = connected || len(host.Engines) > 0
		online = online || h.Online
		pill.Hosts = append(pill.Hosts, host)
	}
	switch {
	case usable:
		pill.State = PillOK
	case connected || !online:
		pill.State = PillOffline
	default:
		pill.State = PillNotSigned
	}
	return pill
}

var keptPills = userKept[*AgentsPill]{name: "pill", ttl: 30}

// AgentsPillOf is the doer's pill. Whether they may use agents is read every time, so a policy change hides it at
// once; their hosts are kept half a minute, and a change of their sign-ins makes what was kept stale.
func AgentsPillOf(ctx context.Context, doer *user_model.User) *AgentsPill {
	if !AgentsOn(ctx) {
		return nil
	}
	if ok, err := CanConnectAgents(ctx, doer); err != nil || !ok {
		if err != nil {
			log.Error("%s agents pill of user %d: %v", logPrefix, doer.ID, err)
		}
		return nil
	}
	c := diffCache()
	gen := keptPills.gen(c, doer.ID) // before the read, so a change during it leaves this read's pill stale
	if pill, ok := keptPills.get(c, doer.ID, gen); ok {
		return pill
	}
	hosts, err := AgentConnections(ctx, doer)
	if err != nil {
		log.Error("%s agents pill of user %d: %v", logPrefix, doer.ID, err)
		return nil
	}
	pill := pillState(hosts)
	keptPills.keep(c, doer.ID, gen, pill)
	return pill
}

// ForgetAgentsPill moves the person's pill generation on, when one of their sign-ins changed.
func ForgetAgentsPill(userID int64) {
	keptPills.forget(diffCache(), userID)
}
