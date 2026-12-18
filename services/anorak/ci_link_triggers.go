// Copyright 2026 GreyWolf Labs. All rights reserved.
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
	"gitea.dev/services/audit"
)

// ciLinkLockKey serializes linking and unlinking one code repo and pipeline repo pair, and syncing its start rules.
func ciLinkLockKey(repoID, ciRepoID int64) string {
	return fmt.Sprintf("anorak_ci_link:%d:%d", repoID, ciRepoID)
}

// linkSyncSeedKey marks the one-time start of each pair's sync state from its pipeline repo's one synced commit.
const linkSyncSeedKey = "anorak_link_sync_seed"

// SeedLinkSyncs runs anorak_model.SeedLinkSyncs once.
func SeedLinkSyncs(ctx context.Context) error {
	release, err := globallock.Lock(ctx, linkSyncSeedKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, linkSyncSeedKey); err != nil || done != "" {
		return err
	}
	if err := anorak_model.SeedLinkSyncs(ctx); err != nil {
		return err
	}
	return system_model.SaveAppStateContent(ctx, linkSyncSeedKey, "done")
}

// ciLinksExplicitKey marks the one-time removal of the links made before linking made pipelines run.
const ciLinksExplicitKey = "anorak_ci_links_explicit"

// DropImplicitCILinks removes, once, every link but a code repo's to its own store. Before, a link only put a pipeline
// repo first in lists; now it runs every pipeline there, so a kept link would start pipelines where none ran. The uses
// that made them keep running, and reach their pipeline repos through themselves.
func DropImplicitCILinks(ctx context.Context) error {
	release, err := globallock.Lock(ctx, ciLinksExplicitKey)
	if err != nil {
		return err
	}
	defer release()
	if done, err := system_model.GetAppStateContent(ctx, ciLinksExplicitKey); err != nil || done != "" {
		return err
	}
	var links []*anorak_model.CILink
	if err := db.GetEngine(ctx).Find(&links); err != nil {
		return err
	}
	for _, l := range links {
		if store, err := anorak_model.UnconvertedStoreOf(ctx, l.RepoID); err != nil {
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
		if removed && repos[l.RepoID] != nil {
			name := strconv.FormatInt(l.CIRepoID, 10)
			if ci := repos[l.CIRepoID]; ci != nil {
				name = ci.FullName()
			}
			audit.RecordAs(ctx, user_model.NewActionsUser(), audit_model.RepositoryAnorakCILinkRemove, repos[l.RepoID], "ci_repo", name, "ci_repo_id", l.CIRepoID, "upgrade", true)
		}
	}
	return system_model.SaveAppStateContent(ctx, ciLinksExplicitKey, "done")
}
