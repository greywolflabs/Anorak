// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/services/audit"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

func runnerLockKey(hostID int64) string { return fmt.Sprintf("anorak_agents_runner_%d", hostID) }

// RetireAgentHost starts a host's retirement: from then on it
// is never picked, polled or leased, and the turns it holds are stopped with host_retired. It takes the host's lock,
// the lock dispatch takes first, and then the agent lock of every repo it could be leasing in, in order, catching their
// tasks up, so a grant either lands before the mark and is stopped or sees the host retiring. Starting it again keeps
// the first retirement. It answers the retirement's ID.
func RetireAgentHost(ctx context.Context, host *anorak_model.AgentRunner) (retirementID string, err error) {
	if host.Level == anorak_model.HostLevelPerson { // under the lock making one takes, so it never hands out a host retiring meanwhile
		err = globallock.LockAndDo(ctx, anorak_model.HostScopeLockKey(host.Scope()), func(ctx context.Context) error {
			retirementID, err = retireAgentHost(ctx, host)
			return err
		})
		return retirementID, err
	}
	return retireAgentHost(ctx, host)
}

func retireAgentHost(ctx context.Context, host *anorak_model.AgentRunner) (retirementID string, err error) {
	var stopping []*anorak_model.AgentTask
	err = globallock.LockAndDo(ctx, runnerLockKey(host.ID), func(ctx context.Context) error {
		release, err := lockHostRepos(ctx, host.ID)
		if err != nil {
			return err
		}
		defer release()
		return db.WithTx(ctx, func(ctx context.Context) error {
			if retirementID, err = anorak_model.MarkAgentHostRetiring(ctx, host.ID, newAgentID()); err != nil {
				return err
			}
			return db.GetEngine(ctx).Where(builder.Eq{"pending_stop": anorak_model.StopHostRetired}).
				And(builder.In("id", builder.Select("task_id").From("anorak_agent_lease").Where(builder.Eq{"runner_id": host.ID}))).
				Find(&stopping)
		})
	})
	if errors.Is(err, anorak_model.ErrAgentHostGone) { // finished or forgotten since the caller read it
		return "", errRunnerNotFound
	}
	if err != nil {
		return "", err
	}
	host.State, host.RetirementID = anorak_model.HostRetiring, retirementID
	for _, task := range stopping { // reconciliation writes any a crash leaves
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			log.Error("%s agents stop for a retiring host in repo %d: %v", logPrefix, task.RepoID, err)
			continue
		}
		logAgentError("stop for a retiring host", repo, task.Index, writePendingStop(ctx, repo, task.Index))
	}
	return retirementID, nil
}

// lockHostRepos takes, in order, the agent lock of every repo a host could be leasing in. Call it under the host's lock.
func lockHostRepos(ctx context.Context, hostID int64) (func(), error) {
	var repos []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentRepoSetting)).Where("host_id = ?", hostID).Cols("repo_id").Find(&repos); err != nil {
		return nil, err
	}
	var leased []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("runner_id = ?", hostID).Cols("repo_id").Find(&leased); err != nil {
		return nil, err
	}
	var releases []func()
	release := func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}
	for _, repoID := range slices.Compact(slices.Sorted(slices.Values(append(repos, leased...)))) {
		r, err := anorak_model.LockAgentRepoForFence(ctx, repoID)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, r)
	}
	return release, nil
}

var errNotRetiring = agentErr(http.StatusConflict, "not_retiring", "the host isn't retiring: remove it first, and forget it only if its retirement can't finish")

// ForgetAgentHost gives up a retiring host's retirement under that ID: the server stops waiting for it and deletes it at
// once, as its retirement would once finished. Saves of its work not uploaded yet are cancelled, completed ones stay,
// and the turns it ran end; what is left on the machine is its admin's to clean up.
func ForgetAgentHost(ctx context.Context, host *anorak_model.AgentRunner, retirementID string) error {
	var leases []*anorak_model.AgentLease
	var cancelled []*anorak_model.AgentSave
	err := globallock.LockAndDo(ctx, runnerLockKey(host.ID), func(ctx context.Context) error {
		release, err := lockHostRepos(ctx, host.ID)
		if err != nil {
			return err
		}
		defer release()
		return db.WithTx(ctx, func(ctx context.Context) error {
			current, has, err := db.GetByID[anorak_model.AgentRunner](ctx, host.ID)
			switch {
			case err != nil:
				return err
			case !has:
				return errRunnerNotFound
			case current.Active():
				return errNotRetiring
			case current.RetirementID != retirementID:
				return errRetirementConflict
			}
			// its evidence goes first: a save's completion racing this has landed, and stays, or is refused
			if err := anorak_model.DeleteAgentHosts(ctx, builder.Eq{"id": host.ID}); err != nil {
				return err
			}
			if err := db.GetEngine(ctx).Where("host_id = ? AND state = ?", host.ID, anorak_model.SavePending).Find(&cancelled); err != nil {
				return err
			}
			if err := anorak_model.CancelPendingAgentSavesOfHost(ctx, host.ID); err != nil {
				return err
			}
			if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("runner_id = ? AND state = ?", host.ID, anorak_model.LeaseActive).
				Update(map[string]any{"state": anorak_model.LeaseExpiring}); err != nil {
				return err
			}
			return db.GetEngine(ctx).Where("runner_id = ? AND state = ?", host.ID, anorak_model.LeaseExpiring).Find(&leases)
		})
	})
	if err != nil {
		return err
	}
	if IsPersonHost(host) {
		KickPeople()
	}
	log.Info("%s agents forgot retiring host %d (retirement %s)", logPrefix, host.ID, retirementID)
	recordAgentHostForget(ctx, host, retirementID)
	publishSaveHints(cancelled...)
	endLeases(ctx, leases) // endForgottenHostTurns ends any a crash leaves, also while agents are off
	return nil
}

