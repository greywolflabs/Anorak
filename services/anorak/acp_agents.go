// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// acpCheckPickup is how long a queued ACP check waits for its host, and acpCheckClaim how long a host may take on one.
var (
	acpCheckPickup = 2 * time.Minute
	acpCheckClaim  = agent.ACPCheckTimeout + time.Minute
)

var (
	errACPCheckFenced  = agentErr(http.StatusConflict, "fenced", "the ACP check isn't this host's claim any more")
	errACPAgentMany    = agentErr(http.StatusConflict, "too_many", "Anorak takes at most 24 agents from the ACP list")
	errACPAgentThere   = agentErr(http.StatusConflict, "exists", "this agent is allowed already")
	errACPAgentGone    = agentErr(http.StatusNotFound, "not_found", "no such agent from the ACP list")
	errACPAgentChanged = agentErr(http.StatusConflict, "changed", "the agent changed meanwhile; look again")
	errACPCheckGone    = agentErr(http.StatusNotFound, "not_found", "no such check")
	errACPCheckNotOK   = agentErr(http.StatusConflict, "not_checked", "check it on a host first, and allow it once the check passed")
	errACPHostNoAgents = agentErr(http.StatusConflict, "no_acp_agents", "this host doesn't take agents from the ACP list")
	errACPHostUnmapped = agentErr(http.StatusConflict, "unmapped", "you have no account on this host, which the check runs as")
)

// runsACPAgents is a host whose owner lets it run agents from the ACP list.
func runsACPAgents(host *anorak_model.AgentRunner) bool {
	return host.Active() && slices.Contains(host.Capabilities.Extensions, agent.ExtensionACPAgents)
}

// ACPAgentPins are the pins of the agents admins allowed.
func ACPAgentPins(ctx context.Context) ([]agent.ACPAgent, error) {
	rows, err := anorak_model.ACPAgents(ctx)
	if err != nil {
		return nil, err
	}
	pins := make([]agent.ACPAgent, 0, len(rows))
	for _, r := range rows {
		pins = append(pins, r.Pin)
	}
	return pins, nil
}

// LoadACPAgents makes the allowed agents part of the server's engine list, at start and after every change.
func LoadACPAgents(ctx context.Context) error {
	pins, err := ACPAgentPins(ctx)
	if err != nil {
		return err
	}
	if err := agent.ValidateACPAgents(pins); err != nil {
		return err
	}
	agent.SetACPAgents(pins, "")
	return nil
}

// acpAgentsFor are the pins for a host's heartbeat answer: only to a host that runs them, and only when the ones it
// holds differ.
func acpAgentsFor(ctx context.Context, host *anorak_model.AgentRunner, held string) *[]agent.ACPAgent {
	if !slices.Contains(host.Capabilities.Extensions, agent.ExtensionACPAgents) {
		return nil
	}
	pins, err := ACPAgentPins(ctx)
	if err != nil {
		log.Error("%s ACP agents for host %d: %v", logPrefix, host.ID, err)
		return nil
	}
	if agent.ACPAgentsDigest(pins) == held {
		return nil
	}
	return &pins
}

// QueueACPCheck queues a check of candidate on the host, run as the admin who asks, who must have an account there; an
// update's check names the revision it updates.
func QueueACPCheck(ctx context.Context, doer, hostID int64, purpose anorak_model.ACPCheckPurpose, candidate agent.ACPAgent, base int64) (int64, error) {
	if err := candidate.ValidateCandidate(); err != nil {
		return 0, agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	host, has, err := db.Get[anorak_model.AgentRunner](ctx, builder.Eq{"id": hostID})
	if err != nil {
		return 0, err
	}
	if !has || !runsACPAgents(host) {
		return 0, errACPHostNoAgents
	}
	if mapped, err := db.Exist[anorak_model.AgentHostUser](ctx, builder.Eq{"host_id": hostID, "user_id": doer}); err != nil || !mapped {
		return 0, cmpErr(err, errACPHostUnmapped)
	}
	c := &anorak_model.ACPAgentCheck{
		AgentID: candidate.ID, Purpose: purpose, BaseRevision: base, Candidate: candidate, RunnerID: hostID, Person: doer,
		State: anorak_model.ModelCheckQueued, ExpiresUnix: timeutil.TimeStamp(time.Now().Add(acpCheckPickup).Unix()),
	}
	if err := db.Insert(ctx, c); err != nil {
		return 0, err
	}
	return c.ID, nil
}

// GetACPAgentCheck is a check, for the page that asked.
func GetACPAgentCheck(ctx context.Context, id int64) (*anorak_model.ACPAgentCheck, error) {
	c, has, err := db.Get[anorak_model.ACPAgentCheck](ctx, builder.Eq{"id": id})
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errACPCheckGone
	}
	return c, nil
}

