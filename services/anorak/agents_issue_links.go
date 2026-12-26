// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// TaskIssueLink is a task's link with its issue, which the viewer may see.
type TaskIssueLink struct {
	Issue  *issues_model.Issue // its Repo loaded
	Closes bool
}

// IssueTask is a task linked to an issue, which the viewer may see.
type IssueTask struct {
	Task   *anorak_model.AgentTask
	Repo   *repo_model.Repository
	Closes bool
}

// viewerPerms reads a viewer's permission once per repo. publicOnly is a public-only token's request, which reaches no
// private repo nor one of a hidden owner.
type viewerPerms struct {
	viewer     *user_model.User
	publicOnly bool
	perms      map[int64]*access_model.Permission
}

func newViewerPerms(viewer *user_model.User, publicOnly bool) *viewerPerms {
	return &viewerPerms{viewer: viewer, publicOnly: publicOnly, perms: map[int64]*access_model.Permission{}}
}

// of is the viewer's permission on repo, none for a repo a public-only token can't reach.
func (v *viewerPerms) of(ctx context.Context, repo *repo_model.Repository) (access_model.Permission, error) {
	if p, ok := v.perms[repo.ID]; ok {
		return *p, nil
	}
	var perm access_model.Permission
	if err := repo.LoadOwner(ctx); err != nil {
		return perm, err
	}
	if !v.publicOnly || !repo.IsPrivate && repo.Owner.Visibility.IsPublic() {
		var err error
		if perm, err = access_model.GetDoerRepoPermission(ctx, repo, v.viewer); err != nil {
			return perm, err
		}
	}
	v.perms[repo.ID] = &perm
	return perm, nil
}

// VisibleTaskIssueLinks are a task's links, in the order linked, to the issues the viewer (nil for an anonymous visitor)
// reads. The caller has checked that the viewer reads the task.
func VisibleTaskIssueLinks(ctx context.Context, viewer *user_model.User, publicOnly bool, task *anorak_model.AgentTask) ([]TaskIssueLink, error) {
	links, err := taskIssueLinks(ctx, task)
	if err != nil {
		return nil, err
	}
	perms := newViewerPerms(viewer, publicOnly)
	visible := make([]TaskIssueLink, 0, len(links))
	for _, l := range links {
		perm, err := perms.of(ctx, l.Issue.Repo)
		if err != nil {
			return nil, err
		}
		if perm.CanRead(unit_model.TypeIssues) {
			visible = append(visible, l)
		}
	}
	return visible, nil
}

