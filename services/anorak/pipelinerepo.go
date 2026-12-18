// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/audit"
)

// SetPipelineRepo makes repo a CI repo or stops it being one, which also removes the links to it. Only a change is recorded.
func SetPipelineRepo(ctx context.Context, repo *repo_model.Repository, on bool) error {
	return setPipelineRepo(ctx, repo, on, 0)
}

func setPipelineRepo(ctx context.Context, repo *repo_model.Repository, on bool, createdFor int64) error {
	is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil || is == on {
		return err
	}
	if on {
		if err := anorak_model.CheckFleetRepoChange(ctx, repo.ID, "made a pipeline repository"); err != nil {
			return err
		}
		err = anorak_model.MarkPipelineRepoFor(ctx, repo, createdFor)
	} else {
		err = anorak_model.UnmarkPipelineRepo(ctx, repo.ID)
	}
	if err != nil {
		return err
	}
	action := audit_model.RepositoryAnorakPipelineRepoDisable
	if on {
		action = audit_model.RepositoryAnorakPipelineRepoEnable
	}
	audit.Record(ctx, action, repo)
	if !on {
		if err := dropRunsHereRows(ctx, repo); err != nil {
			log.Error("drop the runs-here start rules of %s: %v", repo.FullName(), err) // they can't run outside a pipeline repo
		}
		if err := sweepTriesIn(ctx, repo, time.Now()); err != nil { // the daily sweep finds the rest only while their runs last
			log.Error("removing the ended tries in %s: %v", repo.FullName(), err)
		}
	}
	if !unit_model.TypeActions.UnitGlobalDisabled() && repo.UnitEnabled(ctx, unit_model.TypeActions) {
		if err := actions_service.ReconcileSchedules(ctx, repo); err != nil {
			log.Error("ReconcileSchedules(%s): %v", repo.FullName(), err) // the startTask check covers a failed mark
		}
	}
	return nil
}

// dropRunsHereRows removes the start rules of repo's own runs-here files once it stops being a pipeline repo; making it
// one again brings them back with the next sync.
func dropRunsHereRows(ctx context.Context, repo *repo_model.Repository) error {
	rows, err := anorak_model.ListFileTriggers(ctx, repo.ID, repo.ID)
	if err != nil {
		return err
	}
	by := TriggerChangeBy{Doer: user_model.NewActionsUser(), fromFile: true, nobody: true}
	for _, t := range rows {
		if err := deleteTrigger(ctx, repo, by, t.ID, optional.None[int64]()); err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ListVisiblePipelineRepos returns the pipeline repos that repo may use: those with its owner, by name, then for a
// user's own repo its org pipeline repos shared with members' own repos that a team of the user can read.
func ListVisiblePipelineRepos(ctx context.Context, repo *repo_model.Repository) ([]*repo_model.Repository, error) {
	own, err := anorak_model.ListPipelineReposByOwner(ctx, repo.OwnerID)
	if err != nil {
		return nil, err
	}
	if user, err := isUserOwned(ctx, repo); err != nil || !user {
		return own, err
	}
	shared, err := anorak_model.ListMemberPipelineRepos(ctx, repo.OwnerID)
	return append(own, shared...), err
}

// CanUsePipelineRepo reports whether repo may use the pipeline repo ci, and when it's one of an org that repo used as a
// member's own repo, why it may not any more.
func CanUsePipelineRepo(ctx context.Context, repo, ci *repo_model.Repository) (bool, anorak_model.UseOffReason, error) {
	if repo.ID == ci.ID {
		return false, "", nil
	}
	if repo.OwnerID == ci.OwnerID {
		ok, err := anorak_model.IsPipelineRepo(ctx, ci.ID)
		return ok, "", err
	}
	if user, err := isUserOwned(ctx, repo); err != nil || !user {
		return false, "", err
	}
	if ok, err := anorak_model.IsMemberPipelineRepo(ctx, repo.OwnerID, ci.ID); err != nil || ok {
		return ok, "", err
	}
	shared, err := anorak_model.SharesWithMembers(ctx, ci.ID)
	if err != nil {
		return false, "", err
	}
	return false, util.Iif(shared, anorak_model.UseOffNoTeamRead, anorak_model.UseOffNotShared), nil
}

func isUserOwned(ctx context.Context, repo *repo_model.Repository) (bool, error) {
	if err := repo.LoadOwner(ctx); err != nil {
		return false, err
	}
	return repo.Owner.IsIndividual(), nil
}

// SetMembersOwnRepos turns on or off whether members' own repos may use repo, an org's pipeline repo, through team
// read. Turning it off turns their uses off at once.
func SetMembersOwnRepos(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, on bool) error {
	if err := repo.LoadOwner(ctx); err != nil {
		return err
	}
	is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		return err
	}
	if !is || !repo.Owner.IsOrganization() {
		return util.NewInvalidArgumentErrorf("only an organization's pipeline repository can share with members' own repositories")
	}
	changed, err := anorak_model.SetMembersOwnRepos(ctx, repo.OwnerID, repo.ID, on)
	if err != nil || !changed {
		return err
	}
	audit.RecordAs(ctx, doer, util.Iif(on, audit_model.RepositoryAnorakPipelineMembersOn, audit_model.RepositoryAnorakPipelineMembersOff), repo)
	if on {
		return nil
	}
	return CheckMemberUses(ctx, repo.ID)
}

// SetAdminsPutLive sets who puts changes live in repo, a pipeline repository: only its admins (on), or everyone who can
// change its code. Writers who may not keep saving to their own branches and ask.
func SetAdminsPutLive(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, on bool) error {
	changed, err := anorak_model.SetAdminsPutLive(ctx, repo.ID, on)
	if err != nil || !changed {
		return err
	}
	audit.RecordAs(ctx, doer, util.Iif(on, audit_model.RepositoryAnorakPipelineAdminsLive, audit_model.RepositoryAnorakPipelineWritersLive), repo)
	return nil
}
