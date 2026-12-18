// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/base"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/services/audit"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

var hiddenFleetNameRE = regexp.MustCompile(`^fleet-[0-9a-f]{6}$`)

// MoveFleetIntoHiddenRepo moves a fleet kept in a pipeline repository into its hidden repository, once, at start
//. It runs in Init, before the web and SSH servers listen, so
// no push, merge or request lands meanwhile. A safe, fleet-only repo is tucked: unmarked and renamed. Anything else is
// copied into a new hidden repo with the applied version kept, and left alone. Each durable step is recorded before
// the next, so a start cut short goes on where it stopped; a failure is saved for the Fleet page and the old repo keeps
// working as the fleet's until the next start.
func MoveFleetIntoHiddenRepo(ctx context.Context) {
	err := anorak_model.WithFleet(ctx, func(ctx context.Context) error {
		row, err := anorak_model.GetFleet(ctx, 0)
		if err != nil || row == nil {
			return err
		}
		if row.MovedHow == anorak_model.FleetMovedTucking {
			return finishFleetTuck(ctx, row)
		}
		if row.RepoID == 0 {
			return nil
		}
		repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		if is, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || !is {
			return err // already hidden, or made since
		}
		if why, err := fleetNotTuckable(ctx, repo); err != nil {
			return err
		} else if why != "" {
			log.Info("%s fleet: copying %s into a hidden repository, as it %s", logPrefix, repo.FullName(), why)
			return copyFleet(ctx, row, repo)
		}
		return tuckFleet(ctx, repo)
	})
	if err == nil {
		return
	}
	log.Error("%s fleet: moving it into its hidden repository: %v", logPrefix, err)
	if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MoveError: err.Error()}, "move_error"); err != nil {
		log.Error("%s fleet: %v", logPrefix, err)
	}
}

// fleetNotTuckable says why the fleet repo can't become the hidden one itself, "" when it can: it holds the fleet and
// nothing else, and nothing else uses it
func fleetNotTuckable(ctx context.Context, repo *repo_model.Repository) (string, error) {
	if err := repo.LoadOwner(ctx); err != nil {
		return "", err
	}
	switch {
	case repo.Owner.IsOrganization():
		return "belongs to an organization", nil
	case !repo.IsPrivate:
		return "is public", nil
	case repo.Status == repo_model.RepositoryPendingTransfer:
		return "is being transferred", nil
	case !repo.UnitEnabled(ctx, unit_model.TypePullRequests):
		return "has pull requests off", nil
	}
	if code, err := anorak_model.CreatedFor(ctx, repo.ID); err != nil {
		return "", err
	} else if code != 0 {
		return "is a pipeline store of an older version not converted yet", nil
	}
	if has, err := db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": repo.ID}).Exist(new(anorak_model.CILink)); err != nil {
		return "", err
	} else if has {
		return "is linked as a pipeline repository", nil
	}
	if has, err := db.GetEngine(ctx).Where(builder.Eq{"ci_repo_id": repo.ID}).Exist(new(anorak_model.Trigger)); err != nil {
		return "", err
	} else if has {
		return "has pipelines that run", nil
	}
	if repo.IsEmpty {
		return "", nil
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return "", err
	}
	tree, err := gitRepo.GetTree(ctx, commit.TreeID.String())
	if err != nil {
		return "", err
	}
	entries, err := tree.ListEntries(ctx, gitRepo)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		name := e.Name()
		if name == runnerfleet.Dir || strings.HasPrefix(name, ".") || strings.HasPrefix(strings.ToUpper(name), "README") {
			continue
		}
		return "holds more than the fleet (" + name + ")", nil
	}
	return "", nil
}

// tuckFleet unmarks the fleet-only repo as a pipeline repository, which hides it, then renames it
func tuckFleet(ctx context.Context, repo *repo_model.Repository) error {
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		for _, table := range []any{new(anorak_model.PipelineRepo), new(anorak_model.PipelineSetting)} {
			if _, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repo.ID}).Delete(table); err != nil {
				return err
			}
		}
		return anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedHow: anorak_model.FleetMovedTucking, MovedFrom: repo.FullName()},
			"moved_how", "moved_from", "moved_seen", "move_error")
	}); err != nil {
		return err
	}
	log.Info("%s fleet: %s is now the fleet's hidden repository", logPrefix, repo.FullName())
	row, err := anorak_model.GetFleet(ctx, 0)
	if err != nil {
		return err
	}
	return finishFleetTuck(ctx, row)
}

