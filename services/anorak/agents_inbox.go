// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// What the task list reads of a task the way Home's inbox sorted it (issue 430,
// the inbox itself gone with issue 1606): its group and its open pull request.

type InboxGroup int

const (
	InboxNeedsYou InboxGroup = iota
	InboxReview
	InboxRunning
	InboxQuiet
)

// InboxPull is a task's open pull request and its checks.
type InboxPull struct {
	Index   int64
	Link    string
	Checks  string // the head commit's combined status, empty when it has none
	Failing string // the first failing check's name
}

// inboxGroup sorts a task into its group, Needs you as anorak_model.NeedsDriverCond selects it; pull is its open pull
// request the doer may read, if any.
func inboxGroup(task *anorak_model.AgentTask, doerID int64, pull bool, now time.Time) InboxGroup {
	driving := task.DriverID == doerID
	if driving && task.QueuedID != "" && slices.Contains([]agent.Status{agent.StatusIdle, agent.StatusStopped, agent.StatusFailed}, task.Status) {
		return InboxNeedsYou // its held message
	}
	switch task.Status {
	case agent.StatusQueued, agent.StatusRunning:
		return InboxRunning
	case agent.StatusNeedsYou:
		if driving {
			return InboxNeedsYou
		}
		return InboxRunning // its driver's approval, mid-turn
	case agent.StatusPlanReady:
		if driving {
			return InboxNeedsYou
		}
	case agent.StatusIdle:
		switch {
		case !driving:
		case task.RepliesLive && len(task.Replies) > 0, task.ReviewStalled != "":
			return InboxNeedsYou
		case pull:
			return InboxReview
		}
	case agent.StatusFailed:
		if driving && int64(task.StatusSince) >= now.Add(-anorak_model.FailedWaitsFor).Unix() {
			return InboxNeedsYou
		}
	}
	return InboxQuiet
}

// TaskPulls are the open pull requests of the doer's idle tasks, by task ID, in the repos whose pull requests the doer
// may read (pullRepos), as Home's inbox reads them.
func TaskPulls(ctx context.Context, tasks []*anorak_model.AgentTask, doerID int64, repos map[int64]*repo_model.Repository, pullRepos map[int64]bool) map[int64]*InboxPull {
	return inboxPulls(ctx, tasks, doerID, repos, pullRepos, false)
}

// ReadyToReview is whether Home's inbox lists the task as Ready to review, given whether it has an open pull request
// the doer may read.
func ReadyToReview(task *anorak_model.AgentTask, doerID int64, pull bool, now time.Time) bool {
	return inboxGroup(task, doerID, pull, now) == InboxReview
}

