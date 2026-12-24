// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// agentsMinGitVersion is the first git with proc-receive, without which the pre-receive hook never sees pushes to
// refs/anorak/*, so it could not refuse them.
const agentsMinGitVersion = "2.29"

// initAgents reads app.ini's [anorak.agents] ENABLED, which overrides the switch on the admin Agents page when set.
func initAgents() error {
	section := setting.CfgProvider.Section("anorak.agents")
	anorak_model.AgentsINI = optional.None[bool]()
	if section.HasKey("ENABLED") {
		anorak_model.AgentsINI = optional.Some(section.Key("ENABLED").MustBool(false))
	}
	anorak_model.PreviewsINI = optional.None[bool]()
	if section.HasKey("PREVIEWS") {
		anorak_model.PreviewsINI = optional.Some(section.Key("PREVIEWS").MustBool(false))
	}
	anorak_model.AgentsBlocked = ""
	if !git.DefaultFeatures().CheckVersionAtLeast(agentsMinGitVersion) {
		if anorak_model.AgentsINI.ValueOrDefault(false) {
			return fmt.Errorf("[anorak.agents] ENABLED needs git %s or newer, found %s", agentsMinGitVersion, git.DefaultFeatures().VersionInfo())
		}
		anorak_model.AgentsBlocked = fmt.Sprintf("Agents need git %s or newer, and this server has %s.", agentsMinGitVersion, git.DefaultFeatures().VersionInfo())
	}
	if err := loadRedactRules(); err != nil {
		return err
	}
	// Every repo has the unit by default, forks and templates too, unless the admin chose that kind's defaults, and
	// whether agents are on or off, so turning them on needs nothing more. Mirrors never get it, as they can't run agents.
	unit_model.DefaultMirrorRepoUnits = slices.DeleteFunc(unit_model.DefaultMirrorRepoUnits, isAgentsUnit)
	for units, chosen := range map[*[]unit_model.Type][]string{
		&unit_model.DefaultRepoUnits:         setting.Repository.DefaultRepoUnits,
		&unit_model.DefaultForkRepoUnits:     setting.Repository.DefaultForkRepoUnits,
		&unit_model.DefaultTemplateRepoUnits: setting.Repository.DefaultTemplateRepoUnits,
	} {
		if !adminChoseUnits(chosen) && !unit_model.TypeAgents.UnitGlobalDisabled() && !slices.Contains(*units, unit_model.TypeAgents) {
			*units = append(*units, unit_model.TypeAgents)
		}
	}
	return nil
}

// agentsUnitBatch is how many repos one insert gives the unit, within every database's limit on parameters.
var agentsUnitBatch = func() int { return db.MaxBatchInsertSize(new(repo_model.RepoUnit)) }

// agentsUnitOnEveryRepoKey marks, in app_state, that the repos made before every repo had the Agents unit got it, so
// a repo whose admin turns it off afterwards keeps it off.
const agentsUnitOnEveryRepoKey = "anorak.agents.unit_on_every_repo"

// addAgentsUnitToEveryRepo gives every repo but mirrors the Agents unit, once
//. While an admin disables the unit it waits. The global lock
// keeps two server processes from doing it at once only when they share it, as Gitea's own setup with several
// processes has them do.
var addAgentsUnitToEveryRepo = func(ctx context.Context) error {
	if unit_model.TypeAgents.UnitGlobalDisabled() {
		return nil
	}
	release, err := globallock.Lock(ctx, agentsUnitOnEveryRepoKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, agentsUnitOnEveryRepoKey); err != nil || done != "" {
		return err
	}
	for {
		var ids []int64
		if err := db.GetEngine(ctx).Table(new(repo_model.Repository)).Where(builder.Eq{"is_mirror": false}.Or(builder.IsNull{"is_mirror"})).
			And("id NOT IN (SELECT repo_id FROM repo_unit WHERE type = ?)", unit_model.TypeAgents).Cols("id").Limit(agentsUnitBatch()).Find(&ids); err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		units := make([]*repo_model.RepoUnit, 0, len(ids))
		for _, id := range ids {
			units = append(units, &repo_model.RepoUnit{RepoID: id, Type: unit_model.TypeAgents})
		}
		if err := db.Insert(ctx, units); err != nil {
			return err
		}
	}
	return system_model.SaveAppStateContent(ctx, agentsUnitOnEveryRepoKey, "done")
}

func isAgentsUnit(t unit_model.Type) bool { return t == unit_model.TypeAgents }

// AgentsOn is anorak_model.AgentsOn.
func AgentsOn(ctx context.Context) bool {
	return anorak_model.AgentsOn(ctx)
}

// AgentsEligible is anorak_model.AgentsEligible.
func AgentsEligible(ctx context.Context, repo *repo_model.Repository) bool {
	return anorak_model.AgentsEligible(ctx, repo)
}

// CanRunAgents is anorak_model.CanRunAgents, the one check for using a repo's agents and terminals.
func CanRunAgents(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository) (bool, error) {
	return anorak_model.CanRunAgentsErr(ctx, doer, perm, repo)
}

// CanConnectAgents is anorak_model.CanConnectAgentsErr, the check for signing in to the engines of the hosts that map
// the doer.
func CanConnectAgents(ctx context.Context, doer *user_model.User) (bool, error) {
	return anorak_model.CanConnectAgentsErr(ctx, doer)
}

// CanReadAgents is the check for reading tasks and their conversations, which follows Code read.
func CanReadAgents(ctx context.Context, perm access_model.Permission) bool {
	return perm.CanRead(unit_model.TypeCode) && AgentsOn(ctx)
}