// finishFleetTuck renames the tucked repo to fleet-<hex>; Gitea keeps a redirect for its old addresses
func finishFleetTuck(ctx context.Context, row *anorak_model.Fleet) error {
	repo, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedHow: anorak_model.FleetMovedTucked}, "moved_how")
	} else if err != nil {
		return err
	}
	if !hiddenFleetNameRE.MatchString(repo.Name) {
		if err := repo.LoadOwner(ctx); err != nil {
			return err
		}
		name, err := pickFleetRepoName(ctx, repo.Owner)
		if err != nil {
			return err
		}
		if err := repo_service.ChangeRepositoryName(ctx, repo.Owner, repo, name); err != nil {
			return fmt.Errorf("rename %s to %s: %w", repo.FullName(), name, err)
		}
		log.Info("%s fleet: renamed %s to %s", logPrefix, row.MovedFrom, repo.FullName())
	}
	return anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedHow: anorak_model.FleetMovedTucked}, "moved_how", "move_error")
}

// copyFleetOwner is who the copy's hidden repo belongs to: the old repo's owner when a site admin, else who applied the
// fleet last when still one, else the oldest site admin
func copyFleetOwner(ctx context.Context, old *repo_model.Repository, applied *anorak_model.FleetApply) (*user_model.User, error) {
	usable := func(u *user_model.User) bool {
		return u != nil && u.IsAdmin && u.IsActive && !u.ProhibitLogin && u.IsIndividual()
	}
	if err := old.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if usable(old.Owner) {
		return old.Owner, nil
	}
	if applied != nil {
		if u, err := user_model.GetUserByID(ctx, applied.DoerID); err == nil && usable(u) {
			return u, nil
		} else if err != nil && !user_model.IsErrUserNotExist(err) {
			return nil, err
		}
	}
	u := new(user_model.User)
	has, err := db.GetEngine(ctx).Where(builder.Eq{"is_admin": true, "is_active": true, "prohibit_login": false, "type": user_model.UserTypeIndividual}).Asc("id").Get(u)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, errors.New("there is no active site administrator to own the hidden fleet repository")
	}
	return u, nil
}

// copyFleet copies runners/ into a new hidden repo: version 1 at the applied commit, version 2 at the old head when
// it differs. Then, in one transaction, the fleet points there and the applied row at version 1, so no runner changes
// and an unapplied head stays pending.
func copyFleet(ctx context.Context, row *anorak_model.Fleet, old *repo_model.Repository) error {
	applied, err := anorak_model.LatestFleetApply(ctx, 0, anorak_model.FleetApplyApplied)
	if err != nil {
		return err
	}
	if applied != nil && applied.RepoID != old.ID {
		applied = nil
	}
	plan, err := planFleetCopy(ctx, old, applied)
	if err != nil {
		return err
	}
	owner, err := copyFleetOwner(ctx, old, applied)
	if err != nil {
		return err
	}
	var repo *repo_model.Repository
	if row.MovingRepoID != 0 {
		if repo, err = repo_model.GetRepositoryByID(ctx, row.MovingRepoID); repo_model.IsErrRepoNotExist(err) {
			repo = nil
		} else if err != nil {
			return err
		}
	}
	if repo == nil {
		if repo, err = makeFleetRepo(ctx, owner, old.ObjectFormatName); err != nil {
			return err
		}
		if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovingRepoID: repo.ID}, "moving_repo_id", "move_head", "move_next", "making_owner_id", "making_name"); err != nil {
			return err
		}
		row.MoveHead, row.MoveNext = "", ""
	}
	if err := syncFleetRepo(ctx, repo, owner); err != nil {
		return err
	}
	tip, err := fleetRepoTip(ctx, repo)
	if err != nil {
		return err
	}
	if tip != "" && tip != row.MoveHead && tip != row.MoveNext { // only a tip the move saved before pushing it is its own
		return fmt.Errorf("the hidden repository %s holds commits the move didn't write", repo.FullName())
	}
	shas, err := copiedFleet(ctx, repo, plan)
	if err != nil {
		return err
	}
	if shas == nil {
		if shas, err = pushFleetCommits(ctx, repo, owner, old, tip, func(next string) error {
			return anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MoveNext: next}, "move_next")
		}, plan.commits...); err != nil {
			return err
		}
	}
	if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MoveHead: shas[len(shas)-1]}, "move_head", "move_next"); err != nil {
		return err
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if head, err := openHead(ctx, old); err != nil && !old.IsEmpty {
			return err
		} else if head != plan.head {
			return fmt.Errorf("%s moved on to %s while the fleet was being copied", old.FullName(), base.ShortSha(head))
		}
		if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{
			RepoID: repo.ID, MovedHow: anorak_model.FleetMovedCopied, MovedFrom: old.FullName(),
		}, "repo_id", "moving_repo_id", "move_head", "move_next", "moved_how", "moved_from", "moved_seen", "move_error"); err != nil {
			return err
		}
		if applied != nil { // in place: who and when stay, and every slot's apply still points at it
			if _, err := db.GetEngine(ctx).ID(applied.ID).Cols("repo_id", "commit_sha").Update(&anorak_model.FleetApply{RepoID: repo.ID, CommitSHA: shas[0]}); err != nil {
				return err
			}
		}
		_, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": 0, "repo_id": old.ID}.
			And(builder.In("state", anorak_model.FleetApplyPending, anorak_model.FleetApplyWaiting, anorak_model.FleetApplyBuilding))).
			Cols("state", "message").Update(&anorak_model.FleetApply{State: anorak_model.FleetApplySkipped, Message: "the fleet moved to " + repo.FullName()})
		return err
	})
	if err != nil {
		return err
	}
	audit.RecordAs(ctx, owner, audit_model.SystemAnorakFleetRepoSet, nil, "fleet_repo", repo.FullName(), "fleet_repo_id", repo.ID)
	log.Info("%s fleet: copied from %s into its hidden repository %s", logPrefix, old.FullName(), repo.FullName())
	return nil
}

