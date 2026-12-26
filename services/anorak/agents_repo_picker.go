// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
)

const (
	pickerFound    = 10  // repos a search lists
	pickerSearched = 30  // repos a search checks, so ten that can't be added don't hide those that can
	pickerQueryMax = 100 // characters of a search
)

// RepoPickID is a repo the person picked already, by ID, with the generic name they gave it.
type RepoPickID struct {
	ID   int64
	Name string
}

// RepoPickerAsk is what the repo picker of a composer or a task's Repos card asks (docs/anorak/agents.md, "Adding repos
// in the pages").
type RepoPickerAsk struct {
	Task   int64        // the task's index when adding to one, 0 for the task a composer starts
	Query  string       // searched in the names of repos the doer reads
	Picked []RepoPickID // the composer's picks, at most MaxAddedRepos
	Text   string       // a create's instruction, whose first line names the task
	Issues []int64      // a create's linked issues
}

// RepoPick is one repo as the picker shows it: why it can't be added (empty when it can, else a code the page words),
// whether it is more private or more open than home (unsure counts as both), and in a more open repo the generic name
// the add would give its branch and pull request now.
type RepoPick struct {
	Repo        *repo_model.Repository
	Visibility  string // who reads its code: public (anyone), internal (anyone signed in) or private
	Why         string
	MorePrivate bool
	MoreOpen    bool
	PublicName  string
}

// RepoPicker is the picker's answer: Blocked when the task can't take repos at all (not_available, pipeline_task or
// project_mode), the default generic name, from the task's title, the issue number a more open repo's name starts with
// (0: the task's number), and the repos.
type RepoPicker struct {
	Blocked     string
	NameDefault string
	NameIssue   int64
	Found       []*RepoPick
	Picked      []*RepoPick
}

var errPickerNotFound = agentErr(http.StatusNotFound, "not_found", "there is no such repository or task")

