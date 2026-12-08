// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"

	org_model "gitea.dev/models/organization"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/services/mailer"
	org_service "gitea.dev/services/org"
	repo_service "gitea.dev/services/repository"
)

// The API of the team and transfer actions Gitea has no API for:
// leaving a team, team invites by email, cancelling a transfer.

// LeaveTeam takes the doer out of a team, as the team page's Leave does.
func LeaveTeam(ctx context.Context, team *org_model.Team, doer *user_model.User) error {
	member, err := org_model.IsTeamMember(ctx, team.OrgID, team.ID, doer.ID)
	if err != nil {
		return err
	} else if !member {
		return agentErr(http.StatusNotFound, "not_found", "you aren't a member of team %s", team.Name)
	}
	if err := org_service.RemoveTeamMember(ctx, team, doer); org_model.IsErrLastOrgOwner(err) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "you are the organization's last owner: make someone else an owner first")
	} else if err != nil {
		return err
	}
	return nil
}

// TeamInvitesOf lists a team's invites waiting to be opened.
func TeamInvitesOf(ctx context.Context, team *org_model.Team) ([]api.TeamInvite, error) {
	invites, err := org_model.GetInvitesByTeamID(ctx, team.ID)
	if err != nil {
		return nil, err
	}
	inviters := map[int64]string{}
	out := make([]api.TeamInvite, 0, len(invites))
	for _, i := range invites {
		if _, ok := inviters[i.InviterID]; !ok {
			inviters[i.InviterID] = ""
			if _, u, err := user_model.GetPossibleUserByID(ctx, i.InviterID); err == nil && u != nil {
				inviters[i.InviterID] = u.Name
			}
		}
		out = append(out, api.TeamInvite{ID: i.ID, Email: i.Email, Inviter: inviters[i.InviterID], Created: i.CreatedUnix.AsTime()})
	}
	return out, nil
}

// InviteToTeam emails an invite to join a team, as the team page does for an address that is no user's name. Whoever
// opens the link while signed in joins the team.
func InviteToTeam(ctx context.Context, doer *user_model.User, team *org_model.Team, email string) (*api.TeamInvite, error) {
	if setting.MailService == nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "this site sends no email, so it can't invite by email")
	}
	if user_model.ValidateEmail(email) != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%q isn't an email address this site accepts", email)
	}
	invite, err := org_model.CreateTeamInvite(ctx, doer, team, email)
	switch {
	case org_model.IsErrTeamInviteAlreadyExist(err):
		return nil, agentErr(http.StatusConflict, "conflict", "team %s already has an invite for %s", team.Name, email)
	case org_model.IsErrUserEmailAlreadyAdded(err):
		return nil, agentErr(http.StatusConflict, "conflict", "the user with %s is already in team %s", email, team.Name)
	case err != nil:
		return nil, err
	}
	if err := mailer.MailTeamInvite(ctx, doer, team, invite); err != nil {
		if rmErr := org_model.RemoveInviteByID(ctx, invite.ID, team.ID); rmErr != nil { // so a retry isn't a duplicate
			return nil, errors.Join(err, rmErr)
		}
		return nil, err
	}
	return &api.TeamInvite{ID: invite.ID, Email: invite.Email, Inviter: doer.Name, Created: invite.CreatedUnix.AsTime()}, nil
}

// RemoveTeamInvite withdraws a team's invite, so its link stops working.
func RemoveTeamInvite(ctx context.Context, team *org_model.Team, id int64) error {
	invites, err := org_model.GetInvitesByTeamID(ctx, team.ID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(invites, func(i *org_model.TeamInvite) bool { return i.ID == id }) {
		return agentErr(http.StatusNotFound, "not_found", "team %s has no invite %d", team.Name, id)
	}
	return org_model.RemoveInviteByID(ctx, id, team.ID)
}

// CancelTransfer cancels the repository's pending transfer, as its settings' danger zone does.
func CancelTransfer(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	transfer, err := repo_model.GetPendingRepositoryTransfer(ctx, repo)
	if repo_model.IsErrNoPendingTransfer(err) {
		return agentErr(http.StatusNotFound, "not_found", "%s has no pending transfer", repo.FullName())
	} else if err != nil {
		return err
	}
	if err := repo_service.CancelRepositoryTransfer(ctx, transfer, doer); errors.Is(err, util.ErrPermissionDenied) {
		return agentErr(http.StatusForbidden, "forbidden", "only the one who started the transfer, the owner or a site admin cancels it")
	} else if err != nil {
		return err
	}
	return nil
}
