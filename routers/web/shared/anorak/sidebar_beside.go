// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	goctx "context"
	"errors"
	"net/url"
	"strings"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// sessionListShown is "1" once this browser showed the task list beside an ordinary page: the next page draws it in
const sessionListShown = "anorak_list_shown"

// besideLinks are the page flags a repo's header lights its tabs by, with the list's link of the same page
var besideLinks = []struct {
	key   string
	flags []string
}{
	{"settings", []string{"PageIsRepoSettings"}},
	{"code", []string{"PageIsViewCode", "PageIsProjectFiles"}},
	{"drive", []string{"PageIsDocs"}},
	{"issues", []string{"PageIsIssueList"}},
	{"pulls", []string{"PageIsPullList"}},
	{"pipelines", []string{"PageIsActions", "PageIsPipelines"}},
	{"projects", []string{"IsProjectsPage"}},
	{"releases", []string{"PageIsReleaseList", "PageIsTagList"}},
	{"packages", []string{"IsPackagesPage"}},
	{"activity", []string{"PageIsActivity"}},
	{"wiki", []string{"PageIsWiki"}},
	{"memory", []string{"PageIsAgentMemory"}},
}

// TaskListBeside is the doer's task list beside a page that is no AI page
//: drawn into the page when this browser showed the list
// last, else left to the page's script, which asks for it once it shows, so a hidden list costs the page no read.
// Nil, logged, when the read fails: the page comes without its list.
func TaskListBeside(ctx *context.Context) *common.TaskListTmpl {
	var repo, at string
	if ctx.Repo.Repository != nil {
		repo = ctx.Repo.Repository.FullName()
		for _, link := range besideLinks {
			for _, flag := range link.flags {
				if on, _ := ctx.Data[flag].(bool); on && at == "" {
					at = link.key
				}
			}
		}
	}
	list := &common.TaskListTmpl{WholeURL: setting.AppSubURL + "/user/agents/sidebar/whole"}
	if repo != "" {
		list.WholeURL += "?" + url.Values{"beside": {repo}, "at": {at}}.Encode()
	}
	if shown, _ := ctx.Session.Get(sessionListShown).(string); shown != "1" {
		return list
	}
	sidebar, err := LoadSidebarBeside(ctx, repo, at)
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("LoadSidebarBeside for user:%-v: %v", ctx.Doer, err)
		}
		return nil
	}
	list.Shown, list.Sidebar = true, sidebar
	return list
}

// SetListShown remembers whether this browser shows the task list beside ordinary pages
func SetListShown(ctx *context.Context, shown bool) error {
	if !shown {
		return ctx.Session.Delete(sessionListShown)
	}
	return ctx.Session.Set(sessionListShown, "1")
}

// LoadSidebarBeside reads the doer's sidebar as Home's, for an ordinary page of the repo named ("" for none) that at
// keys among its links. Where the doer may run that repo's agents and no focus leaves it out, the repo is listed, open
// until closed by hand, with that link marked, and New task starts on it; any other repo changes nothing. It never ends
// a focus (rule 7 of issue 1553).
func LoadSidebarBeside(ctx *context.Context, repoName, at string) (*Sidebar, error) {
	focus, err := FocusOf(ctx)
	if err != nil {
		return nil, err
	}
	var pick *SidebarPick
	if owner, name, ok := strings.Cut(repoName, "/"); ok && !strings.Contains(name, "/") {
		beside, err := besideRepo(ctx, owner, name)
		if err != nil {
			return nil, err
		}
		if len(beside) > 0 {
			pick = &SidebarPick{Repo: beside[0], Beside: true}
		}
	}
	if !KnownSidebarLink(at) {
		at = ""
	}
	return loadSidebar(ctx, nil, access_model.Permission{}, 0, at, pick, focus)
}

// besideRepo is the repo as the lists hold it, or none: not one that is gone or hidden, nor one whose agents the doer
// may not run.
func besideRepo(ctx *context.Context, owner, name string) ([]*anorak_service.HomeRepo, error) {
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			err = nil
		}
		return nil, err
	}
	if hidden, err := repo_model.IsHiddenRepo(ctx, repo.ID); err != nil || hidden {
		return nil, err
	}
	return anorak_service.HomeReposOf(ctx, ctx.Doer, []int64{repo.ID})
}
