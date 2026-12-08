// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
)

// The navbar pill of docs/anorak/agents.md ("Home"): whether the person's agents can run, over the hosts they may sign
// in on.
const (
	PillOK        = "ok"         // an online host has an engine connected
	PillOffline   = "offline"    // none of the hosts with a connected engine is online, or none is online at all
	PillNotSigned = "not_signed" // a host is online, but nothing is connected on any host
	pillTTL       = 30
	pillGenTTL    = 24 * 3600 // far longer than a kept pill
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
			if e.Connection != nil && e.Connection.Connected {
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

func pillKey(userID int64) string {
	return fmt.Sprintf("anorak-pill:%d", userID)
}

func pillGenKey(userID int64) string {
	return fmt.Sprintf("anorak-pill-gen:%d", userID)
}

// pillGen is the person's pill generation, which a change of their sign-ins moves on, so a pill read before it is
// never taken for current. One that's gone, evicted or expired, is made anew, never back to a value seen before.
func pillGen(c inboxDiffCache, userID int64) string {
	if gen, ok := c.Get(pillGenKey(userID)); ok && gen != "" {
		return gen
	}
	gen := newPillGen()
	_ = c.Put(pillGenKey(userID), gen, pillGenTTL)
	return gen
}

func newPillGen() string {
	return newAgentID() // unique, so no generation comes back
}

// keptPill is a kept pill with the generation it was read in.
type keptPill struct {
	Gen  string      `json:"gen"`
	Pill *AgentsPill `json:"pill"`
}

func keepPill(c inboxDiffCache, userID int64, gen string, pill *AgentsPill) {
	if b, err := json.Marshal(keptPill{Gen: gen, Pill: pill}); err == nil {
		_ = c.Put(pillKey(userID), string(b), pillTTL)
	}
}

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
	gen := pillGen(c, doer.ID) // before the read, so a change during it leaves this read's pill stale
	if cached, ok := c.Get(pillKey(doer.ID)); ok {
		var kept keptPill
		if json.Unmarshal([]byte(cached), &kept) == nil && kept.Gen == gen {
			return kept.Pill
		}
	}
	hosts, err := AgentConnections(ctx, doer)
	if err != nil {
		log.Error("%s agents pill of user %d: %v", logPrefix, doer.ID, err)
		return nil
	}
	pill := pillState(hosts)
	keepPill(c, doer.ID, gen, pill)
	return pill
}

// ForgetAgentsPill moves the person's pill generation on, when one of their sign-ins changed.
func ForgetAgentsPill(userID int64) {
	c := diffCache()
	_ = c.Put(pillGenKey(userID), newPillGen(), pillGenTTL)
	_ = c.Delete(pillKey(userID))
}
