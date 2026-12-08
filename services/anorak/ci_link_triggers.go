// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/services/audit"
)

// ciLinksBackfillKey marks the one-time linking of code repos to the CI repos their triggers used before links existed.
const ciLinksBackfillKey = "anorak_ci_links_backfill"

// BackfillCILinks links every code repo to the CI repos of its owner that its triggers use, once, so a link someone
// removes later isn't added back.
func BackfillCILinks(ctx context.Context) error {
	release, err := globallock.Lock(ctx, ciLinksBackfillKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, ciLinksBackfillKey); err != nil || done != "" {
		return err
	}
	var pairs []struct {
		RepoID    int64 `xorm:"repo_id"`
		CIRepoID  int64 `xorm:"ci_repo_id"`
		CreatedBy int64 `xorm:"created_by"`
	}
	if err := db.GetEngine(ctx).Table(new(anorak_model.Trigger)).Select("repo_id, ci_repo_id, MIN(created_by) AS created_by").
		Where("ci_repo_id <> 0").GroupBy("repo_id, ci_repo_id").Find(&pairs); err != nil {
		return err
	}
	for _, p := range pairs {
		ok, err := canLinkByTrigger(ctx, p.RepoID, p.CIRepoID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, []int64{p.RepoID, p.CIRepoID})
		if err != nil {
			return err
		}
		_, doer, err := user_model.GetPossibleUserByID(ctx, p.CreatedBy)
		if err != nil {
			return err
		}
		added, err := anorak_model.AddCILink(ctx, p.RepoID, p.CIRepoID, p.CreatedBy)
		if err != nil {
			return err
		}
		if added { // as made by the person whose trigger used the CI repo, after the insert as every link's record is
			audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkAdd, repos[p.RepoID], "ci_repo", repos[p.CIRepoID].FullName(), "ci_repo_id", p.CIRepoID, "backfill", true)
		}
	}
	return system_model.SaveAppStateContent(ctx, ciLinksBackfillKey, "done")
}

// canLinkByTrigger reports whether a trigger's CI repo still counts for a link: still a CI repo, with the code repo's owner.
func canLinkByTrigger(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	if repoID == ciRepoID {
		return false, nil
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, []int64{repoID, ciRepoID})
	if err != nil || repos[repoID] == nil || repos[ciRepoID] == nil || repos[repoID].OwnerID != repos[ciRepoID].OwnerID {
		return false, err
	}
	return anorak_model.IsPipelineRepo(ctx, ciRepoID)
}

// linkTriggerCIRepo links repo to the CI repo a trigger was just saved with, after the trigger's transaction, which a
// link can't join. The trigger is saved either way, so a failure only logs.
func linkTriggerCIRepo(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ciRepoID int64) {
	release, err := globallock.Lock(ctx, ciLinkLockKey(repo.ID, ciRepoID))
	if err != nil {
		log.Error("lock the link of %s to pipeline repo %d: %v", repo.FullName(), ciRepoID, err)
		return
	}
	defer release()
	ok, err := canLinkByTrigger(ctx, repo.ID, ciRepoID)
	if err == nil && ok {
		var ci *repo_model.Repository
		if ci, err = repo_model.GetRepositoryByID(ctx, ciRepoID); err == nil {
			err = addCILink(ctx, doer, repo, ci)
		}
	}
	if err != nil {
		log.Error("link %s to pipeline repo %d: %v", repo.FullName(), ciRepoID, err)
	}
}

// ciLinkLockKey serializes linking and unlinking one code repo and pipeline repo pair.
func ciLinkLockKey(repoID, ciRepoID int64) string {
	return fmt.Sprintf("anorak_ci_link:%d:%d", repoID, ciRepoID)
}

// unlinkUnusedCIRepo removes repo's link to a pipeline repo none of its triggers uses any more: links follow uses. Its
// own store stays linked.
func unlinkUnusedCIRepo(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, ciRepoID int64) {
	if doer == nil { // the start rule sync's own store rows, which stay linked anyway
		return
	}
	release, err := globallock.Lock(ctx, ciLinkLockKey(repo.ID, ciRepoID)) // a use saved meanwhile links after this, not before
	if err != nil {
		log.Error("lock the link of %s to pipeline repo %d: %v", repo.FullName(), ciRepoID, err)
		return
	}
	defer release()
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		log.Error("triggers of %s: %v", repo.FullName(), err)
		return
	}
	for _, t := range triggers {
		if t.CIRepoID == ciRepoID {
			return
		}
	}
	if store, err := anorak_model.OwnStoreOf(ctx, repo.ID); err != nil || store != nil && store.ID == ciRepoID {
		return
	}
	if err := UnlinkCIRepo(ctx, doer, repo, ciRepoID); err != nil {
		log.Error("unlink %s from pipeline repo %d: %v", repo.FullName(), ciRepoID, err)
	}
}

// ciLinksFollowUsesKey marks the one-time removal of links no trigger uses, from before links followed uses.
const ciLinksFollowUsesKey = "anorak_ci_links_follow_uses"

// DropUnusedCILinks removes, once, every link from a code repo to a pipeline repo none of its triggers uses, but its own
// store's. A link made by REST or an agent afterwards stays until it's unlinked or its repo's last use goes.
func DropUnusedCILinks(ctx context.Context) error {
	release, err := globallock.Lock(ctx, ciLinksFollowUsesKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, ciLinksFollowUsesKey); err != nil || done != "" {
		return err
	}
	var links []*anorak_model.CILink
	if err := db.GetEngine(ctx).Find(&links); err != nil {
		return err
	}
	for _, l := range links {
		used, err := db.GetEngine(ctx).Where("repo_id = ? AND ci_repo_id = ?", l.RepoID, l.CIRepoID).Exist(new(anorak_model.Trigger))
		if err != nil {
			return err
		}
		if used {
			continue
		}
		if store, err := anorak_model.OwnStoreOf(ctx, l.RepoID); err != nil {
			return err
		} else if store != nil && store.ID == l.CIRepoID {
			continue
		}
		removed, err := anorak_model.RemoveCILink(ctx, l.RepoID, l.CIRepoID)
		if err != nil {
			return err
		}
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, []int64{l.RepoID, l.CIRepoID})
		if err != nil {
			return err
		}
		if removed && repos[l.RepoID] != nil { // as undone by the person who made it, as the backfill records its links
			_, doer, err := user_model.GetPossibleUserByID(ctx, l.CreatedBy)
			if err != nil {
				return err
			}
			name := strconv.FormatInt(l.CIRepoID, 10)
			if ci := repos[l.CIRepoID]; ci != nil {
				name = ci.FullName()
			}
			audit.RecordAs(ctx, doer, audit_model.RepositoryAnorakCILinkRemove, repos[l.RepoID], "ci_repo", name, "ci_repo_id", l.CIRepoID, "unused", true)
		}
	}
	return system_model.SaveAppStateContent(ctx, ciLinksFollowUsesKey, "done")
}
