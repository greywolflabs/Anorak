// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	notify_service "gitea.dev/services/notify"

	"xorm.io/builder"
)

// Issues an agent creates with create_issue (docs/anorak/agents.md, "The create_issue tool"), posted as the turn's
// driver, each marked as made by agent and linked to the task by an issue.created the server writes.

// What keeps a person from posting an issue by hand, as cantPostIssue gives it.
const (
	barArchived  = "archived"
	barIssuesOff = "issues_off"
	barCantRead  = "cant_read"
	barBlocked   = "blocked"
)

// issueBar is why a person can't post an issue: code for the caller to tell apart, why to show the agent.
type issueBar struct{ code, why string }

// cantPostIssue says why user can't post an issue in repo by hand, no code when they can: the repo's issues are on and
// not an external tracker, it isn't archived, they read its issues and its owner hasn't blocked them. They can sign
// in, which the caller checked.
func cantPostIssue(ctx context.Context, user *user_model.User, repo *repo_model.Repository) (issueBar, error) {
	switch {
	case repo.IsArchived:
		return issueBar{barArchived, repo.FullName() + " is archived"}, nil
	case !repo.UnitEnabled(ctx, unit_model.TypeIssues):
		return issueBar{barIssuesOff, repo.FullName() + " has no issues here"}, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
	if err != nil {
		return issueBar{}, err
	}
	switch {
	case !perm.CanRead(unit_model.TypeIssues):
		return issueBar{barCantRead, fmt.Sprintf("%s can't read the issues of %s", user.Name, repo.FullName())}, nil
	case user_model.IsUserBlockedBy(ctx, user, repo.OwnerID):
		return issueBar{barBlocked, fmt.Sprintf("%s is blocked by the owner of %s", user.Name, repo.FullName())}, nil
	}
	return issueBar{}, nil
}

// issueRepos are the repos a task's create_issue may post in: its own, then the pipeline repos it links or uses.
func issueRepos(ctx context.Context, repo *repo_model.Repository) ([]*repo_model.Repository, error) {
	links, err := anorak_model.ListReachableCIRepos(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	return append([]*repo_model.Repository{repo}, slices.DeleteFunc(links, func(r *repo_model.Repository) bool { return r.ID == repo.ID })...), nil
}

// leaseCreateIssue says whether a turn's lease offers create_issue: a build turn, not a fix, whose driver could post an
// issue in one of the task's issue repos.
func leaseCreateIssue(ctx context.Context, repo *repo_model.Repository, turn *anorak_model.AgentTurn) (bool, error) {
	if turn.Mode != agent.PhaseBuild || turn.Fix != nil {
		return false, nil
	}
	driver, err := user_model.GetUserByID(ctx, turn.Identity.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !driver.IsActive || driver.ProhibitLogin {
		return false, nil
	}
	repos, err := issueRepos(ctx, repo)
	if err != nil {
		return false, err
	}
	for _, r := range repos {
		bar, err := cantPostIssue(ctx, driver, r)
		if err != nil {
			return false, err
		}
		if bar.code == "" {
			return true, nil
		}
	}
	return false, nil
}

func issueInvalid(format string, args ...any) error {
	return agentErr(http.StatusUnprocessableEntity, "invalid", format, args...)
}

// AgentLeaseCreateIssue creates an issue for the turn's create_issue call as its driver, marks it as made by agent and
// links it to the task, or answers the issue the same call made before.
func AgentLeaseCreateIssue(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, in agent.IssueCreate) (*agent.IssueCreatedAnswer, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if d.turn.Mode != agent.PhaseBuild || d.turn.Fix != nil {
		return nil, agentErr(http.StatusForbidden, "refused", "only build turns create issues")
	}
	title := agent.CleanLine(in.Title)
	switch {
	case title == "" || utf8.RuneCountInString(title) > agent.MaxNewIssueTitle || strings.ContainsAny(in.Title, "\r\n"):
		return nil, issueInvalid("title must be 1 to %d characters on one line", agent.MaxNewIssueTitle)
	case len(in.Body) > agent.MaxNewIssueBody || !utf8.ValidString(in.Body):
		return nil, issueInvalid("body must be text of at most %d KiB", agent.MaxNewIssueBody/1024)
	case len(in.Labels) > agent.MaxIssueLabels:
		return nil, issueInvalid("give at most %d labels", agent.MaxIssueLabels)
	case in.CallID == "" || len(in.CallID) > agent.MaxIssueCallIDLen:
		return nil, issueInvalid("call_id must be the engine's call, at most %d bytes", agent.MaxIssueCallIDLen)
	}
	closes := in.Closes == nil || *in.Closes

	var made *anorak_model.AgentMadeIssue
	var leftOut []string
	key := anorak_model.MadeIssueCallKey(attemptID, in.CallID)
	err = globallock.LockAndDo(ctx, madeIssuesLockKey(d.repo.ID, d.task.Index), func(ctx context.Context) error {
		had, has, err := anorak_model.GetAgentMadeIssueByCall(ctx, key)
		if err != nil {
			return err
		} else if has { // the issue it made, wherever the task's links point now
			perm, err := stillReads(ctx, d.driver, had.IssueRepoID)
			if err != nil {
				return err
			}
			if len(in.Labels) > 0 && !perm.CanWrite(unit_model.TypeIssues) { // a retry names the same labels
				leftOut = slices.Clone(in.Labels)
			}
			made = had
			logAgentError("note made issues", d.repo, d.task.Index, writeMadeIssueEvents(ctx, d.repo, d.task.Index))
			return nil
		}
		repos, err := issueRepos(ctx, d.repo)
		if err != nil {
			return err
		}
		target := repos[0]
		if in.Repo != "" {
			i := slices.IndexFunc(repos, func(r *repo_model.Repository) bool { return strings.EqualFold(r.FullName(), in.Repo) })
			if i < 0 {
				return issueInvalid("repo must be this task's repository or a pipeline repository it links")
			}
			target = repos[i]
		}
		if bar, err := cantPostIssue(ctx, d.driver, target); err != nil {
			return err
		} else if bar.code != "" {
			return agentErr(http.StatusForbidden, "refused", "%s", bar.why)
		}
		if n, err := anorak_model.CountAgentMadeIssues(ctx, d.task.ID, agent.MadeIssueTool); err != nil {
			return err
		} else if n >= agent.MaxToolIssues {
			return agentErr(http.StatusConflict, "too_many", "a task creates at most %d issues", agent.MaxToolIssues)
		}
		if links, err := anorak_model.AgentIssueLinks(ctx, d.task.ID); err != nil {
			return err
		} else if len(links) >= agent.MaxIssueLinks {
			return agentErr(http.StatusConflict, "too_many_links", "the task links %d issues already, the most it may", agent.MaxIssueLinks)
		}
		var labelIDs []int64
		if labelIDs, leftOut, err = issueLabels(ctx, d.driver, target, in.Labels); err != nil {
			return err
		}
		made = &anorak_model.AgentMadeIssue{TaskID: d.task.ID, TaskRepoID: d.repo.ID, TaskIndex: d.task.Index, Kind: agent.MadeIssueTool, Closes: closes, CallKey: key}
		if err := postMadeIssue(ctx, d.driver, target, title, in.Body, labelIDs, made, nil); err != nil {
			return err
		}
		logAgentError("note made issues", d.repo, d.task.Index, writeMadeIssueEvents(ctx, d.repo, d.task.Index)) // else reconciliation writes it
		return nil
	})
	if err != nil {
		return nil, err
	}
	issue, err := issues_model.GetIssueByID(ctx, made.IssueID)
	if err != nil {
		return nil, err
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return nil, err
	}
	linked, err := db.Exist[anorak_model.AgentIssueLink](ctx, builder.Eq{"task_id": d.task.ID, "issue_id": issue.ID, "pending_unlink": false})
	if err != nil {
		return nil, err
	}
	return &agent.IssueCreatedAnswer{Number: issue.Index, Repo: issue.Repo.FullName(), URL: issue.HTMLURL(ctx), Linked: linked, LabelsLeftOut: leftOut}, nil
}

// stillReads is the driver's permission on the repo a retried call made its issue in, refused without naming the issue
// when they can no longer read its issues.
func stillReads(ctx context.Context, driver *user_model.User, repoID int64) (access_model.Permission, error) {
	var perm access_model.Permission
	refused := agentErr(http.StatusForbidden, "refused", "%s can no longer read the issues where this call created one", driver.Name)
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return perm, refused
	} else if err != nil {
		return perm, err
	}
	if perm, err = access_model.GetDoerRepoPermission(ctx, repo, driver); err != nil {
		return perm, err
	}
	if !perm.CanRead(unit_model.TypeIssues) {
		return perm, refused
	}
	return perm, nil
}

// madeIssuesLockKey is the lock of a task's own under which it makes issues and notes them: never the repo's agent
// lock, since Gitea's create notifies and runs triggers, which write tasks.
func madeIssuesLockKey(repoID, index int64) string {
	return fmt.Sprintf("anorak_task_made_issues_%d_%d", repoID, index)
}

// issueLabels resolves label names in repo, its own or its owner's: all left out when user can't set labels there, as
// Gitea's own form leaves them out, and an unknown one refused.
func issueLabels(ctx context.Context, user *user_model.User, repo *repo_model.Repository, names []string) (ids []int64, leftOut []string, err error) {
	if len(names) == 0 {
		return nil, nil, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
	if err != nil {
		return nil, nil, err
	}
	if !perm.CanWrite(unit_model.TypeIssues) {
		return nil, slices.Clone(names), nil
	}
	if err := repo.LoadOwner(ctx); err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		label, err := issues_model.GetLabelInRepoByName(ctx, repo.ID, name)
		if errors.Is(err, util.ErrNotExist) && repo.Owner.IsOrganization() {
			label, err = issues_model.GetLabelInOrgByName(ctx, repo.OwnerID, name)
		}
		if errors.Is(err, util.ErrNotExist) {
			return nil, nil, issueInvalid("%s has no label %q", repo.FullName(), name)
		} else if err != nil {
			return nil, nil, err
		}
		if !slices.Contains(ids, label.ID) {
			ids = append(ids, label.ID)
		}
	}
	return ids, nil, nil
}

// postMadeIssue posts an issue as poster with its made by agent marker, and what also records it, in one transaction,
// then notifies as Gitea's own create does. made gets the issue.
func postMadeIssue(ctx context.Context, poster *user_model.User, repo *repo_model.Repository, title, body string, labelIDs []int64, made *anorak_model.AgentMadeIssue, also func(context.Context) error) error {
	issue := &issues_model.Issue{RepoID: repo.ID, Repo: repo, Title: title, PosterID: poster.ID, Poster: poster, Content: body}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := issues_model.NewIssue(ctx, repo, issue, labelIDs, nil); err != nil {
			return err
		}
		made.IssueID, made.IssueRepoID = issue.ID, repo.ID
		if err := db.Insert(ctx, made); err != nil || also == nil {
			return err
		}
		return also(ctx)
	}); err != nil {
		return err
	}
	mentions, err := issues_model.FindAndUpdateIssueMentions(ctx, issue, poster, issue.Content)
	if err != nil {
		log.Error("%s mentions of made issue %d: %v", logPrefix, issue.ID, err)
	}
	notify_service.NewIssue(ctx, issue, mentions)
	if len(issue.Labels) > 0 {
		notify_service.IssueChangeLabels(ctx, poster, issue, issue.Labels, nil)
	}
	return nil
}

