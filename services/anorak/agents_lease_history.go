// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"
)

// Past work as an attempt's docs tools read it: the repo's
// people's tasks while the driver reads tasks, its issues and pull requests while they read each unit, the rules the
// web pages use. Answers go into the task's conversation, whose readers read the repo's tasks and its issues, so
// nothing reaches a reader who couldn't read it on the web. Never with scope=mine, and only for a runner that asks
// (history=1).

var (
	errHistoryIn     = agentErr(http.StatusUnprocessableEntity, "invalid", "give in as files, artifacts, tasks, issues or pulls, or leave it out")
	errHistoryMine   = agentErr(http.StatusUnprocessableEntity, "invalid", "your own Drive holds no tasks, issues or pull requests: leave scope out with in tasks, issues or pulls, a task without a path, or an issue")
	errHistoryBoth   = agentErr(http.StatusUnprocessableEntity, "invalid", "give one of in and source, or of issue, task and source")
	errHistoryOff    = agentErr(http.StatusUnprocessableEntity, "invalid", "give a file's path")
	errNoSuchIssue   = agentErr(http.StatusNotFound, "not_found", "no such issue or pull request in this repository: give the issue number docs_search gave")
	errNoSuchHistory = agentErr(http.StatusNotFound, "not_found", "no such task in this repository: give the task number docs_search gave")
)

// leaseHistoryReader is which of the repo's past work the turn's driver reads.
func leaseHistoryReader(ctx context.Context, d *leaseDriver) (tasks, issues, pulls bool) {
	return CanReadAgents(ctx, d.perm), d.perm.CanRead(unit_model.TypeIssues), d.perm.CanRead(unit_model.TypePullRequests)
}

// leaseDriveIn reads a search's in, refusing past work its runner didn't ask for, in the person's own Drive, beside a
// source, or that the driver can't read.
func leaseDriveIn(d *leaseDriver, drive Drive, reader DriveReader, in string, source int64, history bool) (DriveIn, error) {
	switch in {
	case DriveInFiles, DriveInArtifacts:
	case DriveInTasks, DriveInIssues, DriveInPulls:
		if !history {
			return DriveIn{}, errHistoryIn
		} else if drive.Person != nil {
			return DriveIn{}, errHistoryMine
		}
	default:
		return DriveIn{}, errHistoryIn
	}
	if source != 0 {
		return DriveIn{}, errHistoryBoth
	}
	what := ""
	switch {
	case in == DriveInTasks && !reader.Tasks:
		what = "tasks"
	case in == DriveInIssues && !reader.Issues:
		what = "issues"
	case in == DriveInPulls && !reader.Pulls:
		what = "pull requests"
	}
	if what != "" {
		return DriveIn{}, agentErr(http.StatusForbidden, "refused", "%s can't read this repository's %s", d.driver.Name, what)
	}
	return DriveIn{Kind: in}, nil
}

// leaseHistoryReadable checks a read of past work's arguments: a runner that asked, the repo's Drive, one item.
func leaseHistoryReadable(drive Drive, task, source, issue int64, history bool, filePath string) error {
	switch {
	case !history:
		return errHistoryOff
	case drive.Person != nil:
		return errHistoryMine
	case source != 0 || issue != 0 && (task != 0 || filePath != ""):
		return errHistoryBoth
	}
	return nil
}

