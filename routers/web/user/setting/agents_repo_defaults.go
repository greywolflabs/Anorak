// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The Repository defaults card of Settings → Agents.

// repoDefaultsTexts are the card's texts, each under agents.repo_defaults.<name>.
var repoDefaultsTexts = []string{
	"your_default", "your_reviewers", "reviewers_one", "reviewers_other", "coding_agent", "coding_help", "reviewers",
	"only_these", "only_none", "only_limit", "remove", "add", "search", "search_none", "search_failed", "saved",
	"not_saved", "coding_gone", "coding_gone_no_default", "reviewers_gone", "agent_filter", "agent_none", "empty",
}

// repoDefaultRow is one row as the card shows it.
type repoDefaultRow struct {
	RepoID        int64   `json:"repo_id"`
	Repository    string  `json:"repository"`
	CodingAgent   int64   `json:"coding_agent"`
	Reviewers     []int64 `json:"reviewers"` // nil for Your reviewers
	CodingGone    string  `json:"coding_gone,omitempty"`
	ReviewersGone string  `json:"reviewers_gone,omitempty"`
}

func repoDefaultsState(ctx *context.Context) ([]*repoDefaultRow, error) {
	list, err := anorak_service.ListRepoDefaults(ctx, ctx.Doer)
	if err != nil {
		return nil, err
	}
	rows := make([]*repoDefaultRow, 0, len(list))
	for _, r := range list {
		row := &repoDefaultRow{RepoID: r.RepoID, Repository: r.Repo.FullName(), CodingAgent: r.CodingAgent, CodingGone: r.CodingGone, ReviewersGone: r.ReviewersGone}
		if r.OnlyReviewers {
			row.Reviewers = r.Reviewers
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func writeRepoDefaultsState(ctx *context.Context) {
	rows, err := repoDefaultsState(ctx)
	if err != nil {
		ctx.ServerError("repoDefaultsState", err)
		return
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, map[string]any{"rows": rows})
}

// AgentRepoDefaults answers the card's rows, which it reads again after an agent is deleted.
func AgentRepoDefaults(ctx *context.Context) {
	if mayConnectAgents(ctx) {
		writeRepoDefaultsState(ctx)
	}
}

// repoDefaultsForm is what the card saves: the rows it changed or added, with only the fields it set, and the repos
// whose rows it removed. A row's reviewers_mode is "yours" or "only" (with reviewers), left out to keep them.
type repoDefaultsForm struct {
	Rows []struct {
		RepoID        int64   `json:"repo_id"`
		CodingAgent   *int64  `json:"coding_agent"`
		ReviewersMode string  `json:"reviewers_mode"`
		Reviewers     []int64 `json:"reviewers"`
	} `json:"rows"`
	Removed []int64 `json:"removed"`
}

// AgentRepoDefaultsPost saves the card at once and answers its new rows.
func AgentRepoDefaultsPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	form, ok := common.DecodeAgentBody[repoDefaultsForm](ctx.Base)
	if !ok {
		return
	}
	save := &anorak_service.RepoDefaultsSave{Removed: form.Removed}
	for _, r := range form.Rows {
		c := &anorak_service.RepoDefaultChange{RepoID: r.RepoID, CodingAgent: r.CodingAgent}
		switch r.ReviewersMode {
		case "":
		case "yours":
			c.SetReviewers = true
		case "only":
			c.SetReviewers, c.Reviewers = true, append([]int64{}, r.Reviewers...)
		default:
			ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: `a row's reviewers_mode is "yours" or "only"`})
			return
		}
		save.Rows = append(save.Rows, c)
	}
	if len(save.Rows)+len(save.Removed) > 2*anorak_service.MaxRepoDefaults {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "too_many", Message: "the card saves too many rows at once"})
		return
	}
	if err := anorak_service.SaveRepoDefaults(ctx, ctx.Doer, save); err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("SaveRepoDefaults", err)
		}
		return
	}
	writeRepoDefaultsState(ctx)
}

const repoSearchPage, repoSearchPages, repoSearchShown = 50, 5, 10

// AgentRepoSearch answers up to ten repos matching q that the doer may start tasks in and has no row for yet, for
// + Add repository; it looks through a few pages, since many matches may be repos they can't start tasks in.
func AgentRepoSearch(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	rows, err := anorak_model.ListAgentRepoDefaults(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("ListAgentRepoDefaults", err)
		return
	}
	type repoHit struct {
		ID         int64  `json:"id"`
		Repository string `json:"repository"`
	}
	hits := make([]repoHit, 0, repoSearchShown)
	for page := 1; page <= repoSearchPages && len(hits) < repoSearchShown; page++ {
		found, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
			HideHiddenRepos: true,
			ListOptions:     db.ListOptions{Page: page, PageSize: repoSearchPage},
			Actor:           ctx.Doer,
			OwnerID:         ctx.Doer.ID,
			Private:         true,
			Keyword:         ctx.FormTrim("q"),
			Archived:        optional.Some(false),
			Mirror:          optional.Some(false),
			OrderBy:         db.SearchOrderByAlphabetically,
		})
		if err != nil {
			ctx.ServerError("SearchRepository", err)
			return
		}
		for _, repo := range found {
			if len(hits) == repoSearchShown {
				break
			}
			if slices.ContainsFunc(rows, func(r *anorak_model.AgentRepoDefault) bool { return r.RepoID == repo.ID }) {
				continue
			}
			if may, err := anorak_service.MayStartTasks(ctx, ctx.Doer, repo); err != nil {
				ctx.ServerError("MayStartTasks", err)
				return
			} else if may {
				hits = append(hits, repoHit{ID: repo.ID, Repository: repo.FullName()})
			}
		}
		if len(found) < repoSearchPage {
			break
		}
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, hits)
}
