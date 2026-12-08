// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"

	"xorm.io/builder"
)

// A member pipeline repo of a user is an org's pipeline repository that shares with its members' own repositories
// (members_own_repos) and that a team of the org, with the user as member, gives code read on. The conditions below
// take SQL expressions for the user and the pipeline repo, a column or an ID, so links can check them per row.

// sharedWithMembersCond: ciExpr is a pipeline repo, still marked for its owner, an org, with members_own_repos on and a
// code unit, and no repo's own store, whose access follows its code repo rather than teams.
func sharedWithMembersCond(ciExpr string) builder.Cond {
	return builder.Expr("EXISTS (SELECT 1 FROM repository shared_ci"+
		" INNER JOIN branci_pipeline_repo shared_pr ON shared_pr.repo_id = shared_ci.id AND shared_pr.owner_id = shared_ci.owner_id AND shared_pr.created_for_repo_id = 0"+
		" INNER JOIN anorak_pipeline_setting shared_ps ON shared_ps.repo_id = shared_ci.id"+
		" INNER JOIN `user` shared_owner ON shared_owner.id = shared_ci.owner_id"+
		" WHERE shared_ci.id = "+ciExpr+" AND shared_ps.members_own_repos = ? AND shared_owner.type = ?"+
		" AND EXISTS (SELECT 1 FROM repo_unit WHERE repo_unit.repo_id = shared_ci.id AND repo_unit.type = ?))",
		true, user_model.UserTypeOrganization, unit.TypeCode)
}

// memberPipelineCond: ciExpr is a member pipeline repo of the individual user userExpr. A team's code read is its own
// access mode or its code unit's, whichever is higher, as Team.UnitAccessModeEx counts it.
func memberPipelineCond(userExpr, ciExpr string) builder.Cond {
	return builder.And(
		sharedWithMembersCond(ciExpr),
		builder.Expr("EXISTS (SELECT 1 FROM `user` member_user WHERE member_user.id = "+userExpr+" AND member_user.type = ?)", user_model.UserTypeIndividual),
		builder.Expr("EXISTS (SELECT 1 FROM team_repo"+
			" INNER JOIN team_user ON team_user.team_id = team_repo.team_id"+
			" INNER JOIN team ON team.id = team_repo.team_id"+
			" WHERE team_repo.repo_id = "+ciExpr+" AND team_user.uid = "+userExpr+
			" AND (team.authorize >= ? OR EXISTS (SELECT 1 FROM team_unit WHERE team_unit.team_id = team.id AND team_unit.type = ? AND team_unit.access_mode >= ?)))",
			perm.AccessModeRead, unit.TypeCode, perm.AccessModeRead),
	)
}

func idExpr(id int64) string {
	return strconv.FormatInt(id, 10)
}

// ownerOfExpr is the owner of repoID as an SQL expression.
func ownerOfExpr(repoID int64) string {
	return "(SELECT owner_id FROM repository WHERE id = " + idExpr(repoID) + ")"
}

// ListMemberPipelineRepos are the member pipeline repos of userID, by owner and name.
func ListMemberPipelineRepos(ctx context.Context, userID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(memberPipelineCond(idExpr(userID), "repository.id")).
		OrderBy("repository.owner_name, repository.lower_name").Find(&repos)
}

// IsMemberPipelineRepo reports whether repoID is a member pipeline repo of userID.
func IsMemberPipelineRepo(ctx context.Context, userID, repoID int64) (bool, error) {
	return db.GetEngine(ctx).Table("repository").Where(memberPipelineCond(idExpr(userID), idExpr(repoID))).And("repository.id = ?", repoID).Exist()
}

// SharesWithMembers reports whether repoID is an org pipeline repository with members_own_repos on.
func SharesWithMembers(ctx context.Context, repoID int64) (bool, error) {
	return db.GetEngine(ctx).Table("repository").Where(sharedWithMembersCond(idExpr(repoID))).And("repository.id = ?", repoID).Exist()
}

// ListMemberUses are the uses in users' own repositories of org pipeline repositories, of ciRepoID only when it isn't 0:
// those Anorak turns off once their owner may no longer use the pipeline repo.
func ListMemberUses(ctx context.Context, ciRepoID int64) ([]*Trigger, error) {
	ownedBy := func(t user_model.UserType) *builder.Builder {
		return builder.Select("repository.id").From("repository").Join("INNER", "`user`", "`user`.id = repository.owner_id").
			Where(builder.Eq{"`user`.type": t})
	}
	cond := builder.Eq{"file": ""}.And(builder.In("repo_id", ownedBy(user_model.UserTypeIndividual)), builder.In("ci_repo_id", ownedBy(user_model.UserTypeOrganization)))
	if ciRepoID != 0 {
		cond = cond.And(builder.Eq{"ci_repo_id": ciRepoID})
	}
	uses := make([]*Trigger, 0, 8)
	return uses, db.GetEngine(ctx).Where(cond).Asc("repo_id", "id").Find(&uses)
}

// SetUseOffReason changes only the reason of a use that is off.
func SetUseOffReason(ctx context.Context, t *Trigger, reason UseOffReason) error {
	_, err := db.GetEngine(ctx).ID(t.ID).Where("repo_id = ? AND enabled = ?", t.RepoID, false).Cols("off_reason").Update(&Trigger{OffReason: reason})
	return err
}
