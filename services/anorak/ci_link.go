// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
)

// LinkableCIRepos is the CI repos doer may link repo to: those repo may use whose code doer can read.
func LinkableCIRepos(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) ([]*repo_model.Repository, error) {
	visible, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return nil, err
	}
	readable := visible[:0]
	for _, ci := range visible {
		perm, err := access_model.GetDoerRepoPermission(ctx, ci, doer)
		if err != nil {
			return nil, err
		}
		if ci.ID != repo.ID && perm.CanRead(unit_model.TypeCode) {
			readable = append(readable, ci)
		}
	}
	return readable, nil
}

// ErrLinkNeedsAdmin refuses a link or unlink by someone who isn't an admin of the code repo.
var ErrLinkNeedsAdmin = util.NewPermissionDeniedErrorf("linking a pipeline repository makes its pipelines run here: it needs a repository admin")

// checkLinkAdmin refuses doer unless they are an admin of repo.
func checkLinkAdmin(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.IsAdmin() {
		return ErrLinkNeedsAdmin
	}
	if repo.IsArchived {
		return util.NewInvalidArgumentErrorf("%s is archived", repo.FullName())
	}
	return nil
}

// LinkCIRepo links repo to the CI repo ci, for doer, an admin of repo, and brings in ci's pipelines: each starts here as
// its Starts on says. Linking what is linked already changes nothing.
func LinkCIRepo(ctx context.Context, doer *user_model.User, repo, ci *repo_model.Repository) error {
	if err := checkLinkAdmin(ctx, doer, repo); err != nil {
		return err
	}
	linkable, err := LinkableCIRepos(ctx, doer, repo)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(linkable, func(r *repo_model.Repository) bool { return r.ID == ci.ID }) {
		return util.NewInvalidArgumentErrorf("%s is not a pipeline repository this repository can use", ci.FullName())
	}
	var added bool
	if err := withLinkLocks(ctx, repo.ID, ci.ID, func() (err error) {
		added, err = addCILink(ctx, doer, repo, ci)
		return err
	}); err != nil || !added {
		return err
	}
	if err := SyncStartRules(ctx, ci, TriggerChangeBy{Doer: doer}, false); err != nil { // linked either way: the next push or check retries
		log.Error("%s start rules of %s after linking %s: %v", logPrefix, ci.FullName(), repo.FullName(), err)
	}
	return nil
}

// addCILink links repo to ci as doer, recorded once.
func addCILink(ctx context.Context, doer *user_model.User, repo, ci *repo_model.Repository) (bool, error) {
	added, err := anorak_model.AddCILink(ctx, repo.ID, ci.ID, doer.ID)
	if err != nil || !added {
		return false, err
	}
	audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkAdd, repo, "ci_repo", ci.FullName(), "ci_repo_id", ci.ID)
	return true, nil
}

// UnlinkCIRepo stops ci's pipelines starting in repo: its rows for them go, their runs stay. The uses of single
// pipelines from ci keep running.
func UnlinkCIRepo(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ciRepoID int64) error {
	if err := checkLinkAdmin(ctx, doer, repo); err != nil {
		return err
	}
	return withLinkLocks(ctx, repo.ID, ciRepoID, func() error {
		removed, err := anorak_model.RemoveCILink(ctx, repo.ID, ciRepoID)
		if err != nil || !removed {
			return err
		}
		name := strconv.FormatInt(ciRepoID, 10)
		if ci, err := repo_model.GetRepositoryByID(ctx, ciRepoID); err == nil {
			name = ci.FullName()
		}
		audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkRemove, repo, "ci_repo", name, "ci_repo_id", ciRepoID)
		return dropUnlinkedRows(ctx, TriggerChangeBy{Doer: doer}, repo, ciRepoID) // the sweep finishes what a failure leaves
	})
}

// withLinkLocks runs fn holding ciRepoID's start rules lock and then the pair's, the order every sync takes them in, so
// a link, an unlink, a sweep and a sync of the pair never interleave.
func withLinkLocks(ctx context.Context, repoID, ciRepoID int64, fn func() error) error {
	release, err := startRulesLock(ctx, ciRepoID)
	if err != nil {
		return err
	}
	defer release()
	releasePair, err := globallock.Lock(ctx, ciLinkLockKey(repoID, ciRepoID))
	if err != nil {
		return err
	}
	defer releasePair()
	return fn()
}

