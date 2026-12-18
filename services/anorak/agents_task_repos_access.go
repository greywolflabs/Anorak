// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// Sureness answers a privacy question the server may be unable to settle (docs/anorak/agents.md, "Who may add a repo,
// and privacy").
type Sureness string

const (
	SureNo  Sureness = "no"
	SureYes Sureness = "yes"
	Unsure  Sureness = "unsure"
)

// privacyBound is how many people with access the server compares one by one before it answers Unsure.
var privacyBound = 500

// Readers classes, widest first: anyone, everyone signed in who isn't restricted, only the people given access.
const (
	classGiven    = 1
	classSignedIn = 2
	classAnyone   = 3
)

func readersClass(ctx context.Context, repo *repo_model.Repository) (int, error) {
	if err := repo.LoadOwner(ctx); err != nil {
		return 0, err
	}
	if repo.IsPrivate || repo.Owner.Visibility.IsPrivate() {
		return classGiven, nil
	}
	if !setting.Service.RequireSignInViewStrict && repo.Owner.Visibility.IsPublic() {
		perm, err := access_model.GetIndividualUserRepoPermission(ctx, repo, nil)
		if err != nil {
			return 0, err
		}
		if perm.CanRead(unit_model.TypeCode) {
			return classAnyone, nil
		}
	}
	return classSignedIn, nil
}

// comparePrivacy says whether added is more private than home (someone who reads home's code can't read added's) and
// whether it is more open (the reverse), from effective permissions, recomputed on every call.
func comparePrivacy(ctx context.Context, home, added *repo_model.Repository) (morePrivate, moreOpen Sureness) {
	hc, err := readersClass(ctx, home)
	if err != nil {
		return Unsure, Unsure
	}
	ac, err := readersClass(ctx, added)
	if err != nil {
		return Unsure, Unsure
	}
	return readsOnlyFirst(ctx, home, hc, added, ac), readsOnlyFirst(ctx, added, ac, home, hc)
}

// readsOnlyFirst says whether someone who reads first's code can't read second's: yes when first's class is wider,
// no when anyone reads second, else first's people given access are compared one by one, only the restricted ones
// when everyone signed in reads second, since they see only what they were given.
func readsOnlyFirst(ctx context.Context, first *repo_model.Repository, fc int, second *repo_model.Repository, sc int) Sureness {
	switch {
	case fc > sc:
		return SureYes
	case sc == classAnyone:
		return SureNo
	}
	ids, err := access_model.GetUserIDsWithAnyUnitAccess(ctx, first, perm_model.AccessModeRead, unit_model.TypeCode)
	if err != nil {
		return Unsure
	}
	if sc == classSignedIn {
		if ids, err = restrictedOf(ctx, ids); err != nil {
			return Unsure
		}
	}
	if len(ids) > privacyBound {
		return Unsure
	}
	users, err := user_model.GetUsersMapByIDs(ctx, ids.Values())
	if err != nil {
		return Unsure
	}
	for _, u := range users {
		p1, err := access_model.GetIndividualUserRepoPermission(ctx, first, u)
		if err != nil {
			return Unsure
		}
		if !p1.CanRead(unit_model.TypeCode) {
			continue
		}
		p2, err := access_model.GetIndividualUserRepoPermission(ctx, second, u)
		if err != nil {
			return Unsure
		}
		if !p2.CanRead(unit_model.TypeCode) {
			return SureYes
		}
	}
	return SureNo
}

func restrictedOf(ctx context.Context, ids container.Set[int64]) (container.Set[int64], error) {
	out := container.Set[int64]{}
	if len(ids) == 0 {
		return out, nil
	}
	var restricted []int64
	if err := db.GetEngine(ctx).Table("user").Where(builder.In("id", ids.Values()).And(builder.Eq{"is_restricted": true})).Cols("id").Find(&restricted); err != nil {
		return nil, err
	}
	out.AddMultiple(restricted...)
	return out, nil
}

// addedRepoRefusal is why driver can't have the task of home change added, nil when it can: the rules of "Who may
// add a repo", checked when it is added, at dispatch and on every git request of the task's push token. A repo the
// driver can't read answers as one that doesn't exist.
func addedRepoRefusal(ctx context.Context, driver *user_model.User, home, added *repo_model.Repository) (*AgentError, error) {
	name := added.FullName()
	if added.ID == home.ID {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s is the task's own repository", name), nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, added, driver)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return agentErr(http.StatusNotFound, "not_found", "there is no repository %s you can read", name), nil
	}
	kind, why := "", ""
	if hidden, err := repo_model.IsHiddenRepo(ctx, added.ID); err != nil {
		return nil, err
	} else if hidden {
		kind, why = "a hidden repository", "hidden"
	}
	if fleet, err := anorak_model.IsFleetRepo(ctx, added.ID); err != nil {
		return nil, err
	} else if fleet {
		kind, why = "the runner fleet's repository", "fleet"
	}
	if pipelines, err := anorak_model.IsPipelineRepo(ctx, added.ID); err != nil {
		return nil, err
	} else if pipelines {
		kind, why = "a pipeline repository", "pipelines"
	}
	switch {
	case added.IsArchived:
		kind, why = "archived", "archived"
	case added.IsMirror:
		kind, why = "a mirror", "mirror"
	}
	if kind != "" {
		return refusedFor(why, agentErr(http.StatusUnprocessableEntity, "invalid", "%s is %s: a task changes only code repositories it can push to", name, kind)), nil
	}
	hc, err := readersClass(ctx, home)
	if err != nil {
		return nil, err
	}
	ac, err := readersClass(ctx, added)
	if err != nil {
		return nil, err
	}
	if ac == classGiven && hc > classGiven {
		return refusedFor("private_home_open", agentErr(http.StatusUnprocessableEntity, "added_repo_private", "%s is private and %s isn't: a private repository joins only a private repository's task", name, home.FullName())), nil
	}
	if !perm.CanWrite(unit_model.TypeCode) {
		return refusedFor("no_push", agentErr(http.StatusForbidden, "refused", "%s can't push to %s", driver.Name, name)), nil
	}
	if ok, err := CanRunAgents(ctx, driver, perm, added); err != nil {
		return nil, err
	} else if !ok {
		return refusedFor("no_agents", agentErr(http.StatusForbidden, "refused", "%s can't use agents in %s", driver.Name, name)), nil
	}
	return nil, nil //nolint:nilnil // nil is "it may"
}

// refusedFor puts why a repo can't be added in the refusal's current, as the repo picker words it.
func refusedFor(why string, e *AgentError) *AgentError {
	e.Current = map[string]any{"why": why}
	return e
}

// morePrivateThan reports whether added may be more private than task's own repo, as the add warned: unsure counts.
func morePrivateThan(ctx context.Context, task *anorak_model.AgentTask, added *repo_model.Repository) bool {
	home, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return true
	}
	more, _ := comparePrivacy(ctx, home, added)
	return more != SureNo
}
