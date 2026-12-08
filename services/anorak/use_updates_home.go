// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	websocket_service "gitea.dev/services/websocket"
)

// HomeUpdate is an Ask me offer as Needs you shows it, on Home and in the AI sidebar.
type HomeUpdate struct {
	Trigger *anorak_model.Trigger
	Repo    *repo_model.Repository // the code repo
	From    *Version               // the version it runs, nil once it left the history
	To      *Version
	When    timeutil.TimeStamp
	Link    string // the use's page with its update dialog open
	Dismiss string // "not now"
}

// HomeUpdates are the offers doer is asked about (anorak_model.VisiblePipelineUpdates), newest first; only repoID's
// when it isn't 0.
func HomeUpdates(ctx context.Context, doer *user_model.User, repoID int64) ([]*HomeUpdate, error) {
	offers, err := anorak_model.VisiblePipelineUpdates(ctx, doer, repoID)
	if err != nil || len(offers) == 0 {
		return []*HomeUpdate{}, err
	}
	repoIDs := make([]int64, 0, 2*len(offers))
	triggerIDs := make([]int64, 0, len(offers))
	for _, o := range offers {
		repoIDs, triggerIDs = append(repoIDs, o.RepoID, o.CIRepoID), append(triggerIDs, o.TriggerID)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs)
	if err != nil {
		return nil, err
	}
	triggers, err := anorak_model.GetTriggersByIDs(ctx, triggerIDs)
	if err != nil {
		return nil, err
	}
	numbered := map[int64]map[string]*Version{} // each pipeline repo's versions by commit, read once
	versionsOf := func(ci *repo_model.Repository) (map[string]*Version, error) {
		if v, ok := numbered[ci.ID]; ok {
			return v, nil
		}
		commits, err := readVersions(ctx, ci)
		if err != nil {
			return nil, err
		}
		v := make(map[string]*Version, len(commits))
		for i, c := range commits {
			v[c.sha] = versionOf(c, len(commits)-i)
		}
		numbered[ci.ID] = v
		return v, nil
	}
	out := make([]*HomeUpdate, 0, len(offers))
	for _, o := range offers {
		t := triggers[o.TriggerID]
		if t == nil {
			continue
		}
		versions, err := versionsOf(repos[o.CIRepoID])
		if err != nil {
			return nil, err
		}
		u := &HomeUpdate{Trigger: t, Repo: repos[o.RepoID], When: o.UpdatedUnix, To: versions[o.ToCommit], From: versions[t.CIRef]}
		if u.To == nil {
			continue // a rewrite took it away; the next push offers again
		}
		u.Link = u.Repo.Link() + "/pipelines/shared/" + strconv.FormatInt(t.ID, 10) + "?update=1"
		u.Dismiss = u.Repo.Link() + "/pipelines/shared/" + strconv.FormatInt(t.ID, 10) + "/update/dismiss"
		out = append(out, u)
	}
	return out, nil
}

// DismissUseUpdate puts a use's current offer off for doer until a newer version is offered.
func DismissUseUpdate(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, triggerID int64) error {
	offers, err := anorak_model.VisiblePipelineUpdates(ctx, doer, repo.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(offers, func(o *anorak_model.PipelineUpdate) bool { return o.TriggerID == triggerID })
	if i < 0 {
		return util.ErrNotExist
	}
	if err := anorak_model.DismissPipelineUpdate(ctx, triggerID, doer.ID, offers[i].ToCommit); err != nil {
		return err
	}
	websocket_service.PublishAgentTasks(doer.ID)
	return nil
}

// publishUpdateOffer tells the code repo's admins who read the pipeline repo that an offer came, moved or went, so
// Home and the AI sidebar refresh.
func publishUpdateOffer(ctx context.Context, t *anorak_model.Trigger) {
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, []int64{t.RepoID, t.CIRepoID})
	code, ci := repos[t.RepoID], repos[t.CIRepoID]
	if err != nil || code == nil || ci == nil {
		return
	}
	admins, err := access_model.GetUserIDsWithAnyUnitAccess(ctx, code, perm_model.AccessModeAdmin, unit.TypeCode)
	if err != nil {
		log.Error("%s admins of %s: %v", logPrefix, code.FullName(), err)
		return
	}
	readers, err := access_model.GetUserIDsWithAnyUnitAccess(ctx, ci, perm_model.AccessModeRead, unit.TypeCode)
	if err != nil {
		log.Error("%s readers of %s: %v", logPrefix, ci.FullName(), err)
		return
	}
	ids := make([]int64, 0, len(admins))
	for id := range admins {
		if !ci.IsPrivate || readers.Contains(id) {
			ids = append(ids, id)
		}
	}
	websocket_service.PublishAgentTasks(ids...)
}