// dropUnlinkedRows removes repo's rows for the pipeline files of ciRepoID, which it no longer links.
func dropUnlinkedRows(ctx context.Context, by TriggerChangeBy, repo *repo_model.Repository, ciRepoID int64) error {
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		return err
	}
	by.fromFile = true
	for _, t := range triggers {
		if t.IsFileOwned() && t.CIRepoID == ciRepoID {
			if err := deleteTrigger(ctx, repo, by, t.ID, optional.None[int64]()); err != nil && !errors.Is(err, util.ErrNotExist) {
				return err
			}
		}
	}
	return anorak_model.ForgetOtherLinkSyncs(ctx, repo.ID, ciRepoID) // their names are free for other files
}

// sweepUnlinkedRows removes the rows left in code repos whose link went without its rows: a transfer, an unmark or a
// delete, which change links in the database, or an unlink that failed halfway.
func sweepUnlinkedRows(ctx context.Context) error {
	rows, err := anorak_model.ListUnlinkedStartRules(ctx, 500)
	if err != nil {
		return err
	}
	by := TriggerChangeBy{Doer: user_model.NewActionsUser(), nobody: true}
	done := map[[2]int64]bool{}
	var errs []error
	for _, t := range rows {
		pair := [2]int64{t.RepoID, t.CIRepoID}
		if done[pair] {
			continue
		}
		done[pair] = true
		repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := withLinkLocks(ctx, repo.ID, t.CIRepoID, func() error {
			if linked, err := anorak_model.HasCILink(ctx, repo.ID, t.CIRepoID); err != nil || linked {
				return err // linked again since the rows were listed
			}
			return dropUnlinkedRows(ctx, by, repo, t.CIRepoID)
		}); err != nil {
			errs = append(errs, fmt.Errorf("rows of %d in %s: %w", t.CIRepoID, repo.FullName(), err))
		}
	}
	return errors.Join(errs...)
}

// ReconcileStartRules removes rows left without their link, then syncs every pipeline repo with a pair that isn't
// in line: never synced, forgotten, failed, or from before the sync's rules changed, as after an upgrade.
func ReconcileStartRules(ctx context.Context) error {
	errs := []error{sweepUnlinkedRows(ctx)}
	ids, err := anorak_model.ListStaleLinkSyncs(ctx, startRulesVersion)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	slices.Sort(ids)
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, slices.Compact(ids))
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, id := range slices.Compact(ids) {
		if r := repos[id]; r != nil {
			if err := SyncStartRules(ctx, r, TriggerChangeBy{}, true); err != nil {
				errs = append(errs, fmt.Errorf("start rules of %s: %w", r.FullName(), err))
			}
		}
	}
	return errors.Join(errs...)
}

// leaseCILinks names a lease's linked CI repos, those the turn's account can read, which the Pipelines list already shows
// the code repo's readers by name. For a CI repo it names the code repos that link to it only where anyone who can read
// the task can see them, public repos of a public owner, since whatever the agent repeats lands in the task, and
// stops at agent.MaxCIUsedBy.
func leaseCILinks(ctx context.Context, repo *agent.LeaseRepo, accountID int64) error {
	if repo.CIRepo {
		names, err := anorak_model.ListPublicCILinkUsers(ctx, repo.ID, agent.MaxCIUsedBy)
		repo.CIUsedBy = names
		return err
	}
	_, account, err := user_model.GetPossibleUserByID(ctx, accountID)
	if err != nil {
		return err
	}
	links, err := anorak_model.ListReachableCIRepos(ctx, repo.ID)
	if err != nil {
		return err
	}
	for _, r := range links {
		perm, err := access_model.GetDoerRepoPermission(ctx, r, account)
		if err != nil {
			return err
		}
		if perm.CanRead(unit_model.TypeCode) {
			repo.CILinks = append(repo.CILinks, r.FullName())
		}
	}
	return nil
}
