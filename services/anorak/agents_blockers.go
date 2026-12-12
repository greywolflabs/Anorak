// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"maps"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
)

// BlockedHost is the host a blocked turn ran on, as its task's page offers it to a viewer: its settings page for
// whoever manages it, and whether it is the viewer's own host.
type BlockedHost struct {
	Turn string `json:"turn"`
	Name string `json:"name"`
	Link string `json:"link,omitempty"`
	Own  bool   `json:"own,omitempty"`
}

// TaskBlockedHost is the host of a task failed with workspace_blocked, for doer, read again on every call so a host
// gone or a permission lost since shows no link; none when the task isn't blocked or doer may do nothing about it.
func TaskBlockedHost(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask) (*BlockedHost, bool, error) {
	if doer == nil || task.Status != agent.StatusFailed || task.FailReason != agent.FailWorkspaceBlocked {
		return nil, false, nil
	}
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID) // the lease the failed attempt held, until the next one
	if err != nil || !has {
		return nil, false, err
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, lease.RunnerID)
	if err != nil || !has {
		return nil, false, err
	}
	link, err := agentHostPageFor(ctx, doer, host)
	if err != nil {
		return nil, false, err
	}
	own := host.Level == anorak_model.HostLevelPerson && host.OwnerID == doer.ID
	if link == "" && !own {
		return nil, false, nil
	}
	return &BlockedHost{Turn: task.TurnID, Name: host.Name, Link: link, Own: own}, true, nil
}

// agentHostPageFor is the host's settings page if doer may open it, as the pages themselves allow: site admins any
// host's in Site Administration, an organization's owners its hosts', a repo's admins its own host's; empty otherwise.
func agentHostPageFor(ctx context.Context, doer *user_model.User, host *anorak_model.AgentRunner) (string, error) {
	if doer.IsAdmin {
		return fmt.Sprintf("%s/-/admin/agents/hosts/%d", setting.AppSubURL, host.ID), nil
	}
	switch host.Level {
	case anorak_model.HostLevelOrg:
		owner, err := organization.IsOrganizationOwner(ctx, host.OwnerID, doer.ID)
		if err != nil || !owner {
			return "", err
		}
		org, err := organization.GetOrgByID(ctx, host.OwnerID)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s/settings/agents/hosts/%d", org.AsUser().OrganisationLink(), host.ID), nil
	case anorak_model.HostLevelRepo:
		repo, err := repo_model.GetRepositoryByID(ctx, host.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil || !perm.IsAdmin() {
			return "", err
		}
		return fmt.Sprintf("%s/settings/agents/hosts/%d", repo.Link(), host.ID), nil
	}
	return "", nil
}

// AgentHostBlocker is one of a host's blockers as its page shows it to a viewer.
type AgentHostBlocker struct {
	agent.InventoryEntry
	PersonName string // empty for someone gone or hidden from the viewer
	RepoName   string // empty for a repo gone or hidden from the viewer
	Detail     string // the host's own words, for site admins only
}

// AgentHostNames names the people and repos a host's page lists, as far as its viewer may see them: all of them for
// site admins; for an organization's owners or a repo's admins, a person only while the host maps them and a repo only
// within the host's scope.
func AgentHostNames(ctx context.Context, host *anorak_model.AgentRunner, siteAdmin bool, personIDs, repoIDs []int64) (map[int64]*user_model.User, map[int64]*repo_model.Repository, error) {
	if !siteAdmin {
		var mapped []anorak_model.AgentHostUser
		if err := db.GetEngine(ctx).Where("host_id = ?", host.ID).Find(&mapped); err != nil {
			return nil, nil, err
		}
		personIDs = slices.DeleteFunc(slices.Clone(personIDs), func(id int64) bool {
			return !slices.ContainsFunc(mapped, func(m anorak_model.AgentHostUser) bool { return m.UserID == id })
		})
	}
	people, err := user_model.GetUsersMapByIDs(ctx, personIDs)
	if err != nil {
		return nil, nil, err
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs)
	if err != nil {
		return nil, nil, err
	}
	if !siteAdmin {
		maps.DeleteFunc(repos, func(_ int64, r *repo_model.Repository) bool {
			switch host.Level {
			case anorak_model.HostLevelOrg:
				return r.OwnerID != host.OwnerID
			case anorak_model.HostLevelRepo:
				return r.ID != host.RepoID
			}
			return true // the instance's hosts and people's own, whose pages only site admins open
		})
	}
	return people, repos, nil
}

// AgentHostBlockers are the blockers host last listed, named as AgentHostNames allows, with the detail, which may hold
// paths, other people's IDs or a server's refusal, only for site admins.
func AgentHostBlockers(ctx context.Context, host *anorak_model.AgentRunner, siteAdmin bool) ([]*AgentHostBlocker, error) {
	if host.Blockers == nil || len(host.Blockers.Entries) == 0 {
		return nil, nil
	}
	var personIDs, repoIDs []int64
	for _, e := range host.Blockers.Entries {
		personIDs, repoIDs = append(personIDs, e.Person), append(repoIDs, e.Repo)
	}
	people, repos, err := AgentHostNames(ctx, host, siteAdmin, personIDs, repoIDs)
	if err != nil {
		return nil, err
	}
	out := make([]*AgentHostBlocker, 0, len(host.Blockers.Entries))
	for _, e := range host.Blockers.Entries {
		b := &AgentHostBlocker{InventoryEntry: e}
		if u := people[e.Person]; u != nil {
			b.PersonName = u.Name
		}
		if r := repos[e.Repo]; r != nil {
			b.RepoName = r.FullName()
		}
		if siteAdmin && e.Blocker != nil {
			b.Detail = e.Blocker.Detail
		}
		out = append(out, b)
	}
	return out, nil
}

// ID is the entry's ID, which `anorak agent-runner clear` takes on the host.
func (b *AgentHostBlocker) ID() string { return b.Identity().EntryID() }

// Code is the entry's blocker, a folder the host couldn't safely recover when it names none.
func (b *AgentHostBlocker) Code() agent.BlockerCode {
	if b.Blocker != nil {
		return b.Blocker.Code
	}
	return agent.BlockerRecoveryRequired
}