// offerACPChecks hands a host with room the checks queued for it, each claimed with a new claim generation.
func offerACPChecks(ctx context.Context, host *anorak_model.AgentRunner, room int) []agent.ACPCheck {
	if room <= 0 || !runsACPAgents(host) {
		return nil
	}
	var rows []*anorak_model.ACPAgentCheck
	err := db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID, "state": anorak_model.ModelCheckQueued}.And(builder.Gte{"expires_unix": timeutil.TimeStampNow()})).
		OrderBy("id").Limit(min(room, agent.MaxACPChecks)).Find(&rows)
	var jobs []agent.ACPCheck
	for _, c := range rows {
		if err != nil {
			break
		}
		until := time.Now().Add(acpCheckClaim)
		var took bool
		took, err = affected(db.Exec(ctx, "UPDATE `anorak_acp_agent_check` SET state = ?, claim_gen = ?, expires_unix = ? WHERE id = ? AND claim_gen = ? AND state = ?",
			anorak_model.ModelCheckClaimed, c.ClaimGen+1, until.Unix(), c.ID, c.ClaimGen, anorak_model.ModelCheckQueued))
		if err == nil && took {
			jobs = append(jobs, agent.ACPCheck{ID: c.ID, ClaimGen: c.ClaimGen + 1, Person: c.Person, Pin: c.Candidate, ExpiresAt: until})
		}
	}
	if err != nil {
		log.Error("%s ACP checks for host %d: %v", logPrefix, host.ID, err)
	}
	return jobs
}

// ApplyACPCheck takes a host's result of a check it claimed: dropped unless the claim is the latest, given back to the
// queue when the host was busy, else kept on the check; a passed update's check then pins its candidate, while the pin
// is still at the revision it updates.
func ApplyACPCheck(ctx context.Context, host *anorak_model.AgentRunner, id int64, in *agent.ACPCheckResult) error {
	var update *anorak_model.ACPAgentCheck
	err := db.WithTx(ctx, func(ctx context.Context) error {
		c, has, err := db.Get[anorak_model.ACPAgentCheck](ctx, builder.Eq{"id": id, "runner_id": host.ID})
		if err != nil {
			return err
		}
		if !has || c.ClaimGen != in.ClaimGen || c.State != anorak_model.ModelCheckClaimed {
			return errACPCheckFenced
		}
		if in.Busy {
			_, err := db.GetEngine(ctx).ID(c.ID).Cols("state", "expires_unix").Update(&anorak_model.ACPAgentCheck{
				State: anorak_model.ModelCheckQueued, ExpiresUnix: timeutil.TimeStamp(time.Now().Add(acpCheckPickup).Unix()),
			})
			return err
		}
		res := in.Clean()
		if _, err := db.GetEngine(ctx).ID(c.ID).Cols("state", "result").Update(&anorak_model.ACPAgentCheck{State: anorak_model.ModelCheckDone, Result: res}); err != nil {
			return err
		}
		if c.Purpose == anorak_model.ACPCheckUpdate && res.Problem == "" {
			c.Result, update = res, c
		}
		return nil
	})
	if err != nil || update == nil {
		return err
	}
	pin, err := checkedPin(ctx, update, update.Result) // outside the transaction: it may ask the registry
	if err != nil {
		log.Warn("%s update %s from the ACP list: %v", logPrefix, update.AgentID, err)
		return nil // a package set the registry doesn't confirm pins nothing; the check keeps its result
	}
	a, has, err := db.Get[anorak_model.ACPAgent](ctx, builder.Eq{"agent_id": update.AgentID})
	if err != nil || !has {
		return err
	}
	if changed, err := savePin(ctx, a.ID, update.BaseRevision, pin); err != nil || !changed {
		return err // a pin removed or changed since keeps it: the result stays on the check
	}
	return LoadACPAgents(ctx)
}

// savePin replaces an agent's pin while it is still at base, and reports whether it was.
func savePin(ctx context.Context, id, base int64, pin agent.ACPAgent) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "revision": base}).Cols("pin", "revision").
		Update(&anorak_model.ACPAgent{Pin: pin, Revision: pin.Revision})
	return n == 1, err
}

