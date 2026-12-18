// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/services/context"
)

// agentEventRepo is a repo the page's events name: its name as the task added it, which every reader of the task sees
// (docs/anorak/agents.md, "Who may add a repo, and privacy"), its link only for a reader of its code, and whether
// the reader reads its pull requests, without which its pull requests' numbers are left out.
type agentEventRepo struct {
	Name  string `json:"name"`
	URL   string `json:"url,omitempty"`
	Pulls bool   `json:"pulls,omitempty"`
}

// agentEventRepos describes the repos the page's added-repo events name, home among them, and empties what the viewer
// may not see of their pull requests; the API's events still carry it to every code reader.
func agentEventRepos(ctx *context.Context, index int64, events []agent.Envelope) (map[int64]agentEventRepo, error) {
	out := map[int64]agentEventRepo{}
	names := func() bool {
		for _, e := range events {
			switch e.Kind {
			case agent.KindRepoAdded, agent.KindRepoRemoved, agent.KindRepoPROpened, agent.KindRepoPRMerged, agent.KindMergeOrdered, agent.KindMergeAllStarted, agent.KindMergeAllStopped:
				return true
			}
		}
		return false
	}
	if !names() {
		return out, nil
	}
	home := ctx.Repo.Repository
	out[home.ID] = agentEventRepo{Name: home.FullName(), URL: home.Link(), Pulls: ctx.Repo.Permission.CanRead(unit_model.TypePullRequests)}
	task, has, err := anorak_model.GetAgentTask(ctx, home.ID, index)
	if err != nil || !has {
		return out, err
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		r := agentEventRepo{Name: row.FullNameAtAdd}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if err == nil {
			perm, err := access_model.GetDoerRepoPermission(ctx, added, ctx.Doer)
			if err != nil {
				return nil, err
			}
			if perm.CanRead(unit_model.TypeCode) {
				r.URL = added.Link()
				r.Pulls = perm.CanRead(unit_model.TypePullRequests)
			}
		} else if !repo_model.IsErrRepoNotExist(err) {
			return nil, err
		}
		out[row.AddedRepoID] = r
	}
	for i, e := range events {
		switch e.Kind {
		case agent.KindRepoPROpened, agent.KindRepoPRMerged:
			var d agent.RepoPRMerged
			if json.Unmarshal(e.Data, &d) == nil && !out[d.RepoID].Pulls {
				events[i].Data, _ = json.Marshal(agent.RepoRemoved{RepoID: d.RepoID})
			}
		case agent.KindMergeAllStarted: // the chat names the run, not the pull requests it pinned
			var d agent.MergeAllStarted
			if json.Unmarshal(e.Data, &d) == nil {
				d.PRs = nil
				events[i].Data, _ = json.Marshal(d)
			}
		}
	}
	return out, nil
}
