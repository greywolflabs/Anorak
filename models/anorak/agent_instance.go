// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// The instance's agent settings are one row: whether agents
// are on, the instance's owner, the account the install made, by its ID so a rename keeps it, and who uses agents. An
// instance without the row, as every one before it, has agents off unless app.ini turns them on, and lets whoever can
// write to a repo use them.
const (
	AgentPolicyOwner   = "owner"   // only the owner
	AgentPolicyWriters = "writers" // whoever can write to the repo
	// AgentModeSingle is an install for one person, whose agents run on the built-in host as the install's account.
	AgentModeSingle = "single"
	// AgentModeMulti is an install for several people, each with their own agent host in a container on the server.
	AgentModeMulti = "multi"
	// StopAccessRevoked stops the active task of a driver the policy no longer lets use agents.
	StopAccessRevoked = "access_revoked"
)

const agentInstanceID = 1

// AgentInstance is the instance's agent settings.
type AgentInstance struct {
	ID      int64 `xorm:"pk"`
	Enabled bool  `xorm:"NOT NULL DEFAULT false"`
	// DefaultHostID is the host of every repo that never chose one: the built-in host, once the install set it up.
	DefaultHostID int64  `xorm:"NOT NULL DEFAULT 0"`
	OwnerUserID   int64  `xorm:"NOT NULL DEFAULT 0"`
	Policy        string `xorm:"VARCHAR(16) NOT NULL DEFAULT 'writers'"`
	Mode          string `xorm:"VARCHAR(16) NOT NULL DEFAULT 'single'"`
	// RunsIn is where the agents of repos that never chose run on a multi-user install: RunsInPersonal, or anything
	// else for the default host.
	RunsIn      string             `xorm:"VARCHAR(16) NOT NULL DEFAULT 'host'"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentInstance) TableName() string { return "anorak_agent_instance" }

func init() {
	db.RegisterModel(new(AgentInstance))
}

// GetAgentInstance reads the instance's agent settings, the writers policy when none are saved. An error is never
// taken for that: the callers that decide access deny on it.
func GetAgentInstance(ctx context.Context) (*AgentInstance, error) {
	row, has, err := db.GetByID[AgentInstance](ctx, agentInstanceID)
	if err != nil {
		return nil, err
	}
	if !has {
		return &AgentInstance{ID: agentInstanceID, Policy: AgentPolicyWriters, Mode: AgentModeSingle, RunsIn: RunsInHost}, nil
	}
	return row, nil
}

// Multi reports whether the instance is installed for several people.
func (i *AgentInstance) Multi() bool { return i.Mode == AgentModeMulti }

// ErrPersonHostsLeft is a switch to single-user while people still have agent hosts on the server.
var ErrPersonHostsLeft = errors.New("people still have agent hosts on this server: remove them first")

// AgentModeLockKey serializes switching the mode with making a person's host, which takes it after the person's lock.
const AgentModeLockKey = "anorak_agents_mode"

// SetAgentMode saves whether the instance is installed for one person or several. Back to one is refused while any
// person's host is left, active or retiring, as nothing would serve or clean it up then.
func SetAgentMode(ctx context.Context, mode string) error {
	if mode != AgentModeSingle && mode != AgentModeMulti {
		return fmt.Errorf("unknown agent mode %q", mode)
	}
	return globallock.LockAndDo(ctx, AgentModeLockKey, func(ctx context.Context) error { return setAgentMode(ctx, mode) })
}

func setAgentMode(ctx context.Context, mode string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if mode == AgentModeSingle {
			if left, err := db.Exist[AgentRunner](ctx, builder.Eq{"level": HostLevelPerson}); err != nil || left {
				return cmp.Or(err, ErrPersonHostsLeft)
			}
		}
		has, err := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance))
		if err != nil {
			return err
		}
		if !has {
			insertErr := db.Insert(ctx, &AgentInstance{ID: agentInstanceID, Policy: AgentPolicyWriters, Mode: mode})
			if insertErr == nil {
				return nil
			}
			// another save may have inserted the row first
			if has, err = db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance)); err != nil || !has {
				return cmp.Or(err, insertErr)
			}
		}
		_, err = db.GetEngine(ctx).ID(agentInstanceID).Cols("mode").Update(&AgentInstance{Mode: mode})
		return err
	})
}

// SetAgentRunsIn saves where the agents of repos that never chose run on a multi-user install.
func SetAgentRunsIn(ctx context.Context, runsIn string) error {
	if runsIn != RunsInHost && runsIn != RunsInPersonal {
		return fmt.Errorf("unknown place for agents %q", runsIn)
	}
	has, err := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance))
	if err != nil {
		return err
	}
	if !has {
		insertErr := db.Insert(ctx, &AgentInstance{ID: agentInstanceID, Policy: AgentPolicyWriters, Mode: AgentModeSingle, RunsIn: runsIn})
		if insertErr == nil {
			return nil
		}
		// another save may have inserted the row first
		if has, err = db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance)); err != nil || !has {
			return cmp.Or(err, insertErr)
		}
	}
	_, err = db.GetEngine(ctx).ID(agentInstanceID).Cols("runs_in").Update(&AgentInstance{RunsIn: runsIn})
	return err
}

// AgentsINI is [anorak.agents] ENABLED when app.ini sets it, which then decides whatever the saved switch says.
var AgentsINI optional.Option[bool]

// AgentsBlocked is why this server can't run agents, such as a git too old. Agents stay off while it is set.
var AgentsBlocked string

// On reports whether agents are on: app.ini's ENABLED when it sets it, else the saved switch.
func (i *AgentInstance) On() bool {
	return AgentsBlocked == "" && AgentsINI.ValueOrDefault(i.Enabled)
}

// AgentsOnErr reports whether agents are on. Every check reads it afresh, so the switch takes effect at once.
func AgentsOnErr(ctx context.Context) (bool, error) {
	if AgentsBlocked != "" || AgentsINI.Has() {
		return (&AgentInstance{}).On(), nil
	}
	instance, err := GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return instance.On(), nil
}

// AgentsOn is AgentsOnErr, off when the switch can't be read.
func AgentsOn(ctx context.Context) bool {
	on, err := AgentsOnErr(ctx)
	if err != nil {
		log.Error("Reading whether agents are on: %v", err)
	}
	return on
}

// SetAgentsEnabled saves the switch, which app.ini's ENABLED still overrides when it sets it.
func SetAgentsEnabled(ctx context.Context, on bool) error {
	has, err := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance))
	if err != nil {
		return err
	}
	if !has {
		insertErr := db.Insert(ctx, &AgentInstance{ID: agentInstanceID, Policy: AgentPolicyWriters, Enabled: on})
		if insertErr == nil {
			return nil
		}
		// another save may have inserted the row first
		if has, err = db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance)); err != nil || !has {
			return cmp.Or(err, insertErr)
		}
	}
	_, err = db.GetEngine(ctx).ID(agentInstanceID).Cols("enabled").Update(&AgentInstance{Enabled: on})
	return err
}

// SetAgentDefaultHost saves the host every repo that never chose one uses, while the default saved is still expected:
// otherwise it changes nothing and returns ErrAgentInstanceChanged, so two saves at once never both win.
func SetAgentDefaultHost(ctx context.Context, expected, hostID int64) error {
	has, err := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance))
	if err != nil {
		return err
	}
	if !has {
		if expected != 0 {
			return ErrAgentInstanceChanged
		}
		if err := db.Insert(ctx, &AgentInstance{ID: agentInstanceID, Policy: AgentPolicyWriters, DefaultHostID: hostID}); err != nil {
			if exists, existsErr := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance)); existsErr == nil && exists {
				return ErrAgentInstanceChanged
			}
			return err
		}
		return nil
	}
	if expected == hostID {
		return nil
	}
	n, err := db.GetEngine(ctx).ID(agentInstanceID).Where("default_host_id = ?", expected).Cols("default_host_id").Update(&AgentInstance{DefaultHostID: hostID})
	if err == nil && n == 0 {
		err = ErrAgentInstanceChanged
	}
	return err
}

// Allows reports whether the policy lets the user use agents, once every other check passed.
func (i *AgentInstance) Allows(userID int64) bool {
	return i.Policy != AgentPolicyOwner || i.OwnerUserID != 0 && userID == i.OwnerUserID
}

// ErrAgentInstanceChanged is a save whose expected owner isn't the one saved any more, as when two saves race.
var ErrAgentInstanceChanged = errors.New("the instance's agent settings changed meanwhile")

// SetAgentInstance saves the owner and the policy when the owner saved is still expectedOwnerID (0 for none), and in
// the same transaction marks the active tasks of every driver they no longer allow to stop; reconciliation writes the
// stops, and stops a task this missed too. A save whose expectation no longer holds changes nothing and returns
// ErrAgentInstanceChanged.
func SetAgentInstance(ctx context.Context, expectedOwnerID, ownerUserID int64, policy string) error {
	return saveAgentInstance(ctx, expectedOwnerID, ownerUserID, policy, optional.None[bool]())
}

// SetAgentSettings saves who uses agents and, when enabled is set, the switch, in one transaction, while the owner saved
// is still ownerUserID, which it keeps; it fences as SetAgentInstance does.
func SetAgentSettings(ctx context.Context, ownerUserID int64, policy string, enabled optional.Option[bool]) error {
	return saveAgentInstance(ctx, ownerUserID, ownerUserID, policy, enabled)
}

func saveAgentInstance(ctx context.Context, expectedOwnerID, ownerUserID int64, policy string, enabled optional.Option[bool]) error {
	switch {
	case policy != AgentPolicyOwner && policy != AgentPolicyWriters:
		return fmt.Errorf("unknown agent policy %q", policy)
	case policy == AgentPolicyOwner && ownerUserID == 0:
		return errors.New("only the owner can use agents, so the instance needs an owner")
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		row := &AgentInstance{ID: agentInstanceID, OwnerUserID: ownerUserID, Policy: policy, Enabled: enabled.Value()}
		cols := []string{"owner_user_id", "policy"}
		if enabled.Has() {
			cols = append(cols, "enabled")
		}
		has, err := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance))
		if err != nil {
			return err
		}
		if has {
			// the condition makes the check and the save one step, also across processes
			n, err := db.GetEngine(ctx).ID(agentInstanceID).Where("owner_user_id = ?", expectedOwnerID).Cols(cols...).Update(row)
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrAgentInstanceChanged
			}
		} else if expectedOwnerID != 0 {
			return ErrAgentInstanceChanged
		} else if err := db.Insert(ctx, row); err != nil {
			// another save inserted the row first
			if exists, existsErr := db.GetEngine(ctx).ID(agentInstanceID).Exist(new(AgentInstance)); existsErr == nil && exists {
				return ErrAgentInstanceChanged
			}
			return err
		}
		if policy != AgentPolicyOwner {
			return nil
		}
		_, err = db.GetEngine(ctx).Table(new(AgentTask)).
			Where("driver_id <> ? AND pending_stop = '' AND status IN (?, ?, ?)", ownerUserID, agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).
			Update(map[string]any{"pending_stop": StopAccessRevoked})
		return err
	})
}