// AllowACPAgent adds the agent a passed Add check checked, with the sign-in command and mode the admin set.
func AllowACPAgent(ctx context.Context, doer, checkID int64, signIn []string, mode string) error {
	c, has, err := db.Get[anorak_model.ACPAgentCheck](ctx, builder.Eq{"id": checkID, "purpose": anorak_model.ACPCheckAdd})
	if err != nil {
		return err
	}
	if !has || c.State != anorak_model.ModelCheckDone || c.Result.Problem != "" || time.Since(c.UpdatedUnix.AsTime()) > anorak_model.ACPCheckKept {
		return errACPCheckNotOK
	}
	pin, err := checkedPin(ctx, c, c.Result) // before the transaction: it may ask the registry
	if err != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		pins, err := ACPAgentPins(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(pins, func(p agent.ACPAgent) bool { return p.ID == c.AgentID }) {
			return errACPAgentThere
		}
		if len(pins) >= agent.MaxACPAgents {
			return errACPAgentMany
		}
		pin.Revision, pin.SignIn, pin.Mode = 1, signIn, mode
		if err := pin.Validate(); err != nil {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
		}
		return db.Insert(ctx, &anorak_model.ACPAgent{AgentID: pin.ID, Pin: pin, Revision: pin.Revision, ListVersion: pin.Version, AddedBy: doer})
	})
	if err != nil {
		return err
	}
	return LoadACPAgents(ctx)
}

// UpdateACPAgent queues a check of the agent's candidate version on the host, which pins it once it passes.
func UpdateACPAgent(ctx context.Context, doer, hostID int64, candidate agent.ACPAgent) (int64, error) {
	a, has, err := db.Get[anorak_model.ACPAgent](ctx, builder.Eq{"agent_id": candidate.ID})
	if err != nil {
		return 0, err
	}
	if !has {
		return 0, errACPAgentGone
	}
	candidate.Revision, candidate.SignIn, candidate.Mode = a.Pin.Revision+1, a.Pin.SignIn, a.Pin.Mode
	return QueueACPCheck(ctx, doer, hostID, anorak_model.ACPCheckUpdate, candidate, a.Pin.Revision)
}

// TryAgainACPAgent pins the agent again with a new revision, so every host installs it afresh: after a download that
// didn't match or files that changed.
func TryAgainACPAgent(ctx context.Context, agentID string) error {
	err := db.WithTx(ctx, func(ctx context.Context) error {
		a, has, err := db.Get[anorak_model.ACPAgent](ctx, builder.Eq{"agent_id": agentID})
		if err != nil {
			return err
		}
		if !has {
			return errACPAgentGone
		}
		pin := a.Pin
		pin.Revision++
		if saved, err := savePin(ctx, a.ID, a.Revision, pin); err != nil || !saved {
			return cmpErr(err, errACPAgentChanged)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return LoadACPAgents(ctx)
}

// EditACPAgent changes an agent's sign-in command and start mode, checked against its pin at base, with a new revision:
// a host's install keeps the pin its sign-in reads, so every host installs it again, as after Try again.
func EditACPAgent(ctx context.Context, agentID string, base int64, signIn []string, mode string) error {
	err := db.WithTx(ctx, func(ctx context.Context) error {
		a, has, err := db.Get[anorak_model.ACPAgent](ctx, builder.Eq{"agent_id": agentID})
		if err != nil {
			return err
		}
		if !has {
			return errACPAgentGone
		}
		if a.Revision != base {
			return errACPAgentChanged // its program may be another since the command was checked
		}
		pin := a.Pin
		pin.SignIn, pin.Mode = signIn, mode
		pin.Revision++
		if err := pin.Validate(); err != nil {
			return agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
		}
		if saved, err := savePin(ctx, a.ID, a.Revision, pin); err != nil || !saved {
			return cmpErr(err, errACPAgentChanged)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return LoadACPAgents(ctx)
}

// RemoveACPAgent takes an agent away: hosts remove it once no turn runs it.
func RemoveACPAgent(ctx context.Context, agentID string) error {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"agent_id": agentID}).Delete(new(anorak_model.ACPAgent))
	if err != nil {
		return err
	}
	if n == 0 {
		return errACPAgentGone
	}
	return LoadACPAgents(ctx)
}

// checkedPin is a check's candidate with the package set its check worked out, which the registry confirms.
func checkedPin(ctx context.Context, c *anorak_model.ACPAgentCheck, res agent.ACPCheckResult) (agent.ACPAgent, error) {
	pin := c.Candidate
	if pin.Package == nil {
		return pin, nil
	}
	pkg := *pin.Package
	pkg.Lock, pkg.Bin = res.Lock, res.Bin
	pin.Package = &pkg
	if err := pin.Validate(); err != nil {
		return pin, err
	}
	return pin, crossCheckPackage(ctx, &pin)
}