// taskIssueLinks are all of a task's links, in the order linked, with their issues; one whose issue is gone is left out.
func taskIssueLinks(ctx context.Context, task *anorak_model.AgentTask) ([]TaskIssueLink, error) {
	links, err := anorak_model.AgentIssueLinks(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	out := make([]TaskIssueLink, 0, len(links))
	for _, l := range links {
		issue, err := issues_model.GetIssueByID(ctx, l.IssueID)
		if issues_model.IsErrIssueNotExist(err) {
			continue // deleted meanwhile; its row goes on the next pass
		} else if err != nil {
			return nil, err
		}
		if err := issue.LoadRepo(ctx); errors.Is(err, util.ErrNotExist) {
			continue // its repo is being deleted
		} else if err != nil {
			return nil, err
		}
		out = append(out, TaskIssueLink{Issue: issue, Closes: l.Closes})
	}
	return out, nil
}

// MaxIssueTasksPage is how many linked tasks a page of an issue's list holds at most.
const MaxIssueTasksPage = 50

// VisibleIssueTasks is a page of up to limit tasks linked to an issue, newest first, that the viewer reads, among those
// older than the task beforeTaskID (0 for the newest). next is the last one's ID while there may be more, else 0, so a
// cursor never names a task the viewer doesn't see. The caller has checked that the viewer reads the issue.
func VisibleIssueTasks(ctx context.Context, viewer *user_model.User, publicOnly bool, issueID, beforeTaskID int64, limit int) (visible []IssueTask, next int64, err error) {
	if limit <= 0 || limit > MaxIssueTasksPage {
		limit = MaxIssueTasksPage
	}
	perms := newViewerPerms(viewer, publicOnly)
	visible = make([]IssueTask, 0, limit)
	for cursor := beforeTaskID; ; {
		links, err := anorak_model.AgentIssueLinksByIssue(ctx, issueID, cursor, limit)
		if err != nil {
			return nil, 0, err
		}
		taskIDs := make([]int64, 0, len(links))
		for _, l := range links {
			taskIDs = append(taskIDs, l.TaskID)
		}
		tasks, repos, err := tasksWithRepos(ctx, taskIDs)
		if err != nil {
			return nil, 0, err
		}
		for _, l := range links {
			cursor = l.TaskID
			task := tasks[l.TaskID]
			if task == nil || repos[task.RepoID] == nil {
				continue
			}
			repo := repos[task.RepoID]
			perm, err := perms.of(ctx, repo)
			if err != nil {
				return nil, 0, err
			}
			if !CanReadAgents(ctx, perm) || TaskHidden(perm, task) {
				continue
			}
			visible = append(visible, IssueTask{Task: task, Repo: repo, Closes: l.Closes})
			if len(visible) == limit {
				return visible, task.ID, nil
			}
		}
		if len(links) < limit {
			return visible, 0, nil
		}
	}
}

// tasksWithRepos reads the tasks by ID and their repos, one query each; a task or repo that is gone is left out.
func tasksWithRepos(ctx context.Context, taskIDs []int64) (map[int64]*anorak_model.AgentTask, map[int64]*repo_model.Repository, error) {
	tasks := make(map[int64]*anorak_model.AgentTask, len(taskIDs))
	if len(taskIDs) == 0 {
		return tasks, nil, nil
	}
	if err := db.GetEngine(ctx).In("id", taskIDs).Find(&tasks); err != nil {
		return nil, nil, err
	}
	repoIDs := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		repoIDs = append(repoIDs, t.RepoID)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs)
	return tasks, repos, err
}

// MaxLinkableTasks is how many tasks the issue page's Link a task search offers at most.
const MaxLinkableTasks = 20

// linkableScan is how many open tasks one search looks at, of repos the doer has a role in, before it stops.
const linkableScan = 200

// LinkableIssueTasks are up to MaxLinkableTasks open tasks the doer may link to the issue, those holding keyword in
// their title: tasks in repos where the doer may run agents, their node tasks only where the doer reads Actions, and not
// linked to it already. The doer's own come first, then the others, each most recently changed first. The link
// operation checks again, as this only proposes.
func LinkableIssueTasks(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, keyword string) ([]IssueTask, error) {
	cond := builder.NewCond().And(
		builder.Neq{"status": agent.StatusDone},
		builder.Eq{"damaged": false, "pull_id": 0},
		builder.NotIn("id", builder.Select("task_id").From("anorak_agent_issue_link").Where(builder.Eq{"issue_id": issue.ID, "pending_unlink": false})),
	)
	if !doer.IsAdmin { // may run agents needs Code write, which only an owner, a collaborator or a team gives
		cond = cond.And(builder.In("repo_id", builder.Select("id").From("repository").Where(builder.Or(
			builder.Eq{"owner_id": doer.ID},
			repo_model.UserCollaborationRepoCond("id", doer.ID),
			repo_model.UserOrgTeamRepoCond("id", doer.ID),
		))))
	}
	if keyword != "" {
		cond = cond.And(titleHolds(keyword))
	}
	type repoCheck struct {
		repo         *repo_model.Repository
		run, actions bool
	}
	checked := map[int64]*repoCheck{}
	found := make([]IssueTask, 0, MaxLinkableTasks)
	for _, mine := range []builder.Cond{builder.Eq{"driver_id": doer.ID}, builder.Neq{"driver_id": doer.ID}} {
		var tasks []*anorak_model.AgentTask
		if err := db.GetEngine(ctx).Where(cond.And(mine)).OrderBy("updated_unix DESC, id DESC").Limit(linkableScan).Find(&tasks); err != nil {
			return nil, err
		}
		for _, task := range tasks {
			c := checked[task.RepoID]
			if c == nil {
				c = &repoCheck{}
				checked[task.RepoID] = c
				repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
				if repo_model.IsErrRepoNotExist(err) {
					continue
				} else if err != nil {
					return nil, err
				}
				perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
				if err != nil {
					return nil, err
				}
				if c.run, err = CanRunAgents(ctx, doer, perm, repo); err != nil {
					return nil, err
				}
				c.repo, c.actions = repo, perm.CanRead(unit_model.TypeActions)
			}
			if !c.run || task.NodeRunID != 0 && !c.actions {
				continue
			}
			found = append(found, IssueTask{Task: task, Repo: c.repo})
			if len(found) == MaxLinkableTasks {
				return found, nil
			}
		}
	}
	return found, nil
}