var agentHostForget = audit.ScopedActions{
	Repo: audit_model.RepositoryAnorakAgentHostForget, Org: audit_model.OrganizationAnorakAgentHostForget, System: audit_model.SystemAnorakAgentHostForget,
}

// recordAgentHostForget writes who forgot the host to its level's audit log, or the instance's once its organization or
// repo is gone.
func recordAgentHostForget(ctx context.Context, host *anorak_model.AgentRunner, retirementID string) {
	var owner *user_model.User
	var repo *repo_model.Repository
	switch host.Level {
	case anorak_model.HostLevelRepo:
		repo, _ = repo_model.GetRepositoryByID(ctx, host.RepoID)
	case anorak_model.HostLevelOrg:
		if org, err := user_model.GetUserByID(ctx, host.OwnerID); err == nil && org.IsOrganization() {
			owner = org
		}
	}
	meta := []any{"agent_host", host.Name, "agent_host_id", host.ID, "retirement", retirementID}
	if host.Level == anorak_model.HostLevelPerson {
		meta = append(meta, "person_id", host.OwnerID)
	}
	audit.RecordScoped(ctx, owner, repo, agentHostForget, meta...)
}

// endLeases ends the leases of hosts that are gone, writing the stop a turn is due first, such as a transfer's, so a
// lost lease never takes its place.
func endLeases(ctx context.Context, leases []*anorak_model.AgentLease) {
	for _, lease := range leases {
		repo, err := repo_model.GetRepositoryByID(ctx, lease.RepoID)
		if err != nil {
			log.Error("%s agents end a gone host's turn in repo %d: %v", logPrefix, lease.RepoID, err)
			continue
		}
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, lease.TaskID)
		if err != nil {
			logAgentError("end a gone host's turn", repo, lease.TaskID, err)
			continue
		}
		if has && task.PendingStop != "" {
			logAgentError("stop a gone host's turn", repo, task.Index, writePendingStop(ctx, repo, task.Index))
		}
		logAgentError("end a gone host's turn", repo, lease.TaskID, ExpireLease(ctx, repo, lease))
	}
}

// registerEndForgottenTurnsTask ends, also while agents are off, the turns of hosts that are gone which a crash left.
var registerEndForgottenTurnsTask = func() error {
	return cron.RegisterTask("anorak_end_forgotten_host_turns", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return endForgottenHostTurns(ctx)
		})
}

// endForgottenHostTurns writes the stops a retiring host's turns were marked for, such as by its organization's
// deletion, which only reconciliation writes otherwise, and ends the leases of hosts that are gone, such as one
// forgotten before its turns were ended. It runs also while agents are off.
func endForgottenHostTurns(ctx context.Context) error {
	retiring := builder.Select("id").From("anorak_agent_runner").Where(builder.Eq{"state": anorak_model.HostRetiring})
	var stopping []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.Neq{"pending_stop": ""}.And(builder.In("id",
		builder.Select("task_id").From("anorak_agent_lease").Where(builder.In("runner_id", retiring))))).Find(&stopping); err != nil {
		return err
	}
	for _, task := range stopping {
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			log.Error("%s agents stop a retiring host's turn in repo %d: %v", logPrefix, task.RepoID, err)
			continue
		}
		logAgentError("stop a retiring host's turn", repo, task.Index, writePendingStop(ctx, repo, task.Index))
	}
	gone := builder.NotIn("runner_id", builder.Select("id").From("anorak_agent_runner"))
	if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where(builder.Eq{"state": anorak_model.LeaseActive}.And(gone)).
		Update(map[string]any{"state": anorak_model.LeaseExpiring}); err != nil {
		return err
	}
	var leases []*anorak_model.AgentLease
	if err := db.GetEngine(ctx).Where(builder.Eq{"state": anorak_model.LeaseExpiring}.And(gone)).Find(&leases); err != nil {
		return err
	}
	endLeases(ctx, leases)
	return nil
}
