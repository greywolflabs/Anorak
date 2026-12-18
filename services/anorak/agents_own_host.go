// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/services/anorak/runners"
)

// How far a person's own agent host on a multi-user server is, as their Settings → Agents page and Site Administration
// show it, from what the server knows: the person's row, their
// host, the drain, the unit and the host's reports.
const (
	OwnHostNone       = "none"       // no container to run: signing in makes one, a kept volume coming back
	OwnHostRemoving   = "removing"   // their host retires, or a removal is under way
	OwnHostUpgrading  = "upgrading"  // an upgrade holds people's hosts
	OwnHostFailed     = "failed"     // the unit failed, or waits to start again after failing
	OwnHostStopped    = "stopped"    // the unit doesn't run; the reconcile starts it again
	OwnHostMaking     = "making"     // the unit starts: Podman makes the container, copying the image the first time
	OwnHostUnknown    = "unknown"    // the unit can't be read
	OwnHostInstalling = "installing" // the container runs, its host never reported: the engines install, then it starts
	OwnHostConnecting = "connecting" // the container runs again, its host not reported since
	OwnHostReady      = "ready"      // the host reported since its container started
)

// OwnHost is the doer's own agent host's state, as their Settings → Agents page asks for it.
type OwnHost struct {
	State  string `json:"state"`
	HostID int64  `json:"host_id,omitzero"`
}

// personHostState is how far the person's container is, removal first, without the drain.
func personHostState(row *anorak_model.PersonContainer, host *anorak_model.AgentRunner, unit runners.PersonUnit, unitErr error) string {
	switch {
	case host != nil && host.State == anorak_model.HostRetiring, row != nil && row.State == anorak_model.PersonContainerRemoving:
		return OwnHostRemoving
	case row == nil || row.State != anorak_model.PersonContainerActive, host == nil: // no host: its retirement ended, the reconcile removes the container next
		return OwnHostNone
	case unitErr != nil:
		return OwnHostUnknown
	case unit.Failed():
		return OwnHostFailed
	case unit.Active == "activating":
		return OwnHostMaking
	case unit.Active != "active":
		return OwnHostStopped
	case row.HostID == host.ID && AgentHostOnline(host) && host.UsersUnix.AsTime().After(unit.Entered):
		return OwnHostReady // a report from before the container started again doesn't count
	case host.LastOnlineUnix == 0:
		return OwnHostInstalling
	default:
		return OwnHostConnecting
	}
}

// OwnHostStatus is the doer's own agent host's state on a multi-user server, nil on a single-user one or for a doer
// who may not use agents.
func OwnHostStatus(ctx context.Context, doer *user_model.User) (*OwnHost, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || !instance.Multi() {
		return nil, err
	}
	if ok, err := CanConnectAgents(ctx, doer); err != nil || !ok {
		return nil, err
	}
	row, err := anorak_model.GetPersonContainer(ctx, doer.ID)
	if err != nil {
		return nil, err
	}
	host, err := personHostLocked(ctx, doer.ID) // a read: the state is only shown
	if err != nil {
		return nil, err
	}
	own := &OwnHost{}
	if host != nil {
		own.HostID = host.ID
	}
	var unit runners.PersonUnit
	var unitErr error
	if row != nil && row.State == anorak_model.PersonContainerActive {
		if unit, unitErr = runners.PersonUnitStatus(ctx, doer.ID); unitErr != nil {
			log.Warn("%s person %d's unit can't be read: %v", logPrefix, doer.ID, unitErr)
		}
	}
	own.State = personHostState(row, host, unit, unitErr)
	if own.State != OwnHostRemoving && instance.PeopleDrainUntil > 0 {
		if draining, err := anorak_model.PeopleDraining(ctx); err != nil {
			return nil, err
		} else if draining {
			own.State = OwnHostUpgrading
		}
	}
	return own, nil
}

// MaxPeople is how many people's containers the install makes room for, 0 when it says nothing.
func MaxPeople() int {
	c, err := runners.People()
	if err != nil {
		return 0
	}
	return c.MaxPeople
}

// PersonHostRow is a person's own agent host as Site Administration lists it: their container and their host.
type PersonHostRow struct {
	*PersonContainerInfo
	State string // one of the OwnHost states, as a container: OwnHostNone is a kept volume or a leftover
	// CanRemove is a host that may be removed, which retires it; CanDeleteFiles a person without a host whose volume
	// and slot may go
	CanRemove, CanDeleteFiles bool
}

// PeopleHosts is Site Administration's table of people's own agent hosts on a multi-user server.
type PeopleHosts struct {
	Rows      []*PersonHostRow
	Used, Max int
	Limits    runners.PersonLimits
	Draining  bool
	Unread    error // the containers couldn't be read, so the rows are only people's hosts
}

// ListPeopleHosts lists every person's container and own host, a host without a container too, with the places used.
func ListPeopleHosts(ctx context.Context) (*PeopleHosts, error) {
	out := &PeopleHosts{}
	var list []*PersonContainerInfo
	c, err := peopleConfig()
	if err == nil {
		var held map[int]bool
		list, held, err = listPersonContainers(ctx)
		out.Used, out.Max, out.Limits = len(held), c.MaxPeople, c.Limits
	}
	if err != nil { // the hosts without their containers rather than nothing
		out.Unread, list = err, nil
	}
	hosts, err := PersonAgentHosts(ctx)
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		if slices.ContainsFunc(list, func(i *PersonContainerInfo) bool { return i.UserID == h.OwnerID }) {
			continue
		}
		info := &PersonContainerInfo{UserID: h.OwnerID, Host: h, HostID: h.ID}
		if info.Person, err = user_model.GetUserByID(ctx, h.OwnerID); err != nil && !user_model.IsErrUserNotExist(err) {
			return nil, err
		}
		list = append(list, info)
	}
	draining, err := anorak_model.PeopleDraining(ctx)
	if err != nil {
		return nil, err
	}
	out.Draining = draining
	for _, info := range list {
		row := &PersonHostRow{PersonContainerInfo: info, State: personHostState(info.Row, info.Host, info.UnitInfo, info.UnitErr)}
		if out.Unread != nil && row.State != OwnHostRemoving {
			row.State = OwnHostUnknown
		}
		row.CanRemove = info.Host != nil && info.Host.State == anorak_model.HostActive
		row.CanDeleteFiles = info.Host == nil && (info.Volume || info.Row != nil)
		out.Rows = append(out.Rows, row)
	}
	slices.SortStableFunc(out.Rows, func(a, b *PersonHostRow) int { return cmp.Compare(a.UserID, b.UserID) })
	return out, nil
}