// inboxPulls are the open pull requests of the doer's idle tasks, by task ID, where the doer may read them, read a
// few queries per repo whatever their number; any opens them for the doer's tasks of every status, for Overview. A
// part it can't read is logged and left out.
func inboxPulls(ctx context.Context, tasks []*anorak_model.AgentTask, doerID int64, repos map[int64]*repo_model.Repository, pullRepos map[int64]bool, anyStatus bool) map[int64]*InboxPull {
	byRepo := map[int64]map[int64]*anorak_model.AgentTask{} // repo ID to pull request index to its task
	for _, task := range tasks {
		if (anyStatus || task.Status == agent.StatusIdle) && task.DriverID == doerID && task.PRIndex != 0 && pullRepos[task.RepoID] {
			if byRepo[task.RepoID] == nil {
				byRepo[task.RepoID] = map[int64]*anorak_model.AgentTask{}
			}
			if _, taken := byRepo[task.RepoID][task.PRIndex]; !taken { // tasks sharing one keep it on the first, Home's newest
				byRepo[task.RepoID][task.PRIndex] = task
			}
		}
	}
	pulls := map[int64]*InboxPull{}
	for repoID, byIndex := range byRepo {
		var prs issues_model.PullRequestList
		if err := db.GetEngine(ctx).Where(builder.Eq{"base_repo_id": repoID}.And(builder.In("`index`", slices.Collect(maps.Keys(byIndex))))).Find(&prs); err != nil {
			log.Error("%s agents inbox: pull requests of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		if _, err := prs.LoadIssues(ctx); err != nil {
			log.Error("%s agents inbox: pull requests of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		open := map[string][]*issues_model.PullRequest{} // by head branch, in this repo
		for _, pr := range prs {
			if pr.HasMerged || pr.Issue == nil || pr.Issue.IsClosed {
				continue
			}
			pr.Issue.Repo = repos[repoID] // its link needs it, and it is this repo's
			pulls[byIndex[pr.Index].ID] = &InboxPull{Index: pr.Index, Link: pr.Issue.Link()}
			if pr.HeadRepoID == repoID {
				open[pr.HeadBranch] = append(open[pr.HeadBranch], pr)
			}
		}
		if len(open) == 0 {
			continue
		}
		branches, err := git_model.GetBranches(ctx, repoID, slices.Collect(maps.Keys(open)), false)
		if err != nil {
			log.Error("%s agents inbox: branches of repo %d: %v", logPrefix, repoID, err)
			continue
		}
		heads := map[string][]*issues_model.PullRequest{}
		for _, branch := range branches {
			heads[branch.CommitID] = append(heads[branch.CommitID], open[branch.Name]...)
		}
		for chunk := range slices.Chunk(slices.Collect(maps.Keys(heads)), maxInboxHeads) {
			statuses, err := git_model.GetLatestCommitStatusForRepoCommitIDs(ctx, repoID, chunk)
			if err != nil {
				log.Error("%s agents inbox: checks of repo %d: %v", logPrefix, repoID, err)
				break
			}
			for _, sha := range chunk {
				if combined := git_model.CalcCommitStatus(statuses[sha]); combined != nil {
					failing := ""
					for _, st := range statuses[sha] {
						if st.State.IsFailure() || st.State.IsError() {
							failing = st.Context
							break
						}
					}
					for _, pr := range heads[sha] {
						pulls[byIndex[pr.Index].ID].Checks, pulls[byIndex[pr.Index].ID].Failing = string(combined.State), failing
					}
				}
			}
		}
	}
	return pulls
}

const maxInboxHeads = 500 // GetLatestCommitStatusForRepoCommitIDs reads at most this many at once

// inboxDiffCache is where the +/- counts are kept: the instance's cache, or a small one of this process's when that
// is off, so counts still build up across refreshes.
type inboxDiffCache interface {
	Get(key string) (string, bool)
	Put(key, value string, ttl int64) error
	Delete(key string) error
}

const inboxLocalDiffs = 1024

var inboxLocalCache = &localDiffCache{entries: map[string]localDiff{}}

type localDiff struct {
	value   string
	expires time.Time
}

type localDiffCache struct {
	sync.Mutex
	entries map[string]localDiff
}

func (c *localDiffCache) Get(key string) (string, bool) {
	c.Lock()
	defer c.Unlock()
	e, has := c.entries[key]
	if !has || time.Now().After(e.expires) {
		return "", false
	}
	return e.value, true
}

func (c *localDiffCache) Delete(key string) error {
	c.Lock()
	defer c.Unlock()
	delete(c.entries, key)
	return nil
}

func (c *localDiffCache) Put(key, value string, ttl int64) error {
	c.Lock()
	defer c.Unlock()
	if len(c.entries) >= inboxLocalDiffs {
		now := time.Now()
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		for k := range c.entries { // still full of live ones: any goes
			if len(c.entries) < inboxLocalDiffs {
				break
			}
			delete(c.entries, k)
		}
	}
	c.entries[key] = localDiff{value: value, expires: time.Now().Add(time.Duration(ttl) * time.Second)}
	return nil
}

func diffCache() inboxDiffCache {
	if c := cache.GetCache(); c != nil && setting.CacheService.TTL != 0 {
		return c
	}
	return inboxLocalCache
}