// ReadableIssues are, by ID, those of the issues that the viewer (nil for an anonymous visitor) reads, their Repo loaded;
// one that is gone is left out.
func ReadableIssues(ctx context.Context, viewer *user_model.User, publicOnly bool, ids []int64) (map[int64]*issues_model.Issue, error) {
	perms := newViewerPerms(viewer, publicOnly)
	readable := make(map[int64]*issues_model.Issue, len(ids))
	for _, id := range ids {
		if _, done := readable[id]; done {
			continue
		}
		issue, err := issues_model.GetIssueByID(ctx, id)
		if issues_model.IsErrIssueNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if err := issue.LoadRepo(ctx); errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		perm, err := perms.of(ctx, issue.Repo)
		if err != nil {
			return nil, err
		}
		if perm.CanRead(unit_model.TypeIssues) {
			readable[id] = issue
		}
	}
	return readable, nil
}

// IssuesReadBy reports, by issue ID, whether user (nil for an anonymous visitor) reads each of the issues, their Repo
// loaded.
func IssuesReadBy(ctx context.Context, user *user_model.User, issues []*issues_model.Issue) (map[int64]bool, error) {
	perms := newViewerPerms(user, false)
	reads := make(map[int64]bool, len(issues))
	for _, issue := range issues {
		perm, err := perms.of(ctx, issue.Repo)
		if err != nil {
			return nil, err
		}
		reads[issue.ID] = perm.CanRead(unit_model.TypeIssues)
	}
	return reads, nil
}

// OpenToTaskReaders reports whether every reader of a task in repo reads the issue, so its title may name the task:
// it is in repo, or anonymous visitors read its repo's issues.
func OpenToTaskReaders(ctx context.Context, repo *repo_model.Repository, issue *issues_model.Issue) (bool, error) {
	if issue.RepoID == repo.ID {
		return true, nil
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return false, err
	}
	perm, err := access_model.GetIndividualUserRepoPermission(ctx, issue.Repo, nil)
	return perm.CanRead(unit_model.TypeIssues), err
}

// PrefillIssue is the issue a composer starts linked to, from its ?issue=owner/repo#N, when the doer may link it.
func PrefillIssue(ctx context.Context, doer *user_model.User, owner, name string, index int64) (*issues_model.Issue, bool, error) {
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, index)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, false, err
	}
	if issue, err = LinkableIssue(ctx, doer, perm, repo, issue.ID, false); err != nil {
		if errors.Is(err, ErrIssueNotLinkable) {
			return nil, false, nil
		}
		return nil, false, err
	}
	issue.Repo = repo
	return issue, true, nil
}

// MadeIssueTask says whether Anorak made the issue, and the task that made it when the viewer (nil for an anonymous
// visitor) reads that task, for the issue page's Made by agent badge.
func MadeIssueTask(ctx context.Context, viewer *user_model.User, issue *issues_model.Issue) (made bool, task *anorak_model.AgentTask, repo *repo_model.Repository, err error) {
	m, has, err := anorak_model.GetAgentMadeIssue(ctx, issue.ID)
	if err != nil || !has {
		return false, nil, nil, err
	}
	if m.TaskID == 0 {
		return true, nil, nil, nil
	}
	tasks, repos, err := tasksWithRepos(ctx, []int64{m.TaskID})
	if err != nil {
		return false, nil, nil, err
	}
	task = tasks[m.TaskID]
	if task == nil || repos[task.RepoID] == nil {
		return true, nil, nil, nil
	}
	repo = repos[task.RepoID]
	perm, err := newViewerPerms(viewer, false).of(ctx, repo)
	if err != nil {
		return false, nil, nil, err
	}
	if !CanReadAgents(ctx, perm) || TaskHidden(perm, task) {
		return true, nil, nil, nil
	}
	return true, task, repo, nil
}