// leaseHistoryText reads a stretch of a task's conversation, or with issue of an issue or pull request, from the cursor
// next on, only the pages (turns, posts) given. The text is caught up first, so a read never lags its item. A task's
// text only grows, so its cursor keeps across new turns; an issue's changes, and a cursor of an older one starts over.
func leaseHistoryText(ctx context.Context, repo *repo_model.Repository, perm access_model.Permission, task, issue int64, pages, next string) (*agent.DriveText, error) {
	pageFrom, pageTo, err := parseDrivePages(pages)
	if err != nil {
		return nil, err
	}
	cursor, ok := parseDriveCursor(next)
	if !ok {
		return nil, errDriveCursor
	}
	answer := &agent.DriveText{Text: "text", Parts: []agent.DriveTextPart{}}
	kind, missing := anorak_model.HistoryTask, errNoSuchHistory
	var itemID int64
	if issue != 0 {
		kind, missing = anorak_model.HistoryIssue, errNoSuchIssue
		i, err := issues_model.GetIssueByIndex(ctx, repo.ID, issue)
		if issues_model.IsErrIssueNotExist(err) {
			return nil, missing
		} else if err != nil {
			return nil, err
		} else if !perm.CanRead(util.Iif(i.IsPull, unit_model.TypePullRequests, unit_model.TypeIssues)) {
			return nil, missing
		}
		itemID = i.ID
		answer.Kind, answer.Issue, answer.Title, answer.State = util.Iif(i.IsPull, agent.HitPull, agent.HitIssue), i.Index, i.Title, string(i.State())
	} else {
		if !CanReadAgents(ctx, perm) {
			return nil, missing
		}
		t, has, err := anorak_model.GetAgentTask(ctx, repo.ID, task)
		if err != nil {
			return nil, err
		} else if !has || t.NodeRunID != 0 {
			return nil, missing
		}
		itemID = t.ID
		answer.Kind, answer.Task, answer.Title = agent.HitTask, t.Index, t.Title
	}
	if err := catchUpHistory(ctx, kind, itemID); err != nil {
		return nil, err
	}
	s, err := anorak_model.GetHistorySearch(ctx, kind, itemID)
	if err != nil {
		return nil, err
	} else if s == nil {
		return nil, missing // gone meanwhile
	}
	answer.Revision = util.Iif(kind == anorak_model.HistoryTask, itemID, s.Gen)
	answer.Cut = s.Cut
	if answer.Pages, err = anorak_model.HistoryLastPage(ctx, s.ID); err != nil {
		return nil, err
	}
	if cursor.revision != 0 && cursor.revision != answer.Revision {
		answer.Changed, cursor = true, driveCursor{}
	}
	return answer, fillTextParts(answer, answer.Revision, cursor, func(from int) ([]snippetText, error) {
		parts, err := anorak_model.ListHistoryParts(ctx, s.ID, from, pageFrom, pageTo, drivePartBatch)
		texts := make([]snippetText, len(parts))
		for i, p := range parts {
			texts[i] = snippetText{Part: p.Part, Page: p.Page, Seq: p.Seq, Text: p.Text}
		}
		return texts, err
	})
}

// Past tasks of the driver's other repos, with scope repos or a
// repo: only for a person's turn run on their own account, whose journal keeps the calls and answers for that person
// alone (memory_private.go), since this task's readers may not read those repos. A repo the driver can't read tasks
// in answers as one that doesn't exist.

var (
	errReposScope   = agentErr(http.StatusUnprocessableEntity, "invalid", "give scope repos with repo, or leave scope out")
	errReposHistory = agentErr(http.StatusUnprocessableEntity, "invalid", "past tasks of other repositories need history=1")
	errReposIn      = agentErr(http.StatusUnprocessableEntity, "invalid", "other repositories are searched for past tasks only: give in tasks or leave it out, and no source")
	errReposRead    = agentErr(http.StatusUnprocessableEntity, "invalid", "give repo and a task's number, as docs_search gave them, to read another repository's task")
	errReposHere    = agentErr(http.StatusUnprocessableEntity, "invalid", "that's this repository: leave scope and repo out to search or read it")
	errReposOff     = agentErr(http.StatusForbidden, "refused", "only a person's own task, run on their own account, reads past tasks of their other repositories")
	errNoSuchRepo   = agentErr(http.StatusNotFound, "not_found", "no such repository whose tasks you may read: give owner/name as docs_search gave it")
)

// leaseHistoryRepos reports whether a turn reads past tasks of its driver's other repos: a person's planning or build
// turn (never a pipeline node's) run on its driver's own account, so the journal's hidden copy and the engine's account
// are that person's.
func leaseHistoryRepos(task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) bool {
	return (turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild) && task.NodeRunID == 0 && turn.Identity.DriverID != 0 &&
		turn.Identity.CredentialOwnerID == turn.Identity.DriverID && task.DriverID == turn.Identity.DriverID
}

