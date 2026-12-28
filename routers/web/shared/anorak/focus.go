// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	websocket_service "gitea.dev/services/websocket"
)

// sessionSidebarFocus is the projects and repos the doer's task list and Home narrow to in this browser
//: "id,id", a list so several can be focused at once.
const sessionSidebarFocus = "anorak_sidebar_focus"

func storedFocus(ctx *context.Context) []int64 {
	s, _ := ctx.Session.Get(sessionSidebarFocus).(string)
	var ids []int64
	for item := range strings.SplitSeq(s, ",") {
		if id, err := strconv.ParseInt(item, 10, 64); err == nil && id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func storeFocus(ctx *context.Context, repos []*anorak_service.HomeRepo) error {
	if len(repos) == 0 {
		return ctx.Session.Delete(sessionSidebarFocus)
	}
	ids := make([]string, len(repos))
	for i, r := range repos {
		ids[i] = strconv.FormatInt(r.Repo.ID, 10)
	}
	return ctx.Session.Set(sessionSidebarFocus, strings.Join(ids, ","))
}

// FocusOf is the doer's focus in this browser, those they can no longer run agents in left out; nil for none. It never
// writes: a refresh that read an older focus mustn't overwrite a newer one, so only a pick and a page opening store it.
func FocusOf(ctx *context.Context) ([]*anorak_service.HomeRepo, error) {
	return anorak_service.HomeReposOf(ctx, ctx.Doer, storedFocus(ctx))
}

func inFocus(focus []*anorak_service.HomeRepo, repoID int64) bool {
	return slices.ContainsFunc(focus, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == repoID })
}

// FocusOnOpen is a page with the task list being opened for the repo (0: Home asked for none): a focus without it ends,
// and focused repos the doer lost are forgotten. The doer's other pages follow.
func FocusOnOpen(ctx *context.Context, repoID int64) error {
	stored := storedFocus(ctx)
	if len(stored) == 0 {
		return nil
	}
	focus, err := FocusOf(ctx)
	if err != nil {
		return err
	}
	if repoID != 0 && !inFocus(focus, repoID) {
		focus = nil
	}
	if len(focus) == len(stored) {
		return nil
	}
	if err := storeFocus(ctx, focus); err != nil {
		return err
	}
	websocket_service.PublishAgentTasks(ctx.Doer.ID)
	return nil
}

// SetFocus focuses the doer's task list and Home in this browser on the project or repo, alone or, with keep, beside
// those focused already. It must be one the task list lists with no focus set, or focused already; false, changing
// nothing, for any other. Its group opens.
func SetFocus(ctx *context.Context, repoID int64, keep bool) (bool, error) {
	focus, err := FocusOf(ctx)
	if err != nil {
		return false, err
	}
	if !inFocus(focus, repoID) {
		listed, err := focusable(ctx)
		if err != nil || !slices.Contains(listed, repoID) {
			return false, err
		}
	} else if keep {
		return true, nil
	}
	picked, err := anorak_service.HomeReposOf(ctx, ctx.Doer, []int64{repoID})
	if err != nil || len(picked) == 0 {
		return false, err
	}
	if keep {
		picked = append(focus, picked...)
	}
	if err := storeFocus(ctx, picked); err != nil {
		return false, err
	}
	if err := SetSidebarOpen(ctx, repoID, true); err != nil {
		return false, err
	}
	websocket_service.PublishAgentTasks(ctx.Doer.ID)
	return true, nil
}

// RemoveFocus takes the project or repo out of the doer's focus in this browser; taking the last one out ends it.
func RemoveFocus(ctx *context.Context, repoID int64) error {
	if !slices.Contains(storedFocus(ctx), repoID) {
		return nil
	}
	focus, err := FocusOf(ctx)
	if err != nil {
		return err
	}
	if err := storeFocus(ctx, slices.DeleteFunc(focus, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == repoID })); err != nil {
		return err
	}
	websocket_service.PublishAgentTasks(ctx.Doer.ID)
	return nil
}

// EndFocus shows every project and repo again in the doer's task list and Home in this browser.
func EndFocus(ctx *context.Context) error {
	if err := ctx.Session.Delete(sessionSidebarFocus); err != nil {
		return err
	}
	websocket_service.PublishAgentTasks(ctx.Doer.ID)
	return nil
}

// FocusRow is a project or repo the focus button's list offers.
type FocusRow struct {
	*SidebarRepo
	Picked bool // focused now
}

// FocusChoices is what the focus button's list offers: the projects and repos the task list lists with no focus set, in
// its order, and those focused that it no longer lists.
type FocusChoices struct {
	Projects, Repos []FocusRow
	All             bool // no focus: "All projects and repositories" is picked
	More            bool // the task list says there are more repos than it lists
}

// FocusList reads the focus button's list, the same read as the task list's with no focus set, so only on its opening.
func FocusList(ctx *context.Context) (*FocusChoices, error) {
	focus, err := FocusOf(ctx)
	if err != nil {
		return nil, err
	}
	s, err := loadSidebar(ctx, nil, access_model.Permission{}, 0, "", nil, nil)
	if err != nil {
		return nil, err
	}
	out := &FocusChoices{All: len(focus) == 0, More: s.MoreRepos}
	add := func(r *SidebarRepo) {
		row := FocusRow{SidebarRepo: r, Picked: inFocus(focus, r.Repo.ID)}
		if r.Project {
			out.Projects = append(out.Projects, row)
		} else {
			out.Repos = append(out.Repos, row)
		}
	}
	listed := map[int64]bool{}
	for _, r := range slices.Concat(s.Projects, s.Repos) {
		if slices.Contains(s.listed, r.Repo.ID) {
			listed[r.Repo.ID] = true
			add(r)
		}
	}
	var gone []int64 // focused, past the ones listed now
	for _, r := range focus {
		if !listed[r.Repo.ID] {
			gone = append(gone, r.Repo.ID)
		}
	}
	if len(gone) == 0 {
		return out, nil
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, gone)
	if err != nil {
		return nil, err
	}
	counts, err := anorak_model.CountAgentTasksNeedingDriverByRepo(ctx, ctx.Doer.ID, gone)
	if err != nil {
		return nil, err
	}
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, 0) // counted as the task list counts them
	if err != nil {
		return nil, err
	}
	for _, u := range updates {
		if slices.Contains(gone, u.Repo.ID) {
			counts[u.Repo.ID]++
		}
	}
	for _, r := range focus {
		if slices.Contains(gone, r.Repo.ID) {
			setup := setups[r.Repo.ID]
			add(&SidebarRepo{Repo: r.Repo, Project: r.Project, Name: cmp.Or(setup.ProjectName(), r.Repo.Name), NeedsYou: counts[r.Repo.ID], Mark: setup.Mark()})
		}
	}
	return out, nil
}

// focusable are the projects and repos the doer's task list lists with no focus set, as Home's page draws it, past
// those it lists only for saved work or memory.
func focusable(ctx *context.Context) ([]int64, error) {
	s, err := loadSidebar(ctx, nil, access_model.Permission{}, 0, "", nil, nil)
	if err != nil {
		return nil, err
	}
	return s.listed, nil
}