// madeIssueEventID is the ID of the issue.created of a made issue: the same on every try, so the task gets it once.
func madeIssueEventID(repoID, issueID int64) string {
	return derivedEventID(fmt.Appendf(nil, "issue.created\x00%d\x00%d", repoID, issueID))
}

// writeMadeIssueEvents writes the issue.created of each of the task's made issues whose event isn't written, a batch at
// a time, then its pull request lines when they're due. A damaged task takes none, which isn't a failure.
func writeMadeIssueEvents(ctx context.Context, repo *repo_model.Repository, index int64) error {
	for range maxAppendTries {
		more := false
		written, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
			if task == nil {
				return &writePlan{done: true}, nil
			}
			rows, err := anorak_model.UnnotedAgentMadeIssues(ctx, task.ID)
			if err != nil || len(rows) == 0 {
				return &writePlan{done: true}, err
			}
			ids := make([]string, len(rows))
			for i, m := range rows {
				ids[i] = madeIssueEventID(repo.ID, m.IssueID)
			}
			held, err := anorak_model.AgentEventIDsHeld(ctx, task.ID, ids)
			if err != nil {
				return nil, err
			}
			var events []agent.Envelope
			for i, m := range rows {
				if held.Contains(ids[i]) {
					continue
				}
				data, err := json.Marshal(agent.IssueCreated{IssueID: m.IssueID, Kind: m.Kind, Closes: m.Closes})
				if err != nil {
					return nil, err
				}
				events = append(events, agent.Envelope{ID: ids[i], Kind: agent.KindIssueCreated, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data})
			}
			if len(events) == 0 {
				return &writePlan{done: true}, nil
			}
			more = len(events) > journal.MaxBatchEvents
			return &writePlan{events: events[:min(len(events), journal.MaxBatchEvents)]}, nil
		})
		if errors.Is(err, errAgentsDamaged) {
			return nil
		} else if err != nil {
			return err
		}
		if !more {
			if written.task == nil || !needsPullLines(written.task) {
				return nil
			}
			return syncTaskPullLines(ctx, repo, index)
		}
	}
	return errAgentsBusy
}

// noteMadeIssues writes the issue.created events a crash after making an issue left out, for every task.
func noteMadeIssues(ctx context.Context) {
	tasks, err := anorak_model.TasksWithUnnotedAgentMadeIssues(ctx)
	if err != nil {
		log.Error("%s made issues to note: %v", logPrefix, err)
		return
	}
	for _, t := range tasks {
		repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
		if err != nil {
			log.Error("%s made issues of task %d: %v", logPrefix, t.ID, err)
			continue
		}
		err = globallock.LockAndDo(ctx, madeIssuesLockKey(repo.ID, t.Index), func(ctx context.Context) error {
			return writeMadeIssueEvents(ctx, repo, t.Index)
		})
		logAgentError("note made issues", repo, t.Index, err)
	}
}
