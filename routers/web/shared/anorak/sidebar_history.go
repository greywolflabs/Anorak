// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"errors"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	docs_indexer "gitea.dev/modules/indexer/docs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const sidebarHistoryShown = 4 // hits a search shows before Show more

// SidebarHistory is the task list's "In conversations": past tasks whose conversation matched the search
//. More is a later page, which brings only its hits.
type SidebarHistory struct {
	Query    string
	Hits     []SidebarHit
	Total    int
	Next     int
	Repos    int // searched, when the cap left some out
	ShowMore bool
	NotReady bool
	More     bool
}

// SidebarHit is a task found by its conversation: Path is the task's page, Link opens it at the matching turn with a
// find bar for the search.
type SidebarHit struct {
	Path, Link, Title, Dot, Status, Age, Where, Driver, Said string
	Snippet                                                  []docs_indexer.SnippetPart
	Folded                                                   bool
	Mark                                                     anorak_model.AgentRepoMark
}

// SidebarSearch fills the sidebar search's answer: the doer's tasks whose title holds q and the past tasks whose
// conversation matched (from two characters on) or, given skip, only the next page of the latter. False when it
// answered with an error.
func SidebarSearch(ctx *context.Context) bool {
	q, skip := ctx.FormTrim("q"), ctx.FormInt("skip")
	rows := []SidebarRow{}
	if q != "" && skip <= 0 {
		var err error
		if rows, err = LoadSidebarMatches(ctx, q); err != nil {
			ctx.ServerError("LoadSidebarMatches", err)
			return false
		}
	}
	ctx.Data["AgentSidebarMatches"] = rows
	if utf8.RuneCountInString(q) < 2 || len(q) > 256 {
		return true
	}
	history, err := LoadSidebarHistory(ctx, q, skip)
	if err != nil {
		ctx.ServerError("LoadSidebarHistory", err)
		return false
	}
	ctx.Data["AgentSidebarHistory"] = history
	return true
}

// LoadSidebarHistory searches past tasks' conversations for the task list, in every repo the doer may read tasks of,
// from the skip-th index hit.
func LoadSidebarHistory(ctx *context.Context, q string, skip int) (*SidebarHistory, error) {
	h := &SidebarHistory{Query: q, More: skip > 0}
	found, err := anorak_service.SearchTaskConversations(ctx, ctx.Doer, nil, q, skip)
	if errors.Is(err, anorak_service.ErrDocsSearchNotReady) {
		h.NotReady = true
		return h, nil
	} else if err != nil {
		return nil, err
	}
	h.Total, h.Next = found.Total, found.Next
	if found.LeftOut > 0 {
		h.Repos = found.Repos
	}
	var driverIDs []int64
	repos := newSidebarRepos()
	for _, hit := range found.Hits {
		repos.byID[hit.Repo.ID] = hit.Repo
		if hit.Task.DriverID != ctx.Doer.ID {
			driverIDs = append(driverIDs, hit.Task.DriverID)
		}
	}
	drivers, err := user_model.GetUsersMapByIDs(ctx, driverIDs)
	if err != nil {
		return nil, err
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, repos.ids())
	if err != nil {
		return nil, err
	}
	b := sidebarBuilder{locale: ctx.Locale, now: time.Now(), doerID: ctx.Doer.ID, repos: repos, where: true}
	for i, hit := range found.Hits {
		row := b.row(hit.Task)
		status, _ := taskStatus(ctx.Locale, hit.Task)
		path := hit.Repo.Link() + "/agents/" + strconv.FormatInt(hit.Task.Index, 10)
		link := path + "?find=" + url.QueryEscape(q)
		if hit.Seq > 0 {
			link += "#agent-e" + strconv.FormatInt(hit.Seq, 10)
		}
		shown := SidebarHit{
			Path: path, Link: link, Title: hit.Task.Title, Dot: row.Dot, Status: status, Age: row.Age, Where: cmp.Or(setups[hit.Repo.ID].ProjectName(), row.Where),
			Said: saidLabel(ctx, hit), Snippet: hit.Snippet, Folded: !h.More && i >= sidebarHistoryShown, Mark: setups[hit.Repo.ID].Mark(),
		}
		if hit.Task.DriverID != ctx.Doer.ID {
			shown.Driver = user_model.NewGhostUser().Name
			if u := drivers[hit.Task.DriverID]; u != nil {
				shown.Driver = u.Name
			}
		}
		h.Hits = append(h.Hits, shown)
		h.ShowMore = h.ShowMore || shown.Folded
	}
	h.ShowMore = h.ShowMore || h.Next > 0
	return h, nil
}

func saidLabel(ctx *context.Context, hit *anorak_service.TaskConversationHit) string {
	switch hit.Said {
	case anorak_service.SaidByPerson:
		if hit.SaidBy == ctx.Doer.Name {
			return ctx.Locale.TrString("agents.sidebar.said_you")
		}
		return hit.SaidBy
	case anorak_service.SaidByAgent:
		return ctx.Locale.TrString("agents.sidebar.said_agent")
	case anorak_service.SaidByPlan:
		return ctx.Locale.TrString("agents.sidebar.said_plan")
	case anorak_service.SaidByReview:
		return ctx.Locale.TrString("agents.sidebar.said_review")
	}
	return ""
}