// leaseReposDriver is the attempt's turn's driver, as leaseDriveReader, where leaseHistoryRepos allows the call.
func leaseReposDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope string, history bool) (*leaseDriver, error) {
	if scope != "" && scope != agent.DriveScopeRepos {
		return nil, errReposScope
	} else if !history {
		return nil, errReposHistory
	}
	d, _, err := leaseDriveReader(ctx, runner, attemptID, gen, "")
	if err != nil {
		return nil, err
	} else if !leaseHistoryRepos(d.task, d.turn) {
		return nil, errReposOff
	}
	return d, nil
}

// leaseReposNamed is the repo owner/name names, other than the turn's, whose tasks the driver reads, with their
// permission there.
func leaseReposNamed(ctx context.Context, d *leaseDriver, name string) (*repo_model.Repository, access_model.Permission, error) {
	owner, repoName, ok := strings.Cut(name, "/")
	if !ok || owner == "" || repoName == "" || strings.Contains(repoName, "/") {
		return nil, access_model.Permission{}, errNoSuchRepo
	}
	r, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, repoName)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, access_model.Permission{}, errNoSuchRepo
	} else if err != nil {
		return nil, access_model.Permission{}, err
	}
	perm, ok, err := canReadPastTasks(ctx, r, d.driver)
	switch {
	case err != nil:
		return nil, perm, err
	case !ok:
		return nil, perm, errNoSuchRepo
	case r.ID == d.repo.ID:
		return nil, perm, errReposHere
	}
	return r, perm, nil
}

// AgentLeaseHistoryReposSearch searches past tasks of the driver's other repos (or of the one repo names), from the
// after-th hit on: the dashboard's repos holding tasks, at most historyReposMax, naming some the cap left out.
func AgentLeaseHistoryReposSearch(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope, repo string, source int64, in, query string, after int, history bool) (*agent.DriveSearch, error) {
	d, err := leaseReposDriver(ctx, runner, attemptID, gen, scope, history)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(query) == "" || len(query) > 256 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "give a query of at most 256 bytes")
	} else if source != 0 || in != "" && in != DriveInTasks {
		return nil, errReposIn
	}
	var repos, leftOut []*repo_model.Repository
	if repo != "" {
		r, _, err := leaseReposNamed(ctx, d, repo)
		if err != nil {
			return nil, err
		}
		repos = []*repo_model.Repository{r}
	} else if repos, leftOut, err = pastTaskRepos(ctx, d.driver, d.repo.ID); err != nil {
		return nil, err
	}
	after = max(after, 0)
	res, err := searchPastTasks(ctx, repos, query, after)
	if errors.Is(err, ErrDocsSearchNotReady) {
		return nil, errDriveNotReady
	} else if err != nil {
		return nil, err
	}
	answer := &agent.DriveSearch{Total: res.Total, About: res.About, Files: make([]agent.DriveSearchFile, 0, len(res.Files)), Repos: len(repos)}
	for _, r := range leftOut {
		answer.ReposLeftOut = append(answer.ReposLeftOut, r.FullName())
	}
	fillDriveSearch(answer, res, after)
	return answer, nil
}

// AgentLeaseHistoryReposText reads a stretch of a past task's conversation in another repo of the driver's, as
// leaseHistoryText reads one of the turn's repo.
func AgentLeaseHistoryReposText(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, scope, repo string, task, source, issue int64, history bool, filePath, pages, next string) (*agent.DriveText, error) {
	d, err := leaseReposDriver(ctx, runner, attemptID, gen, scope, history)
	if err != nil {
		return nil, err
	}
	if repo == "" || task <= 0 || source != 0 || issue != 0 || filePath != "" {
		return nil, errReposRead
	}
	r, perm, err := leaseReposNamed(ctx, d, repo)
	if err != nil {
		return nil, err
	}
	t, err := leaseHistoryText(ctx, r, perm, task, 0, pages, next)
	if err != nil {
		return nil, err
	}
	t.Repo = r.FullName()
	return t, nil
}