// fleetCopyPlan is what a copy writes, read from the old repo
type fleetCopyPlan struct {
	head    string // the old repo's head, "" when empty
	commits []fleetCommit
}

func planFleetCopy(ctx context.Context, old *repo_model.Repository, applied *anorak_model.FleetApply) (*fleetCopyPlan, error) {
	p := &fleetCopyPlan{}
	if old.IsEmpty {
		p.commits = []fleetCommit{{Message: "Explain the fleet repository"}}
		return p, nil
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, old)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	runnersAt := func(sha string) (string, error) {
		commit, err := gitRepo.GetCommit(ctx, sha)
		if err != nil {
			return "", err
		}
		te, err := commit.GetTreeEntryByPath(ctx, gitRepo, runnerfleet.Dir)
		if git.IsErrNotExist(err) || err == nil && !te.IsDir() {
			return "", nil
		} else if err != nil {
			return "", err
		}
		return te.ID.String(), nil
	}
	if p.head, err = openHead(ctx, old); err != nil {
		return nil, err
	}
	headTree, err := runnersAt(p.head)
	if err != nil {
		return nil, err
	}
	at := func(sha string) string { return old.FullName() + " at " + base.ShortSha(sha) }
	if applied != nil {
		appliedTree, err := runnersAt(applied.CommitSHA)
		if err != nil {
			return nil, fmt.Errorf("read the applied commit %s of %s: %w", applied.CommitSHA, old.FullName(), err)
		}
		p.commits = append(p.commits, fleetCommit{Message: "Copy the applied fleet from " + at(applied.CommitSHA), Runners: appliedTree})
		if headTree != appliedTree {
			p.commits = append(p.commits, fleetCommit{Message: "Copy the fleet's changes not applied yet from " + at(p.head), Runners: headTree})
		}
		return p, nil
	}
	p.commits = append(p.commits, fleetCommit{Message: "Copy the fleet from " + at(p.head), Runners: headTree})
	return p, nil
}

// fleetRepoTip is the repo's default branch head, "" when it has none
func fleetRepoTip(ctx context.Context, repo *repo_model.Repository) (string, error) {
	if repo.IsEmpty {
		return "", nil
	}
	return git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
}

// copiedFleet is the line an earlier start pushed into the move's own hidden repo, oldest first, when it is this plan's
// commit for commit; nil when the repo is empty or holds an older plan, from before the old repo changed, to replace
func copiedFleet(ctx context.Context, repo *repo_model.Repository, plan *fleetCopyPlan) ([]string, error) {
	if repo.IsEmpty {
		return nil, nil
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	var shas, trees []string
	for {
		tree := ""
		if te, err := commit.GetTreeEntryByPath(ctx, gitRepo, runnerfleet.Dir); err == nil {
			tree = te.ID.String()
		} else if !git.IsErrNotExist(err) {
			return nil, err
		}
		shas, trees = append([]string{commit.ID.String()}, shas...), append([]string{tree}, trees...)
		if commit.ParentCount() == 0 || len(shas) > len(plan.commits) {
			break
		}
		if commit, err = commit.Parent(ctx, gitRepo, 0); err != nil {
			return nil, err
		}
	}
	if len(shas) != len(plan.commits) {
		return nil, nil
	}
	for i, c := range plan.commits {
		if trees[i] != c.Runners {
			return nil, nil
		}
	}
	return shas, nil
}