// PickRepos answers the repo picker for doer in home, each repo through the add's own rules as a dry run, so what it
// shows is what an add would do. A repo doer can't read is left out, as one that doesn't exist.
func PickRepos(ctx context.Context, doer *user_model.User, home *repo_model.Repository, ask RepoPickerAsk) (*RepoPicker, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, home, doer)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, errPickerNotFound
	}
	if ok, err := CanRunAgents(ctx, doer, perm, home); err != nil {
		return nil, err
	} else if !ok {
		return nil, errPickerNotFound
	}
	task, issues, err := pickerTask(ctx, doer, perm, home, ask)
	if err != nil {
		return nil, err
	}
	out := &RepoPicker{NameDefault: agent.Slug(task.Title)}
	if len(issues) > 0 {
		issue, err := issues_model.GetIssueByID(ctx, issues[0])
		if err != nil {
			return nil, err
		}
		out.NameIssue = issue.Index
	}
	switch {
	case !addedReposOn():
		out.Blocked = "not_available"
	case ServerDriven(task): // a pull request's task reads as a pipeline's: neither changes other repositories
		out.Blocked = "pipeline_task"
	case task.WorkspaceMode.OrDefault() == agent.WorkspaceProject:
		out.Blocked = "project_mode"
	case task.WorkspaceMode == agent.WorkspaceSameFiles:
		out.Blocked = "same_files"
	}
	if out.Blocked != "" {
		return out, nil
	}
	seen := map[int64]bool{home.ID: true}
	for _, p := range ask.Picked[:min(len(ask.Picked), agent.MaxAddedRepos)] {
		repo, err := repo_model.GetRepositoryByID(ctx, p.ID)
		if repo_model.IsErrRepoNotExist(err) || err == nil && seen[repo.ID] {
			continue
		} else if err != nil {
			return nil, err
		}
		seen[repo.ID] = true
		if pick, err := pickOf(ctx, doer, home, task, issues, repo, p.Name, out.NameDefault); err != nil {
			return nil, err
		} else if pick != nil {
			out.Picked = append(out.Picked, pick)
		}
	}
	found, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		ListOptions: db.ListOptions{Page: 1, PageSize: pickerSearched + len(seen)}, Actor: doer, Private: true,
		Keyword:  clipRunes(strings.TrimSpace(ask.Query), pickerQueryMax),
		Archived: optional.Some(false), Mirror: optional.Some(false), OrderBy: db.SearchOrderByRecentUpdated,
	})
	if err != nil {
		return nil, err
	}
	for _, repo := range found {
		if seen[repo.ID] {
			continue
		}
		if pick, err := pickOf(ctx, doer, home, task, issues, repo, "", out.NameDefault); err != nil {
			return nil, err
		} else if pick != nil {
			out.Found = append(out.Found, pick)
		}
	}
	slices.SortStableFunc(out.Found, func(a, b *RepoPick) int { // those it can add first
		return boolOrder(a.Why == "", b.Why == "")
	})
	out.Found = out.Found[:min(len(out.Found), pickerFound)]
	return out, nil
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// pickerTask is the task the repos would join: the doer's own task they drive, or for a create the task the composer
// would start now, named as the web create names it, with the issues doer reads of those asked.
func pickerTask(ctx context.Context, doer *user_model.User, perm access_model.Permission, home *repo_model.Repository, ask RepoPickerAsk) (*anorak_model.AgentTask, []int64, error) {
	if ask.Task > 0 {
		task, has, err := anorak_model.GetAgentTask(ctx, home.ID, ask.Task)
		if err != nil {
			return nil, nil, err
		}
		if !has || TaskHidden(perm, task) || task.DriverID != doer.ID {
			return nil, nil, errPickerNotFound
		}
		links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
		if err != nil {
			return nil, nil, err
		}
		issues := make([]int64, 0, len(links))
		for _, l := range links {
			issues = append(issues, l.IssueID)
		}
		return task, issues, nil
	}
	asked := ask.Issues[:min(len(ask.Issues), agent.MaxIssueLinks)]
	readable, err := ReadableIssues(ctx, doer, false, asked)
	if err != nil {
		return nil, nil, err
	}
	issues := slices.DeleteFunc(slices.Clone(asked), func(id int64) bool { return readable[id] == nil })
	title := agent.TitleFromText(ask.Text, "")
	if len(issues) == 1 {
		if open, err := OpenToTaskReaders(ctx, home, readable[issues[0]]); err != nil {
			return nil, nil, err
		} else if open {
			title = agent.TitleFromText(readable[issues[0]].Title, title)
		}
	}
	top, err := anorak_model.AgentTaskMaxIndex(ctx, home.ID)
	if err != nil {
		return nil, nil, err
	}
	setting, err := anorak_model.GetAgentRepoSetting(ctx, home.ID)
	if err != nil {
		return nil, nil, err
	}
	return &anorak_model.AgentTask{RepoID: home.ID, Index: top + 1, Title: title, DriverID: doer.ID, WorkspaceMode: setting.WorkspaceMode}, issues, nil
}

// pickOf is repo as the picker shows it, nil for one doer can't read. name is the generic name doer gave it, the
// default when empty.
func pickOf(ctx context.Context, doer *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, issues []int64, repo *repo_model.Repository, name, nameDefault string) (*RepoPick, error) {
	class, err := readersClass(ctx, repo)
	if err != nil {
		return nil, err
	}
	pick := &RepoPick{Repo: repo, Visibility: map[int]string{classAnyone: "public", classSignedIn: "internal", classGiven: "private"}[class]}
	events, err := planAddedRepos(ctx, doer, home, task, task.Title, issues, []TaskRepoPick{{Repo: repo.FullName(), Name: cmp.Or(strings.TrimSpace(name), nameDefault, task.Title)}})
	if refused, ok := errors.AsType[*AgentError](err); ok {
		switch {
		case refused.Code == "not_found":
			return nil, nil //nolint:nilnil // one doer can't read isn't listed
		case refused.Current["why"] != nil:
			pick.Why, _ = refused.Current["why"].(string)
		case refused.Code == "exists":
			pick.Why = "in_task"
		default:
			pick.Why = refused.Code
		}
		return pick, nil
	} else if err != nil {
		return nil, err
	}
	var d agent.RepoAdded
	if err := json.Unmarshal(events[0].Data, &d); err != nil {
		return nil, err
	}
	pick.PublicName = d.PublicName
	morePrivate, moreOpen := comparePrivacy(ctx, home, repo)
	pick.MorePrivate, pick.MoreOpen = morePrivate != SureNo, moreOpen != SureNo
	return pick, nil
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	return string(r[:min(len(r), n)])
}
