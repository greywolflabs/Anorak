// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
)

var errKeepSessionsHost = agentErr(http.StatusNotFound, "not_found", "this host has no kept sessions switch")

// KeepSessionsCard is the host page's kept sessions switch.
type KeepSessionsCard struct {
	On bool
	// File is what the host's own file says, which wins over the switch: on, off, or empty when it says nothing.
	File string
	// Older is a host that reported its version but not ExtensionKeepSessions: it reads only its own file.
	Older   bool
	Builtin bool
}

// keepSessionsHost is a host the switch is for: not a retiring one, which takes no new turns.
func keepSessionsHost(host *anorak_model.AgentRunner) bool {
	return host.Active()
}

// What decides whether a host keeps sessions, as KeepSessionsState.Source says it.
const (
	KeepSessionsBySwitch    = "switch"
	KeepSessionsByFile      = "file"
	KeepSessionsByOlderHost = "older_host"
)

// KeepSessionsState is whether a host keeps sessions from its next turn and what decides it, for its page and the API.
type KeepSessionsState struct {
	// On is nil for an older host, which reads only its own file and doesn't report it.
	On     *bool
	Source string
	// Switch is the host page's switch, on while nobody set it; SwitchSet is whether someone did.
	Switch, SwitchSet bool
	// File is the host's own file's line, which wins over the switch; nil when it has none or the host is older.
	File *bool
}

// AgentHostKeepSessionsState is whether the host keeps sessions from its next turn, and what decides it.
func AgentHostKeepSessionsState(host *anorak_model.AgentRunner) *KeepSessionsState {
	st := &KeepSessionsState{Switch: host.KeepsSessions(), SwitchSet: host.KeepSessions != "", Source: KeepSessionsBySwitch}
	switch f := host.Capabilities.KeepSessions; {
	case host.Version != "" && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionKeepSessions):
		st.Source = KeepSessionsByOlderHost
	case f != nil:
		st.Source, st.File, st.On = KeepSessionsByFile, new(*f), new(*f)
	default:
		st.On = new(st.Switch)
	}
	return st
}

// AgentHostKeepSessions is the host page's card of the switch, and false for a host that has none.
func AgentHostKeepSessions(host *anorak_model.AgentRunner) (*KeepSessionsCard, bool) {
	if !keepSessionsHost(host) {
		return nil, false
	}
	st := AgentHostKeepSessionsState(host)
	card := &KeepSessionsCard{On: st.Switch, Builtin: host.Builtin, Older: st.Source == KeepSessionsByOlderHost}
	if st.File != nil {
		card.File = map[bool]string{true: anorak_model.KeepSessionsOn, false: anorak_model.KeepSessionsOff}[*st.File]
	}
	return card, true
}

// SetAgentHostKeepSessions turns the host page's switch on or off, which the host takes with its next turn's lease.
func SetAgentHostKeepSessions(ctx context.Context, host *anorak_model.AgentRunner, on bool) error {
	if !keepSessionsHost(host) {
		return errKeepSessionsHost
	}
	host.KeepSessions = anorak_model.KeepSessionsOff
	if on {
		host.KeepSessions = anorak_model.KeepSessionsOn
	}
	_, err := db.GetEngine(ctx).ID(host.ID).Cols("keep_sessions").Update(host)
	return err
}
